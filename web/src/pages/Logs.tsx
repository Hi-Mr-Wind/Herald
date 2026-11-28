import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { api } from '../api/client';
import type { LogLines } from '../api/types';
import { useInterval } from '../lib/hooks';
import { errOf, fmtTime } from '../lib/util';

const AUTO_REFRESH_MS = 3000;
const LIMIT_OPTIONS = [200, 500, 1000];
const LEVEL_RE = /\blevel=(\w+)/;

/** slog TextHandler 行着色：ERROR 红、WARN 黄、INFO/其他 灰白。 */
function lineColor(line: string): string {
  const m = LEVEL_RE.exec(line);
  const lv = (m?.[1] ?? '').toUpperCase();
  if (lv === 'ERROR' || lv === 'FATAL') return 'var(--bad)';
  if (lv === 'WARN' || lv === 'WARNING') return 'var(--warn)';
  return 'var(--fg)';
}

/** 系统日志：monospace tail 视图，按级别着色，自动刷新时只在已到底部才跟随。 */
export default function Logs() {
  const [lines, setLines] = useState<string[]>([]);
  const [limit, setLimit] = useState(200);
  const [auto, setAuto] = useState(true);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [lastRefresh, setLastRefresh] = useState('');

  const boxRef = useRef<HTMLPreElement>(null);
  /** 刷新瞬间是否已贴在底部（贴底才跟随，否则保持阅读位置）。 */
  const followRef = useRef(true);
  /** 刷新前的 scrollTop，未贴底时恢复用。 */
  const pendingTopRef = useRef<number | null>(null);

  const load = useCallback(async () => {
    const el = boxRef.current;
    if (el) {
      followRef.current = el.scrollTop + el.clientHeight >= el.scrollHeight - 24;
      pendingTopRef.current = el.scrollTop;
    }
    setLoading(true);
    setError('');
    try {
      const data = await api.get<LogLines>('/v1/admin/logs?limit=' + limit);
      setLines(data.lines);
      setLastRefresh(fmtTime(new Date().toISOString()));
    } catch (e) {
      setError(errOf(e));
    } finally {
      setLoading(false);
    }
  }, [limit]);

  useEffect(() => {
    void load();
  }, [load]);

  useInterval(() => void load(), auto ? AUTO_REFRESH_MS : null);

  // 刷新后：贴底 → 滚到底部；未贴底 → 恢复原滚动位置
  useLayoutEffect(() => {
    const el = boxRef.current;
    if (!el) return;
    if (followRef.current) {
      el.scrollTop = el.scrollHeight;
    } else if (pendingTopRef.current !== null) {
      el.scrollTop = pendingTopRef.current;
    }
    pendingTopRef.current = null;
  }, [lines]);

  function jumpBottom() {
    const el = boxRef.current;
    if (!el) return;
    el.scrollTop = el.scrollHeight;
    followRef.current = true;
  }

  return (
    <div>
      <div className="page-title">
        系统日志<small>slog 行式输出，新→旧追加于底部</small>
      </div>

      <div className="card">
        <div className="toolbar">
          <select value={limit} onChange={(e) => setLimit(Number(e.target.value))}>
            {LIMIT_OPTIONS.map((n) => (
              <option key={n} value={n}>
                最近 {n} 行
              </option>
            ))}
          </select>
          <label style={{ margin: 0 }}>
            <input type="checkbox" checked={auto} onChange={(e) => setAuto(e.target.checked)} /> 自动刷新（3
            秒）
          </label>
          <button onClick={() => void load()}>刷新</button>
          <button onClick={jumpBottom}>跳到底部</button>
          <div className="spacer" />
          <span className="muted">共 {lines.length} 行</span>
          <span className="muted">上次刷新 {lastRefresh || '—'}</span>
        </div>
        <div className="muted" style={{ marginBottom: 8, fontSize: 12 }}>
          着色：<span style={{ color: 'var(--bad)' }}>ERROR</span> ·{' '}
          <span style={{ color: 'var(--warn)' }}>WARN</span> ·{' '}
          <span style={{ color: 'var(--fg)' }}>INFO</span>
        </div>

        {error && (
          <div className="msg">
            <span className="pill bad">{error}</span>
          </div>
        )}

        <pre
          className="out"
          ref={boxRef}
          onScroll={() => {
            const el = boxRef.current;
            if (!el) return;
            followRef.current = el.scrollTop + el.clientHeight >= el.scrollHeight - 24;
          }}
          style={{ maxHeight: 'calc(100vh - 300px)' }}
        >
          {lines.length === 0 ? (
            <span className="muted">{loading ? '加载中…' : '暂无日志（日志环未启用或为空）'}</span>
          ) : (
            lines.map((l, i) => (
              <span key={i} style={{ display: 'block', color: lineColor(l) }}>
                {l}
              </span>
            ))
          )}
        </pre>
      </div>
    </div>
  );
}
