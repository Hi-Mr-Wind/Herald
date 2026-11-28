// API 客户端：Bearer 鉴权（会话 token 存 localStorage）、JSON 编解码、统一错误。
import type { LoginResult } from './types';

// —— 会话 token（WebUI 登录态） ——
const TOKEN_STORE = 'herald_token';

export function getToken(): string {
  return localStorage.getItem(TOKEN_STORE) || '';
}
export function setToken(token: string) {
  if (token) localStorage.setItem(TOKEN_STORE, token);
  else localStorage.removeItem(TOKEN_STORE);
}
export function clearToken() {
  localStorage.removeItem(TOKEN_STORE);
}

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

// —— 401 → 未授权回调：注册后收到 401 时触发；防抖窗口内只触发一次 ——
type UnauthorizedCb = () => void;
const unauthorizedCbs = new Set<UnauthorizedCb>();
let lastUnauthorizedAt = 0;
/** 防抖窗口（ms）：并发请求同时 401 只通知一次。 */
const UNAUTHORIZED_DEBOUNCE_MS = 2500;

/**
 * 注册未授权回调（收到 401 且清 token 后触发）。
 * 返回取消注册函数，可直接用作 useEffect 的清理函数。
 */
export function onUnauthorized(cb: UnauthorizedCb): () => void {
  unauthorizedCbs.add(cb);
  return () => {
    unauthorizedCbs.delete(cb);
  };
}

function handleUnauthorized() {
  clearToken();
  const now = Date.now();
  if (now - lastUnauthorizedAt < UNAUTHORIZED_DEBOUNCE_MS) return; // 防抖：只触发一次
  lastUnauthorizedAt = now;
  unauthorizedCbs.forEach((cb) => {
    try {
      cb();
    } catch {
      /* 单个回调异常不影响其余回调 */
    }
  });
}

async function request<T>(method: string, path: string, body?: unknown, raw?: boolean): Promise<T> {
  const headers: Record<string, string> = {};
  const token = getToken();
  if (token) headers['Authorization'] = 'Bearer ' + token;
  let payload: BodyInit | undefined;
  if (body !== undefined) {
    if (raw) payload = body as BodyInit;
    else {
      headers['Content-Type'] = 'application/json';
      payload = JSON.stringify(body);
    }
  }
  const resp = await fetch(path, { method, headers, body: payload });
  const text = await resp.text();
  let data: unknown = text;
  try { data = JSON.parse(text); } catch { /* 保留原文 */ }
  if (!resp.ok) {
    // 401（登录接口自身的 401 只是口令错误，不触发跳转）→ 清 token + 通知一次
    if (resp.status === 401 && !path.startsWith('/v1/auth/login')) handleUnauthorized();
    const msg = (data as { error?: string })?.error || text || `HTTP ${resp.status}`;
    throw new ApiError(resp.status, msg);
  }
  return data as T;
}

export const api = {
  get: <T>(path: string) => request<T>('GET', path),
  post: <T>(path: string, body?: unknown) => request<T>('POST', path, body),
  postRaw: <T>(path: string, body: BodyInit) => request<T>('POST', path, body, true),
  put: <T>(path: string, body?: unknown) => request<T>('PUT', path, body),
  del: <T>(path: string) => request<T>('DELETE', path),
  text: async (path: string) => {
    const token = getToken();
    const resp = await fetch(path, { headers: token ? { Authorization: 'Bearer ' + token } : {} });
    if (!resp.ok) {
      if (resp.status === 401) handleUnauthorized();
      throw new ApiError(resp.status, `HTTP ${resp.status}`);
    }
    return resp.text();
  },
};

// —— 鉴权便捷方法（只做接口调用；token 写入由调用方决定） ——

/** 登录：200 → LoginResult{token,username,must_change_password}；401 → ApiError。 */
export function login(username: string, password: string): Promise<LoginResult> {
  return request<LoginResult>('POST', '/v1/auth/login', { username, password });
}

/** 修改密码（需 Bearer 会话）：200 成功；400 口令不合规。 */
export async function changePassword(oldPassword: string, newPassword: string): Promise<void> {
  await request<unknown>('POST', '/v1/auth/change-password', {
    old_password: oldPassword,
    new_password: newPassword,
  });
}

/** 退出登录：尽力通知服务端，随后无论结果都清掉本地 token。 */
export async function logout(): Promise<void> {
  try {
    await request<unknown>('POST', '/v1/auth/logout');
  } catch {
    /* 会话可能已失效；本地照常清理 */
  }
  clearToken();
}

/** 解析路由 strategy 字段（可能是字符串或对象）。 */
export function parseStrategy(raw: string | import('./types').Strategy | undefined): import('./types').Strategy {
  if (!raw) return { type: 'fanout' };
  if (typeof raw === 'string') {
    try { return JSON.parse(raw); } catch { return { type: 'fanout' }; }
  }
  return raw;
}
