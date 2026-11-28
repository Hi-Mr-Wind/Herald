// 管理台页面共享的工具函数。

/** 把任意异常转成可展示的错误消息（ApiError.message 优先）。 */
export function errOf(e: unknown): string {
  if (e instanceof Error && e.message) return e.message;
  return String(e);
}

/** ISO 时间 → 本地可读时间；空值显示 —。 */
export function fmtTime(s?: string | null): string {
  if (!s) return '—';
  const d = new Date(s);
  if (Number.isNaN(d.getTime())) return s;
  return d.toLocaleString('zh-CN', { hour12: false });
}

/** JSON 值 → 缩进文本（纯字符串原样展示）。 */
export function pretty(v: unknown): string {
  if (v === undefined || v === null) return '—';
  if (typeof v === 'string') return v;
  try {
    return JSON.stringify(v, null, 2) ?? String(v);
  } catch {
    return String(v);
  }
}

export type JsonParseResult = { ok: true; value: unknown } | { ok: false; error: string };

/** 校验并解析 JSON 文本（表单提交前用），失败给出错误文案。 */
export function parseJson(text: string): JsonParseResult {
  try {
    return { ok: true, value: JSON.parse(text) as unknown };
  } catch (e) {
    return { ok: false, error: errOf(e) };
  }
}

/** 状态 → .pill 配色：成功 ok、失败 bad、等待/部分成功 mid、其余 info。 */
export function pillClass(status: string): string {
  switch (status) {
    case 'sent':
    case 'succeeded':
    case 'closed':
    case 'ok':
      return 'ok';
    case 'failed':
    case 'dead':
    case 'open':
    case 'error':
      return 'bad';
    case 'waiting':
    case 'partially_sent':
    case 'half-open':
    case 'suppressed':
      return 'mid';
    default:
      return 'info';
  }
}
