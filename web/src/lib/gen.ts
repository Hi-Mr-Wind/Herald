/**
 * AI 生成工作流（自然语言 → Pipeline DSL）—— 前端契约与画布填充构件。
 *
 * 后端两段式（POST /v1/admin/workflows/generate）：
 *  1. 本地规则引擎（source=rules）：零依赖秒出，预设模板 + 参数填充；
 *  2. 可选 LLM 后端（source=llm）：设置键 llm_base_url/llm_model 配置后启用，
 *     未配置时 use_llm 请求自动降级规则引擎（notes 里说明）。
 *
 * 两条通路的 DSL 都必过后端 flow.Validate + dry_run 语义检查；返回的 workflow
 * 是完整 PipelineDoc（apiVersion/kind/metadata/spec），可直接走
 * components/flow/mapping 的 parseWorkflow 填充画布。
 */
import { api, ApiError, getToken } from '../api/client';
import type { PipelineDoc, SettingEntry } from '../api/types';
import type { FlowNodeType, FlowEdgeType } from '../components/flow/types';
import { TRIGGER_ID } from '../components/flow/types';
import { parseWorkflow, specToGraph } from '../components/flow/mapping';

// ---------------------------------------------------------------------------
// API 契约（internal/api/workflow.go handleGenerateWorkflow）
// ---------------------------------------------------------------------------

export interface GenerateRequest {
  /** 自然语言描述（必填；空 → 400）。 */
  description: string;
  /** 可选：绑定路由后按其 channel_ids 填充渠道槽位（不足用 ch-N 占位）。 */
  route_id?: string;
  /** true 且 LLM 已配置时走 LLM 后端；未配置则 200 降级 source=rules。 */
  use_llm?: boolean;
}

export interface GenerateResult {
  source: 'rules' | 'llm';
  workflow: PipelineDoc;
  /** 生成依据 / 渠道槽位说明 / 提示（画布上方提示条展示）。 */
  notes: string[];
}

/** 生成一个工作流 DSL（失败抛 ApiError：400 描述为空 / 502 LLM 失败）。 */
export async function generateWorkflow(req: GenerateRequest): Promise<GenerateResult> {
  return api.post<GenerateResult>('/v1/admin/workflows/generate', req);
}

// ---------------------------------------------------------------------------
// 生成过程流（SSE over POST）：让用户看到 AI 正在生成的过程
// ---------------------------------------------------------------------------

/**
 * 生成过程事件（后端 internal/gen.ProgressEvent）：
 *  - step：阶段推进（解析/命中意图/构建/请求模型/提取 DSL/完成…）；
 *  - thinking：模型思考（reasoning_content）或对下一步的说明；
 *  - tool：智能体工具调用与结果摘要；
 *  - validate：结构校验 + 干跑语义检查结论；
 *  - error：失败原因（随后会收到 event:error 终止流）。
 */
export interface GenerateProgressEvent {
  type: 'step' | 'thinking' | 'tool' | 'validate' | 'error';
  stage?: string;
  message: string;
  detail?: string;
}

/** 解析一帧 SSE（event + 单/多行 data）。 */
function parseSSEFrame(frame: string): { event: string; data: string } | null {
  let event = 'message';
  const data: string[] = [];
  for (const line of frame.split('\n')) {
    if (line.startsWith('event:')) event = line.slice(6).trim();
    else if (line.startsWith('data:')) data.push(line.slice(5).replace(/^ /, ''));
  }
  if (data.length === 0) return null;
  return { event, data: data.join('\n') };
}

/**
 * 流式生成：POST /v1/admin/workflows/generate/stream（SSE，fetch 读流；
 * EventSource 只支持 GET 且带不了请求体/Bearer 头）。
 * onEvent 收到每条过程事件；返回与同步端点相同的 GenerateResult。
 * 失败抛 ApiError（event:error 的 status 或 HTTP 状态）；可用 signal 取消。
 */
export async function generateWorkflowStream(
  req: GenerateRequest,
  onEvent: (ev: GenerateProgressEvent) => void,
  signal?: AbortSignal,
): Promise<GenerateResult> {
  const token = getToken();
  const headers: Record<string, string> = { 'Content-Type': 'application/json' };
  if (token) headers.Authorization = 'Bearer ' + token;
  const resp = await fetch('/v1/admin/workflows/generate/stream', {
    method: 'POST',
    headers,
    body: JSON.stringify(req),
    signal,
  });
  if (!resp.ok) {
    const text = await resp.text();
    let msg = text;
    try {
      msg = (JSON.parse(text) as { error?: string }).error || text;
    } catch {
      /* 保留原文 */
    }
    throw new ApiError(resp.status, msg || `HTTP ${resp.status}`);
  }
  if (!resp.body) throw new ApiError(0, '当前浏览器不支持流式响应');

  const reader = resp.body.getReader();
  const decoder = new TextDecoder();
  let buf = '';
  let result: GenerateResult | null = null;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    buf += decoder.decode(value, { stream: true });
    let idx = buf.indexOf('\n\n');
    while (idx >= 0) {
      const frame = parseSSEFrame(buf.slice(0, idx));
      buf = buf.slice(idx + 2);
      idx = buf.indexOf('\n\n');
      if (!frame) continue;
      if (frame.event === 'progress') {
        try {
          onEvent(JSON.parse(frame.data) as GenerateProgressEvent);
        } catch {
          /* 单条事件解析失败不应中断生成 */
        }
      } else if (frame.event === 'result') {
        result = JSON.parse(frame.data) as GenerateResult;
      } else if (frame.event === 'error') {
        let msg = '生成失败';
        let status = 502;
        try {
          const e = JSON.parse(frame.data) as { error?: string; status?: number };
          msg = e.error || msg;
          status = e.status ?? status;
        } catch {
          /* 保留缺省文案 */
        }
        throw new ApiError(status, msg);
      }
    }
  }
  if (!result) throw new ApiError(0, '生成流意外结束（未收到结果）');
  return result;
}

// ---------------------------------------------------------------------------
// LLM 配置状态（未配置时「使用 LLM」开关禁用并提示）
// ---------------------------------------------------------------------------

export interface LLMStatus {
  configured: boolean;
  /** 已配置的模型名（展示用）。 */
  model: string;
}

/**
 * 读全局设置判断 LLM 后端是否已配置：llm_base_url 与 llm_model 均非空即视为可用
 * （llm_api_key 可空，本地 LLM 不需要）。设置读失败按未配置处理。
 */
export async function getLLMStatus(): Promise<LLMStatus> {
  try {
    const res = await api.get<{ settings: SettingEntry[] }>('/v1/admin/settings');
    const byKey = new Map((res.settings ?? []).map((s) => [s.key, (s.value ?? '').trim()]));
    const base = byKey.get('llm_base_url') ?? '';
    const model = byKey.get('llm_model') ?? '';
    return { configured: base !== '' && model !== '', model };
  } catch {
    return { configured: false, model: '' };
  }
}

// ---------------------------------------------------------------------------
// 画布填充：替换 / 追加二选一
// ---------------------------------------------------------------------------

/** 填充模式：替换当前画布，或把生成的图追加合并进当前画布。 */
export type FillMode = 'replace' | 'append';

export interface AppendResult {
  nodes: FlowNodeType[];
  edges: FlowEdgeType[];
  /** 追加时为避免 id 冲突做的改名（原 id → 新 id，提示条可说明）。 */
  renamed: Map<string, string>;
}

/**
 * 追加合并：把生成的 PipelineDoc 并入现有画布。
 *  - 生成子图独立分层布局后整体下移到现有图下方，不动现有节点坐标；
 *  - id 冲突自动改名（-2/-3…），loop 的 with.body 引用同步改名；
 *  - trigger 节点不并入（画布唯一，代表 spec.trigger；追加保留当前触发器）。
 */
export function appendGraph(
  nodes: FlowNodeType[],
  edges: FlowEdgeType[],
  doc: PipelineDoc,
): AppendResult {
  const parsed = parseWorkflow(doc);
  const g = specToGraph(parsed); // 自动分层布局 + trigger 派生边
  const genNodes = g.nodes.filter((n) => n.id !== TRIGGER_ID);
  const genEdges = g.edges.filter((e) => e.source !== TRIGGER_ID && e.target !== TRIGGER_ID);

  // id 改名表：与现有节点冲突时加 -2/-3…（生成图内部 id 本身唯一）。
  const taken = new Set(nodes.map((n) => n.id));
  const renamed = new Map<string, string>();
  const remap = (id: string): string => {
    let mapped = renamed.get(id);
    if (mapped) return mapped;
    mapped = id;
    for (let i = 2; taken.has(mapped); i++) mapped = `${id}-${i}`;
    taken.add(mapped);
    renamed.set(id, mapped);
    return mapped;
  };
  for (const n of genNodes) remap(n.id);

  // 整体下移到现有图下方（保留生成子图的相对布局）。
  let maxY = 0;
  for (const n of nodes) {
    if (n.id === TRIGGER_ID) continue;
    const y = (n.data?._pos ?? n.position)?.y ?? 0;
    if (y > maxY) maxY = y;
  }
  let genMinY = Number.POSITIVE_INFINITY;
  for (const n of genNodes) genMinY = Math.min(genMinY, n.position.y);
  if (!Number.isFinite(genMinY)) genMinY = 0;
  const dy = maxY > 0 ? maxY + 160 - genMinY : 0;

  const outNodes: FlowNodeType[] = genNodes.map((n) => {
    const id = renamed.get(n.id) ?? n.id;
    const pos = { x: n.position.x, y: n.position.y + dy };
    const withObj: Record<string, unknown> = { ...(n.data?.with ?? {}) };
    // loop 的 body 引用同步改名（body 子图成员）。
    if (Array.isArray(withObj.body)) {
      withObj.body = (withObj.body as unknown[]).map((b) =>
        typeof b === 'string' ? (renamed.get(b) ?? b) : b,
      );
    }
    return {
      ...n,
      id,
      position: pos,
      data: { ...n.data, with: withObj, _pos: { ...pos } },
    };
  });

  const edgeIds = new Set(edges.map((e) => e.id));
  const outEdges: FlowEdgeType[] = [];
  genEdges.forEach((e, i) => {
    const source = renamed.get(e.source) ?? e.source;
    const target = renamed.get(e.target) ?? e.target;
    let id = `ae:${source}->${target}:${i}`;
    for (let k = 2; edgeIds.has(id); k++) id = `ae:${source}->${target}:${i}-${k}`;
    edgeIds.add(id);
    outEdges.push({ ...e, id, source, target });
  });

  return { nodes: [...nodes, ...outNodes], edges: [...edges, ...outEdges], renamed };
}
