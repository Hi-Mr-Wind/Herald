// 会话状态与口令策略。传输层（token 存取 / 401 处理）在 api/client.ts，
// 这里只管"登录态语义"：是否已登录、当前用户名、口令校验规则。
import { clearToken, getToken, setToken } from '../api/client';
import type { LoginResult } from '../api/types';

const USER_STORE = 'herald_username';

/** 新口令最小长度。 */
export const MIN_PASSWORD_LENGTH = 6;

/** 是否已登录（存在会话 token）。 */
export function isLoggedIn(): boolean {
  return !!getToken();
}

/** 当前登录用户名（登录成功时写入，供页面展示）。 */
export function getUsername(): string {
  return localStorage.getItem(USER_STORE) || '';
}

/**
 * 登录成功后写入会话：保存 token（改密等接口需要 Bearer）与用户名。
 * must_change_password 的登录同样返回可用 token，改密步骤依赖它。
 */
export function saveSession(result: LoginResult): void {
  setToken(result.token);
  localStorage.setItem(USER_STORE, result.username);
}

/** 清除会话（退出登录时调用）。 */
export function clearSession(): void {
  clearToken();
  localStorage.removeItem(USER_STORE);
}

/** 新口令校验：返回错误文案，null 表示通过。 */
export function validateNewPassword(pw: string): string | null {
  if (pw.length < MIN_PASSWORD_LENGTH) return `新密码至少 ${MIN_PASSWORD_LENGTH} 位`;
  return null;
}

/** 确认口令一致性校验：返回错误文案，null 表示通过。 */
export function validatePasswordConfirm(pw: string, confirm: string): string | null {
  if (pw !== confirm) return '两次输入的新密码不一致';
  return null;
}
