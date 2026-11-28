import { useCallback, useEffect, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import type { Channel, JsonSchema, PluginInfo, TestReport } from '../api/types';
import { errOf } from '../lib/util';
import SchemaForm, { applyDefaults, validateSchemaValue } from '../components/SchemaForm';

/** 渠道 ID 规则（与 internal/api/admin.go idPattern 对齐）。 */
const ID_RE = /^[a-z][a-z0-9-]{1,63}$/;

/** 插件 config_schema（json.RawMessage → 对象/字符串都兼容）→ JsonSchema。 */
function toSchema(raw: unknown): JsonSchema | null {
  if (!raw) return null;
  if (typeof raw === 'string') {
    try {
      return toSchema(JSON.parse(raw) as unknown);
    } catch {
      return null;
    }
  }
  if (typeof raw === 'object' && !Array.isArray(raw)) return raw as JsonSchema;
  return null;
}

/** 配置关键值 chips：每项取 key=值，疑似密钥打码，超长截断。 */
const SECRET_KEY_RE = /secret|token|password|auth|key/i;
function configChips(config: Record<string, unknown>): { key: string; text: string }[] {
  const out: { key: string; text: string }[] = [];
  for (const [k, v] of Object.entries(config ?? {})) {
    if (v === undefined || v === null || v === '') continue;
    let text: string;
    if (SECRET_KEY_RE.test(k)) text = '••••••';
    else if (typeof v === 'object') text = JSON.stringify(v);
    else text = String(v);
    if (text.length > 26) text = text.slice(0, 26) + '…';
    out.push({ key: k, text });
    if (out.length >= 4) break;
  }
  return out;
}

/** 渠道配置里的 default_target（平台级可选键，插件不感知）：非字符串按空处理。 */
function defaultTargetOf(config: Record<string, unknown> | undefined): string {
  const v = config?.default_target;
  return typeof v === 'string' ? v : '';
}

interface ChannelFormState {
  mode: 'create' | 'edit';
  id: string;
  provider: string;
  name: string;
  config: Record<string, unknown>;
  enabled: boolean;
}

/** 对话框内试发面板：发样例消息并展示脱敏 TestReport。 */
function TestPanel({
  channelId,
  autoSend,
  defaultTarget,
}: {
  channelId: string;
  autoSend?: boolean;
  /** 渠道配置的 default_target：target 留空时后端用它兜底，这里只做提示。 */
  defaultTarget?: string;
}) {
  const [target, setTarget] = useState('');
  const [title, setTitle] = useState('Herald 测试消息');
  const [content, setContent] = useState('这是一条 test-send 试发消息，收到即代表渠道配置可用。');
  const [report, setReport] = useState<TestReport | null>(null);
  const [error, setError] = useState('');
  const [testing, setTesting] = useState(false);

  const send = useCallback(async () => {
    setTesting(true);
    setError('');
    setReport(null);
    try {
      // target 是接收方（邮箱 / 手机号 / 群 ID / topic…）：留空时后端回落到
      // 渠道配置的 default_target（POST /v1/admin/channels/{id}/test）。
      const body: Record<string, unknown> = { payload: { title, content } };
      if (target.trim() !== '') body.target = target.trim();
      const rep = await api.post<TestReport>(
        '/v1/admin/channels/' + encodeURIComponent(channelId) + '/test',
        body,
      );
      setReport(rep);
    } catch (e) {
      setError(errOf(e));
    } finally {
      setTesting(false);
    }
  }, [channelId, target, title, content]);

  // 保存并试发场景：挂载后自动发一次。
  useEffect(() => {
    if (autoSend) void send();
    // 仅挂载时触发一次。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <div className="test-panel">
      <div className="test-panel-title">试发</div>
      <div className="muted">向该渠道发一条样例消息，验证配置是否可用（报告已脱敏）。</div>
      <label>收件人 / target（可选）</label>
      <div className="sf-desc">
        按插件定位接收方：邮箱、手机号、群 ID、MQTT topic 等。
        {defaultTarget
          ? `留空则用渠道的默认接收方 ${defaultTarget}。`
          : '留空则用渠道配置的「默认接收方 default_target」（当前未配置）；邮件/短信这类渠道两者至少要有其一。'}
      </div>
      <input
        value={target}
        placeholder={defaultTarget || '如 alice@example.com / 13800000000 / 群 ID'}
        onChange={(e) => setTarget(e.target.value)}
      />
      <label>title</label>
      <input value={title} onChange={(e) => setTitle(e.target.value)} />
      <label>content</label>
      <textarea rows={3} value={content} onChange={(e) => setContent(e.target.value)} />
      {error && (
        <div className="msg">
          <span className="pill bad">{error}</span>
        </div>
      )}
      {report && (
        <div>
          <div className="msg">
            {report.ok ? (
              <span className="pill ok">试发成功</span>
            ) : (
              <span className="pill bad">试发失败</span>
            )}
            {report.external_id ? (
              <>
                {' '}
                <span className="pill info">external_id: {report.external_id}</span>
              </>
            ) : null}
          </div>
          {report.error && <div className="err msg">错误：{report.error}</div>}
          {report.request && (
            <>
              <label>request（已脱敏）</label>
              <pre className="out">{report.request}</pre>
            </>
          )}
          {report.response && (
            <>
              <label>response（已脱敏）</label>
              <pre className="out">{report.response}</pre>
            </>
          )}
        </div>
      )}
      <div className="actions">
        <button className="primary" disabled={testing} onClick={() => void send()}>
          {testing ? '发送中…' : '发送试发'}
        </button>
      </div>
    </div>
  );
}

/** 渠道管理：卡片式列表 + 新建/编辑对话框（SchemaForm 自动生成配置）+ 试发 + 删除。 */
export default function Channels() {
  const [searchParams, setSearchParams] = useSearchParams();
  const [channels, setChannels] = useState<Channel[]>([]);
  const [plugins, setPlugins] = useState<PluginInfo[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [msg, setMsg] = useState<{ kind: 'ok' | 'bad'; text: string } | null>(null);

  const [form, setForm] = useState<ChannelFormState | null>(null);
  const [formError, setFormError] = useState('');
  const [saving, setSaving] = useState(false);
  const [autoSeq, setAutoSeq] = useState(0);

  const [testFor, setTestFor] = useState<Channel | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [c, p] = await Promise.all([
        api.get<Channel[]>('/v1/admin/channels'),
        api.get<PluginInfo[]>('/v1/admin/plugins'),
      ]);
      setChannels(c);
      setPlugins(p);
      setError('');
    } catch (e) {
      setError(errOf(e));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const openCreate = useCallback(() => {
    setFormError('');
    setAutoSeq(0);
    setForm({
      mode: 'create',
      id: '',
      provider: plugins[0]?.id ?? '',
      name: '',
      config: {},
      enabled: true,
    });
  }, [plugins]);

  // 概览「快速入口 → 新建渠道」带 ?new=1 直接打开对话框。
  useEffect(() => {
    if (searchParams.get('new') === '1') {
      openCreate();
      setSearchParams({}, { replace: true });
    }
  }, [searchParams, setSearchParams, openCreate]);

  function openEdit(ch: Channel) {
    setFormError('');
    setAutoSeq(0);
    setForm({
      mode: 'edit',
      id: ch.id,
      provider: ch.provider_id,
      name: ch.name,
      config: { ...(ch.config ?? {}) },
      enabled: ch.enabled,
    });
  }

  const schemaOf = (provider: string): JsonSchema => {
    const p = plugins.find((x) => x.id === provider);
    return toSchema(p?.config_schema) ?? {};
  };

  /** 设置/清除渠道配置的 default_target（空串即删除该键，避免落库空串）。 */
  function setDefaultTarget(v: string) {
    setForm((f) => {
      if (!f) return f;
      const config = { ...f.config };
      if (v.trim() === '') delete config.default_target;
      else config.default_target = v;
      return { ...f, config };
    });
  }

  const pluginOf = (provider: string): PluginInfo | undefined =>
    plugins.find((x) => x.id === provider);

  /** 保存；thenTest 时保存成功后留在对话框并自动试发（创建模式下试发需先落库）。 */
  async function submit(thenTest: boolean) {
    if (!form) return;
    const id = form.id.trim();
    if (!ID_RE.test(id)) {
      setFormError('ID 必须匹配 ^[a-z][a-z0-9-]{1,63}$（小写字母开头，可含数字与连字符，如 wecom-alert）');
      return;
    }
    if (!form.name.trim()) {
      setFormError('请填写显示名称');
      return;
    }
    const missing = validateSchemaValue(schemaOf(form.provider), form.config);
    if (missing.length > 0) {
      setFormError('请补全必填项：' + missing.join('、'));
      return;
    }
    setSaving(true);
    setFormError('');
    try {
      const body = {
        provider_id: form.provider,
        name: form.name.trim(),
        config: applyDefaults(schemaOf(form.provider), form.config),
        enabled: form.enabled,
      };
      if (form.mode === 'edit') {
        await api.put('/v1/admin/channels/' + encodeURIComponent(id), body);
        setMsg({ kind: 'ok', text: '渠道 ' + id + ' 已更新' });
      } else {
        await api.post('/v1/admin/channels', { id, ...body });
        setMsg({ kind: 'ok', text: '渠道 ' + id + ' 已创建' });
      }
      if (thenTest) {
        // 保存成功：转编辑态并触发试发（试发走已保存的渠道）。
        setForm({ ...form, mode: 'edit' });
        setAutoSeq((s) => s + 1);
      } else {
        setForm(null);
      }
      await load();
    } catch (e) {
      setFormError(errOf(e));
    } finally {
      setSaving(false);
    }
  }

  async function remove(ch: Channel) {
    if (!window.confirm('确认删除渠道 ' + ch.id + '？删除后不可恢复。')) return;
    try {
      await api.del('/v1/admin/channels/' + encodeURIComponent(ch.id));
      setMsg({ kind: 'ok', text: '渠道 ' + ch.id + ' 已删除' });
      await load();
    } catch (e) {
      // 被路由引用时后端返回 409，错误原文照展示。
      setMsg({ kind: 'bad', text: '删除失败：' + errOf(e) });
    }
  }

  return (
    <div>
      <div className="page-title">
        渠道<small>管理投递渠道：新建 / 编辑 / 试发 / 删除</small>
      </div>
      {msg && (
        <div className="msg">
          <span className={'pill ' + msg.kind}>{msg.text}</span>
        </div>
      )}
      {error && (
        <div className="alert bad">
          <span>⚠</span>
          <span>{error}</span>
        </div>
      )}

      <div className="card">
        <div className="toolbar">
          <div className="spacer" />
          <span className="muted">{loading ? '加载中…' : `共 ${channels.length} 个渠道`}</span>
          <button className="primary" onClick={openCreate}>
            ＋ 新建渠道
          </button>
        </div>
        {loading ? (
          <div className="loading">加载渠道列表…</div>
        ) : channels.length === 0 ? (
          <div className="empty">
            <span className="empty-ico">📡</span>
            <b>还没有渠道</b>
            点右上角「新建渠道」，选择插件后按提示填好配置即可接入。
          </div>
        ) : (
          <table>
            <thead>
              <tr>
                <th>渠道</th>
                <th>插件</th>
                <th>配置</th>
                <th>状态</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              {channels.map((ch) => {
                const p = pluginOf(ch.provider_id);
                const chips = configChips(ch.config);
                return (
                  <tr key={ch.id}>
                    <td>
                      <div className="chan-name">{ch.name}</div>
                      <code className="chan-id">{ch.id}</code>
                    </td>
                    <td>
                      <span className="badge plugin">{p ? p.name : ch.provider_id}</span>
                      {p && <div className="chan-id">v{p.version}</div>}
                    </td>
                    <td>
                      <div className="chips">
                        {chips.map((c) => (
                          <span className="chip" key={c.key} title={c.key}>
                            <b>{c.key}</b>
                            {c.text}
                          </span>
                        ))}
                        {chips.length === 0 && <span className="muted">（空配置）</span>}
                      </div>
                    </td>
                    <td>
                      {ch.enabled ? (
                        <span className="pill ok">启用</span>
                      ) : (
                        <span className="pill bad">禁用</span>
                      )}
                    </td>
                    <td>
                      <div className="toolbar" style={{ marginBottom: 0 }}>
                        <button
                          className="mini"
                          onClick={() => {
                            setTestFor(ch);
                          }}
                        >
                          试发
                        </button>
                        <button className="mini" onClick={() => openEdit(ch)}>
                          编辑
                        </button>
                        <button className="mini danger" onClick={() => void remove(ch)}>
                          删除
                        </button>
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </div>

      {form && (
        <div className="dialog-backdrop">
          <div className="dialog">
            <h2>{form.mode === 'edit' ? '编辑渠道 ' + form.id : '新建渠道'}</h2>
            {formError && (
              <div className="alert bad">
                <span>⚠</span>
                <span>{formError}</span>
              </div>
            )}
            <label>ID（小写字母开头，可含数字与连字符）</label>
            <input
              value={form.id}
              disabled={form.mode === 'edit'}
              placeholder="如 wecom-alert"
              onChange={(e) => setForm({ ...form, id: e.target.value.trim() })}
            />
            <label>插件（provider）</label>
            <select
              value={form.provider}
              onChange={(e) =>
                // 切换插件即按新 schema 重建表单（配置随之重置为默认值）。
                setForm({ ...form, provider: e.target.value, config: {} })
              }
            >
              {plugins.length === 0 && <option value="">（暂无已安装插件）</option>}
              {plugins.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.id}（{p.name} v{p.version}）
                </option>
              ))}
            </select>
            {form.provider && pluginOf(form.provider)?.config_schema ? (
              <div className="alert info">
                <span>ℹ</span>
                <span>{toSchema(pluginOf(form.provider)?.config_schema)?.description || '按下方配置项填写渠道参数。'}</span>
              </div>
            ) : null}
            <label>显示名称</label>
            <input
              value={form.name}
              placeholder="如 运维告警群"
              onChange={(e) => setForm({ ...form, name: e.target.value })}
            />
            <div className="sf-sep">
              <label>插件配置（按插件 schema 自动生成）</label>
            </div>
            <SchemaForm
              key={form.provider}
              schema={schemaOf(form.provider)}
              value={form.config}
              onChange={(config) => setForm((f) => (f ? { ...f, config } : f))}
            />
            <div className="sf-sep">
              <label>接收方（平台级可选键，插件不感知）</label>
            </div>
            <div className="sf-field">
              <label htmlFor="ch-default-target">默认接收方 default_target</label>
              <div className="sf-desc">
                消息没带 targets 时投给谁：邮件填邮箱、短信填手机号、QQ 填群
                openid、MQTT 填 topic。试发不填 target 时也用它兜底；留空则该渠道必须由消息指定接收方。
              </div>
              <input
                id="ch-default-target"
                value={defaultTargetOf(form.config)}
                placeholder="如 oncall@example.com（按插件类型填接收方）"
                onChange={(e) => setDefaultTarget(e.target.value)}
              />
            </div>
            <div className="sf-sep">
              <label>
                <input
                  type="checkbox"
                  checked={form.enabled}
                  onChange={(e) => setForm({ ...form, enabled: e.target.checked })}
                />{' '}
                启用渠道
              </label>
            </div>
            <TestPanel
              key={form.mode + ':' + autoSeq}
              channelId={form.id}
              autoSend={autoSeq > 0}
              defaultTarget={defaultTargetOf(form.config)}
            />
            <div className="actions">
              <button onClick={() => setForm(null)}>取消</button>
              {form.mode === 'create' ? (
                <button className="primary" disabled={saving} onClick={() => void submit(true)}>
                  {saving ? '保存中…' : '保存并试发'}
                </button>
              ) : (
                <>
                  <button disabled={saving} onClick={() => void submit(false)}>
                    {saving ? '保存中…' : '保存'}
                  </button>
                  <button className="primary" disabled={saving} onClick={() => void submit(true)}>
                    {saving ? '保存中…' : '保存并试发'}
                  </button>
                </>
              )}
            </div>
          </div>
        </div>
      )}

      {testFor && (
        <div className="dialog-backdrop">
          <div className="dialog">
            <h2>
              试发渠道 <code>{testFor.id}</code>
            </h2>
            <TestPanel
              channelId={testFor.id}
              defaultTarget={defaultTargetOf(testFor.config)}
            />
            <div className="actions">
              <button onClick={() => setTestFor(null)}>关闭</button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
