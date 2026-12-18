// 节点配置面板（.flow-side）：选中节点 → NodeSpec.with 表单（字段名严格按 pipeline-dsl.md）。
// 教学化：每个字段 = 中文标签 + 灰色说明 + placeholder 示例（content.ts 内容字典）；
// 必填缺失红色提示；表达式类字段下方 = 可折叠「可用变量」小字 + 「可引用的上游输出」动态提示
// （沿入边找相邻上游节点，逐个列出 nodes.<id>.<字段> ← 节点中文名；找不到上游时列消息全局变量）；
// 顶部给当前节点的「输入 → 输出」卡片（形状来自 internal/flow/node.go）。
// 柔性化：推销式提示改成可关闭的一次性提示条（TipStrip）。
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import './flow.css';
import type { FlowNodeType, FlowEdgeType, FlowNodeData } from './types';
import { TRIGGER_ID } from './types';
import type { Limits } from './mapping';
import { computeLoopBody } from './mapping';
import {
  EXPR_HELP,
  EXPR_HELP_TPL,
  FIELD_DOCS,
  GLOBAL_VAR_REFS,
  hasExprField,
  nodeGuideByType,
  nodeIoByType,
} from './content';
import NodeIoCard from './NodeIoCard';
import TipStrip from './TipStrip';
import { NodeIcon } from './icons';

export type NodeRunInfo = {
  statusLabel?: string;
  outputText?: string;
  error?: string;
};

export type NodeConfigPanelProps = {
  node: FlowNodeType | null;
  nodes: FlowNodeType[];
  edges: FlowEdgeType[];
  channels: { id: string; name: string }[];
  limits: Limits;
  runInfo?: NodeRunInfo;
  onPatch: (patch: Partial<FlowNodeData>) => void;
  onIdChange: (id: string) => void;
  onLimitsChange: (limits: Limits) => void;
};

// ---------------------------------------------------------------------------
// 上游输出提示（B.2）：沿入边找相邻上游节点 → 可引用的输出路径
// ---------------------------------------------------------------------------

export type UpstreamLine = { path: string; label: string; note?: string };

export type UpstreamInfo = {
  /** 有上游时逐行列出上游输出；无上游时为空（列消息全局变量）。 */
  lines: UpstreamLine[];
  hasUpstream: boolean;
};

/**
 * 求 nodeId 的「可引用的上游输出」：直接前驱（不含 trigger）各自的输出字段，
 * 外加 loop body 上下文的 item/index。引用语法 = nodes.<id>.<字段>（实现见
 * internal/flow/runner.go nodesOutputs：nodes.<id> 直接挂输出，无 .output 层）。
 */
export function computeUpstream(nodeId: string, nodes: FlowNodeType[], edges: FlowEdgeType[]): UpstreamInfo {
  const lines: UpstreamLine[] = [];
  const seen = new Set<string>();
  for (const e of edges) {
    if (e.target !== nodeId || e.source === TRIGGER_ID || seen.has(e.source)) continue;
    seen.add(e.source);
    const p = nodes.find((n) => n.id === e.source);
    if (!p) continue;
    const g = nodeGuideByType[p.data.nodeType];
    const io = nodeIoByType[p.data.nodeType];
    const label = p.data.name || g?.zh || p.data.nodeType;
    if (io && io.fields.length > 0) {
      for (const f of io.fields) {
        lines.push({ path: `nodes.${e.source}.${f.path}`, label });
      }
    } else if (p.data.nodeType === 'transform') {
      lines.push({ path: `nodes.${e.source}`, label, note: '输出即计算结果' });
    } else if (p.data.nodeType === 'trigger') {
      // trigger 无输出，跳过
    } else {
      lines.push({ path: `nodes.${e.source}`, label, note: '透传上游输出' });
    }
  }
  // loop body 上下文：item / index（及 loop.as 绑定名）
  for (const n of nodes) {
    if (n.data.nodeType !== 'loop') continue;
    const body = computeLoopBody(n.id, nodes, edges);
    if (!body.includes(nodeId)) continue;
    const w = n.data.with ?? {};
    const as = typeof w.as === 'string' && w.as ? w.as : 'item';
    const note = `loop ${n.id}`;
    lines.push({ path: 'item', label: '循环当前项', note });
    lines.push({ path: 'index', label: '循环序号', note });
    if (as !== 'item' && as !== 'index') {
      lines.push({ path: as, label: '循环当前项（loop.as 绑定名）', note });
    }
  }
  return { lines, hasUpstream: seen.size > 0 };
}

// ---------------------------------------------------------------------------
// wait-until 时刻字符串校验：人性化 2026-12-01 09:00:00 为主，兼容 RFC3339
// ---------------------------------------------------------------------------

const WAIT_TIME_RE = /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/;
const RFC3339_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/;

/** 时刻值两种格式其一通过：人性化 2026-12-01 09:00:00，或 RFC3339。 */
function isWaitTimeValue(v: string): boolean {
  const t = v.trim();
  return WAIT_TIME_RE.test(t) || RFC3339_RE.test(t);
}

// ---------------------------------------------------------------------------
// 字段零件：可折叠「可用变量」小字 + 上游输出提示
// ---------------------------------------------------------------------------

function ExprHelpBox({ tpl }: { tpl?: boolean }) {
  return (
    <details className="expr-help" open>
      <summary>可用变量（速查）</summary>
      <div className="eh-body">
        {EXPR_HELP}
        {tpl ? ` ${EXPR_HELP_TPL}` : ''}
      </div>
    </details>
  );
}

function UpstreamHints({ info, tpl }: { info: UpstreamInfo; tpl?: boolean }) {
  const rows: UpstreamLine[] = info.hasUpstream
    ? info.lines
    : GLOBAL_VAR_REFS.map((g) => ({ path: g.path, label: g.desc }));
  return (
    <div className="upstream">
      <div className="up-title">
        {info.hasUpstream ? '可引用的上游输出' : '消息全局变量'}
        {tpl ? '（模板里写 {{ .路径 }}）' : ''}
      </div>
      <ul className="up-list">
        {rows.map((l) => (
          <li key={l.path + (l.note ?? '')}>
            <code className="up-path">{l.path}</code>
            <span className="up-arrow" aria-hidden>
              ←
            </span>
            <span className="up-label">
              {l.label}
              {l.note ? <span className="up-note">（{l.note}）</span> : null}
            </span>
          </li>
        ))}
      </ul>
    </div>
  );
}

/** 单个字段：中文标签（含 DSL 字段名）+ 灰色说明 + 示例/占位 + 表达式帮助。 */
function Field(props: {
  docKey: string;
  /** DSL 字段名（如 expr / with.channel），显示在标签里。 */
  dsl: string;
  required?: boolean;
  missing?: boolean;
  placeholder?: string;
  children: ReactNode;
  hint?: ReactNode;
  /** 表达式类字段：附加「可用变量」小字 + 上游输出提示。 */
  upstream?: UpstreamInfo;
  /** 模板语法（template 字段）。 */
  tpl?: boolean;
}) {
  const doc = FIELD_DOCS[props.docKey];
  return (
    <div className="ff">
      <label>
        <span className="ff-label">{doc.label}</span>
        <code className="ff-dsl">{props.dsl}</code>
        {props.required && <span className="ff-req">必填</span>}
      </label>
      <div className="ff-desc">{doc.desc}</div>
      {props.children}
      {props.missing && (
        <div className="hint err">
          必填项缺失：{doc.label}（{props.dsl}）不能为空，后端校验将拒绝
          {props.placeholder ? `。示例：${props.placeholder}` : ''}
        </div>
      )}
      {doc.expr && (
        <>
          <ExprHelpBox tpl={props.tpl} />
          {props.upstream && <UpstreamHints info={props.upstream} tpl={props.tpl} />}
        </>
      )}
      {props.hint}
    </div>
  );
}

export default function NodeConfigPanel(props: NodeConfigPanelProps) {
  const { node, nodes, edges, channels, limits, runInfo, onPatch, onIdChange, onLimitsChange } = props;
  return (
    <>
      <NodeFormCard
        node={node}
        nodes={nodes}
        edges={edges}
        channels={channels}
        runInfo={runInfo}
        onPatch={onPatch}
        onIdChange={onIdChange}
      />
      <LimitsCard limits={limits} onChange={onLimitsChange} />
    </>
  );
}

// ---------------------------------------------------------------------------
// 节点表单
// ---------------------------------------------------------------------------

type NodeFormProps = Pick<NodeConfigPanelProps, 'node' | 'nodes' | 'edges' | 'channels' | 'runInfo' | 'onPatch' | 'onIdChange'>;

function NodeFormCard({ node, nodes, edges, channels, runInfo, onPatch, onIdChange }: NodeFormProps) {
  // id 输入用草稿态，失焦/回车才提交（同步边引用）。
  const [idDraft, setIdDraft] = useState(node?.id ?? '');
  useEffect(() => {
    setIdDraft(node?.id ?? '');
  }, [node?.id]);

  // loop 迭代方式状态（遍历集合 / 按次数）：必须在任何提前 return 之前声明
  // （Hook 规则 —— 否则无选中节点时渲染会因 Hook 数不一致整页崩溃）。
  const [loopModeUI, setLoopModeUI] = useState<'over' | 'count' | null>(null);
  useEffect(() => {
    setLoopModeUI(null);
  }, [node?.id]);

  // wait-until 等待方式状态（绝对时刻 / 每日固定 / 表达式）：同 loop 的二选一，
  // Hook 同样必须在提前 return 之前声明。
  const [waitModeUI, setWaitModeUI] = useState<'at' | 'daily' | 'expr' | null>(null);
  useEffect(() => {
    setWaitModeUI(null);
  }, [node?.id]);

  const upstream = useMemo(
    () => (node ? computeUpstream(node.id, nodes, edges) : { lines: [], hasUpstream: false }),
    [node, nodes, edges],
  );

  if (!node) {
    return (
      <div className="card">
        <h2>节点配置</h2>
        <div className="flow-form">
          <div className="hint">
            画布上点选一个节点，这里会显示它的参数说明；拖动摆位、从边缘拉线连接，点边设置线的含义。
          </div>
          <TipStrip storageKey="wf.tip.unknownNode">
            节点图鉴见工具条「使用指引」。
          </TipStrip>
        </div>
      </div>
    );
  }

  const data = node.data;
  const w = data.with ?? {};
  const t = data.nodeType;
  const isTrigger = t === 'trigger';
  const str = (k: string) => (typeof w[k] === 'string' ? (w[k] as string) : '');
  const patchWith = (k: string, v: unknown) => onPatch({ with: { ...w, [k]: v } });

  // loop 迭代方式（遍历集合 / 按次数二选一）：
  // 用户选择优先于字段派生；清空 count 输入不跳回另一模式；切节点重置（Hook 在上方）。
  const countRaw: unknown = w.count;
  const countVal = typeof countRaw === 'number' ? String(countRaw) : typeof countRaw === 'string' ? countRaw : '';
  const loopMode: 'over' | 'count' = loopModeUI ?? (countVal !== '' ? 'count' : 'over');
  const patchCount = (raw: string) => {
    const t = raw.trim();
    patchWith('count', t === '' ? undefined : /^\d+$/.test(t) ? parseInt(t, 10) : t);
  };
  const switchLoopMode = (m: 'over' | 'count') => {
    setLoopModeUI(m);
    if (m === 'count') {
      // 切「按次数」：清空 over 并给 count 默认值 1（保持可编辑、可校验）。
      onPatch({ with: { ...w, over: '', count: typeof countRaw === 'number' || typeof countRaw === 'string' ? countRaw : 1 } });
    } else {
      onPatch({ with: { ...w, count: undefined } });
    }
  };

  // wait-until 等待方式（绝对时刻 / 每日固定 / 表达式三选一）：
  // 与 loop 的 over/count 同款 —— 用户选择优先于字段派生（at > daily > expr）；
  // 清空当前输入不跳回其他模式；切节点重置（Hook 在上方）。切模式时清掉其他字段。
  const waitMode: 'at' | 'daily' | 'expr' =
    waitModeUI ??
    (str('at') === '' && str('daily') !== '' ? 'daily' : str('at') === '' && str('expr') !== '' ? 'expr' : 'at');
  const switchWaitMode = (m: 'at' | 'daily' | 'expr') => {
    setWaitModeUI(m);
    if (m === 'daily') {
      // 切「每日固定」：清空 at/expr 并给 daily 默认值 09:00（保持可编辑、可校验）。
      onPatch({ with: { ...w, at: '', expr: '', daily: str('daily') !== '' ? str('daily') : '09:00' } });
    } else if (m === 'expr') {
      // 切「表达式」：清空 at/daily，保留已写的 expr（保持可编辑、可校验）。
      onPatch({ with: { ...w, at: '', daily: undefined, expr: str('expr') } });
    } else {
      onPatch({ with: { ...w, daily: undefined, expr: '' } });
    }
  };
  const idConflict = idDraft !== node.id && nodes.some((n) => n.id === idDraft);
  const submitId = () => {
    const v = idDraft.trim();
    if (!v || v === node.id || nodes.some((n) => n.id === v)) return;
    onIdChange(v);
  };
  const guide = nodeGuideByType[t];

  return (
    <div className="card">
      <h2>节点配置</h2>
      <div className="flow-form">
        <div className="ff">
          <label>
            <span className="ff-label">类型</span>
            <code className="ff-dsl">type</code>
          </label>
          <div className="ff-desc guide-line">
            {guide ? (
              <>
                <NodeIcon type={guide.type} className="guide-ico" /> {guide.zh} · {guide.brief}
              </>
            ) : (
              '节点类型'
            )}
          </div>
          <input value={t} disabled />
        </div>
        <div className="ff">
          <label>
            <span className="ff-label">节点 id</span>
            <code className="ff-dsl">id</code>
          </label>
          <div className="ff-desc">节点唯一标识；改名会同步全部边引用，供 nodes.&lt;节点id&gt; 引用输出。示例：c1、send_sms</div>
          <input
            value={idDraft}
            disabled={isTrigger}
            placeholder="c1"
            onChange={(e) => setIdDraft(e.target.value)}
            onBlur={submitId}
            onKeyDown={(e) => {
              if (e.key === 'Enter') submitId();
            }}
          />
          {idConflict && <div className="hint err">id 已被其他节点占用</div>}
          {!idDraft.trim() && !isTrigger && <div className="hint err">id 不能为空</div>}
        </div>
        <div className="ff">
          <label>
            <span className="ff-label">显示名</span>
            <code className="ff-dsl">name</code>
            <span className="ff-opt">可选</span>
          </label>
          <div className="ff-desc">画布卡片上展示的名称。示例：是否 P1</div>
          <input
            value={data.name ?? ''}
            disabled={isTrigger}
            placeholder="如：是否 P1"
            onChange={(e) => onPatch({ name: e.target.value })}
          />
        </div>

        {/* 这个节点进什么、出什么（B.1）；无表达式字段的节点，上游提示挂在这里（B.2） */}
        <NodeIoCard nodeType={t} />
        {!hasExprField(t) && <UpstreamHints info={upstream} />}

        {isTrigger && (
          <div className="hint">
            trigger 固定唯一，代表 <code>spec.trigger</code>（type=api，保存进文档 trigger 字段，不进 nodes）。
            工作流的起点：调用 POST /v1/notify 且 route_id 指向本路由时，从这里开始执行。
          </div>
        )}

        {(t === 'condition' || t === 'switch') && (
          <Field
            docKey={`${t}.expr`}
            dsl="with.expr"
            required
            missing={!str('expr')}
            placeholder={FIELD_DOCS[`${t}.expr`].placeholder}
            upstream={upstream}
          >
            <textarea
              value={str('expr')}
              placeholder={FIELD_DOCS[`${t}.expr`].placeholder}
              onChange={(e) => patchWith('expr', e.target.value)}
            />
          </Field>
        )}

        {t === 'loop' && (
          <>
            {/* 迭代方式二选一：遍历集合（over）/ 按次数（count） */}
            <div className="ff">
              <label>
                <span className="ff-label">迭代方式</span>
                <code className="ff-dsl">with.over | with.count</code>
              </label>
              <div className="seg" style={{ display: 'flex', gap: 6, marginTop: 4 }}>
                <button
                  type="button"
                  className={'mini' + (loopMode === 'over' ? '' : ' ghost')}
                  style={loopMode === 'over' ? { borderColor: 'var(--acc)', color: 'var(--acc)' } : undefined}
                  onClick={() => switchLoopMode('over')}
                >
                  遍历集合
                </button>
                <button
                  type="button"
                  className={'mini' + (loopMode === 'count' ? '' : ' ghost')}
                  style={loopMode === 'count' ? { borderColor: 'var(--acc)', color: 'var(--acc)' } : undefined}
                  onClick={() => switchLoopMode('count')}
                >
                  按次数
                </button>
              </div>
              <div className="ff-desc">二选一：逐项处理一个列表，或把某段流程重复 N 次。</div>
            </div>
            {loopMode === 'over' ? (
              <Field
                docKey="loop.over"
                dsl="with.over"
                required
                missing={!str('over')}
                placeholder={FIELD_DOCS['loop.over'].placeholder}
                upstream={upstream}
              >
                <input value={str('over')} placeholder={FIELD_DOCS['loop.over'].placeholder} onChange={(e) => patchWith('over', e.target.value)} />
              </Field>
            ) : (
              <Field
                docKey="loop.count"
                dsl="with.count"
                required
                missing={countVal === ''}
                placeholder={FIELD_DOCS['loop.count'].placeholder}
                upstream={upstream}
              >
                <input value={countVal} placeholder={FIELD_DOCS['loop.count'].placeholder} onChange={(e) => patchCount(e.target.value)} />
              </Field>
            )}
            {loopMode === 'over' && (
              <Field docKey="loop.as" dsl="with.as" placeholder={FIELD_DOCS['loop.as'].placeholder}>
                <input value={str('as')} placeholder={FIELD_DOCS['loop.as'].placeholder} onChange={(e) => patchWith('as', e.target.value)} />
              </Field>
            )}
            {loopMode === 'count' && (
              <div className="ff">
                <div className="ff-desc">
                  按次数模式下 <code className="ff-dsl">item</code> = 第几次（0 起），<code className="ff-dsl">index</code> 同值；
                  循环体里可直接用 <code className="ff-dsl">item</code>、<code className="ff-dsl">nodes.&lt;id&gt;.output</code> 等变量。
                </div>
              </div>
            )}
            <Field docKey="loop.maxIterations" dsl="with.maxIterations" hint={<div className="hint">0 = 取缺省 100</div>}>
              <input
                type="number"
                min={0}
                placeholder="100"
                value={typeof w.maxIterations === 'number' ? w.maxIterations : 0}
                onChange={(e) => patchWith('maxIterations', Math.max(0, parseInt(e.target.value || '0', 10) || 0))}
              />
            </Field>
            <div className="ff">
              <label>
                <span className="ff-label">循环体</span>
                <code className="ff-dsl">with.body</code>
              </label>
              <div className="ff-desc">
                循环体内画什么顺序就跑什么顺序（按画的连线顺序执行）。循环体自动推导（不用手填）：
                从 loop 拉「body 线」圈进要重复的节点，末节点再拉 body
                线回连 loop；循环出口走 loop 的「done」线。改图即改循环体。
              </div>
              <div className="derived">
                {(() => {
                  const body = computeLoopBody(node.id, nodes, edges);
                  return body.length > 0 ? body.join(', ') : '（空 —— 从 loop 拉出 body 边圈定循环体）';
                })()}
              </div>
            </div>
          </>
        )}

        {t === 'break' && (
          <>
            <Field
              docKey="break.expr"
              dsl="with.expr"
              placeholder={FIELD_DOCS['break.expr'].placeholder}
              hint={<div className="hint">留空 = 执行到就跳出；写了条件 = 成立才跳出（重试循环里"成功即停"就是它）</div>}
              upstream={upstream}
            >
              <input
                value={str('expr')}
                placeholder={FIELD_DOCS['break.expr'].placeholder}
                onChange={(e) => patchWith('expr', e.target.value)}
              />
            </Field>
            <div className="ff">
              <div className="ff-desc">
                只能放在 loop 的循环体或兜底分支内。跳出后循环以提前成功收工
                （loop 输出 <code className="ff-dsl">{"{iteration: 已跑轮数, broken: true}"}</code>），
                走 loop 的 done 线继续下游。
              </div>
            </div>
          </>
        )}

        {t === 'wait-until' && (
          <>
            {/* 等待方式三选一：绝对时刻（at）/ 每日固定（daily）/ 表达式（expr）——同 loop 的 over/count 切换样式 */}
            <div className="ff">
              <label>
                <span className="ff-label">等待方式</span>
                <code className="ff-dsl">with.at | with.daily | with.expr</code>
              </label>
              <div className="seg" style={{ display: 'flex', gap: 6, marginTop: 4 }}>
                <button
                  type="button"
                  className={'mini' + (waitMode === 'at' ? '' : ' ghost')}
                  style={waitMode === 'at' ? { borderColor: 'var(--acc)', color: 'var(--acc)' } : undefined}
                  onClick={() => switchWaitMode('at')}
                >
                  绝对时刻
                </button>
                <button
                  type="button"
                  className={'mini' + (waitMode === 'daily' ? '' : ' ghost')}
                  style={waitMode === 'daily' ? { borderColor: 'var(--acc)', color: 'var(--acc)' } : undefined}
                  onClick={() => switchWaitMode('daily')}
                >
                  每日固定
                </button>
                <button
                  type="button"
                  className={'mini' + (waitMode === 'expr' ? '' : ' ghost')}
                  style={waitMode === 'expr' ? { borderColor: 'var(--acc)', color: 'var(--acc)' } : undefined}
                  onClick={() => switchWaitMode('expr')}
                >
                  表达式
                </button>
              </div>
              <div className="ff-desc">
                三选一：等到某个绝对时刻（2026-12-01 09:00:00 或 RFC3339）、每天到固定时刻（HH:MM）、
                或用表达式求出时刻（字符串同前，数字 = unix 秒）。
              </div>
            </div>
            {waitMode === 'at' ? (
              <Field
                docKey="wait-until.at"
                dsl="with.at"
                required
                missing={!str('at')}
                placeholder={FIELD_DOCS['wait-until.at'].placeholder}
                hint={
                  str('at') && !isWaitTimeValue(str('at')) ? (
                    <div className="hint err">时刻应为 2026-12-01 09:00:00 格式（或 RFC3339）</div>
                  ) : undefined
                }
              >
                <input value={str('at')} placeholder={FIELD_DOCS['wait-until.at'].placeholder} onChange={(e) => patchWith('at', e.target.value)} />
              </Field>
            ) : waitMode === 'daily' ? (
              <Field
                docKey="wait-until.daily"
                dsl="with.daily"
                required
                missing={!str('daily')}
                placeholder={FIELD_DOCS['wait-until.daily'].placeholder}
                hint={
                  str('daily') && !/^([01]\d|2[0-3]):[0-5]\d$/.test(str('daily').trim()) ? (
                    <div className="hint err">daily 应为 HH:MM（示例：09:00）</div>
                  ) : undefined
                }
              >
                <input
                  value={str('daily')}
                  placeholder={FIELD_DOCS['wait-until.daily'].placeholder}
                  onChange={(e) => patchWith('daily', e.target.value)}
                />
              </Field>
            ) : (
              <Field
                docKey="wait-until.expr"
                dsl="with.expr"
                required
                missing={!str('expr')}
                placeholder={FIELD_DOCS['wait-until.expr'].placeholder}
                upstream={upstream}
                hint={
                  <div className="hint">
                    时刻表达式示例：payload.deadline、params.run_at（字符串按 2026-12-01 09:00:00 或 RFC3339，数字 = unix 秒）
                  </div>
                }
              >
                <textarea
                  value={str('expr')}
                  placeholder={FIELD_DOCS['wait-until.expr'].placeholder}
                  onChange={(e) => patchWith('expr', e.target.value)}
                />
              </Field>
            )}
            <div className="ff">
              <label>
                <span className="ff-label">时区</span>
                <code className="ff-dsl">with.timezone</code>
                <span className="ff-opt">可选</span>
              </label>
              <div className="ff-desc">时刻（尤其 2026-12-01 09:00:00 格式）按这个时区解释（IANA 时区名），缺省用系统时区。示例：Asia/Shanghai</div>
              <input value={str('timezone')} placeholder="Asia/Shanghai" onChange={(e) => patchWith('timezone', e.target.value)} />
            </div>
            <div className="ff">
              <div className="ff-desc">
                时刻已过去则立即通过（不等待）。到点继续并输出{' '}
                <code className="ff-dsl">{'{waited, until}'}</code>；at/daily/expr 三选一，保存校验必居其一。
              </div>
            </div>
          </>
        )}

        {t === 'transform' && (
          <>
            <Field
              docKey="transform.expr"
              dsl="with.expr"
              required
              missing={!str('expr')}
              placeholder={FIELD_DOCS['transform.expr'].placeholder}
              upstream={upstream}
            >
              <textarea value={str('expr')} placeholder={FIELD_DOCS['transform.expr'].placeholder} onChange={(e) => patchWith('expr', e.target.value)} />
            </Field>
            <Field docKey="transform.output" dsl="with.output" placeholder={FIELD_DOCS['transform.output'].placeholder}>
              <input value={str('output')} placeholder={FIELD_DOCS['transform.output'].placeholder} onChange={(e) => patchWith('output', e.target.value)} />
            </Field>
          </>
        )}

        {t === 'template' && (
          <Field
            docKey="template.template"
            dsl="with.template"
            required
            missing={!str('template')}
            placeholder={FIELD_DOCS['template.template'].placeholder}
            upstream={upstream}
            tpl
          >
            <textarea
              value={str('template')}
              placeholder={FIELD_DOCS['template.template'].placeholder}
              onChange={(e) => patchWith('template', e.target.value)}
            />
          </Field>
        )}

        {t === 'script' && (
          <>
            <Field
              docKey="script.source"
              dsl="with.source"
              required
              missing={!str('source')}
              placeholder={FIELD_DOCS['script.source'].placeholder}
              upstream={upstream}
            >
              <textarea
                className="script-src"
                rows={8}
                value={str('source')}
                placeholder={FIELD_DOCS['script.source'].placeholder}
                onChange={(e) => patchWith('source', e.target.value)}
              />
            </Field>
            <Field
              docKey="script.timeout_ms"
              dsl="with.timeout_ms"
              hint={
                typeof w.timeout_ms === 'number' && (w.timeout_ms < 0 || w.timeout_ms > 30000) ? (
                  <div className="hint err">timeout_ms 必须在 0..30000（0=取缺省 2000）</div>
                ) : undefined
              }
            >
              <input
                type="number"
                min={0}
                max={30000}
                placeholder={FIELD_DOCS['script.timeout_ms'].placeholder}
                value={typeof w.timeout_ms === 'number' ? w.timeout_ms : ''}
                onChange={(e) => {
                  const v = e.target.value.trim();
                  patchWith('timeout_ms', v === '' ? undefined : Math.max(0, parseInt(v, 10) || 0));
                }}
              />
            </Field>
            {/* 沙箱三条说明：能读什么 / 不能做什么 / 输出限制 */}
            <div className="ff">
              <label>
                <span className="ff-label">沙箱说明</span>
              </label>
              <div className="ff-desc">
                <div>能读什么：payload / variables / params / priority / target / item / index / nodes（只读深冻结，改写抛 TypeError，改不到宿主数据）。</div>
                <div>不能做什么：纯计算沙箱——无 http/crypto/template 等宿主能力，eval/Function 已禁用；超时（含 timeout_ms）到点强制中断。</div>
                <div>输出限制：return 值须 JSON 可序列化（对象/数组/标量），序列化后 ≤ 64KB，超限节点失败。</div>
              </div>
            </div>
          </>
        )}

        {t === 'delay' && (
          <Field
            docKey="delay.duration"
            dsl="with.duration"
            required
            missing={!str('duration')}
            placeholder={FIELD_DOCS['delay.duration'].placeholder}
            hint={
              str('duration') && !/^\d+(\.\d+)?(ns|us|µs|ms|s|m|h)/.test(str('duration')) ? (
                <div className="hint err">duration 无法解析（示例：5m、30s、1h30m）</div>
              ) : undefined
            }
          >
            <input value={str('duration')} placeholder={FIELD_DOCS['delay.duration'].placeholder} onChange={(e) => patchWith('duration', e.target.value)} />
          </Field>
        )}

        {t === 'send' && (
          <>
            <Field docKey="send.channel" dsl="with.channel" required missing={!str('channel')}>
              <select value={str('channel')} onChange={(e) => patchWith('channel', e.target.value)}>
                <option value="">（未选择）</option>
                {channels.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.id} — {c.name}
                  </option>
                ))}
                {str('channel') && !channels.some((c) => c.id === str('channel')) && (
                  <option value={str('channel')}>{str('channel')}（当前配置值）</option>
                )}
              </select>
            </Field>
            <Field docKey="send.target" dsl="with.target" placeholder={FIELD_DOCS['send.target'].placeholder}>
              <input value={str('target')} placeholder={FIELD_DOCS['send.target'].placeholder} onChange={(e) => patchWith('target', e.target.value)} />
            </Field>
            <Field docKey="send.await" dsl="with.await">
              <div className="check">
                <input
                  id="wf-await"
                  type="checkbox"
                  checked={w.await === true}
                  onChange={(e) => patchWith('await', e.target.checked)}
                />
                <label htmlFor="wf-await">等待发送结果（勾选）</label>
              </div>
            </Field>
          </>
        )}

        {t === 'merge' && (
          <Field
            docKey="merge.k"
            dsl="with.k"
            hint={
              <div className="hint">
                0 或留空 = 等全部分支完成后继续（现状）；k &gt; 0 = 定数（quorum）：成功分支 ≥ k 即提前成功（输出{' '}
                <code className="ff-dsl">{'{succeeded,failed,k,total}'}</code>），全部终态仍不足 k 则失败；
                提前放行时未启动的同汇分支自动跳过。
              </div>
            }
          >
            <input
              type="number"
              min={0}
              placeholder={FIELD_DOCS['merge.k'].placeholder}
              value={typeof w.k === 'number' ? w.k : 0}
              onChange={(e) => patchWith('k', Math.max(0, parseInt(e.target.value || '0', 10) || 0))}
            />
          </Field>
        )}

        {(t === 'fanout' || t === 'error-handler') && (
          <div className="hint">
            {t === 'fanout' && 'fanout 并行：同时触发多条分支并行执行。无 with 字段，拉多条出线即可。'}
            {t === 'error-handler' &&
              'error-handler 错误处理：前面节点失败时（沿红色 error 线连进来）执行补救。例：主渠道失败 → 这里发备用渠道。无 with 字段。'}
          </div>
        )}

        {runInfo && (runInfo.statusLabel || runInfo.outputText || runInfo.error) && (
          <>
            <label>叠加结果（干跑 / 运行）</label>
            {runInfo.statusLabel && <div className="hint">{runInfo.statusLabel}</div>}
            {runInfo.error && <div className="hint err">{runInfo.error}</div>}
            {runInfo.outputText && <pre className="out">{runInfo.outputText}</pre>}
          </>
        )}
      </div>
    </div>
  );
}

// ---------------------------------------------------------------------------
// limits 护栏
// ---------------------------------------------------------------------------

function LimitsCard({ limits, onChange }: { limits: Limits; onChange: (l: Limits) => void }) {
  return (
    <div className="card">
      <h2>执行护栏 limits</h2>
      <div className="flow-form">
        <div className="ff">
          <label>
            <span className="ff-label">{FIELD_DOCS['limits.maxLoopIterations'].label}</span>
            <code className="ff-dsl">limits.maxLoopIterations</code>
          </label>
          <div className="ff-desc">{FIELD_DOCS['limits.maxLoopIterations'].desc}</div>
          <input
            type="number"
            min={0}
            placeholder="100"
            value={limits.maxLoopIterations ?? 0}
            onChange={(e) => onChange({ ...limits, maxLoopIterations: Math.max(0, parseInt(e.target.value || '0', 10) || 0) })}
          />
        </div>
        <div className="ff">
          <label>
            <span className="ff-label">{FIELD_DOCS['limits.maxParallel'].label}</span>
            <code className="ff-dsl">limits.maxParallel</code>
          </label>
          <div className="ff-desc">{FIELD_DOCS['limits.maxParallel'].desc}</div>
          <input
            type="number"
            min={0}
            placeholder="16"
            value={limits.maxParallel ?? 0}
            onChange={(e) => onChange({ ...limits, maxParallel: Math.max(0, parseInt(e.target.value || '0', 10) || 0) })}
          />
        </div>
        <div
          className="ff"
        >
          <label>
            <span className="ff-label">{FIELD_DOCS['limits.deadline'].label}</span>
            <code className="ff-dsl">limits.deadline</code>
          </label>
          <div className="ff-desc">{FIELD_DOCS['limits.deadline'].desc}</div>
          <input
            value={limits.deadline ?? ''}
            placeholder={FIELD_DOCS['limits.deadline'].placeholder}
            onChange={(e) => onChange({ ...limits, deadline: e.target.value })}
          />
          {limits.deadline && !/^\d+(\.\d+)?(ns|us|µs|ms|s|m|h)/.test(limits.deadline.trim()) && (
            <div className="hint err">deadline 无法解析（示例：10m）</div>
          )}
        </div>
      </div>
    </div>
  );
}
