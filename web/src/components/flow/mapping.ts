// DSL ↔ React Flow 图互转（docs/specs/pipeline-dsl.md）：
//   - spec.nodes/edges ↔ RF nodes/edges；NodeSpec.with 整体放 node.data.with；
//   - 画布上的 trigger 节点代表 spec.trigger（type=api），其连线为纯视觉派生边：
//     保存时剥离，导入/载入时按"无入边的根节点"自动补 trigger→根；
//   - 布局：导入时按拓扑深度分层 x=250*depth，同层 y 均布；保存不带坐标，
//     编辑期坐标放 data._pos；
//   - loop 的 with.body 由「从 loop 沿 body 边可达的子图」推导（对齐
//     internal/flow/validate.go 的 body 闭包：body 成员只能连向成员或回连 loop，
//     故从 body 边进入后沿任意出边闭包扩展）。
import type { CSSProperties } from 'react';
import type { XYPosition } from '@xyflow/react';
import type { NodeSpec, EdgeSpec, PipelineDoc, PipelineSpec } from '../../api/types';
import type { FlowNodeType, FlowEdgeType, FlowNodeData } from './types';
import { TRIGGER_ID } from './types';

export const API_VERSION = 'herald/v1alpha1';

export type Limits = { maxLoopIterations?: number; maxParallel?: number; deadline?: string };

/** 解析后的 DSL（兼容完整文档与裸 spec，后端 UnmarshalJSON 同款语义）。 */
export type ParsedWorkflow = {
  meta: { id?: string; name?: string; version?: number };
  trigger: { type: string; config?: Record<string, unknown> };
  params?: unknown[];
  nodes: NodeSpec[];
  edges: EdgeSpec[];
  limits?: Limits;
};

function isObj(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v);
}

/** 解析 route.workflow / 导入文本（完整文档 {apiVersion,kind,metadata,spec} 或裸 spec）。 */
export function parseWorkflow(raw: unknown): ParsedWorkflow {
  let obj: unknown = raw;
  if (typeof obj === 'string') obj = JSON.parse(obj);
  if (!isObj(obj)) throw new Error('工作流必须是 JSON 对象（完整文档或裸 spec）');
  // 完整文档：取 .spec；裸 spec：自身（与 core.PipelineSpec.UnmarshalJSON 对齐）。
  let spec: Record<string, unknown>;
  let meta: ParsedWorkflow['meta'] = {};
  if (isObj(obj.spec)) {
    spec = obj.spec as Record<string, unknown>;
    const m = isObj(obj.metadata) ? obj.metadata : {};
    meta = {
      id: typeof m.id === 'string' ? m.id : undefined,
      name: typeof m.name === 'string' ? m.name : undefined,
      version: typeof m.version === 'number' ? m.version : undefined,
    };
  } else if (Array.isArray(obj.nodes)) {
    spec = obj;
  } else {
    throw new Error('无法识别的工作流 JSON：缺少 spec 或 nodes');
  }
  const nodes: NodeSpec[] = Array.isArray(spec.nodes) ? (spec.nodes as NodeSpec[]) : [];
  const edges: EdgeSpec[] = Array.isArray(spec.edges) ? (spec.edges as EdgeSpec[]) : [];
  const trig = isObj(spec.trigger) ? (spec.trigger as { type?: string; config?: Record<string, unknown> }) : {};
  return {
    meta,
    trigger: { type: trig.type || 'api', config: trig.config },
    params: Array.isArray(spec.params) ? spec.params : undefined,
    nodes,
    edges,
    limits: isObj(spec.limits) ? (spec.limits as Limits) : undefined,
  };
}

/** 组装保存格式：完整 DSL 文档（route.workflow 承载）。 */
export function buildDoc(
  meta: { id?: string; name?: string },
  parsed: ParsedWorkflow,
  body: { nodes: NodeSpec[]; edges: EdgeSpec[] },
  limits: Limits,
): PipelineDoc {
  const spec: PipelineSpec = {
    trigger: { type: parsed.trigger.type || 'api', ...(parsed.trigger.config ? { config: parsed.trigger.config } : {}) },
    nodes: body.nodes,
    edges: body.edges,
  };
  if (parsed.params && parsed.params.length > 0) spec.params = parsed.params as PipelineSpec['params'];
  const clean: Limits = {};
  if (limits.maxLoopIterations && limits.maxLoopIterations > 0) clean.maxLoopIterations = limits.maxLoopIterations;
  if (limits.maxParallel && limits.maxParallel > 0) clean.maxParallel = limits.maxParallel;
  if (limits.deadline && limits.deadline.trim()) clean.deadline = limits.deadline.trim();
  if (Object.keys(clean).length > 0) spec.limits = clean;
  return {
    apiVersion: API_VERSION,
    kind: 'Pipeline',
    metadata: { id: meta.id, name: meta.name },
    spec,
  };
}

// ---------------------------------------------------------------------------
// DSL → 图
// ---------------------------------------------------------------------------

/** 边的视觉样式：按 when 着色（error 红、body 蓝虚线、done 绿）。 */
export function edgeStyle(when?: string): CSSProperties | undefined {
  switch (when) {
    case 'error':
      return { stroke: 'var(--bad)', strokeDasharray: '6 4' };
    case 'body':
      return { stroke: 'var(--acc)', strokeDasharray: '4 4' };
    case 'done':
      return { stroke: 'var(--ok)' };
    default:
      return undefined;
  }
}

function edgeId(from: string, to: string, when: string, i: number): string {
  return `e:${from}->${to}:${when}:${i}`;
}

/** loop.with.body → 成员归属（body 成员 id → 所属 loop id）。 */
function bodyOwnerMap(nodes: FlowNodeType[]): Map<string, string> {
  const owners = new Map<string, string>();
  for (const n of nodes) {
    if (n.data.nodeType !== 'loop') continue;
    const body = n.data.with?.body;
    if (Array.isArray(body)) {
      for (const b of body) {
        if (typeof b === 'string' && b) owners.set(b, n.id);
      }
    }
  }
  return owners;
}

/**
 * body 末节点回连所属 loop 的回边（validate.go：成员出边仅空|error，故回连线
 * 无标签）。布局分层与 trigger 根判定都忽略它，否则 loop 成环：失去 trigger
 * 派生边、拉偏分层布局。
 */
function isBodyReturnEdge(
  e: FlowEdgeType,
  owners: Map<string, string>,
  typeOf: Map<string, string>,
): boolean {
  return typeOf.get(e.target) === 'loop' && owners.get(e.source) === e.target;
}

/** 拓扑深度分层布局：x = 250*depth，同层 y 均布（环/回边安全）。 */
export function autoLayout(nodes: FlowNodeType[], edges: FlowEdgeType[]): FlowNodeType[] {
  const ids = nodes.filter((n) => n.id !== TRIGGER_ID).map((n) => n.id);
  const typeOf = new Map(nodes.map((n) => [n.id, n.data.nodeType]));
  const bodyOwners = bodyOwnerMap(nodes);
  const depth = new Map<string, number>();
  const indeg = new Map<string, number>();
  const succ = new Map<string, string[]>();
  for (const id of ids) {
    indeg.set(id, 0);
    succ.set(id, []);
  }
  for (const e of edges) {
    if (e.source === TRIGGER_ID || e.target === TRIGGER_ID) continue;
    if (!indeg.has(e.source) || !indeg.has(e.target) || e.source === e.target) continue;
    // body 末节点回连所属 loop 是回边，不参与分层（否则成环拉偏布局）。
    if (isBodyReturnEdge(e, bodyOwners, typeOf)) continue;
    succ.get(e.source)!.push(e.target);
    indeg.set(e.target, (indeg.get(e.target) ?? 0) + 1);
  }
  // Kahn 分层（depth = 最长路径深度）；剩余环上节点顺延到下一层。
  let queue = ids.filter((id) => (indeg.get(id) ?? 0) === 0);
  for (const id of queue) depth.set(id, 0);
  let guard = ids.length + 1;
  while (queue.length > 0 && guard-- > 0) {
    const next: string[] = [];
    for (const u of queue) {
      const du = depth.get(u) ?? 0;
      for (const v of succ.get(u) ?? []) {
        depth.set(v, Math.max(depth.get(v) ?? 0, du + 1));
        const d = (indeg.get(v) ?? 1) - 1;
        indeg.set(v, d);
        if (d === 0) next.push(v);
      }
    }
    queue = next;
  }
  let maxDepth = 0;
  for (const id of ids) {
    if (!depth.has(id)) {
      maxDepth += 1;
      depth.set(id, maxDepth);
    }
    maxDepth = Math.max(maxDepth, depth.get(id) ?? 0);
  }
  // 同层 y 均布
  const layers = new Map<number, string[]>();
  for (const id of ids) {
    const d = depth.get(id) ?? 0;
    if (!layers.has(d)) layers.set(d, []);
    layers.get(d)!.push(id);
  }
  const pos = new Map<string, XYPosition>();
  for (const [d, list] of layers) {
    list.forEach((id, i) => {
      pos.set(id, { x: 250 * d, y: 80 + i * 130 - ((list.length - 1) * 130) / 2 + 150 });
    });
  }
  return nodes.map((n) => {
    if (n.id === TRIGGER_ID) return n;
    const p = pos.get(n.id) ?? n.position;
    return { ...n, position: p, data: { ...n.data, _pos: { ...p } } };
  });
}

/** DSL spec → RF nodes/edges。positions 为空时做分层布局；触发器派生边按根节点补出。 */
export function specToGraph(
  parsed: ParsedWorkflow,
  opts?: { positions?: Map<string, XYPosition>; auto?: boolean },
): { nodes: FlowNodeType[]; edges: FlowEdgeType[] } {
  const nodes: FlowNodeType[] = [];
  const seen = new Set<string>();
  for (const n of parsed.nodes) {
    if (!n || !n.id || seen.has(n.id)) continue;
    seen.add(n.id);
    const withObj: Record<string, unknown> =
      isObj(n.with) ? { ...(n.with as Record<string, unknown>) } : {};
    if (n.type === 'loop' && !Array.isArray(withObj.body)) withObj.body = [];
    const p = opts?.positions?.get(n.id) ?? { x: 0, y: 0 };
    nodes.push({
      id: n.id,
      type: 'flow',
      position: { ...p },
      data: {
        nodeType: n.type,
        name: n.name,
        with: withObj,
        _pos: { ...p },
      },
    });
  }
  // trigger 固定节点（画布唯一，代表 spec.trigger）
  nodes.push({
    id: TRIGGER_ID,
    type: 'flow',
    position: opts?.positions?.get(TRIGGER_ID) ?? { x: -220, y: 150 },
    data: { nodeType: 'trigger', name: 'api 触发', with: {}, _pos: opts?.positions?.get(TRIGGER_ID) ?? { x: -220, y: 150 } },
    deletable: false,
  });

  const edges: FlowEdgeType[] = [];
  const edgeSeen = new Set<string>();
  parsed.edges.forEach((e, i) => {
    if (!e || !e.from || !e.to || e.from === e.to) return;
    if (!seen.has(e.from) || !seen.has(e.to)) return;
    const when = e.when || '';
    const key = `${e.from}|${e.to}|${when}`;
    if (edgeSeen.has(key)) return;
    edgeSeen.add(key);
    edges.push({
      id: edgeId(e.from, e.to, when, i),
      source: e.from,
      target: e.to,
      type: 'smoothstep',
      label: when || undefined,
      style: edgeStyle(when),
      data: { when: when || undefined },
    });
  });

  // 派生 trigger→根 边（无入边的节点；body 末节点回连 loop 的回边不算入边，
  // 否则循环体闭合写法会让 loop 失去 trigger 派生边）。
  const nodeTypeById = new Map(nodes.map((n) => [n.id, n.data.nodeType]));
  const bodyOwners = bodyOwnerMap(nodes);
  const hasIn = new Set<string>();
  for (const e of edges) {
    if (isBodyReturnEdge(e, bodyOwners, nodeTypeById)) continue;
    hasIn.add(e.target);
  }
  let t = 0;
  for (const id of seen) {
    if (hasIn.has(id)) continue;
    edges.push({
      id: `e:${TRIGGER_ID}->${id}::${t++}`,
      source: TRIGGER_ID,
      target: id,
      type: 'smoothstep',
      style: { stroke: 'var(--dim)', strokeDasharray: '3 3' },
      data: {},
    });
  }

  if (opts?.auto !== false && !opts?.positions) {
    return { nodes: autoLayout(nodes, edges), edges };
  }
  return { nodes, edges };
}

// ---------------------------------------------------------------------------
// 图 → DSL
// ---------------------------------------------------------------------------

/**
 * loop 的 with.body 推导：从 loop 沿 when="body" 边进入循环体，
 * 再按 validate.go 的 body 闭包（成员出边只能指向成员或回连 loop）沿任意出边扩展。
 */
export function computeLoopBody(loopId: string, nodes: FlowNodeType[], edges: FlowEdgeType[]): string[] {
  const known = new Set(nodes.filter((n) => n.id !== TRIGGER_ID).map((n) => n.id));
  const out = new Map<string, FlowEdgeType[]>();
  for (const e of edges) {
    if (!out.has(e.source)) out.set(e.source, []);
    out.get(e.source)!.push(e);
  }
  const members = new Set<string>();
  const queue: string[] = [];
  for (const e of out.get(loopId) ?? []) {
    if ((e.data?.when ?? '') === 'body' && known.has(e.target) && e.target !== loopId) {
      if (!members.has(e.target)) {
        members.add(e.target);
        queue.push(e.target);
      }
    }
  }
  while (queue.length > 0) {
    const u = queue.pop()!;
    for (const e of out.get(u) ?? []) {
      const v = e.target;
      if (v === loopId || v === TRIGGER_ID || !known.has(v) || members.has(v)) continue;
      members.add(v);
      queue.push(v);
    }
  }
  // 按发现顺序返回（入口 → 链序）：with.body 的顺序即 runner 的串行执行序，
  // 排序会打乱链式循环体的执行先后。
  return [...members];
}

/** RF 图 → spec.nodes/edges（剥离 trigger 与其派生边；loop 回填 with.body；不带坐标）。 */
export function graphToSpec(nodes: FlowNodeType[], edges: FlowEdgeType[]): { nodes: NodeSpec[]; edges: EdgeSpec[] } {
  const real = nodes.filter((n) => n.id !== TRIGGER_ID);
  const specNodes: NodeSpec[] = real.map((n) => {
    const data: FlowNodeData = n.data;
    const withObj: Record<string, unknown> = { ...(data.with ?? {}) };
    if (data.nodeType === 'loop') {
      withObj.body = computeLoopBody(n.id, nodes, edges);
    }
    const out: NodeSpec = { id: n.id, type: data.nodeType };
    if (data.name) out.name = data.name;
    if (Object.keys(withObj).length > 0) out.with = withObj;
    return out;
  });

  const known = new Set(real.map((n) => n.id));
  const seen = new Set<string>();
  const specEdges: EdgeSpec[] = [];
  for (const e of edges) {
    if (e.source === TRIGGER_ID || e.target === TRIGGER_ID) continue;
    if (!known.has(e.source) || !known.has(e.target)) continue;
    const when = e.data?.when ?? '';
    const key = `${e.source}|${e.target}|${when}`;
    if (seen.has(key)) continue;
    seen.add(key);
    const out: EdgeSpec = { from: e.source, to: e.target };
    if (when) out.when = when;
    specEdges.push(out);
  }
  return { nodes: specNodes, edges: specEdges };
}

// ---------------------------------------------------------------------------
// 节点摘要 / 干跑预览归一
// ---------------------------------------------------------------------------

function trunc(s: string, n = 24): string {
  return s.length > n ? s.slice(0, n) + '…' : s;
}

/** 节点卡片摘要：类型关键参数（send 的 channel、condition 的 expr 截断等）。 */
export function nodeSummary(data: FlowNodeData): string {
  const w = data.with ?? {};
  const str = (k: string) => (typeof w[k] === 'string' ? (w[k] as string) : '');
  switch (data.nodeType) {
    case 'trigger':
      return 'type=api（代表 spec.trigger）';
    case 'condition':
    case 'switch':
      return str('expr') ? trunc(`expr: ${str('expr')}`) : '缺少 expr';
    case 'loop': {
      const cnt: unknown = w.count;
      const cntStr = typeof cnt === 'number' ? String(cnt) : typeof cnt === 'string' ? cnt : '';
      if (cntStr !== '') return `count: ${trunc(cntStr, 14)}`;
      return str('over') ? `over: ${trunc(str('over'), 18)} · as: ${str('as') || 'item'}` : '缺少 over 或 count';
    }
    case 'break':
      return str('expr') ? `跳出条件: ${trunc(str('expr'), 18)}` : '无条件跳出';
    case 'transform':
      return str('expr') ? trunc(`expr: ${str('expr')}`) : '缺少 expr';
    case 'template':
      return str('template') ? trunc(`tpl: ${str('template')}`) : '缺少 template';
    case 'script': {
      // 显示脚本首行（去空行后截断）；空 source 提示缺失。
      const first = str('source').split('\n').find((l) => l.trim() !== '') ?? '';
      return first ? trunc(first) : '缺少 source';
    }
    case 'wait-until':
      return str('daily')
        ? `daily: ${str('daily')}`
        : str('at')
          ? `at: ${trunc(str('at'), 20)}`
          : str('expr')
            ? trunc(`expr: ${str('expr')}`)
            : '缺少 at/daily/expr';
    case 'delay':
      return str('duration') ? `duration: ${str('duration')}` : '缺少 duration';
    case 'send': {
      const ch = str('channel') ? `channel: ${str('channel')}` : '缺少 channel';
      return ch + (w.await ? ' · await' : '');
    }
    case 'fanout':
      return '并发分支（多出边）';
    case 'merge': {
      const kRaw: unknown = w.k;
      const kn = typeof kRaw === 'number' ? kRaw : typeof kRaw === 'string' && /^\d+$/.test(kRaw) ? parseInt(kRaw, 10) : 0;
      return kn > 0 ? `k=${kn}` : '汇合全部前驱';
    }
    case 'error-handler':
      return '错误处理分支入口';
    default:
      return data.nodeType;
  }
}

/** 干跑 NodePreview 归一（types.ts snake_case 与 Go 字段名两种形态都兼容）。 */
export type NormPreview = {
  id: string;
  type: string;
  status: string;
  output_preview?: string;
  error?: string;
  would_send?: string[];
  simulated?: string;
};

function pickStr(o: Record<string, unknown>, a: string, b: string): string {
  const v = o[a] ?? o[b];
  return typeof v === 'string' ? v : '';
}

export function normalizePreviews(raw: unknown): NormPreview[] {
  const list: unknown[] = Array.isArray(raw) ? raw : isObj(raw) && Array.isArray(raw.nodes) ? raw.nodes : [];
  return list.filter(isObj).map((item) => {
    const o = item as Record<string, unknown>;
    const ws = o.would_send ?? o.WouldSend;
    const out: NormPreview = {
      id: pickStr(o, 'id', 'ID'),
      type: pickStr(o, 'type', 'Type'),
      status: pickStr(o, 'status', 'Status'),
    };
    const op = pickStr(o, 'output_preview', 'OutputPreview');
    if (op) out.output_preview = op;
    const err = pickStr(o, 'error', 'Error');
    if (err) out.error = err;
    if (Array.isArray(ws)) out.would_send = ws.filter((x): x is string => typeof x === 'string');
    const sim = pickStr(o, 'simulated', 'Simulated');
    if (sim) out.simulated = sim;
    return out;
  });
}
