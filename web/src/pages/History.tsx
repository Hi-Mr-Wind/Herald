import { Fragment, useCallback, useEffect, useState } from 'react';
import { api } from '../api/client';
import type { DeadLetter, MessageDetail, MessageSummary, Route } from '../api/types';
import MessageDetailCard from '../components/MessageDetailCard';
import Pager, { parsePaged } from '../components/Pager';
import { useInterval } from '../lib/hooks';
import { errOf, fmtTime, pillClass } from '../lib/util';

const PAGE_SIZE_OPTIONS = [20, 50];
/** 死信错误信息截断长度（超出可展开全文）。 */
const ERR_TRUNC = 80;

const STATUS_OPTIONS: { value: string; label: string }[] = [
  { value: '', label: '全部状态' },
  { value: 'queued', label: '排队中（queued）' },
  { value: 'sending', label: '发送中（sending）' },
  { value: 'sent', label: '已发送（sent）' },
  { value: 'partially_sent', label: '部分发送（partially_sent）' },
  { value: 'failed', label: '失败（failed）' },
];

/** 消息历史 / 积压（排队中+发送中）/ 死信（DLQ）：分页、行内展开明细、死信重放。 */
export default function History() {
  const [tab, setTab] = useState<'messages' | 'backlog' | 'dead'>(() =>
    typeof window !== 'undefined' && window.location.hash.includes('tab=backlog') ? 'backlog' : 'messages',
  );
  const backlogMode = tab === 'backlog';

  // —— 共享：路由下拉 / 时钟 ——
  const [routes, setRoutes] = useState<Route[]>([]);
  const [now, setNow] = useState(() => new Date());
  useInterval(() => setNow(new Date()), 1000);
  useEffect(() => {
    let alive = true;
    api
      .get<Route[]>('/v1/admin/routes')
      .then((rs) => {
        if (alive) setRoutes(rs);
      })
      .catch(() => undefined);
    return () => {
      alive = false;
    };
  }, []);

  // ===== 消息历史 =====
  const [status, setStatus] = useState('');
  const [routeId, setRouteId] = useState('');
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(PAGE_SIZE_OPTIONS[0]);
  const [total, setTotal] = useState<number | null>(null);
  const [items, setItems] = useState<MessageSummary[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [lastRefresh, setLastRefresh] = useState('');

  // —— 行展开明细 ——
  const [openId, setOpenId] = useState<string | null>(null);
  const [detail, setDetail] = useState<MessageDetail | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  const [detailError, setDetailError] = useState('');
  const [replayMsg, setReplayMsg] = useState<{ kind: 'ok' | 'bad'; text: string } | null>(null);
  const [replaying, setReplaying] = useState(false);
  const [copiedId, setCopiedId] = useState('');

  const fetchPage = useCallback(async () => {
    setLoading(true);
    setError('');
    const offset = (page - 1) * pageSize;
    try {
      const qs = new URLSearchParams();
      // 积压页固定过滤：排队中+发送中（多状态），发送终态即离开该列表。
      const effStatus = backlogMode ? 'queued,sending' : status;
      if (effStatus) qs.set('status', effStatus);
      if (routeId) qs.set('route_id', routeId);
      qs.set('limit', String(pageSize));
      qs.set('offset', String(offset));
      // 响应容错：裸数组或 {items,total} 均可（后端两种形态都兼容）
      const raw = await api.get<unknown>('/v1/admin/messages?' + qs.toString());
      const { items: list, total: t } = parsePaged<MessageSummary>(raw, offset, pageSize);
      setItems(list);
      setTotal(t);
      // 页码越界（页已不存在）→ 回退一页
      if (list.length === 0 && page > 1) setPage((p) => Math.max(1, p - 1));
      setLastRefresh(fmtTime(new Date().toISOString()));
    } catch (e) {
      setError(errOf(e));
    } finally {
      setLoading(false);
    }
  }, [page, pageSize, status, routeId, backlogMode]);

  // 筛选/页码变化 → 重新加载并收起展开行
  useEffect(() => {
    setOpenId(null);
    setDetail(null);
    setDetailError('');
    setReplayMsg(null);
    void fetchPage();
  }, [fetchPage]);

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

  const toggleRow = useCallback(
    (id: string) => {
      setReplayMsg(null);
      if (openId === id) {
        setOpenId(null);
        setDetail(null);
        setDetailError('');
        return;
      }
      setOpenId(id);
      setDetail(null);
      setDetailError('');
      void loadDetail(id);
    },
    [openId, loadDetail],
  );

  function refresh() {
    void fetchPage();
    if (openId) void loadDetail(openId);
  }

  async function replayDead() {
    if (!detail) return;
    if (!window.confirm('确认重放消息 ' + detail.id + ' 的死信投递？')) return;
    setReplaying(true);
    try {
      const res = await api.post<{ replayed: number }>(
        '/v1/messages/' + encodeURIComponent(detail.id) + '/replay',
      );
      setReplayMsg({ kind: 'ok', text: '已重放 ' + res.replayed + ' 条死信投递' });
      await loadDetail(detail.id);
    } catch (e) {
      setReplayMsg({ kind: 'bad', text: '重放失败：' + errOf(e) });
    } finally {
      setReplaying(false);
    }
  }

  async function copyId(id: string) {
    try {
      await navigator.clipboard.writeText(id);
      setCopiedId(id);
      window.setTimeout(() => setCopiedId((c) => (c === id ? '' : c)), 1500);
    } catch {
      setCopiedId('');
    }
  }

  // ===== 死信（DLQ） =====
  const [dlPage, setDlPage] = useState(1);
  const [dlPageSize, setDlPageSize] = useState(PAGE_SIZE_OPTIONS[0]);
  const [dlTotal, setDlTotal] = useState<number | null>(null);
  const [dlItems, setDlItems] = useState<DeadLetter[]>([]);
  const [dlLoading, setDlLoading] = useState(false);
  const [dlError, setDlError] = useState('');
  const [dlLastRefresh, setDlLastRefresh] = useState('');
  const [dlMsg, setDlMsg] = useState<{ kind: 'ok' | 'bad'; text: string } | null>(null);
  const [dlReplayingId, setDlReplayingId] = useState('');
  const [expandedErrId, setExpandedErrId] = useState<string | null>(null);

  const fetchDlq = useCallback(async () => {
    setDlLoading(true);
    setDlError('');
    const offset = (dlPage - 1) * dlPageSize;
    try {
      const qs = new URLSearchParams();
      qs.set('limit', String(dlPageSize));
      qs.set('offset', String(offset));
      const raw = await api.get<unknown>('/v1/admin/dead-letters?' + qs.toString());
      const { items: list, total: t } = parsePaged<DeadLetter>(raw, offset, dlPageSize);
      setDlItems(list);
      setDlTotal(t);
      if (list.length === 0 && dlPage > 1) setDlPage((p) => Math.max(1, p - 1));
      setDlLastRefresh(fmtTime(new Date().toISOString()));
    } catch (e) {
      setDlError(errOf(e));
    } finally {
      setDlLoading(false);
    }
  }, [dlPage, dlPageSize]);

  // 死信标签页激活时加载（切换回来也顺带刷新）
  useEffect(() => {
    if (tab !== 'dead') return;
    setExpandedErrId(null);
    void fetchDlq();
  }, [tab, fetchDlq]);

  async function replayDeadLetter(d: DeadLetter) {
    if (
      !window.confirm(
        '确认重放死信 ' + d.id + '（消息 ' + d.message_id + '）？将真实重发该消息的死信投递。',
      )
    ) {
      return;
    }
    setDlReplayingId(d.id);
    setDlMsg(null);
    try {
      const res = await api.post<{ replayed?: number }>(
        '/v1/messages/' + encodeURIComponent(d.message_id) + '/replay',
      );
      const n = typeof res?.replayed === 'number' ? ' ' + res.replayed + ' 条死信投递' : '死信投递';
      setDlMsg({ kind: 'ok', text: '已重放' + n + '（' + d.message_id + '）' });
      await fetchDlq();
    } catch (e) {
      setDlMsg({ kind: 'bad', text: '重放失败：' + errOf(e) });
    } finally {
      setDlReplayingId('');
    }
  }

  return (
    <div>
      <div className="page-title">
        消息历史<small>消息投递记录与死信重放，点击行展开明细</small>
      </div>

      <div className="tabs">
        <button className={tab === 'messages' ? 'active' : ''} onClick={() => setTab('messages')}>
          消息历史
        </button>
        <button className={tab === 'backlog' ? 'active' : ''} onClick={() => setTab('backlog')}>
          积压（待发）
        </button>
        <button className={tab === 'dead' ? 'active' : ''} onClick={() => setTab('dead')}>
          死信（DLQ）
        </button>
      </div>

      {(tab === 'messages' || tab === 'backlog') && (
        <div className="card">
          <div className="toolbar">
            {backlogMode ? (
              <span className="pill info">状态：排队中 + 发送中</span>
            ) : (
              <select
                value={status}
                onChange={(e) => {
                  setStatus(e.target.value);
                  setPage(1);
                }}
              >
                {STATUS_OPTIONS.map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
              </select>
            )}
            <select
              value={routeId}
              onChange={(e) => {
                setRouteId(e.target.value);
                setPage(1);
              }}
            >
              <option value="">全部路由</option>
              {routes.map((r) => (
                <option key={r.id} value={r.id}>
                  {r.id}（{r.name}）
                </option>
              ))}
            </select>
            <button onClick={refresh}>刷新</button>
            <div className="spacer" />
            {backlogMode && (
              <span className="muted">积压 = 尚未到终态的消息；发送成功或失败即离开本列表</span>
            )}
            <span className="muted">当前 {fmtTime(now.toISOString())}</span>
            <span className="muted">上次刷新 {lastRefresh || '—'}</span>
          </div>

          {error && (
            <div className="msg">
              <span className="pill bad">{error}</span>
            </div>
          )}

          {items.length === 0 ? (
            <div className="muted">
              {loading ? '加载中…' : backlogMode ? '当前没有积压——所有消息都已到终态' : '暂无消息记录'}
            </div>
          ) : (
            <table>
              <thead>
                <tr>
                  <th>消息 ID</th>
                  <th>路由</th>
                  <th>状态</th>
                  <th>优先级</th>
                  <th>幂等键</th>
                  <th>创建时间</th>
                </tr>
              </thead>
              <tbody>
                {items.map((m) => (
                  <Fragment key={m.id}>
                    <tr className="clickable" onClick={() => toggleRow(m.id)}>
                      <td>
                        <code>{m.id}</code>{' '}
                        <button
                          className="mini"
                          onClick={(e) => {
                            e.stopPropagation();
                            void copyId(m.id);
                          }}
                        >
                          {copiedId === m.id ? '已复制' : '复制'}
                        </button>
                      </td>
                      <td>
                        <code>{m.route_id}</code>
                      </td>
                      <td>
                        <span className={'pill ' + pillClass(m.status)}>{m.status}</span>
                      </td>
                      <td>{m.priority}</td>
                      <td>
                        {m.idempotency_key ? (
                          <code>{m.idempotency_key}</code>
                        ) : (
                          <span className="muted">—</span>
                        )}
                      </td>
                      <td className="muted">{fmtTime(m.created_at)}</td>
                    </tr>
                    {openId === m.id && (
                      <tr>
                        <td colSpan={6}>
                          {detailLoading && (
                            <div className="msg">
                              <span className="pill info">加载消息明细…</span>
                            </div>
                          )}
                          {detailError && (
                            <div className="msg">
                              <span className="pill bad">{detailError}</span>
                            </div>
                          )}
                          {replayMsg && (
                            <div className="msg">
                              <span className={'pill ' + replayMsg.kind}>{replayMsg.text}</span>
                            </div>
                          )}
                          {detail && (
                            <>
                              <div className="toolbar">
                                <button
                                  className="danger"
                                  disabled={replaying}
                                  onClick={() => void replayDead()}
                                >
                                  {replaying ? '重放中…' : '重放死信'}
                                </button>
                                <button onClick={() => void loadDetail(detail.id)}>刷新明细</button>
                              </div>
                              <MessageDetailCard detail={detail} />
                            </>
                          )}
                        </td>
                      </tr>
                    )}
                  </Fragment>
                ))}
              </tbody>
            </table>
          )}

          <Pager
            page={page}
            limit={pageSize}
            total={total}
            onChange={setPage}
            onLimitChange={(n) => {
              setPageSize(n);
              setPage(1);
            }}
            limitOptions={PAGE_SIZE_OPTIONS}
          />
        </div>
      )}

      {tab === 'dead' && (
        <div className="card">
          <h2>死信（DLQ）</h2>
          <div className="muted">
            投递彻底失败（重试耗尽/不可重试）的任务，修复配置后可重放。
          </div>
          <div className="toolbar" style={{ marginTop: 12 }}>
            <button onClick={() => void fetchDlq()}>刷新</button>
            <div className="spacer" />
            <span className="muted">上次刷新 {dlLastRefresh || '—'}</span>
          </div>

          {dlMsg && (
            <div className="msg">
              <span className={'pill ' + dlMsg.kind}>{dlMsg.text}</span>
            </div>
          )}
          {dlError && (
            <div className="msg">
              <span className="pill bad">{dlError}</span>
            </div>
          )}

          {dlItems.length === 0 ? (
            <div className="muted">
              {dlLoading ? '加载中…' : '暂无死信——所有投递都成功或仍在重试中'}
            </div>
          ) : (
            <table>
              <thead>
                <tr>
                  <th>消息 ID</th>
                  <th>渠道</th>
                  <th>插件</th>
                  <th>尝试</th>
                  <th>错误</th>
                  <th>时间</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {dlItems.map((d) => (
                  <tr key={d.id}>
                    <td>
                      <code>{d.message_id}</code>
                    </td>
                    <td>
                      <code>{d.channel_id}</code>
                    </td>
                    <td>
                      <code>{d.provider_id}</code>
                    </td>
                    <td>
                      <span className={'pill ' + (d.attempts >= d.max_attempts ? 'bad' : 'mid')}>
                        {d.attempts}/{d.max_attempts}
                      </span>
                    </td>
                    <td className="err">
                      {d.last_error ? (
                        <>
                          <span style={{ wordBreak: 'break-all' }}>
                            {expandedErrId === d.id || d.last_error.length <= ERR_TRUNC
                              ? d.last_error
                              : d.last_error.slice(0, ERR_TRUNC) + '…'}
                          </span>{' '}
                          {d.last_error.length > ERR_TRUNC && (
                            <button
                              className="mini"
                              onClick={() =>
                                setExpandedErrId((cur) => (cur === d.id ? null : d.id))
                              }
                            >
                              {expandedErrId === d.id ? '收起' : '展开'}
                            </button>
                          )}
                        </>
                      ) : (
                        <span className="muted">—</span>
                      )}
                    </td>
                    <td className="muted">{fmtTime(d.created_at)}</td>
                    <td>
                      <button
                        className="danger"
                        disabled={dlReplayingId === d.id}
                        onClick={() => void replayDeadLetter(d)}
                      >
                        {dlReplayingId === d.id ? '重放中…' : '重放死信'}
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}

          <Pager
            page={dlPage}
            limit={dlPageSize}
            total={dlTotal}
            onChange={setDlPage}
            onLimitChange={(n) => {
              setDlPageSize(n);
              setDlPage(1);
            }}
            limitOptions={PAGE_SIZE_OPTIONS}
          />
        </div>
      )}
    </div>
  );
}
