// 工作流编辑器 —— 画布类型与规则表（DSL 权威：docs/specs/pipeline-dsl.md；
// 边标签合法性对齐 internal/flow/validate.go 的 validateEdgeLabel）。
import type { Node, Edge } from '@xyflow/react';

/** 画布上代表 spec.trigger 的固定节点 id（不进 spec.nodes，保存时剥离其边）。 */
export const TRIGGER_ID = '__trigger__';

/** 自定义节点 data（NodeSpec 的 with 整体放在 data.with，另带编辑期坐标与运行叠加）。 */
export type FlowNodeData = {
  nodeType: string; // trigger | condition | switch | loop | break | wait-until | transform | template | script | delay | send | fanout | merge | error-handler
  name?: string;
  with?: Record<string, unknown>;
  /** 编辑期坐标（保存不带坐标，DSL 无坐标；导入时重新分层布局）。 */
  _pos?: { x: number; y: number };
  /** 运行/干跑叠加：st-* 类（st-succeeded/st-failed/st-skipped/st-waiting/st-running）。 */
  statusCls?: string;
  statusLabel?: string;
  wouldSend?: string[];
  badge?: string;
};

export type FlowNodeType = Node<FlowNodeData, 'flow'>;
export type FlowEdgeType = Edge<{ when?: string }>;

/** 调色板条目（点击即在画布居中添加）。 */
/** 调色板分组（画布右侧「节点」面板按此分节展示）。 */
export const PALETTE_GROUPS: { title: string; items: { type: string }[] }[] = [
  { title: '起点', items: [{ type: 'trigger' }] },
  { title: '分支判断', items: [{ type: 'condition' }, { type: 'switch' }] },
  { title: '循环', items: [{ type: 'loop' }, { type: 'break' }, { type: 'wait-until' }] },
  { title: '内容处理', items: [{ type: 'transform' }, { type: 'template' }, { type: 'script' }, { type: 'delay' }] },
  { title: '发送与汇合', items: [{ type: 'send' }, { type: 'fanout' }, { type: 'merge' }] },
  { title: '收尾', items: [{ type: 'error-handler' }] },
];

/** 平铺清单（旧接口兼容；由分组派生）。 */
export const PALETTE: { type: string; label: string }[] = PALETTE_GROUPS.flatMap((g) =>
  g.items.map((i) => ({ type: i.type, label: i.type })),
);

/** 各类型新建节点的默认 with（字段名严格按 pipeline-dsl.md §3）。 */
export function defaultWith(nodeType: string): Record<string, unknown> {
  switch (nodeType) {
    case 'condition':
    case 'switch':
      return { expr: '' };
    case 'loop':
      return { over: '', as: 'item', maxIterations: 0, body: [] as string[] };
    case 'wait-until':
      return { at: '', daily: '', expr: '', timezone: '' };
    case 'transform':
      return { expr: '', output: '' };
    case 'template':
      return { template: '' };
    case 'script':
      return { source: '', timeout_ms: 2000 };
    case 'delay':
      return { duration: '5m' };
    case 'send':
      return { channel: '', target: '', await: false };
    case 'merge':
      return { k: 0 };
    case 'break':
      return { expr: '' };
    default:
      return {}; // trigger / fanout / error-handler：无 with 字段
  }
}

/** 边标签规则（源节点类型 → 可选标签；对齐 validate.go validateEdgeLabel）。 */
export type EdgeLabelRule = {
  /** 预置标签按钮。 */
  presets: string[];
  /** 允许自由输入 case 值（switch）。 */
  free?: boolean;
  /** 允许无标签。 */
  allowEmpty: boolean;
  /** 必须有标签（condition/switch/loop 出边不允许空标签）。 */
  required: boolean;
};

export const EDGE_LABEL_RULES: Record<string, EdgeLabelRule> = {
  condition: { presets: ['true', 'false', 'error'], allowEmpty: false, required: true },
  switch: { presets: ['default', 'error'], free: true, allowEmpty: false, required: true },
  loop: { presets: ['body', 'done', 'error'], allowEmpty: false, required: true },
  // 其余节点（transform/template/delay/send/fanout/merge/error-handler…）：空|error
  default: { presets: ['error'], allowEmpty: true, required: false },
};

export function edgeLabelRule(srcType: string): EdgeLabelRule {
  return EDGE_LABEL_RULES[srcType] ?? EDGE_LABEL_RULES.default;
}

// 边标签的一句话说明见 content.ts 的 edgeOptionDoc（唯一文案来源）。

/** node_run / 干跑 preview 状态 → styles.css 的 st-* 类。 */
export function statusClass(status?: string): string {
  switch ((status || '').toLowerCase()) {
    case 'succeeded':
      return 'st-succeeded';
    case 'failed':
      return 'st-failed';
    case 'skipped':
      return 'st-skipped';
    case 'waiting':
      return 'st-waiting';
    case 'running':
      return 'st-running';
    default:
      return ''; // pending / 未知
  }
}
