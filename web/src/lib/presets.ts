/**
 * 策略 → 工作流预设库（lib/presets.ts）。
 *
 * 把路由默认的几种投递策略与常用升级形态编译成 Pipeline DSL 预设文档：
 * 预设只是起点 —— 填充画布后可任意修改，保存后与普通工作流无差别。
 *
 * 节点/边严格遵守 docs/specs/pipeline-dsl.md；生成的图逐条对照过
 * internal/flow/validate.go 的结构校验（节点类型白名单、边标签、error 边
 * 目标必须是 error-handler、loop body 闭合、孤岛检测、环检测）。
 *
 * 渠道槽位：build 从 ctx.channels（路由绑定顺序）取渠道 id；槽位不足时以
 * 占位名 ch-N 生成（结构合法，需在 send 节点里替换为实际渠道）。
 *
 * 复用 lib/strategyToWorkflow.ts 的生成构件（buildFanout / buildFailover /
 * sendNode / slug / uniqueId），保证预设与策略转换产出同构的图。
 */
import type { EdgeSpec, NodeSpec, PipelineDoc } from '../api/types';
import type { Graph } from './strategyToWorkflow';
import { buildFailover, buildFanout, uniqueId } from './strategyToWorkflow';

/**
 * 工作流预设。核心字段：key/name/summary/tags/build；
 * flow/note 为展示用扩展（小流程图文字 / 语义差异标注），不影响生成。
 */
export interface WorkflowPreset {
  key: string;
  name: string;
  /** 一句话说明。 */
  summary: string;
  tags: string[];
  /** 生成等价 Pipeline DSL 文档（纯函数）。 */
  build: (ctx: { channels: string[] }) => PipelineDoc;
  /** 卡片上的小流程图文字（纯文本示意）。 */
  flow?: string;
  /** 语义差异 / 注意事项（诚实标注）。 */
  note?: string;
}

// ---------------------------------------------------------------------------
// 构件
// ---------------------------------------------------------------------------

/** 渠道槽位：取绑定列表第 i 位；缺位用占位名 ch-N，保持图结构完整。 */
function slot(channels: string[], i: number): string {
  const ch = channels[i];
  return ch && ch.trim() ? ch : `ch-${i + 1}`;
}

/** 槽位区间 [from, from+count)。 */
function slots(channels: string[], from: number, count: number): string[] {
  const out: string[] = [];
  for (let i = 0; i < count; i++) out.push(slot(channels, from + i));
  return out;
}

/** 绑定渠道（过滤空值）；无绑定时给一个占位槽，保证预设可落画布。 */
function boundChannels(channels: string[]): string[] {
  const list = (channels ?? []).filter((c) => !!c && !!c.trim());
  return list.length > 0 ? list : ['ch-1'];
}

function mkSend(id: string, name: string, channel: string, awaitResult: boolean, extra?: Record<string, unknown>): NodeSpec {
  return {
    id,
    type: 'send',
    name,
    with: { channel, await: awaitResult, ...(extra ?? {}) },
  };
}

/** 组装完整 DSL 文档（与 strategyToWorkflow 同形）。 */
function wrapDoc(presetName: string, g: Graph): PipelineDoc {
  return {
    apiVersion: 'herald/v1alpha1',
    kind: 'Pipeline',
    metadata: { name: presetName },
    spec: {
      trigger: { type: 'api' },
      nodes: g.nodes,
      edges: g.edges,
    },
  };
}

// ---------------------------------------------------------------------------
// 8 个预设
// ---------------------------------------------------------------------------

/** 广播（fanout）：trigger → 并联 send（每渠道一个，await:false）。 */
function buildBroadcast(ctx: { channels: string[] }): PipelineDoc {
  const g: Graph = { nodes: [], edges: [] };
  const used = new Set<string>();
  buildFanout(g, used, boundChannels(ctx.channels));
  return wrapDoc('广播', g);
}

/** 备选链（failover）：send1(await) --error--> 兜底 --> send2(await) --error--> 兜底 --> send3。 */
function buildFailoverChain(ctx: { channels: string[] }): PipelineDoc {
  const g: Graph = { nodes: [], edges: [] };
  const used = new Set<string>();
  buildFailover(g, used, slots(ctx.channels, 0, 3));
  return wrapDoc('备选链', g);
}

/**
 * 条件分级（conditional）：condition(priority == 'urgent')
 * true → 高优渠道 ×2 并联；false → 常规渠道（其余绑定渠道）。
 */
function buildConditionalTiers(ctx: { channels: string[] }): PipelineDoc {
  const g: Graph = { nodes: [], edges: [] };
  const used = new Set<string>();
  const cond: NodeSpec = {
    id: uniqueId('cond-urgent', used),
    type: 'condition',
    name: '紧急优先级',
    with: { expr: "priority == 'urgent'" },
  };
  g.nodes.push(cond);
  // 高优组（并联，取绑定前 2）：condition 为公共前驱，直接拉多条 true 边。
  const hi = [
    mkSend(uniqueId('send-hi-1', used), '高优发送 1', slot(ctx.channels, 0), false),
    mkSend(uniqueId('send-hi-2', used), '高优发送 2', slot(ctx.channels, 1), false),
  ];
  for (const n of hi) {
    g.nodes.push(n);
    g.edges.push({ from: cond.id, to: n.id, when: 'true' });
  }
  // 常规组：其余绑定渠道（无绑定则一个占位槽）。
  const rest = ctx.channels.filter((c) => !!c && !!c.trim()).slice(2);
  const std = (rest.length > 0 ? rest : [slot(ctx.channels, 2)]).map((ch, i) =>
    mkSend(uniqueId(`send-std-${i + 1}`, used), `常规发送 ${i + 1}`, ch, false),
  );
  for (const n of std) {
    g.nodes.push(n);
    g.edges.push({ from: cond.id, to: n.id, when: 'false' });
  }
  return wrapDoc('条件分级', g);
}

/**
 * 夜间静默升级链：主发(await) --error--> 兜底 --> delay 5m --> 备用发(await)
 * --error--> 兜底 --> 兜底告警。表达式环境无 hour 变量，夜间判断建议配合
 * 策略的免打扰（quiet_hours），此处用延迟升级链表达静默重试。
 */
function buildNightEscalation(ctx: { channels: string[] }): PipelineDoc {
  const g: Graph = { nodes: [], edges: [] };
  const used = new Set<string>();
  const primary = mkSend(uniqueId('send-primary', used), '主渠道发送', slot(ctx.channels, 0), true);
  const fallback1: NodeSpec = { id: uniqueId('fallback-primary', used), type: 'error-handler', name: '兜底' };
  const delay: NodeSpec = {
    id: uniqueId('delay-retry', used),
    type: 'delay',
    name: '静默等待',
    with: { duration: '5m' },
  };
  const backup = mkSend(uniqueId('send-backup', used), '备用发送', slot(ctx.channels, 1), true);
  const fallback2: NodeSpec = { id: uniqueId('fallback-backup', used), type: 'error-handler', name: '兜底' };
  const alert = mkSend(uniqueId('send-alert', used), '兜底告警', slot(ctx.channels, 2), false);
  g.nodes.push(primary, fallback1, delay, backup, fallback2, alert);
  const edges: EdgeSpec[] = [
    { from: primary.id, to: fallback1.id, when: 'error' },
    { from: fallback1.id, to: delay.id },
    { from: delay.id, to: backup.id },
    { from: backup.id, to: fallback2.id, when: 'error' },
    { from: fallback2.id, to: alert.id },
  ];
  g.edges.push(...edges);
  return wrapDoc('夜间静默升级链', g);
}

/**
 * 重试直到成功（break 语义示范）：循环最多 N 轮，发送成功即 break 收工；
 * 失败走兜底（延迟）进入下一轮。= "重试最多 N 次，成功即停"。
 */
function buildRetryUntilSuccess(ctx: { channels: string[] }): PipelineDoc {
  const g: Graph = { nodes: [], edges: [] };
  const used = new Set<string>();
  const send = mkSend(uniqueId('send', used), '尝试发送', slot(ctx.channels, 0), true);
  const br: NodeSpec = {
    id: uniqueId('break-success', used),
    type: 'break',
    name: '成功即停',
    with: { expr: `nodes.${send.id}.output != nil` },
  };
  const eh: NodeSpec = { id: uniqueId('fallback', used), type: 'error-handler', name: '失败兜底' };
  const delay: NodeSpec = { id: uniqueId('retry-delay', used), type: 'delay', name: '等一会再试', with: { duration: '10s' } };
  const loop: NodeSpec = {
    id: uniqueId('retry-loop', used),
    type: 'loop',
    name: '重试循环',
    with: { count: 5, body: [send.id, br.id], maxIterations: 0 },
  };
  g.nodes.push(loop, send, br, eh, delay);
  g.edges.push(
    { from: loop.id, to: send.id, when: 'body' },
    { from: send.id, to: br.id, when: 'body' },
    { from: br.id, to: loop.id, when: 'body' },
    { from: send.id, to: eh.id, when: 'error' },
    { from: eh.id, to: delay.id },
    { from: delay.id, to: loop.id },
  );
  return wrapDoc('重试直到成功', g);
}

/**
 * 失败兜底链（error-handler 最小示范）：
 * 主发送（await）失败 → 兜底接线点 → 并行做两件事：换兜底渠道再发 + 给管理员发失败告警。
 * error-handler 本身不做事，只把失败上下文（error/failed_node）交给下游节点；
 * 兜底跑完 run 照常算成功 —— 失败被"消化"成一条可编排的分支。
 */
function buildFallbackDemo(ctx: { channels: string[] }): PipelineDoc {
  const g: Graph = { nodes: [], edges: [] };
  const used = new Set<string>();
  const main = mkSend(uniqueId('send-main', used), '主渠道发送', slot(ctx.channels, 0), true);
  const catchPoint: NodeSpec = { id: uniqueId('fallback', used), type: 'error-handler', name: '失败兜底' };
  const backup = mkSend(uniqueId('send-backup', used), '兜底渠道', slot(ctx.channels, 1), false);
  const alert = mkSend(uniqueId('send-alert', used), '失败告警', slot(ctx.channels, 2), false);
  g.nodes.push(main, catchPoint, backup, alert);
  g.edges.push(
    { from: main.id, to: catchPoint.id, when: 'error' },
    { from: catchPoint.id, to: backup.id },
    { from: catchPoint.id, to: alert.id },
  );
  return wrapDoc('失败兜底链', g);
}

/**
 * 定数成功（quorum 近似）：并联 3 个 send(await) + merge。
 * 工作流以全部完成为准；k-of-n 语义请用策略表单。
 */
function buildQuorumApprox(ctx: { channels: string[] }): PipelineDoc {
  const g: Graph = { nodes: [], edges: [] };
  const used = new Set<string>();
  const sends = slots(ctx.channels, 0, 3).map((ch, i) =>
    mkSend(uniqueId(`send-${i + 1}`, used), `发送 ${i + 1}`, ch, true),
  );
  const merge: NodeSpec = { id: uniqueId('merge', used), type: 'merge', name: '汇合' };
  g.nodes.push(...sends, merge);
  for (const s of sends) g.edges.push({ from: s.id, to: merge.id });
  return wrapDoc('定数成功', g);
}

/**
 * 摘要广播：template（生成摘要文本）→ 并联 send（正文引用摘要输出）。
 */
function buildSummaryFanout(ctx: { channels: string[] }): PipelineDoc {
  const g: Graph = { nodes: [], edges: [] };
  const used = new Set<string>();
  const summary: NodeSpec = {
    id: uniqueId('summary', used),
    type: 'template',
    name: '生成摘要',
    with: {
      template: '摘要：{{ .payload.title }}\n级别：{{ .priority }}\n{{ .payload.detail }}',
    },
  };
  g.nodes.push(summary);
  // 并联广播（await:false）：N≥2 经 fanout 汇聚，send 正文引用摘要文本。
  buildFanout(g, used, boundChannels(ctx.channels));
  for (const n of g.nodes) {
    if (n.type === 'send') {
      n.with = { ...(n.with ?? {}), template: '{{ .nodes.summary.text }}' };
    }
  }
  const entry = g.nodes.find((n) => n.type === 'fanout') ?? g.nodes.find((n) => n.type === 'send');
  if (entry) g.edges.push({ from: summary.id, to: entry.id });
  return wrapDoc('摘要广播', g);
}

/**
 * 循环逐人：loop(payload.recipients) --body--> send(target={{ .item.id }})，
 * 循环体末节点以无标签线回连 loop（validate.go：body 标签仅允许 loop→成员，
 * 成员出边仅空|error）。
 */
function buildLoopPerRecipient(ctx: { channels: string[] }): PipelineDoc {
  const g: Graph = { nodes: [], edges: [] };
  const used = new Set<string>();
  const send = mkSend(uniqueId('send-recipient', used), '逐人发送', slot(ctx.channels, 0), false, {
    target: '{{ .item.id }}',
  });
  g.nodes.push(send);
  const loop: NodeSpec = {
    id: uniqueId('loop-1', used),
    type: 'loop',
    name: '逐人循环',
    with: { over: 'payload.recipients', as: 'item', maxIterations: 0, body: [send.id] },
  };
  g.nodes.unshift(loop);
  g.edges.push({ from: loop.id, to: send.id, when: 'body' });
  g.edges.push({ from: send.id, to: loop.id }); // body 末节点回连所属 loop（无标签）
  return wrapDoc('循环逐人', g);
}

/** 空白（自建）：仅 trigger，从零搭建。 */
function buildBlank(): PipelineDoc {
  return wrapDoc('空白', { nodes: [], edges: [] });
}

// ---------------------------------------------------------------------------
// 预设清单
// ---------------------------------------------------------------------------

export const WORKFLOW_PRESETS: WorkflowPreset[] = [
  {
    key: 'fanout',
    name: '广播',
    summary: '同一消息并联投递到全部绑定渠道。',
    tags: ['广播', '并联'],
    flow: 'trigger → fanout → send ×N（并联，await:false）',
    build: buildBroadcast,
  },
  {
    key: 'failover',
    name: '备选链',
    summary: '主渠道失败后按顺序切换备选渠道，全链失败即运行失败。',
    tags: ['可靠', '备选'],
    flow: 'send1(await) --error--> 兜底 --> send2(await) --error--> 兜底 --> send3',
    build: buildFailoverChain,
  },
  {
    key: 'conditional',
    name: '条件分级',
    summary: '按消息优先级分级投递：紧急走高优渠道并联，其余走常规渠道。',
    tags: ['分级', '条件'],
    flow: "condition(priority=='urgent') --true--> 高优 ×2（并联） --false--> 常规",
    build: buildConditionalTiers,
  },
  {
    key: 'night-escalation',
    name: '夜间静默升级链',
    summary: '主渠道失败后静默等待 5 分钟重发备用渠道，仍失败则告警。',
    tags: ['升级', '夜间', '静默'],
    flow: 'send 主(await) --error--> 兜底 --> delay 5m --> send 备(await) --error--> 兜底 --> send 告警',
    note: '夜间逻辑建议配合策略的免打扰（quiet_hours）；表达式环境无 hour 变量，此处用延迟升级链表达静默重试。',
    build: buildNightEscalation,
  },
  {
    key: 'fallback-catch',
    name: '失败兜底链',
    summary: '发送失败时的 catch：换兜底渠道再发 + 给管理员发失败告警，run 照常成功。',
    tags: ['兜底', 'error-handler', '入门'],
    flow: 'send 主(await) --error--> 兜底 --> send 兜底渠道 + send 失败告警',
    note: 'error-handler 是"接线点"：把失败上下文（error/failed_node）交给下游节点去补救；不加它则失败直接终止整个 run。',
    build: buildFallbackDemo,
  },
  {
    key: 'retry-until-success',
    name: '重试直到成功',
    summary: '循环最多 5 轮：发送成功即 break 收工；失败延迟 10s 进下一轮（每轮自带 5 次引擎重试）。',
    tags: ['重试', 'break', '可靠'],
    flow: 'loop(5) { send(await) --成功--> break 收工 | --error--> 兜底 --> delay 10s --> 下一轮 }',
    note: 'break 的条件引用上一步输出（nodes.<send>.output != nil）= 成功即停；轮数含引擎每轮自带的 5 次投递重试。',
    build: buildRetryUntilSuccess,
  },
  {
    key: 'quorum',
    name: '定数成功',
    summary: '三个渠道并联投递，全部完成后汇合。',
    tags: ['可靠', '汇合'],
    flow: 'send ×3(await) --> merge（全部完成）',
    note: '工作流以全部完成为准，k-of-n 语义请用策略表单。',
    build: buildQuorumApprox,
  },
  {
    key: 'summary-fanout',
    name: '摘要广播',
    summary: '先渲染摘要文本，再并联广播到各渠道。',
    tags: ['广播', '摘要'],
    flow: 'template（摘要） --> fanout --> send ×N（正文引用摘要）',
    build: buildSummaryFanout,
  },
  {
    key: 'loop-recipient',
    name: '循环逐人',
    summary: '按 payload.recipients 逐人投递，循环体用 item 引用当前项。',
    tags: ['循环', '逐人'],
    flow: 'loop(payload.recipients) --body--> send(target={{ .item.id }}) --> loop',
    note: 'send.target 以 {{ .item.id }} 取当前收件人；引擎当前将 target 原样投递（模板渲染待引擎支持），固定接收方可直接填 ID。',
    build: buildLoopPerRecipient,
  },
  {
    key: 'blank',
    name: '空白',
    summary: '仅含 api 触发器，从零搭建自己的工作流。',
    tags: ['自建', '空白'],
    flow: 'trigger（仅触发器）',
    note: '保存前需至少添加一个节点（后端校验：nodes 不能为空）。',
    build: () => buildBlank(),
  },
];
