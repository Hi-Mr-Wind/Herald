/**
 * 路由管理：列表 / 新建 / 编辑 / 删除 / 工作流编排入口。
 *
 * 两条路焊死（UX 重构第三组）：**选策略 = 选预设工作流** ——
 *  - 预设工作流模式（广播 fanout / 备选链 failover / 条件分级 conditional）：
 *    保存时自动用 strategyToWorkflow 生成等价工作流图，连同路由落库（PUT/POST
 *    body 带 workflow 对象），保存即有工作流可编辑（/workflow/:id 继续编排）；
 *    生成失败（如未绑渠道）则只存策略并在提示条说明「绑定渠道后可在工作流编辑器生成」。
 *  - 引擎模式（加权 weighted / 灰度 canary / 定数成功 quorum）：由策略引擎执行
 *    （含随机/定数语义），不生成工作流图 —— 提交体**不带 workflow 字段**。
 *
 * 后端行为依据（internal/api/admin.go validateRoute）：
 *  - 策略引用的渠道必须 ⊆ channel_ids，前端提交前先提示；
 *  - PUT 时**不传 workflow 键** = 清空工作流（req.Workflow 为空即存 NULL）；
 *    传对象 = 保存并走 flow.Validate 校验（孤岛连通、error 边指向 error-handler）
 *    —— 转换器生成的图已按此约束构造（lib/strategyToWorkflow.ts）。
 *  - 编辑已有路由：可转换模式下若已有工作流且与策略生成结果不同 → 保存前确认覆盖；
 *    切换为引擎模式且原先有工作流 → 显式确认「将移除已编排的工作流图」再清空。
 *  - 策略的节流字段（delay / dedup_window / quiet_hours）对工作流路由同样生效
 *    （引擎层处理），所以生成工作流不丢节流。
 *
 * 列表徽标（与工作流编辑器下拉同源，routeModeBadge）：
 *  可转换 + 已生成 →「工作流 · N 节点」（点击进编辑器）；
 *  引擎模式 →「引擎模式 · 加权」灰徽标（hover 说明）；
 *  可转换 + 暂无图 →「策略·广播」（点击进编辑器生成）。
 */
import { useCallback, useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import type { Channel, PipelineDoc, Route, Strategy } from '../api/types';
import { errOf } from '../lib/util';
import { strategyToWorkflow } from '../lib/strategyToWorkflow';
import {
  STRATEGY_META,
  StrategyBuilder,
  isConvertibleType,
  normalizeStrategy,
  routeModeBadge,
  serializeStrategy,
  validateStrategy,
  workflowNodeCount,
} from '../components/StrategyBuilder';
import '../components/routes.css';

interface RouteForm {
  mode: 'create' | 'edit';
  id: string;
  name: string;
  channelIds: string[];
  strategy: Strategy;
  enabled: boolean;
  /** 编辑时已存在的工作流定义（原样带回；undefined = 本来就没有） */
  existingWorkflow?: Route['workflow'];
  /** 用户点了「清除工作流」：保存时省略 workflow 键（后端即清空） */
  clearWorkflow: boolean;
}

/** 同后端 idPattern：^[a-z][a-z0-9-]{1,63}$ */
const ID_RE = /^[a-z][a-z0-9-]{1,63}$/;

/** 工作流文档 → spec（兼容 PipelineDoc 与裸 PipelineSpec 两种形态）。 */
function specOf(w: unknown): unknown {
  return w && typeof w === 'object' && 'spec' in w ? (w as { spec: unknown }).spec : w;
}

/** 键序无关的紧凑序列化（比较既有工作流与策略生成结果是否一致）。 */
function canon(v: unknown): string {
  if (Array.isArray(v)) return '[' + v.map(canon).join(',') + ']';
  if (v && typeof v === 'object') {
    const o = v as Record<string, unknown>;
    return '{' + Object.keys(o).sort().map((k) => JSON.stringify(k) + ':' + canon(o[k])).join(',') + '}';
  }
  return JSON.stringify(v) ?? 'null';
}

export default function RoutesPage() {
  const navigate = useNavigate();
  const [routes, setRoutes] = useState<Route[]>([]);
  const [channels, setChannels] = useState<Channel[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [msg, setMsg] = useState<{ kind: 'ok' | 'bad'; text: string } | null>(null);

  const [form, setForm] = useState<RouteForm | null>(null);
  const [formError, setFormError] = useState('');
  const [saving, setSaving] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [r, c] = await Promise.all([
        api.get<Route[]>('/v1/admin/routes'),
        api.get<Channel[]>('/v1/admin/channels'),
      ]);
      setRoutes(r);
      setChannels(c);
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

  const channelName = useCallback(
    (id: string) => channels.find((c) => c.id === id)?.name ?? id,
    [channels],
  );

  function openCreate() {
    setFormError('');
    setForm({
      mode: 'create',
      id: '',
      name: '',
      channelIds: [],
      strategy: normalizeStrategy(undefined),
      enabled: true,
      clearWorkflow: false,
    });
  }

  function openEdit(r: Route) {
    setFormError('');
    setForm({
      mode: 'edit',
      id: r.id,
      name: r.name,
      channelIds: [...r.channel_ids],
      strategy: normalizeStrategy(r.strategy),
      enabled: r.enabled,
      existingWorkflow: r.workflow,
      clearWorkflow: false,
    });
  }

  /**
   * 提交；thenGotoWorkflow = 保存后跳转 /workflow/:id 可视化编排。
   *
   * 两条路焊死：
   *  - 可转换模式：保存即生成等价工作流（strategyToWorkflow）并随路由落库；
   *  - 引擎模式：不带 workflow 字段（省略键 = 清空，切换前显式确认）。
   */
  async function submit(thenGotoWorkflow: boolean) {
    if (!form) return;
    const errs: string[] = [];
    if (!ID_RE.test(form.id)) errs.push('ID 必须匹配 ^[a-z][a-z0-9-]{1,63}$（小写字母开头，可含数字与连字符）');
    if (!form.name.trim()) errs.push('名称必填');
    const convertible = isConvertibleType(form.strategy.type);
    const meta = STRATEGY_META[form.strategy.type];
    const existing = form.mode === 'edit' ? form.existingWorkflow : undefined;
    const hasExisting = existing != null && !form.clearWorkflow;

    // —— 可转换模式：保存即生成等价工作流图 ——
    let generated: PipelineDoc | null = null;
    let genError = '';
    if (convertible) {
      const res = strategyToWorkflow(form.strategy, form.channelIds, form.name);
      if ('error' in res) genError = res.error;
      else generated = res;
    }

    // 渠道校验（后端：channel_ids 与 workflow 不能同时为空）：
    // 可转换且能带工作流（生成成功或保留既有）时可不绑渠道；否则必须绑。
    const carryWorkflow = convertible && (generated != null || hasExisting);
    if (form.channelIds.length === 0 && !carryWorkflow) {
      errs.push(
        convertible && genError
          ? `${genError}；绑定渠道后可在工作流编辑器生成`
          : '请至少绑定一个渠道（路由需要绑定渠道或工作流才能保存）',
      );
    }
    errs.push(...validateStrategy(form.strategy, form.channelIds));
    if (errs.length) {
      setFormError(errs.join('；'));
      return;
    }

    // —— 覆盖 / 清空前的显式确认 ——
    if (convertible && generated && hasExisting && canon(specOf(existing)) !== canon(specOf(generated))) {
      const ok = window.confirm(
        `保存将按当前「${meta.label}」策略重新生成等价工作流图，` +
          `覆盖已编排的 ${workflowNodeCount(existing)} 节点工作流（可在工作流编辑器再修改）。继续保存？`,
      );
      if (!ok) return;
    }
    if (!convertible && hasExisting) {
      const ok = window.confirm(
        `「${meta.label}」为引擎模式（由策略引擎执行，含随机/定数语义），不携带工作流图：` +
          `保存将移除已编排的工作流图（${workflowNodeCount(existing)} 节点）。` +
          '若需保留工作流，请改用广播 / 备选链 / 条件分级，或到工作流编辑器自建。继续保存？',
      );
      if (!ok) return;
    }

    const body: Record<string, unknown> = {
      id: form.id,
      name: form.name,
      strategy: serializeStrategy(form.strategy),
      channel_ids: form.channelIds,
      enabled: form.enabled,
    };
    // 工作流字段（admin.go：传对象 = 保存，省略键 = 清空）：
    //  - 可转换：生成图优先；生成失败但已有工作流 → 原样保留；
    //  - 引擎模式 / 生成失败且无既有：不传该键（即清空）。
    if (generated) body.workflow = generated;
    else if (convertible && hasExisting) body.workflow = existing;

    setSaving(true);
    setFormError('');
    try {
      if (form.mode === 'edit') {
        await api.put('/v1/admin/routes/' + encodeURIComponent(form.id), body);
      } else {
        await api.post('/v1/admin/routes', body);
      }
      if (thenGotoWorkflow) {
        navigate('/workflow/' + encodeURIComponent(form.id));
        return;
      }
      const wfNote = generated
        ? ` · 已生成工作流（${generated.spec.nodes.length} 节点），可在编辑器继续编排`
        : convertible
          ? hasExisting
            ? ` · 未生成工作流（${genError}），已保留原工作流；绑定渠道后可在工作流编辑器生成`
            : ` · 未生成工作流（${genError}）；绑定渠道后可在工作流编辑器生成`
          : ' · 引擎模式由策略引擎执行（不生成工作流图）';
      setMsg({
        kind: 'ok',
        text: '路由 ' + form.id + (form.mode === 'edit' ? ' 已更新' : ' 已创建') + wfNote,
      });
      setForm(null);
      await load();
    } catch (e) {
      setFormError(errOf(e));
    } finally {
      setSaving(false);
    }
  }

  async function remove(r: Route) {
    if (!window.confirm('确认删除路由 ' + r.id + '？删除后不可恢复。')) return;
    try {
      await api.del('/v1/admin/routes/' + encodeURIComponent(r.id));
      setMsg({ kind: 'ok', text: '路由 ' + r.id + ' 已删除' });
      await load();
    } catch (e) {
      setMsg({ kind: 'bad', text: '删除失败：' + errOf(e) });
    }
  }

  /** 对话框内已绑定渠道（策略构建器只允许引用这些）。 */
  const boundChannels = useMemo(
    () => (form ? channels.filter((c) => form.channelIds.includes(c.id)) : []),
    [channels, form],
  );

  return (
    <div>
      <div className="page-title">
        路由<small>绑定渠道与投递策略（预设工作流模式保存即生成工作流图）</small>
      </div>
      {msg && (
        <div className="msg">
          <span className={'pill ' + msg.kind}>{msg.text}</span>
        </div>
      )}
      {error && (
        <div className="msg">
          <span className="pill bad">{error}</span>
        </div>
      )}

      <div className="card">
        <div className="toolbar">
          <button className="primary" onClick={openCreate}>
            新建路由
          </button>
          <div className="spacer" />
          <span className="muted">{loading ? '加载中…' : `共 ${routes.length} 条路由`}</span>
        </div>
        {routes.length === 0 ? (
          <div className="muted">{loading ? '加载中…' : '暂无路由，点击「新建路由」创建'}</div>
        ) : (
          <table>
            <thead>
              <tr>
                <th>路由</th>
                <th>投递模式</th>
                <th>绑定渠道</th>
                <th>工作流</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              {routes.map((r) => {
                const st = normalizeStrategy(r.strategy);
                const meta = STRATEGY_META[st.type];
                const badge = routeModeBadge(r);
                return (
                  <tr key={r.id}>
                    <td>
                      <div className="rt-name">
                        {r.name}
                        {!r.enabled && <span className="rt-off">已停用</span>}
                      </div>
                      <div className="rt-id">{r.id}</div>
                    </td>
                    <td>
                      <span
                        className="pill info"
                        title={
                          meta.desc +
                          (isConvertibleType(st.type)
                            ? '；= 预设工作流，保存后可在编辑器中修改'
                            : '；由策略引擎执行（含随机/定数语义），不生成工作流图')
                        }
                      >
                        {meta.label}
                      </span>
                      <div className="rt-id">{st.type}</div>
                    </td>
                    <td>
                      <div className="rt-chips">
                        {r.channel_ids.length === 0 ? (
                          <span className="muted">—</span>
                        ) : (
                          r.channel_ids.map((id) => (
                            <span className="rt-chip" key={id} title={id}>
                              {channelName(id)}
                            </span>
                          ))
                        )}
                      </div>
                    </td>
                    <td>
                      {badge.kind === 'engine' ? (
                        <span className="pill mid" title={badge.hover}>
                          {badge.text}
                        </span>
                      ) : (
                        <span
                          className={'pill ' + (badge.kind === 'workflow' ? 'ok' : 'info')}
                          style={{ cursor: 'pointer' }}
                          title={badge.hover}
                          onClick={() => navigate('/workflow/' + encodeURIComponent(r.id))}
                        >
                          {badge.text}
                        </span>
                      )}
                    </td>
                    <td>
                      <div className="toolbar" style={{ marginBottom: 0 }}>
                        <button className="mini" onClick={() => openEdit(r)}>
                          编辑
                        </button>
                        <button
                          className="mini"
                          onClick={() => navigate('/workflow/' + encodeURIComponent(r.id))}
                        >
                          编排工作流
                        </button>
                        <button className="mini danger" onClick={() => void remove(r)}>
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
          <div className="dialog rt-dialog">
            <h2>{form.mode === 'edit' ? '编辑路由 ' + form.id : '新建路由'}</h2>
            {formError && (
              <div className="msg">
                <span className="pill bad">{formError}</span>
              </div>
            )}
            <div className="row">
              <div>
                <label>ID（小写字母开头，可含数字与连字符）</label>
                <input
                  value={form.id}
                  disabled={form.mode === 'edit'}
                  placeholder="如 ops-alert"
                  onChange={(e) => setForm({ ...form, id: e.target.value })}
                />
              </div>
              <div>
                <label>名称</label>
                <input
                  value={form.name}
                  placeholder="如 运维告警路由"
                  onChange={(e) => setForm({ ...form, name: e.target.value })}
                />
              </div>
            </div>

            <label>绑定渠道（勾选卡片；策略只能引用已勾选的渠道）</label>
            <div className="rt-chancard-grid">
              {channels.length === 0 && (
                <div className="muted">暂无渠道，请先在「渠道」页创建</div>
              )}
              {channels.map((c) => {
                const on = form.channelIds.includes(c.id);
                return (
                  <label key={c.id} className={'rt-chancard' + (on ? ' on' : '')}>
                    <input
                      type="checkbox"
                      checked={on}
                      onChange={(e) =>
                        setForm({
                          ...form,
                          channelIds: e.target.checked
                            ? [...form.channelIds, c.id]
                            : form.channelIds.filter((x) => x !== c.id),
                        })
                      }
                    />
                    <span className="rt-chancard-txt">
                      <span className="rt-chancard-name">{c.name}</span>
                      <span className="rt-chancard-id">{c.id}</span>
                    </span>
                  </label>
                );
              })}
            </div>

            <StrategyBuilder
              channels={boundChannels}
              value={form.strategy}
              onChange={(s) => setForm({ ...form, strategy: s })}
            />

            {form.mode === 'edit' && form.existingWorkflow != null && (
              <div className={'rt-wf-box' + (form.clearWorkflow ? ' clearing' : '')}>
                <span className="pill ok">
                  已配置工作流 · {workflowNodeCount(form.existingWorkflow)} 节点
                </span>
                {form.clearWorkflow ? (
                  <>
                    <span className="muted">已标记清除，保存后生效</span>
                    <button onClick={() => setForm({ ...form, clearWorkflow: false })}>
                      撤销清除
                    </button>
                  </>
                ) : (
                  <>
                    <button
                      onClick={() => navigate('/workflow/' + encodeURIComponent(form.id))}
                    >
                      打开工作流编辑器
                    </button>
                    {isConvertibleType(form.strategy.type) ? (
                      <span className="muted">
                        保存将按当前策略重新生成等价工作流图（与手编结果不同时会先确认覆盖）
                      </span>
                    ) : (
                      <>
                        <button
                          className="danger"
                          onClick={() => {
                            if (window.confirm('确认清除该路由的工作流定义？保存后生效。')) {
                              setForm({ ...form, clearWorkflow: true });
                            }
                          }}
                        >
                          清除工作流
                        </button>
                        <span className="muted">
                          引擎模式不使用工作流图；保存时也会在确认后移除它
                        </span>
                      </>
                    )}
                  </>
                )}
              </div>
            )}
            {form.mode === 'create' && (
              <div className="rt-wf-note">
                投递模式选「广播 / 备选链 / 条件分级」（预设工作流）时，保存即自动生成等价工作流图，
                点「保存并进入工作流编排」可继续拖拽加工（加条件/循环/延迟/AI）；
                「加权 / 灰度 / 定数」等引擎模式由策略引擎执行（含随机/定数语义），不生成工作流图。
              </div>
            )}

            <div className="actions">
              <button onClick={() => setForm(null)}>取消</button>
              <button
                className="primary"
                disabled={saving}
                onClick={() => void submit(false)}
              >
                {saving ? '保存中…' : '保存'}
              </button>
              <button
                className="rt-wf-cta"
                disabled={saving}
                onClick={() => void submit(true)}
              >
                保存并进入工作流编排 →
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
