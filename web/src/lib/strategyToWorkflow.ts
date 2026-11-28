/**
 * strategyToWorkflow —— 投递策略 → 可视化工作流（Pipeline DSL）等价转换。
 *
 * 产品心智：预设策略 = 官方帮你编好的快捷工作流。本模块把策略表单的配置
 * 翻译成一张等价的节点图（PipelineDoc），存入 route.workflow 后由节点图接管
 * 投递，用户可在 /workflow/:id 可视化编辑器里继续加条件/循环/延迟/AI。
 *
 * 语义依据（只读参考，不修改）：
 *  - web/src/api/types.ts：Strategy / PipelineDoc / NodeSpec / EdgeSpec；
 *  - docs/specs/pipeline-dsl.md §3/§4/§6：send.with={channel,await}、
 *    condition.with={expr}（出边 true/false）、失败走 error 边；
 *  - internal/core/policy.go SelectChannels：fanout=全并联、failover=按
 *    order/绑定顺序逐个兜底、conditional=按序首真胜出、全假走 default_channels。
 *
 * 与 internal/flow/validate.go 的对齐（生成的图必须能通过后端 PUT 校验）：
 *  - **孤岛校验要求全图边连通**：所以「根级并联」（fanout 策略的 N 个 send）
 *    用一个 fanout 节点汇聚（fanout → N×send），否则 N≥2 个无边 send 会被
 *    拒绝「存在孤岛节点」；条件分支的并联组直接从 condition 拉多条
 *    true/false 边（组内 send 以 condition 为公共前驱，天然连通）。
 *  - error 边必须指向 error-handler（failover 链在 send 间插兜底节点）。
 *  - condition 出边仅 true|false|error；表达式按 cases[i].when 原样拷贝。
 *
 * 节点 id 用可读英文短名：send-ch-a / cond-1 / fallback-ch-a / fanout。
 */
import type { EdgeSpec, NodeSpec, PipelineDoc, Strategy } from '../api/types';

/** 暂不支持转换的策略类型（缺随机/定数语义）。 */
export const CONVERT_UNSUPPORTED_TYPES: ReadonlyArray<Strategy['type']> = [
  'weighted',
  'canary',
  'quorum',
];

/** 不支持类型的确切提示文案（按钮 hover / 点击共用）。 */
export const UNSUPPORTED_ERROR =
  '该策略暂无法转换为工作流（工作流节点暂无随机/定数语义），请继续使用策略表单';

/** 确认对话框里展示的转换语义注记。 */
export const CONVERT_NOTES: string[] = [
  '转换后投递语义由节点图接管：策略表单不再参与投递，节点图可在工作流编辑器里继续调整。',
  '去重窗口（dedup_window / dedup_key_expr）仍生效（引擎层处理，不出现在节点图里）。',
  'delay / quiet_hours 请在工作流里用 delay 节点表达，或继续留在策略表单（转换不自动生成 delay 节点）。',
  '条件表达式变量与工作流环境一致：payload / variables / params / priority / target / nodes（转换原样保留表达式）。',
];

/** 生成中的图（节点 + 边）；预设库 lib/presets.ts 复用同一套构件。 */
export interface Graph {
  nodes: NodeSpec[];
  edges: EdgeSpec[];
}

/** 渠道 id → 节点 id 短名（小写、非法字符归一为连字符）。 */
export function slug(ch: string): string {
  const s = ch
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '');
  return s || 'ch';
}

/** 同名去重：send-ch-a / send-ch-a-2 / send-ch-a-3… */
export function uniqueId(base: string, used: Set<string>): string {
  let id = base;
  for (let n = 2; used.has(id); n++) id = `${base}-${n}`;
  used.add(id);
  return id;
}

/** 单个 send 节点（渠道 + await 语义）。 */
export function sendNode(used: Set<string>, ch: string, awaitResult: boolean): NodeSpec {
  return {
    id: uniqueId(`send-${slug(ch)}`, used),
    type: 'send',
    name: `发送 ${ch}`,
    with: { channel: ch, await: awaitResult },
  };
}

/** 并联 send 组（组内互不等待/按需 await）；返回节点便于接边。 */
export function addSendGroup(g: Graph, used: Set<string>, channels: string[], awaitResult: boolean): NodeSpec[] {
  const out: NodeSpec[] = [];
  for (const ch of channels) {
    if (!ch) continue;
    const n = sendNode(used, ch, awaitResult);
    g.nodes.push(n);
    out.push(n);
  }
  return out;
}

/**
 * fanout（广播）：trigger → 并联 N 个 send（每渠道一个，await:false）。
 * N≥2 时经 fanout 节点汇聚（孤岛校验要求连通）；N=1 直接作为根节点。
 */
export function buildFanout(g: Graph, used: Set<string>, channels: string[]): void {
  const sends = addSendGroup(g, used, channels, false);
  if (sends.length <= 1) return;
  const hub: NodeSpec = { id: uniqueId('fanout', used), type: 'fanout', name: '并联' };
  g.nodes.unshift(hub);
  for (const s of sends) g.edges.push({ from: hub.id, to: s.id });
}

/**
 * failover（备选链）：send1(await:true) --error--> 兜底1 --> send2(await:true)…
 * 任一成功即结束（后续 send 因跳过传播不再执行）；链尾彻底失败 = run 失败。
 */
export function buildFailover(g: Graph, used: Set<string>, chain: string[]): void {
  let prevFallback: NodeSpec | null = null;
  chain.forEach((ch, i) => {
    const s = sendNode(used, ch, true);
    g.nodes.push(s);
    if (prevFallback) g.edges.push({ from: prevFallback.id, to: s.id });
    if (i < chain.length - 1) {
      const fb: NodeSpec = {
        id: uniqueId(`fallback-${slug(ch)}`, used),
        type: 'error-handler',
        name: '兜底',
      };
      g.nodes.push(fb);
      g.edges.push({ from: s.id, to: fb.id, when: 'error' });
      prevFallback = fb;
    }
  });
}

/**
 * conditional（条件分支）：cases 逐个排成 condition 链 ——
 * c_i.expr = cases[i].when；true 边 → 该 case 渠道的并联 send 组；
 * false 边 → 下一个 condition；最后一个 condition 的 false 边 →
 * default_channels 的 send 组（无兜底渠道则不接线，全假不投递）。
 */
function buildConditional(g: Graph, used: Set<string>, strategy: Strategy): void {
  const cases = Array.isArray(strategy.cases) ? strategy.cases : [];
  const def = (Array.isArray(strategy.default_channels) ? strategy.default_channels : []).filter((x) => x);
  if (cases.length === 0) {
    // 无条件分支：语义上恒走兜底组。
    addSendGroup(g, used, def, false);
    return;
  }
  let prev: NodeSpec | null = null;
  cases.forEach((c, i) => {
    const cond: NodeSpec = {
      id: uniqueId(`cond-${i + 1}`, used),
      type: 'condition',
      name: `条件 ${i + 1}`,
      with: { expr: String(c?.when ?? '') },
    };
    g.nodes.push(cond);
    if (prev) g.edges.push({ from: prev.id, to: cond.id, when: 'false' });
    for (const s of addSendGroup(g, used, Array.isArray(c?.channels) ? c.channels : [], false)) {
      g.edges.push({ from: cond.id, to: s.id, when: 'true' });
    }
    prev = cond;
    if (i === cases.length - 1) {
      for (const s of addSendGroup(g, used, def, false)) {
        g.edges.push({ from: cond.id, to: s.id, when: 'false' });
      }
    }
  });
}

/**
 * 策略 → 等价 Pipeline DSL 文档。纯函数：不改入参、不发请求。
 *
 * @param strategy 投递策略（与表单 normalizeStrategy 后同构）
 * @param channels 路由绑定渠道 id（顺序 = 绑定顺序）：fanout 全并联、
 *                 failover 未配置 order 时的缺省链顺序
 * @param routeName 路由名称（写入 metadata.name）
 * @returns PipelineDoc，或 { error }（无法转换时的确切原因）
 */
export function strategyToWorkflow(
  strategy: Strategy,
  channels: string[],
  routeName: string,
): PipelineDoc | { error: string } {
  const g: Graph = { nodes: [], edges: [] };
  const used = new Set<string>();
  const bound = channels.filter((c) => !!c);

  switch (strategy.type) {
    case 'fanout': {
      if (bound.length === 0) return { error: '未绑定任何渠道，无法转换为工作流' };
      buildFanout(g, used, bound);
      break;
    }
    case 'failover': {
      const order = (Array.isArray(strategy.order) ? strategy.order : []).filter((x) => x);
      const chain = order.length > 0 ? order : bound;
      if (chain.length === 0) return { error: '备选链没有任何渠道，无法转换为工作流' };
      buildFailover(g, used, chain);
      break;
    }
    case 'conditional': {
      const cases = Array.isArray(strategy.cases) ? strategy.cases : [];
      const def = Array.isArray(strategy.default_channels) ? strategy.default_channels : [];
      if (cases.length === 0 && def.filter((x) => x).length === 0) {
        return { error: '条件分支与兜底渠道均为空，无法转换为工作流' };
      }
      buildConditional(g, used, strategy);
      break;
    }
    case 'weighted':
    case 'canary':
    case 'quorum':
      return { error: UNSUPPORTED_ERROR };
  }

  return {
    apiVersion: 'herald/v1alpha1',
    kind: 'Pipeline',
    metadata: { name: routeName },
    spec: {
      trigger: { type: 'api' },
      nodes: g.nodes,
      edges: g.edges,
    },
  };
}

// ---------------------------------------------------------------------------
// 等价流程预览（确认对话框用）
// ---------------------------------------------------------------------------

export interface WorkflowPreview {
  /** 节点可读清单，如 "send(ch-a, 等待)" / "兜底" / "condition(...)"。 */
  nodes: string[];
  /** 连线可读清单，线性链合并成一行，如 "send(ch-a, 等待) --error--> 兜底 --> send(ch-b, 等待)"。 */
  edges: string[];
}

function nodeLabel(n: NodeSpec): string {
  const w = n.with ?? {};
  switch (n.type) {
    case 'send':
      return `send(${String(w.channel ?? '?')}${w.await ? ', 等待' : ', 不等待'})`;
    case 'condition':
      return `condition(${String(w.expr ?? '')})`;
    case 'error-handler':
      return '兜底';
    case 'fanout':
      return 'fanout(并联)';
    default:
      return `${n.type}(${n.id})`;
  }
}

/** 把生成的图翻译成可读清单：节点清单 + 连线清单（链式合并）。 */
export function describeWorkflow(doc: PipelineDoc): WorkflowPreview {
  const byId = new Map(doc.spec.nodes.map((n) => [n.id, n]));
  const label = (id: string) => {
    const n = byId.get(id);
    return n ? nodeLabel(n) : id;
  };
  const nodes = doc.spec.nodes.map((n) => nodeLabel(n));

  // 线性合并：中间节点恰好 1 入 1 出时把多条边拼成一行（与示例
  // "send(ch-a, 等待) --error--> 兜底 --> send(ch-b)" 同形）。
  const outEdges = new Map<string, EdgeSpec[]>();
  const inCount = new Map<string, number>();
  for (const e of doc.spec.edges) {
    if (!outEdges.has(e.from)) outEdges.set(e.from, []);
    outEdges.get(e.from)!.push(e);
    inCount.set(e.to, (inCount.get(e.to) ?? 0) + 1);
  }
  const arrow = (when?: string) => (when ? ` --${when}--> ` : ' --> ');
  const usedEdge = new Set<EdgeSpec>();
  const lines: string[] = [];
  for (const e of doc.spec.edges) {
    if (usedEdge.has(e)) continue;
    usedEdge.add(e);
    let line = label(e.from) + arrow(e.when) + label(e.to);
    let cur = e.to;
    for (;;) {
      const nexts = outEdges.get(cur) ?? [];
      if ((inCount.get(cur) ?? 0) !== 1 || nexts.length !== 1 || usedEdge.has(nexts[0])) break;
      const nx = nexts[0];
      usedEdge.add(nx);
      line += arrow(nx.when) + label(nx.to);
      cur = nx.to;
    }
    lines.push(line);
  }
  return { nodes, edges: lines };
}
