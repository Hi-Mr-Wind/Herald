import { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../api/client';
import type { MarketBatchResult, MarketPluginInfo, MarketSource, PluginInfo } from '../api/types';
import { errOf, fmtTime, pretty } from '../lib/util';
import Markdown from '../components/Markdown';
import '../components/market.css';

/** host 徽标：github / gitee / 其它 Git 源。 */
function HostBadge({ host }: { host: string }) {
  const h = (host || '').toLowerCase();
  const cls = h.includes('github') ? 'github' : h.includes('gitee') ? 'gitee' : 'other';
  return <span className={'mk-host ' + cls}>{host || '未知源'}</span>;
}

/**
 * 市场插件条目的按钮状态机：
 * - up_to_date === true        → 「已是最新」（禁用）
 * - 已装版本存在且非最新       → 「更新」
 * - 未安装 / 版本未知          → 「安装」
 */
function pluginAction(p: MarketPluginInfo): { label: string; action: 'install' | 'update' | 'none' } {
  if (p.up_to_date === true) return { label: '已是最新', action: 'none' };
  if (p.installed_version) return { label: '更新', action: 'update' };
  return { label: '安装', action: 'install' };
}

/** 插件管理：插件市场（Git 源识别 / 更新源）+ 列表 / 安装 / 启用 / 禁用 / 卸载。 */
export default function Plugins() {
  const [plugins, setPlugins] = useState<PluginInfo[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [msg, setMsg] = useState<{ kind: 'ok' | 'bad' | 'info'; text: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const [expanded, setExpanded] = useState<string | null>(null);

  // —— 插件市场（Git 源）：识别预览 + 已存更新源 ——
  const [sources, setSources] = useState<MarketSource[]>([]);
  const [srcLoading, setSrcLoading] = useState(true);
  const [srcError, setSrcError] = useState('');
  const [resolveUrl, setResolveUrl] = useState('');
  const [resolving, setResolving] = useState(false);
  const [resolveErr, setResolveErr] = useState('');
  const [preview, setPreview] = useState<MarketSource | null>(null);
  const [adding, setAdding] = useState(false);
  // 互斥的操作标记：null=空闲；'refresh:{id}' / 'install:{id}:{plugin}' / 'batch:{id}' / 'del:{id}'
  const [busyKey, setBusyKey] = useState<string | null>(null);
  // 每个源的批量勾选（插件 id 列表）；key = source.id
  const [picked, setPicked] = useState<Record<string, string[]>>({});

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const list = await api.get<PluginInfo[]>('/v1/admin/plugins');
      setPlugins(list);
      setError('');
    } catch (e) {
      setError(errOf(e));
    } finally {
      setLoading(false);
    }
  }, []);

  // 更新源列表；silent=true 时静默刷新（操作后自动刷新，不闪加载态）。
  const loadSources = useCallback(async (silent = false) => {
    if (!silent) setSrcLoading(true);
    try {
      const list = await api.get<MarketSource[]>('/v1/admin/market/sources');
      setSources(list);
      setSrcError('');
    } catch (e) {
      setSrcError(errOf(e));
    } finally {
      setSrcLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
    void loadSources();
  }, [load, loadSources]);

  async function install(file: File | null) {
    if (!file) return;
    setBusy(true);
    setMsg(null);
    try {
      const buf = await file.arrayBuffer();
      await api.postRaw<unknown>('/v1/admin/plugins', buf);
      setMsg({ kind: 'ok', text: '插件包 ' + file.name + ' 安装成功' });
      await load();
    } catch (e) {
      setMsg({ kind: 'bad', text: '安装失败：' + errOf(e) });
    } finally {
      setBusy(false);
    }
  }

  async function toggle(p: PluginInfo) {
    try {
      if (p.enabled) {
        await api.post('/v1/admin/plugins/' + encodeURIComponent(p.id) + '/disable');
        setMsg({ kind: 'ok', text: '插件 ' + p.id + ' 已禁用' });
      } else {
        await api.post('/v1/admin/plugins/' + encodeURIComponent(p.id) + '/enable');
        setMsg({ kind: 'ok', text: '插件 ' + p.id + ' 已启用' });
      }
      await load();
    } catch (e) {
      setMsg({ kind: 'bad', text: '操作失败：' + errOf(e) });
    }
  }

  async function uninstall(p: PluginInfo) {
    if (!window.confirm('确认卸载插件 ' + p.id + '？卸载后不可恢复。')) return;
    try {
      await api.del('/v1/admin/plugins/' + encodeURIComponent(p.id));
      setMsg({ kind: 'ok', text: '插件 ' + p.id + ' 已卸载' });
      setExpanded((prev) => (prev === p.id ? null : prev));
      await load();
    } catch (e) {
      // 仍被渠道引用时后端返回 409。
      setMsg({ kind: 'bad', text: '卸载失败：' + errOf(e) });
    }
  }

  // —— README 阅读器 ——
  const [readme, setReadme] = useState<{ id: string; name: string; text: string } | null>(null);
  const openReadme = async (p: PluginInfo) => {
    try {
      const res = await api.get<{ readme: string }>(`/v1/admin/plugins/${p.id}/readme`);
      if (!res.readme) {
        setMsg({ kind: 'info', text: '插件 ' + p.id + ' 没有 README 文档' });
        return;
      }
      setReadme({ id: p.id, name: p.name || p.id, text: res.readme });
    } catch (e) {
      setMsg({ kind: 'bad', text: '读取 README 失败：' + errOf(e) });
    }
  };

  // —— 市场操作 ——

  /** 识别仓库（仅预览，不落库）。 */
  async function resolve() {
    const url = resolveUrl.trim();
    if (!url) return;
    setResolving(true);
    setPreview(null);
    setResolveErr('');
    try {
      const src = await api.post<MarketSource>('/v1/admin/market/resolve', { url });
      setPreview(src);
    } catch (e) {
      // 400 {error:"无法识别…"} 经 ApiError.message 原样透出。
      setResolveErr(errOf(e));
    } finally {
      setResolving(false);
    }
  }

  /** 把识别通过的仓库落库为更新源。 */
  async function addSource() {
    const url = (preview?.url || resolveUrl).trim();
    if (!url) return;
    setAdding(true);
    try {
      await api.post<MarketSource>('/v1/admin/market/sources', { url });
      setMsg({ kind: 'ok', text: '已添加更新源 ' + url });
      setPreview(null);
      setResolveUrl('');
      await loadSources(true);
    } catch (e) {
      setMsg({ kind: 'bad', text: '添加更新源失败：' + errOf(e) });
    } finally {
      setAdding(false);
    }
  }

  /** 重新识别该源并比对版本。 */
  async function refreshSource(id: string) {
    setBusyKey('refresh:' + id);
    try {
      await api.post<MarketSource>('/v1/admin/market/sources/' + encodeURIComponent(id) + '/refresh');
      setMsg({ kind: 'ok', text: '已刷新，版本比对完成' });
      await loadSources(true);
    } catch (e) {
      setMsg({ kind: 'bad', text: '刷新失败：' + errOf(e) });
    } finally {
      setBusyKey(null);
    }
  }

  // 从未检查过的源（首次启动预置的默认源、升级上来的旧源）自动识别一次；
  // 结果会写回 last_checked_at，所以不会重复触发。
  const autoChecked = useRef<Set<string>>(new Set());
  useEffect(() => {
    const todo = sources.filter((s) => !s.last_checked_at && !autoChecked.current.has(s.id));
    if (todo.length === 0) return;
    todo.forEach((s) => autoChecked.current.add(s.id));
    let cancelled = false;
    void (async () => {
      for (const s of todo) {
        try {
          await api.post('/v1/admin/market/sources/' + encodeURIComponent(s.id) + '/refresh');
        } catch {
          /* 识别失败原因已写回 last_error，界面照常展示 */
        }
        if (cancelled) return;
      }
      if (!cancelled) await loadSources(true);
    })();
    return () => {
      cancelled = true;
    };
  }, [sources, loadSources]);

  /** 下载安装 / 升级该插件。 */
  async function installPlugin(src: MarketSource, p: MarketPluginInfo) {
    setBusyKey('install:' + src.id + ':' + p.id);
    try {
      const r = await api.post<{ signed?: boolean }>(
        '/v1/admin/market/sources/' + encodeURIComponent(src.id) + '/install',
        { plugin_id: p.id }
      );
      const note = r.signed === false ? '（市场来源，未签名）' : '';
      setMsg({ kind: 'ok', text: '插件 ' + (p.name || p.id) + ' 安装/更新成功' + note });
      await loadSources(true);
    } catch (e) {
      setMsg({ kind: 'bad', text: '安装失败：' + errOf(e) });
    } finally {
      setBusyKey(null);
    }
  }

  /** 某源已勾选的插件 id。 */
  function pickedOf(srcId: string): string[] {
    return picked[srcId] ?? [];
  }

  /** 勾选/取消单个插件。 */
  function togglePick(srcId: string, pluginId: string) {
    setPicked((prev) => {
      const cur = prev[srcId] ?? [];
      const next = cur.includes(pluginId) ? cur.filter((x) => x !== pluginId) : [...cur, pluginId];
      return { ...prev, [srcId]: next };
    });
  }

  /** 全选/取消全选某源插件；传 ids 可只选指定子集。 */
  function togglePickAll(srcId: string, ids: string[]) {
    setPicked((prev) => {
      const cur = prev[srcId] ?? [];
      const all = ids.length > 0 && ids.every((id) => cur.includes(id));
      return { ...prev, [srcId]: all ? [] : ids };
    });
  }

  /** 批量安装/更新该源勾选的插件（后端一次下载归档、逐个安装，逐条返回结果）。 */
  async function installBatch(src: MarketSource) {
    const ids = pickedOf(src.id);
    if (ids.length === 0) return;
    setBusyKey('batch:' + src.id);
    try {
      const r = await api.post<{ results: MarketBatchResult[] }>(
        '/v1/admin/market/sources/' + encodeURIComponent(src.id) + '/install_batch',
        { plugin_ids: ids }
      );
      const results = r.results ?? [];
      const failed = results.filter((x) => x.error);
      const unsigned = results.filter((x) => x.signed === false).length;
      const note = unsigned > 0 ? `（其中 ${unsigned} 个为市场来源、未签名）` : '';
      if (failed.length === 0) {
        setMsg({ kind: 'ok', text: `已安装/更新 ${results.length} 个插件${note}` });
      } else {
        setMsg({
          kind: 'bad',
          text: `批量完成：成功 ${results.length - failed.length} 个，失败 ${failed.length} 个（${failed[0].id}: ${failed[0].error}）`
        });
      }
      setPicked((prev) => ({ ...prev, [src.id]: [] }));
      await loadSources(true);
    } catch (e) {
      setMsg({ kind: 'bad', text: '批量安装失败：' + errOf(e) });
    } finally {
      setBusyKey(null);
    }
  }

  /** 删除更新源（已安装插件不受影响）。 */
  async function removeSource(s: MarketSource) {
    if (!window.confirm('确认删除更新源 ' + s.url + '？已安装的插件不受影响。')) return;
    setBusyKey('del:' + s.id);
    try {
      await api.del('/v1/admin/market/sources/' + encodeURIComponent(s.id));
      setMsg({ kind: 'ok', text: '已删除更新源 ' + s.url });
      await loadSources(true);
    } catch (e) {
      setMsg({ kind: 'bad', text: '删除失败：' + errOf(e) });
    } finally {
      setBusyKey(null);
    }
  }

  return (
    <div>
      <div className="page-title">
        插件<small>插件市场（Git 源）安装 / 更新 .heraldplugin 插件包，管理启用状态与卸载</small>
      </div>
      {msg && (
        <div className="msg">
          <span className={'pill ' + (msg.kind === 'info' ? 'mk-pill-default' : msg.kind)}>{msg.text}</span>
        </div>
      )}
      {error && (
        <div className="msg">
          <span className="pill bad">{error}</span>
        </div>
      )}

      {/* —— 插件市场：仓库识别 —— */}
      <div className="card">
        <h2>插件市场</h2>
        <div className="muted">
          填入 Git 仓库地址（GitHub / Gitee / 自建 Gitea、GitLab、Gogs），自动识别其中的插件清单，用于下载、安装与后续更新。
        </div>
        <div className="toolbar mk-resolve-bar">
          <input
            placeholder="https://github.com/xxx/push-xxx"
            value={resolveUrl}
            disabled={resolving || adding}
            onChange={(e) => setResolveUrl(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter') void resolve();
            }}
          />
          <button
            className="primary"
            disabled={resolving || adding || resolveUrl.trim() === ''}
            onClick={() => void resolve()}
          >
            {resolving ? '识别中…' : '识别'}
          </button>
          <div className="spacer" />
          <span className="muted">支持 GitHub / Gitee / 自建 Git（Gitea、GitLab、Gogs）</span>
        </div>
        {resolveErr && (
          <div className="msg">
            <span className="pill bad">{resolveErr}</span>
          </div>
        )}

        {preview && (
          <div className="mk-preview">
            <div className="mk-preview-head">
              <HostBadge host={preview.host} />
              <b>
                {preview.owner} / {preview.repo}
              </b>
              <code className="mk-url">{preview.url}</code>
            </div>
            {(preview.plugins ?? []).length === 0 ? (
              <div className="muted">该仓库未识别到插件清单，无法作为更新源。</div>
            ) : (
              <table>
                <thead>
                  <tr>
                    <th>名称</th>
                    <th>版本</th>
                    <th>描述</th>
                  </tr>
                </thead>
                <tbody>
                  {(preview.plugins ?? []).map((p) => (
                    <tr key={p.id}>
                      <td>
                        <div style={{ fontWeight: 600 }}>{p.name || p.id}</div>
                        <code className="mk-url">{p.id}</code>
                      </td>
                      <td>
                        <code>{p.version}</code>
                      </td>
                      <td className="muted">{p.description || '—'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
            <div className="toolbar" style={{ marginTop: 12, marginBottom: 0 }}>
              <button
                className="primary"
                disabled={adding || (preview.plugins ?? []).length === 0}
                onClick={() => void addSource()}
              >
                {adding ? '添加中…' : '添加为更新源'}
              </button>
              <button disabled={adding} onClick={() => setPreview(null)}>
                取消
              </button>
              <div className="spacer" />
              <span className="muted">识别结果仅作预览，确认后才保存为更新源</span>
            </div>
          </div>
        )}
      </div>

      {/* —— 已存更新源 —— */}
      <div className="card">
        <h2>更新源</h2>
        <div className="muted">
          首次启动已预置官方源（GitHub + Gitee 镜像），可删除或替换成自建 Git。
        </div>
        <div className="toolbar">
          <div className="spacer" />
          <span className="muted">{srcLoading ? '加载中…' : `共 ${sources.length} 个更新源`}</span>
        </div>
        {srcError && (
          <div className="msg">
            <span className="pill bad">{srcError}</span>
          </div>
        )}
        {sources.length === 0 ? (
          <div className="empty">
            <span className="empty-ico">📦</span>
            <b>暂无更新源</b>
            在上方「插件市场」输入 Git 仓库地址，识别后点击「添加为更新源」。
          </div>
        ) : (
          sources.map((s) => (
            <div className="mk-source" key={s.id}>
              <div className="mk-source-head">
                <HostBadge host={s.host} />
                <b>
                  {s.owner} / {s.repo}
                </b>
                <code className="mk-url">{s.url}</code>
                <div className="spacer" />
                <span className="muted">上次检查：{fmtTime(s.last_checked_at)}</span>
                <button
                  className="mini"
                  disabled={busyKey != null}
                  onClick={() => void refreshSource(s.id)}
                >
                  {busyKey === 'refresh:' + s.id ? '刷新中…' : '刷新'}
                </button>
                <button
                  className="mini danger"
                  disabled={busyKey != null}
                  onClick={() => void removeSource(s)}
                >
                  {busyKey === 'del:' + s.id ? '删除中…' : '删除源'}
                </button>
              </div>
              {s.last_error ? <div className="mk-source-err">上次检查失败：{s.last_error}</div> : null}
              {(s.plugins ?? []).length === 0 ? (
                <div className="mk-empty-src">该源未识别到插件，可点右上角「刷新」重新识别。</div>
              ) : (
                <>
                  <div className="toolbar" style={{ marginBottom: 8 }}>
                    <button
                      className="mini primary"
                      disabled={busyKey != null || pickedOf(s.id).length === 0}
                      onClick={() => void installBatch(s)}
                    >
                      {busyKey === 'batch:' + s.id ? '批量处理中…' : `批量安装/更新（${pickedOf(s.id).length}）`}
                    </button>
                    <button
                      className="mini"
                      disabled={busyKey != null}
                      onClick={() =>
                        togglePickAll(
                          s.id,
                          (s.plugins ?? []).filter((p) => pluginAction(p).action !== 'none').map((p) => p.id)
                        )
                      }
                    >
                      选中可安装/更新项
                    </button>
                    <div className="spacer" />
                    <span className="muted">勾选多个插件可一次下载安装或升级</span>
                  </div>
                  <table>
                    <thead>
                      <tr>
                        <th style={{ width: 34 }}>
                          <input
                            type="checkbox"
                            aria-label="全选该源插件"
                            disabled={busyKey != null}
                            checked={
                              (s.plugins ?? []).length > 0 &&
                              pickedOf(s.id).length === (s.plugins ?? []).length
                            }
                            onChange={() => togglePickAll(s.id, (s.plugins ?? []).map((p) => p.id))}
                          />
                        </th>
                        <th>名称</th>
                      <th>版本</th>
                      <th>已装版本</th>
                      <th>状态</th>
                      <th>操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {(s.plugins ?? []).map((p) => {
                      const act = pluginAction(p);
                      const installing = busyKey === 'install:' + s.id + ':' + p.id;
                      const refreshing = busyKey === 'refresh:' + s.id;
                      return (
                        <tr key={p.id}>
                          <td>
                            <input
                              type="checkbox"
                              aria-label={'选择 ' + (p.name || p.id)}
                              disabled={busyKey != null}
                              checked={pickedOf(s.id).includes(p.id)}
                              onChange={() => togglePick(s.id, p.id)}
                            />
                          </td>
                          <td>
                            <div style={{ fontWeight: 600 }}>{p.name || p.id}</div>
                            {p.description ? (
                              <div className="muted" style={{ fontSize: 11.5 }}>
                                {p.description}
                              </div>
                            ) : null}
                          </td>
                          <td>
                            <code>{p.version}</code>
                          </td>
                          <td className="muted">{p.installed_version ? <code>{p.installed_version}</code> : '—'}</td>
                          <td>
                            {p.up_to_date === true ? (
                              <span className="pill ok">已是最新</span>
                            ) : p.installed_version ? (
                              <span className="pill mk-pill-update">更新可用</span>
                            ) : (
                              <span className="pill info">未安装</span>
                            )}
                          </td>
                          <td>
                            <div className="toolbar" style={{ marginBottom: 0 }}>
                              <button
                                className="mini primary"
                                disabled={installing || refreshing || busyKey != null || act.action === 'none'}
                                onClick={() => void installPlugin(s, p)}
                              >
                                {installing
                                  ? act.action === 'update'
                                    ? '更新中…'
                                    : '安装中…'
                                  : act.label}
                              </button>

                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
                </>
              )}
            </div>
          ))
        )}
      </div>

      {/* —— 已安装插件 —— */}
      <div className="card">
        <h2>已安装插件</h2>
        <div className="toolbar">
          <label className="file-btn">
            {busy ? '安装中…' : '安装插件包'}
            <input
              type="file"
              accept=".heraldplugin,.zip"
              disabled={busy}
              onChange={(e) => {
                const f = e.target.files?.[0] ?? null;
                e.target.value = '';
                void install(f);
              }}
            />
          </label>
          <div className="spacer" />
          <span className="muted">{loading ? '加载中…' : `共 ${plugins.length} 个插件`}</span>
        </div>
        {plugins.length === 0 ? (
          <div className="muted">{loading ? '加载中…' : '暂无已安装插件'}</div>
        ) : (
          <table>
            <thead>
              <tr>
                <th>ID</th>
                <th>名称</th>
                <th>版本</th>
                <th>运行时</th>
                <th>模式</th>
                <th>能力</th>
                <th>状态</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              {plugins.map((p) => (
                <tr key={p.id}>
                  <td>
                    <code>{p.id}</code>
                  </td>
                  <td>
                    <div style={{ fontWeight: 600 }}>{p.name || p.id}</div>
                    {p.description ? (
                      <div className="muted" style={{ fontSize: 11.5 }}>
                        {p.description}
                      </div>
                    ) : null}
                  </td>
                  <td>{p.version}</td>
                  <td className="muted">{p.runtime}</td>
                  <td className="muted">{p.mode}</td>
                  <td>
                    <code className="code-cell">{(p.capabilities ?? []).join('、') || '—'}</code>
                  </td>
                  <td>
                    {p.enabled ? (
                      <span className="pill ok">启用</span>
                    ) : (
                      <span className="pill bad">禁用</span>
                    )}
                  </td>
                  <td>
                    <div className="toolbar" style={{ marginBottom: 0 }}>
                      <button className="mini" onClick={() => void openReadme(p)}>
                        文档
                      </button>
                      <button
                        className="mini"
                        onClick={() => setExpanded((prev) => (prev === p.id ? null : p.id))}
                      >
                        {expanded === p.id ? '收起配置' : '配置模式'}
                      </button>
                      <button className="mini" onClick={() => void toggle(p)}>
                        {p.enabled ? '禁用' : '启用'}
                      </button>
                      <button className="mini danger" onClick={() => void uninstall(p)}>
                        卸载
                      </button>
                    </div>
                  </td>
                </tr>
              ))}
              {plugins.map((p) =>
                expanded === p.id ? (
                  <tr key={p.id + '-schema'}>
                    <td colSpan={8}>
                      <label>config_schema</label>
                      <pre className="out">{p.config_schema != null ? pretty(p.config_schema) : '（无配置模式）'}</pre>
                    </td>
                  </tr>
                ) : null,
              )}
            </tbody>
          </table>
        )}
      </div>

      {/* README 阅读器弹层（渲染后的 Markdown） */}
      {readme && (
        <div
          className="mk-modal-backdrop"
          onClick={() => setReadme(null)}
          style={{
            position: 'fixed', inset: 0, background: 'var(--backdrop)', zIndex: 80,
            display: 'flex', alignItems: 'center', justifyContent: 'center', padding: 24,
          }}
        >
          <div
            className="card"
            onClick={(e) => e.stopPropagation()}
            style={{ width: 'min(880px, 94vw)', maxHeight: '86vh', display: 'flex', flexDirection: 'column', padding: 0 }}
          >
            <div
              className="toolbar"
              style={{
                margin: 0, padding: '12px 18px', borderBottom: '1px solid var(--line)',
                justifyContent: 'space-between', alignItems: 'center',
              }}
            >
              <strong style={{ fontSize: 14 }}>{readme.name} · 使用文档</strong>
              <button className="mini" onClick={() => setReadme(null)}>关闭</button>
            </div>
            <div style={{ overflow: 'auto', padding: '6px 22px 22px' }}>
              <Markdown source={readme.text} />
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
