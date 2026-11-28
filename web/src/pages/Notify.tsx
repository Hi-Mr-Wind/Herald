// 发通知：按路由入队一条消息，随后自动拉取消息明细。
// notify 扩展：消息格式（text/markdown/card/custom）+ 高级字段（metadata/attachments/params/app_id）
// + TTL/schedule_at；「发送预演（dry-run）」零写入返回渠道/定时/notes 预览，确认后可「真实发送」（同一表单）。
import { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../api/client';
import type {
  Attachment,
  NotifyPreview,
  MessageDetail,
  NotifyEx,
  NotifyResult,
  Route,
} from '../api/types';
import MessageDetailCard from '../components/MessageDetailCard';
import { errOf, fmtTime, parseJson, pretty } from '../lib/util';

interface TargetRow {
  kind: string;
  id: string;
}

interface MetaRow {
  key: string;
  value: string;
}

interface AttRow {
  type: Attachment['type'];
  url: string;
  name: string;
}

/** POST /v1/notify 请求体：NotifyEx（format/metadata/attachments/params/app_id/dry_run）
 *  + 路由/幂等/payload/targets/ttl/schedule_at（types.ts 的 NotifyEx 未含后几项，此处本地扩展）。 */
type NotifyBody = NotifyEx & {
  route_id: string;
  idempotency_key?: string;
  payload: Record<string, unknown>;
  targets?: { kind: string; id: string }[];
  ttl?: string;
  schedule_at?: string;
};

type Fmt = NonNullable<NotifyEx['format']>;

const FORMATS: Fmt[] = ['text', 'markdown', 'card', 'custom'];
const ATT_TYPES: Attachment['type'][] = ['image', 'audio', 'video', 'file', 'link'];
// Go duration：1h / 30m / 2h45m / 500ms …
const TTL_RE = /^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/;

function isJsonObject(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v);
}

type BuildResult = { ok: true; body: NotifyBody } | { ok: false; error: string };

/** 发通知：按路由入队一条消息，随后自动拉取消息明细。 */
export default function Notify() {
  const [routes, setRoutes] = useState<Route[]>([]);
  const [routeId, setRouteId] = useState('');
  const [idemKey, setIdemKey] = useState('');
  const [fmt, setFmt] = useState<Fmt>('text');
  const [payloadText, setPayloadText] = useState(
    JSON.stringify({ title: '通知标题', content: '通知内容' }, null, 2),
  );
  const [targets, setTargets] = useState<TargetRow[]>([]);
  const [ttl, setTtl] = useState('');
  const [scheduleAt, setScheduleAt] = useState('');
  const [appId, setAppId] = useState('');
  const [metaRows, setMetaRows] = useState<MetaRow[]>([]);
  const [attRows, setAttRows] = useState<AttRow[]>([]);
  const [paramsText, setParamsText] = useState('');
  const [sending, setSending] = useState(false);
  const [error, setError] = useState('');

  const [dryPreview, setDryPreview] = useState<NotifyPreview | null>(null);
  const [result, setResult] = useState<NotifyResult | null>(null);
  const [detail, setDetail] = useState<MessageDetail | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  const [detailError, setDetailError] = useState('');
  const timerRef = useRef<number | null>(null);

  const loadDetail = useCallback(async (id: string) => {
    setDetailLoading(true);
    setDetailError('');
    try {
      const d = await api.get<MessageDetail>('/v1/messages/' + encodeURIComponent(id));
      setDetail(d);
    } catch (e) {
      setDetail(null);
      setDetailError(errOf(e));
    } finally {
      setDetailLoading(false);
    }
  }, []);

  useEffect(() => {
    async function run() {
      try {
        const rs = await api.get<Route[]>('/v1/admin/routes');
        setRoutes(rs);
        setRouteId((prev) => prev || (rs[0]?.id ?? ''));
      } catch (e) {
        setError(errOf(e));
      }
    }
    void run();
    return () => {
      if (timerRef.current !== null) window.clearTimeout(timerRef.current);
    };
  }, []);

  /** 组装请求体并做前端校验；dry-run 与真实发送共用同一表单。 */
  function buildBody(dryRun: boolean): BuildResult {
    if (!routeId) return { ok: false, error: '请先选择路由' };
    const payload = parseJson(payloadText.trim() || '{}');
    if (!payload.ok) return { ok: false, error: 'payload JSON 语法错误：' + payload.error };
    if (!isJsonObject(payload.value)) return { ok: false, error: 'payload 必须是 JSON 对象' };

    let params: Record<string, unknown> | undefined;
    if (paramsText.trim()) {
      const p = parseJson(paramsText.trim());
      if (!p.ok) return { ok: false, error: 'params JSON 语法错误：' + p.error };
      if (!isJsonObject(p.value)) {
        return { ok: false, error: 'params 必须是 JSON 对象（工作流控制参数，覆盖同名 payload）' };
      }
      params = p.value;
    }

    const metadata: Record<string, string> = {};
    for (const m of metaRows) {
      const k = m.key.trim();
      if (k) metadata[k] = m.value;
    }

    const attachments: Attachment[] = [];
    for (const a of attRows) {
      const url = a.url.trim();
      if (!url) continue;
      attachments.push({ type: a.type, url, name: a.name.trim() || undefined });
    }

    const t = ttl.trim();
    if (t && !TTL_RE.test(t)) {
      return { ok: false, error: 'ttl 不是合法的 Go duration（如 1h、30m、2h45m）' };
    }

    let scheduleIso: string | undefined;
    if (scheduleAt.trim()) {
      const d = new Date(scheduleAt);
      if (Number.isNaN(d.getTime())) return { ok: false, error: '定时发送时间不合法' };
      scheduleIso = d.toISOString();
    }

    const ts = targets
      .filter((t2) => t2.kind.trim() && t2.id.trim())
      .map((t2) => ({ kind: t2.kind.trim(), id: t2.id.trim() }));

    return {
      ok: true,
      body: {
        route_id: routeId,
        idempotency_key: idemKey.trim() || undefined,
        format: fmt,
        app_id: appId.trim() || undefined,
        payload: payload.value,
        targets: ts.length > 0 ? ts : undefined,
        metadata: Object.keys(metadata).length > 0 ? metadata : undefined,
        attachments: attachments.length > 0 ? attachments : undefined,
        params,
        ttl: t || undefined,
        schedule_at: scheduleIso,
        dry_run: dryRun,
      },
    };
  }

  /** 发送预演（dry-run）：同路径校验与展开，零写入；展示渠道表 + notes + 定时。 */
  async function submitDryRun() {
    if (sending) return;
    setError('');
    setResult(null);
    setDetail(null);
    setDetailError('');
    setDryPreview(null);
    const built = buildBody(true);
    if (!built.ok) {
      setError(built.error);
      return;
    }
    setSending(true);
    try {
      const res = await api.post<{ dry_run: boolean; preview: NotifyPreview }>(
        '/v1/notify',
        built.body,
      );
      setDryPreview(res.preview);
    } catch (e) {
      setError(errOf(e));
    } finally {
      setSending(false);
    }
  }

  /** 真实发送：入队消息，随后自动加载明细。 */
  async function submit() {
    if (sending) return;
    setError('');
    setResult(null);
    setDetail(null);
    setDetailError('');
    setDryPreview(null);
    const built = buildBody(false);
    if (!built.ok) {
      setError(built.error);
      return;
    }
    setSending(true);
    try {
      const res = await api.post<NotifyResult>('/v1/notify', built.body);
      setResult(res);
      if (timerRef.current !== null) window.clearTimeout(timerRef.current);
      timerRef.current = window.setTimeout(() => {
        timerRef.current = null;
        void loadDetail(res.message_id);
      }, 1200);
    } catch (e) {
      setError(errOf(e));
    } finally {
      setSending(false);
    }
  }

  return (
    <div>
      <div className="page-title">
        发通知<small>按路由入队消息，提交后自动加载消息明细；可先「发送预演」确认渠道与定时</small>
      </div>
      {error && (
        <div className="msg">
          <span className="pill bad">{error}</span>
        </div>
      )}

      <div className="card">
        <h2>新建通知</h2>
        <label>路由</label>
        <select value={routeId} onChange={(e) => setRouteId(e.target.value)}>
          {routes.length === 0 && <option value="">（暂无路由，请先在「路由」页创建）</option>}
          {routes.map((r) => (
            <option key={r.id} value={r.id}>
              {r.id}（{r.name}）
            </option>
          ))}
        </select>

        <div className="row">
          <div>
            <label>消息格式</label>
            <select value={fmt} onChange={(e) => setFmt(e.target.value as Fmt)}>
              {FORMATS.map((f) => (
                <option key={f} value={f}>
                  {f}
                </option>
              ))}
            </select>
          </div>
          <div>
            <label>idempotency_key（可空；相同键在去重窗口内只放行首条）</label>
            <input
              value={idemKey}
              placeholder="如 deploy-2026-001"
              onChange={(e) => setIdemKey(e.target.value)}
            />
          </div>
        </div>

        <label>payload（JSON 对象）</label>
        <textarea
          rows={6}
          value={payloadText}
          onChange={(e) => setPayloadText(e.target.value)}
        />

        <div className="row">
          <div>
            <label>TTL（可空，Go duration，如 1h、30m；到期未投递按失败落账）</label>
            <input value={ttl} placeholder="如 1h" onChange={(e) => setTtl(e.target.value)} />
          </div>
          <div>
            <label>定时发送 schedule_at（可空；与路由 delay/免打扰取较晚者）</label>
            <input
              type="datetime-local"
              value={scheduleAt}
              onChange={(e) => setScheduleAt(e.target.value)}
            />
          </div>
        </div>

        <label>targets（可选，动态行 kind / id）</label>
        {targets.map((t, i) => (
          <div className="target-row" key={i}>
            <input
              placeholder="kind（如 raw / user）"
              value={t.kind}
              onChange={(e) =>
                setTargets(targets.map((x, j) => (j === i ? { ...x, kind: e.target.value } : x)))
              }
            />
            <input
              placeholder="id"
              value={t.id}
              onChange={(e) =>
                setTargets(targets.map((x, j) => (j === i ? { ...x, id: e.target.value } : x)))
              }
            />
            <button
              type="button"
              className="mini danger"
              onClick={() => setTargets(targets.filter((_, j) => j !== i))}
            >
              移除
            </button>
          </div>
        ))}
        <div className="toolbar">
          <button type="button" className="mini" onClick={() => setTargets([...targets, { kind: '', id: '' }])}>
            + 添加 target
          </button>
        </div>

        <details>
          <summary>高级字段（metadata / attachments / params / app_id）</summary>

          <label>app_id（可选，调用方应用标识）</label>
          <input
            value={appId}
            placeholder="如 console"
            onChange={(e) => setAppId(e.target.value)}
          />

          <label>metadata（可选，键值对；随消息存档并在明细中展示）</label>
          {metaRows.map((m, i) => (
            <div className="target-row" key={i}>
              <input
                placeholder="键"
                value={m.key}
                onChange={(e) =>
                  setMetaRows(metaRows.map((x, j) => (j === i ? { ...x, key: e.target.value } : x)))
                }
              />
              <input
                placeholder="值"
                value={m.value}
                onChange={(e) =>
                  setMetaRows(metaRows.map((x, j) => (j === i ? { ...x, value: e.target.value } : x)))
                }
              />
              <button
                type="button"
                className="mini danger"
                onClick={() => setMetaRows(metaRows.filter((_, j) => j !== i))}
              >
                移除
              </button>
            </div>
          ))}
          <div className="toolbar">
            <button
              type="button"
              className="mini"
              onClick={() => setMetaRows([...metaRows, { key: '', value: '' }])}
            >
              + 添加 metadata
            </button>
          </div>

          <label>attachments（可选，type / url / name）</label>
          {attRows.map((a, i) => (
            <div className="target-row" key={i}>
              <select
                style={{ flex: '0 0 110px', width: 'auto' }}
                value={a.type}
                onChange={(e) =>
                  setAttRows(
                    attRows.map((x, j) =>
                      j === i ? { ...x, type: e.target.value as Attachment['type'] } : x,
                    ),
                  )
                }
              >
                {ATT_TYPES.map((t) => (
                  <option key={t} value={t}>
                    {t}
                  </option>
                ))}
              </select>
              <input
                placeholder="url"
                value={a.url}
                onChange={(e) =>
                  setAttRows(attRows.map((x, j) => (j === i ? { ...x, url: e.target.value } : x)))
                }
              />
              <input
                placeholder="name（可空）"
                value={a.name}
                onChange={(e) =>
                  setAttRows(attRows.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)))
                }
              />
              <button
                type="button"
                className="mini danger"
                onClick={() => setAttRows(attRows.filter((_, j) => j !== i))}
              >
                移除
              </button>
            </div>
          ))}
          <div className="toolbar">
            <button
              type="button"
              className="mini"
              onClick={() => setAttRows([...attRows, { type: 'image', url: '', name: '' }])}
            >
              + 添加 attachment
            </button>
          </div>

          <label>params（JSON 对象，可空；工作流控制参数，覆盖同名 payload）</label>
          <textarea
            rows={4}
            value={paramsText}
            placeholder={'如 {"skip_approval": true}'}
            onChange={(e) => setParamsText(e.target.value)}
          />
        </details>

        <div className="toolbar" style={{ marginTop: 14, marginBottom: 0 }}>
          <div className="spacer" />
          <button type="button" disabled={sending} onClick={() => void submitDryRun()}>
            {sending ? '处理中…' : '发送预演（dry-run）'}
          </button>
          <button type="button" className="primary" disabled={sending} onClick={() => void submit()}>
            {sending ? '提交中…' : '真实发送'}
          </button>
        </div>

        {result && (
          <div className="msg">
            <span className="pill info">message_id：{result.message_id}</span>{' '}
            {result.created ? (
              <span className="pill ok">已创建（created）</span>
            ) : (
              <span className="pill mid">未新建（created=false）</span>
            )}
            {result.deduped ? <> <span className="pill mid">已去重（deduped）</span></> : null}
          </div>
        )}
      </div>

      {dryPreview && (
        <div className="card">
          <h2>
            发送预演（dry-run） <span className="pill info">零写入，未发送</span>
          </h2>
          <div className="kv">
            <span className="k">路由</span>
            <span>{dryPreview.route_id}</span>
            <span className="k">策略</span>
            <span>{dryPreview.strategy_type}</span>
            <span className="k">执行方式</span>
            <span>{dryPreview.workflow ? '工作流路由（仅列 send 节点引用渠道）' : '按路由策略直接投递'}</span>
            <span className="k">定时</span>
            <span>{dryPreview.scheduled_at ? fmtTime(dryPreview.scheduled_at) : '立即投递'}</span>
          </div>
          <label>预演渠道</label>
          {dryPreview.channels && dryPreview.channels.length > 0 ? (
            <table>
              <thead>
                <tr>
                  <th>渠道</th>
                  <th>插件</th>
                  <th>目标</th>
                </tr>
              </thead>
              <tbody>
                {dryPreview.channels.map((c, i) => (
                  <tr key={i}>
                    <td>
                      <code>{c.id}</code>
                    </td>
                    <td className="muted">{c.provider_id || '—'}</td>
                    <td>{c.target || '—'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : (
            <div className="muted">未展开到具体渠道（分支在运行时决定，或路由未引用渠道）</div>
          )}
          {dryPreview.notes && dryPreview.notes.length > 0 && (
            <>
              <label>预演提示</label>
              <ul className="attempt-list">
                {dryPreview.notes.map((n, i) => (
                  <li key={i}>{n}</li>
                ))}
              </ul>
            </>
          )}
          <div className="toolbar" style={{ marginTop: 12, marginBottom: 0 }}>
            <div className="spacer" />
            <button type="button" onClick={() => setDryPreview(null)}>
              取消
            </button>
            <button
              type="button"
              className="primary"
              disabled={sending}
              onClick={() => void submit()}
            >
              {sending ? '提交中…' : '确认无误，真实发送'}
            </button>
          </div>
        </div>
      )}

      {detailLoading && (
        <div className="msg">
          <span className="pill info">正在加载消息明细…</span>
        </div>
      )}
      {detailError && (
        <div className="msg">
          <span className="pill bad">加载消息明细失败：{detailError}</span>
        </div>
      )}
      {detail && (
        <>
          <MessageDetailCard detail={detail} />
          {((detail.metadata && Object.keys(detail.metadata).length > 0) ||
            (detail.attachments && detail.attachments.length > 0)) && (
            <div className="card">
              <h2>消息扩展字段</h2>
              {detail.metadata && Object.keys(detail.metadata).length > 0 && (
                <>
                  <label>metadata</label>
                  <pre className="out">{pretty(detail.metadata)}</pre>
                </>
              )}
              {detail.attachments && detail.attachments.length > 0 && (
                <>
                  <label>attachments</label>
                  <pre className="out">{pretty(detail.attachments)}</pre>
                </>
              )}
            </div>
          )}
        </>
      )}
    </div>
  );
}
