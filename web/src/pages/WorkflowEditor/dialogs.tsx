// 工作流编辑器对话框：新建路由 / 干跑（携带示例数据）/ 运行叠加 / 导入导出。
import { useState } from 'react';
import type { RunSample } from '../../components/flow/DataProbe';
import { DRY_SAMPLE_HINT } from '../../components/flow/content';

const ROUTE_ID_RE = /^[a-z][a-z0-9-]{1,63}$/;

export function NewRouteDialog({
  onSubmit,
  onClose,
}: {
  onSubmit: (id: string, name: string) => void;
  onClose: () => void;
}) {
  const [id, setId] = useState('');
  const [name, setName] = useState('');
  const [err, setErr] = useState('');
  const submit = () => {
    if (!ROUTE_ID_RE.test(id)) {
      setErr('id 必须匹配 ^[a-z][a-z0-9-]{1,63}$');
      return;
    }
    if (!name.trim()) {
      setErr('name 必填');
      return;
    }
    onSubmit(id.trim(), name.trim());
  };
  return (
    <div className="dialog-backdrop" onClick={onClose}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>新建工作流路由</h2>
        <div className="flow-form">
          <label>路由 id</label>
          <input value={id} placeholder="ops-alert" onChange={(e) => setId(e.target.value)} />
          <label>名称</label>
          <input value={name} placeholder="运维告警" onChange={(e) => setName(e.target.value)} />
          {err && <div className="hint err">{err}</div>}
          <div className="hint">将以最小工作流文档（api 触发 + 一个入口节点）创建路由并载入画布。</div>
        </div>
        <div className="actions">
          <button type="button" onClick={onClose}>
            取消
          </button>
          <button type="button" className="primary" onClick={submit}>
            创建并载入
          </button>
        </div>
      </div>
    </div>
  );
}

/** 干跑里可选的节点模拟：normal=正常推演，fail/success=注入模拟结果。 */
export type DryOverrideMode = 'normal' | 'fail' | 'success';

export interface DryOverrideState {
  mode: DryOverrideMode;
  /** fail：失败原因（可空）。 */
  error: string;
  /** success：模拟输出 JSON 文本（可空；condition 缺省走 true）。 */
  output: string;
}

/** 发给后端的 node_overrides 条目（与 internal/flow.NodeOverride 同形）。 */
export interface DryOverridePayload {
  mode: 'fail' | 'success';
  error?: string;
  output?: unknown;
}

/** 干跑弹层里可模拟的节点（触发器等非 spec 节点由调用方过滤掉）。 */
export interface DryNodeOption {
  id: string;
  type: string;
  name: string;
}

export function DryRunDialog({
  sample,
  nodes,
  onSubmit,
  onClose,
}: {
  /** 示例数据（右栏「示例数据」区块）：payload 预填进框，其余随干跑一并携带。 */
  sample: RunSample;
  /** 当前画布节点：可对任意节点注入模拟结果（验证失败分支 / 条件分支）。 */
  nodes: DryNodeOption[];
  onSubmit: (payloadText: string, overrides: Record<string, DryOverridePayload>) => void;
  onClose: () => void;
}) {
  const [text, setText] = useState(sample.payloadText);
  const [overrides, setOverrides] = useState<Record<string, DryOverrideState>>({});
  const [err, setErr] = useState('');

  function patch(id: string, p: Partial<DryOverrideState>) {
    setOverrides((xs) => {
      const cur: DryOverrideState = xs[id] ?? { mode: 'normal', error: '', output: '' };
      return { ...xs, [id]: { ...cur, ...p } };
    });
  }

  /** 组装 node_overrides；成功模式的输出必须是合法 JSON。 */
  function buildOverrides(): Record<string, DryOverridePayload> | null {
    const out: Record<string, DryOverridePayload> = {};
    for (const [id, o] of Object.entries(overrides)) {
      if (!o || o.mode === 'normal') continue;
      if (o.mode === 'fail') {
        out[id] = { mode: 'fail', ...(o.error.trim() ? { error: o.error.trim() } : {}) };
        continue;
      }
      let output: unknown;
      if (o.output.trim()) {
        try {
          output = JSON.parse(o.output);
        } catch {
          setErr(`节点 ${id} 的模拟输出不是合法 JSON`);
          return null;
        }
      }
      out[id] = output === undefined ? { mode: 'success' } : { mode: 'success', output };
    }
    return out;
  }

  function submit() {
    setErr('');
    const built = buildOverrides();
    if (built === null) return;
    onSubmit(text, built);
  }

  const simulated = Object.values(overrides).filter((o) => o && o.mode !== 'normal').length;

  return (
    <div className="dialog-backdrop" onClick={onClose}>
      <div className="dialog dry-dialog" onClick={(e) => e.stopPropagation()}>
        <h2>干跑（dry-run）</h2>
        <div className="flow-form">
          <label>payload JSON（默认携带示例数据，可改）</label>
          <textarea value={text} spellCheck={false} onChange={(e) => setText(e.target.value)} />
          <div className="hint">{DRY_SAMPLE_HINT}</div>

          <label>
            节点模拟（可选）{simulated > 0 ? <span className="pill info">{simulated} 个节点已模拟</span> : null}
          </label>
          {nodes.length === 0 ? (
            <div className="hint">画布还没有节点。</div>
          ) : (
            <div className="dry-overrides">
              {nodes.map((n) => {
                const o = overrides[n.id] ?? { mode: 'normal' as DryOverrideMode, error: '', output: '' };
                return (
                  <div className={`dry-override-row${o.mode !== 'normal' ? ' active' : ''}`} key={n.id}>
                    <div className="dry-override-node">
                      <div className="dry-override-name">{n.name || n.id}</div>
                      <code className="dry-override-meta">
                        {n.id} · {n.type}
                      </code>
                    </div>
                    <select
                      value={o.mode}
                      title="模拟该节点的执行结果（只影响本次干跑）"
                      onChange={(e) => patch(n.id, { mode: e.target.value as DryOverrideMode })}
                    >
                      <option value="normal">正常推演</option>
                      <option value="fail">模拟失败（走 error 边）</option>
                      <option value="success">模拟成功（可自定义输出）</option>
                    </select>
                    {o.mode === 'fail' && (
                      <input
                        value={o.error}
                        placeholder="失败原因（可空，默认：模拟失败）"
                        onChange={(e) => patch(n.id, { error: e.target.value })}
                      />
                    )}
                    {o.mode === 'success' && (
                      <input
                        value={o.output}
                        placeholder={
                          n.type === 'condition'
                            ? '模拟输出 JSON（可空，默认 {"result":true}）'
                            : '模拟输出 JSON（可空，默认 {"mock":true}）'
                        }
                        onChange={(e) => patch(n.id, { output: e.target.value })}
                      />
                    )}
                  </div>
                );
              })}
            </div>
          )}
          <div className="hint">
            把 send 模拟成失败可验证 error 边与兜底链是否接通；condition 模拟成功并给
            <code>{'{"result":false}'}</code> 可验证另一个分支。模拟只影响本次干跑，不改工作流。
          </div>
          {err && <div className="hint err">{err}</div>}
          <div className="hint">
            干跑走后端 mock 执行（POST /v1/admin/routes/&#123;id&#125;/dry-run），不产生真实发送；
            该通路使用已保存的工作流 —— 点击「开始干跑」会先保存当前画布。
          </div>
        </div>
        <div className="actions">
          <button type="button" onClick={onClose}>
            取消
          </button>
          <button type="button" className="primary" onClick={submit}>
            开始干跑
          </button>
        </div>
      </div>
    </div>
  );
}

export function RunOverlayDialog({
  onSubmit,
  onClose,
}: {
  onSubmit: (runId: string) => void;
  onClose: () => void;
}) {
  const [runId, setRunId] = useState('');
  return (
    <div className="dialog-backdrop" onClick={onClose}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>运行叠加</h2>
        <div className="flow-form">
          <label>运行 ID（run id）</label>
          <input
            value={runId}
            placeholder="run-xxxx"
            onChange={(e) => setRunId(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && runId.trim()) onSubmit(runId.trim());
            }}
          />
          <div className="hint">
            加载 GET /v1/admin/runs/&#123;id&#125;，节点按 node_run.status 上色（st-*）；
            点击节点可在右侧查看其 output。也支持 URL 参数 ?run=&lt;id&gt; 直达。
          </div>
        </div>
        <div className="actions">
          <button type="button" onClick={onClose}>
            取消
          </button>
          <button type="button" className="primary" onClick={() => runId.trim() && onSubmit(runId.trim())}>
            加载
          </button>
        </div>
      </div>
    </div>
  );
}

export function IoDialog({
  exportText,
  onImport,
  onClose,
}: {
  exportText: string;
  onImport: (text: string) => void;
  onClose: () => void;
}) {
  const [text, setText] = useState(exportText);
  const [err, setErr] = useState('');
  const doImport = () => {
    try {
      JSON.parse(text);
      setErr('');
    } catch (e) {
      setErr('JSON 解析失败: ' + (e instanceof Error ? e.message : String(e)));
      return;
    }
    onImport(text);
  };
  return (
    <div className="dialog-backdrop" onClick={onClose}>
      <div className="dialog" onClick={(e) => e.stopPropagation()}>
        <h2>导入 / 导出 JSON</h2>
        <div className="flow-form">
          <label>DSL 文档（完整文档或裸 spec；导出为完整文档）</label>
          <textarea value={text} spellCheck={false} rows={16} onChange={(e) => setText(e.target.value)} />
          {err && <div className="hint err">{err}</div>}
          <div className="hint">导出文本即当前画布组装的 DSL 文档；粘贴 DSL 后点「导入」覆盖画布（自动分层布局）。</div>
        </div>
        <div className="actions">
          <button type="button" onClick={onClose}>
            关闭
          </button>
          <button
            type="button"
            onClick={() => {
              setText(exportText);
              setErr('');
            }}
          >
            恢复导出文本
          </button>
          <button type="button" className="primary" onClick={doImport}>
            导入
          </button>
        </div>
      </div>
    </div>
  );
}
