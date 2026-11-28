// 可视化拖拽工作流编辑器（M4 核心）：React Flow 画布 + DSL 互转 + 保存/校验/干跑/运行叠加。
// DSL 唯一事实源：docs/specs/pipeline-dsl.md；校验对齐 internal/flow/validate.go。
import { useEffect, useMemo, useRef, useState } from 'react';
import type { MouseEvent as ReactMouseEvent } from 'react';
import { useNavigate, useParams, useSearchParams } from 'react-router-dom';
import { ReactFlowProvider, useReactFlow, applyNodeChanges, applyEdgeChanges } from '@xyflow/react';
import type { Connection, Edge, NodeChange, EdgeChange } from '@xyflow/react';
import { api } from '../../api/client';
import type { Route, Channel, Run, NodeRun, RunDetail, PipelineDoc } from '../../api/types';
import FlowCanvas from '../../components/flow/FlowCanvas';
import Palette from '../../components/flow/Palette';
import NodeConfigPanel from '../../components/flow/NodeConfigPanel';
import type { NodeRunInfo } from '../../components/flow/NodeConfigPanel';
import EdgeLabelDialog from '../../components/flow/EdgeLabelDialog';
import HelpPanel from '../../components/flow/HelpPanel';
import EmptyCanvasGuide, {
  GuideReopenButton,
  isGuideDismissed,
  setGuideDismissed,
} from '../../components/flow/EmptyCanvasGuide';
import DataProbe, { DEFAULT_SAMPLE, parseRunSample } from '../../components/flow/DataProbe';
import type { RunSample } from '../../components/flow/DataProbe';
import RunResults from '../../components/flow/RunResults';
import type { RunResultRow } from '../../components/flow/RunResults';
import PresetGallery from '../../components/flow/PresetGallery';
import type { WorkflowPreset } from '../../lib/presets';
// 策略 → 工作流（空 workflow 路由的「生成等价工作流」面板）与模式徽标（下拉/面板文案）。
import { strategyToWorkflow } from '../../lib/strategyToWorkflow';
import {
  STRATEGY_META,
  isConvertibleType,
  normalizeStrategy,
  routeModeBadge,
} from '../../components/StrategyBuilder';
import { TRIGGER_ID, defaultWith, statusClass } from '../../components/flow/types';
import type { FlowNodeType, FlowEdgeType, FlowNodeData } from '../../components/flow/types';
import {
  API_VERSION,
  buildDoc,
  edgeStyle,
  graphToSpec,
  normalizePreviews,
  parseWorkflow,
  specToGraph,
} from '../../components/flow/mapping';
import type { Limits, NormPreview, ParsedWorkflow } from '../../components/flow/mapping';
import { useUndoHistory } from '../../components/flow/useUndoHistory';
import { NewRouteDialog, DryRunDialog, RunOverlayDialog, IoDialog } from './dialogs';
import type { DryOverridePayload, DryNodeOption } from './dialogs';
import AIGenerateDialog from './AIGenerateDialog';
// AI 生成工作流（自然语言 → DSL）：生成契约与追加合并构件。
import type { FillMode, GenerateResult } from '../../lib/gen';
import { appendGraph } from '../../lib/gen';

const EMPTY_PARSED: ParsedWorkflow = { meta: {}, trigger: { type: 'api' }, nodes: [], edges: [] };

type OverlayState =
  | { kind: 'dry'; previews: Map<string, NormPreview> }
  | { kind: 'run'; run: Run; records: NodeRun[] };

type Msg = { kind: 'ok' | 'bad' | 'info'; text: string };

function errMsg(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

const ID_PREFIX: Record<string, string> = {
  trigger: 'trg',
  condition: 'c',
  switch: 'sw',
  loop: 'l',
  transform: 't',
  template: 'tpl',
  delay: 'd',
  send: 's',
  fanout: 'f',
  merge: 'm',
  'error-handler': 'eh',
};

export default function WorkflowEditor() {
  return (
    <ReactFlowProvider>
      <WorkflowEditorInner />
    </ReactFlowProvider>
  );
}

function WorkflowEditorInner() {
  const { routeId: routeParam } = useParams();
  const [searchParams, setSearchParams] = useSearchParams();
  const navigate = useNavigate();
  const { screenToFlowPosition, fitView } = useReactFlow();
  const wrapRef = useRef<HTMLDivElement>(null);
  const edgeSeq = useRef(0);
  const lastRunRef = useRef<string | null>(null);

  const [routes, setRoutes] = useState<Route[]>([]);
  const [channels, setChannels] = useState<Channel[]>([]);
  const [route, setRoute] = useState<Route | null>(null);
  const [parsed, setParsed] = useState<ParsedWorkflow | null>(null);
  const [nodes, setNodes] = useState<FlowNodeType[]>(() => specToGraph(EMPTY_PARSED).nodes);
  const [edges, setEdges] = useState<FlowEdgeType[]>([]);
  // 撤销/重做：快照 diff 防抖（拖拽/批量改动合并为一步），Ctrl+Z / Ctrl+Shift+Z。
  const history = useUndoHistory(nodes, edges, setNodes, setEdges);
  const [limits, setLimits] = useState<Limits>({});
  const [selId, setSelId] = useState<string | null>(null);
  const [edgeDlgId, setEdgeDlgId] = useState<string | null>(null);
  const [dialog, setDialog] = useState<'new' | 'dry' | 'run' | 'io' | null>(null);
  const [helpOpen, setHelpOpen] = useState(false);
  const [presetOpen, setPresetOpen] = useState(false);
  // AI 生成弹层与生成后的 notes 提示条（生成依据/渠道槽位说明）。
  const [aiOpen, setAiOpen] = useState(false);
  const [aiNotes, setAiNotes] = useState<string[]>([]);
  const [msg, setMsg] = useState<Msg | null>(null);
  const [overlay, setOverlay] = useState<OverlayState | null>(null);
  const [busy, setBusy] = useState(false);
  // 数据探针的运行输入样例（干跑默认携带）；空画布引导的关闭状态（localStorage 记住）。
  const [sample, setSample] = useState<RunSample>(DEFAULT_SAMPLE);
  const [guideHidden, setGuideHidden] = useState<boolean>(isGuideDismissed);
  // 无 workflow 路由的模式面板：生成失败时的红字提示。
  const [genErr, setGenErr] = useState('');

  const selectedNode = useMemo(() => nodes.find((n) => n.id === selId) ?? null, [nodes, selId]);
  const dlgEdge = useMemo(() => edges.find((e) => e.id === edgeDlgId) ?? null, [edges, edgeDlgId]);

  // —— 初始化与 URL 参数（/workflow/:routeId、?run=<id>）——
  useEffect(() => {
    refreshLists();
  }, []);

  useEffect(() => {
    if (!routeParam || route?.id === routeParam) return;
    loadRoute(routeParam);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [routeParam]);

  useEffect(() => {
    const run = searchParams.get('run');
    if (run && run !== lastRunRef.current) {
      lastRunRef.current = run;
      loadRun(run);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [searchParams]);

  // —— 干跑/运行叠加 → 节点 st-* 状态 ——
  useEffect(() => {
    setNodes((ns) =>
      ns.map((n) => {
        const d: FlowNodeData = { ...n.data };
        delete d.statusCls;
        delete d.statusLabel;
        delete d.wouldSend;
        delete d.badge;
        if (!overlay || n.id === TRIGGER_ID) return { ...n, data: d };
        if (overlay.kind === 'dry') {
          const p = overlay.previews.get(n.id);
          if (!p) return { ...n, data: d };
          d.statusCls = statusClass(p.status);
          d.statusLabel = `干跑: ${p.status}`;
          if (p.would_send && p.would_send.length > 0) d.wouldSend = p.would_send;
          if (p.error) d.badge = p.error;
          return { ...n, data: d };
        }
        const recs = overlay.records.filter((r) => r.node_id === n.id);
        if (recs.length === 0) return { ...n, data: d };
        const last = recs[recs.length - 1];
        d.statusCls = statusClass(last.status);
        d.statusLabel = `运行: ${last.status}${recs.length > 1 ? `（${recs.length} 条迭代记录）` : ''}`;
        if (last.error) d.badge = last.error;
        return { ...n, data: d };
      }),
    );
  }, [overlay]);

  // —— API ——
  async function refreshLists() {
    try {
      const [rts, chs] = await Promise.all([api.get<Route[]>('/v1/admin/routes'), api.get<Channel[]>('/v1/admin/channels')]);
      // 全部路由都可选（含暂无工作流的策略/引擎模式路由）：模式徽标在下拉选项里标注。
      setRoutes(rts ?? []);
      setChannels(chs ?? []);
    } catch (e) {
      setMsg({ kind: 'bad', text: '加载路由/渠道列表失败: ' + errMsg(e) });
    }
  }

  async function loadRoute(id: string) {
    setBusy(true);
    try {
      const rt = await api.get<Route>(`/v1/admin/routes/${encodeURIComponent(id)}`);
      // 无 workflow 也不再是死路：空画布 + 中央模式面板（生成等价工作流 / 自建）。
      const p = rt.workflow
        ? parseWorkflow(rt.workflow)
        : { ...EMPTY_PARSED, meta: { id: rt.id, name: rt.name } };
      const g = specToGraph(p);
      setNodes(g.nodes);
      setEdges(g.edges);
      setLimits(p.limits ?? {});
      setRoute(rt);
      setParsed(p);
      setSelId(null);
      setOverlay(null);
      setGenErr('');
      lastRunRef.current = null;
      navigate(`/workflow/${rt.id}`, { replace: true });
      if (rt.workflow) {
        setMsg({ kind: 'ok', text: `已载入路由 ${rt.id}（${rt.name}）` });
      } else {
        setMsg({
          kind: 'info',
          text: `路由 ${rt.id} 当前没有工作流定义——可在画布中央生成等价工作流或直接自建，保存即落地`,
        });
      }
      setTimeout(() => fitView({ duration: 200 }), 80);
    } catch (e) {
      setMsg({ kind: 'bad', text: '载入路由失败: ' + errMsg(e) });
    } finally {
      setBusy(false);
    }
  }

  async function loadRun(runId: string) {
    setBusy(true);
    try {
      const detail = await api.get<RunDetail>(`/v1/admin/runs/${encodeURIComponent(runId)}`);
      const rid = detail.run?.route_id;
      if (rid && rid !== route?.id) await loadRoute(rid);
      setOverlay({ kind: 'run', run: detail.run, records: detail.nodes ?? [] });
      setMsg({ kind: 'ok', text: `运行叠加：${runId} · 状态 ${detail.run?.status ?? '?'}` });
      setSearchParams(
        (prev) => {
          const p = new URLSearchParams(prev);
          p.set('run', runId);
          return p;
        },
        { replace: true },
      );
    } catch (e) {
      setMsg({ kind: 'bad', text: '加载运行失败: ' + errMsg(e) });
    } finally {
      setBusy(false);
    }
  }

  /** 组装保存格式的完整 DSL 文档（保存/校验/干跑/导出共用）。 */
  function assembleDoc(): PipelineDoc {
    const body = graphToSpec(nodes, edges);
    const m = route ? { id: route.id, name: route.name } : { id: parsed?.meta.id, name: parsed?.meta.name };
    return buildDoc(m, parsed ?? EMPTY_PARSED, body, limits);
  }

  async function save(): Promise<boolean> {
    if (!route) {
      setMsg({ kind: 'bad', text: '请先选择或新建工作流路由再保存' });
      return false;
    }
    setBusy(true);
    try {
      const doc = assembleDoc();
      const updated = await api.put<Route>(`/v1/admin/routes/${encodeURIComponent(route.id)}`, {
        id: route.id,
        name: route.name,
        strategy: route.strategy ?? 'fanout',
        workflow: doc,
        channel_ids: route.channel_ids ?? [],
        enabled: route.enabled ?? true,
      });
      setRoute(updated);
      setParsed((pp) => ({ ...(pp ?? EMPTY_PARSED), meta: { id: updated.id, name: updated.name }, limits }));
      setMsg({ kind: 'ok', text: '已保存工作流（完整 DSL 文档写入 route.workflow）' });
      return true;
    } catch (e) {
      setMsg({ kind: 'bad', text: '保存失败（后端校验）: ' + errMsg(e) });
      return false;
    } finally {
      setBusy(false);
    }
  }

  async function validateDoc() {
    setBusy(true);
    try {
      const doc = assembleDoc();
      await api.post('/v1/admin/workflow/validate', { workflow: doc });
      setMsg({ kind: 'ok', text: '校验通过（POST /v1/admin/workflow/validate）' });
    } catch (e) {
      setMsg({ kind: 'bad', text: '校验失败:\n' + errMsg(e) });
    } finally {
      setBusy(false);
    }
  }

  async function dryRun(payloadText: string, nodeOverrides: Record<string, DryOverridePayload>) {
    if (!route) {
      setMsg({ kind: 'bad', text: '干跑需要已保存的工作流路由（POST /v1/admin/routes/{id}/dry-run）' });
      return;
    }
    // 干跑默认携带「示例数据」：payload 用对话框里的（默认即样例），variables/targets/priority 用右栏样例。
    let input: ReturnType<typeof parseRunSample>;
    try {
      input = parseRunSample({ ...sample, payloadText });
    } catch (e) {
      setMsg({ kind: 'bad', text: '样例 JSON 无效: ' + errMsg(e) });
      return;
    }
    setBusy(true);
    try {
      const ok = await save();
      if (!ok) return;
      const raw = await api.post<unknown>(`/v1/admin/routes/${encodeURIComponent(route.id)}/dry-run`, {
        payload: input.payload,
        variables: input.variables,
        targets: input.targets,
        priority: input.priority,
        node_overrides: nodeOverrides,
      });
      const previews = normalizePreviews(raw);
      setOverlay({ kind: 'dry', previews: new Map(previews.map((p) => [p.id, p])) });
      const sends = previews.filter((p) => (p.would_send ?? []).length > 0);
      const sendText = sends.length
        ? `，${sends.length} 个节点将发送 ${sends.map((s) => (s.would_send ?? []).join('/')).join('、')}`
        : '';
      const simulated = previews.filter((p) => !!p.simulated).length;
      const simText = simulated ? `，${simulated} 个节点使用模拟结果` : '';
      setMsg({ kind: 'ok', text: `干跑完成：${previews.length} 个节点${sendText}${simText}` });
      setDialog(null);
    } catch (e) {
      setMsg({ kind: 'bad', text: '干跑失败: ' + errMsg(e) });
    } finally {
      setBusy(false);
    }
  }

  async function createRoute(id: string, name: string) {
    setBusy(true);
    try {
      const minimal: PipelineDoc = {
        apiVersion: API_VERSION,
        kind: 'Pipeline',
        metadata: { id, name },
        spec: {
          trigger: { type: 'api' },
          nodes: [{ id: 'start', type: 'transform', name: '入口', with: { expr: 'payload' } }],
          edges: [],
        },
      };
      await api.post<Route>('/v1/admin/routes', {
        id,
        name,
        strategy: 'fanout',
        workflow: minimal,
        channel_ids: [],
        enabled: true,
      });
      setDialog(null);
      await refreshLists();
      await loadRoute(id);
      setMsg({ kind: 'ok', text: `已创建工作流路由 ${id}（最小文档：api 触发 + 入口节点）` });
    } catch (e) {
      setMsg({ kind: 'bad', text: '创建失败: ' + errMsg(e) });
    } finally {
      setBusy(false);
    }
  }

  function importText(text: string) {
    try {
      const p = parseWorkflow(JSON.parse(text));
      const g = specToGraph(p);
      setNodes(g.nodes);
      setEdges(g.edges);
      setLimits(p.limits ?? {});
      setParsed(p);
      setSelId(null);
      setOverlay(null);
      setMsg({ kind: 'ok', text: '已导入 DSL（自动分层布局；保存不带坐标）' });
      setDialog(null);
      setTimeout(() => fitView({ duration: 200 }), 80);
    } catch (e) {
      setMsg({ kind: 'bad', text: '导入失败: ' + errMsg(e) });
    }
  }

  function clearOverlay() {
    setOverlay(null);
    lastRunRef.current = null;
    setSearchParams(
      (prev) => {
        const p = new URLSearchParams(prev);
        p.delete('run');
        return p;
      },
      { replace: true },
    );
    setMsg({ kind: 'info', text: '已清除运行/干跑叠加' });
  }

  // —— 画布交互 ——
  function uniqueNodeId(nodeType: string): string {
    const base = ID_PREFIX[nodeType] ?? 'n';
    for (let i = 1; i < 1000; i++) {
      const id = `${base}${i}`;
      if (!nodes.some((n) => n.id === id)) return id;
    }
    return `${base}_${Date.now()}`;
  }

  function addNode(nodeType: string) {
    if (nodeType === 'trigger') {
      if (nodes.some((n) => n.id === TRIGGER_ID)) {
        setMsg({ kind: 'info', text: '画布上只能有一个 trigger（代表 spec.trigger，type=api）' });
        return;
      }
    }
    const rect = wrapRef.current?.getBoundingClientRect();
    const pos = screenToFlowPosition({
      x: (rect?.left ?? 100) + (rect?.width ?? 900) / 2,
      y: (rect?.top ?? 100) + (rect?.height ?? 500) / 2,
    });
    const jitter = (nodes.length % 5) * 22;
    const position = { x: pos.x - 80 + jitter, y: pos.y - 30 + jitter };
    const id = uniqueNodeId(nodeType);
    const node: FlowNodeType = {
      id,
      type: 'flow',
      position,
      data: { nodeType, with: defaultWith(nodeType), _pos: { ...position } },
      ...(nodeType === 'trigger' ? { deletable: false } : {}),
    };
    setNodes((ns) => [...ns, node]);
    setSelId(id);
    setMsg({ kind: 'info', text: `已添加 ${nodeType} 节点 ${id}` });
  }

  function handleNodesChange(changes: NodeChange<FlowNodeType>[]) {
    setNodes((ns) => applyNodeChanges(changes, ns));
  }

  function handleEdgesChange(changes: EdgeChange<FlowEdgeType>[]) {
    setEdges((es) => applyEdgeChanges(changes, es));
  }

  function handleConnect(connection: Connection) {
    const { source, target } = connection;
    if (!source || !target || source === target || target === TRIGGER_ID) return;
    const id = `e:${source}->${target}:${edgeSeq.current++}`;
    const ne: FlowEdgeType = {
      id,
      source,
      target,
      type: 'smoothstep',
      data: {},
      style: edgeStyle(undefined),
    };
    setEdges((es) => [...es, ne]);
    const srcType = nodes.find((n) => n.id === source)?.data.nodeType ?? '';
    if (srcType === 'condition' || srcType === 'switch' || srcType === 'loop') {
      setEdgeDlgId(id); // 这三类出边必须带标签 → 连线后立即弹出选择
    }
    setMsg({ kind: 'info', text: `已连线 ${source} → ${target}（点边可设置标签）` });
  }

  function isValidConnection(c: Connection | Edge): boolean {
    if (!c.source || !c.target || c.source === c.target) return false;
    if (c.target === TRIGGER_ID) return false; // trigger 无入边
    return true;
  }

  function handleNodeClick(_e: ReactMouseEvent, node: FlowNodeType) {
    setSelId(node.id);
  }

  function handleEdgeClick(_e: ReactMouseEvent, edge: FlowEdgeType) {
    setEdgeDlgId(edge.id);
  }

  function handleNodeDragStop(_e: MouseEvent | TouchEvent, node: FlowNodeType) {
    setNodes((ns) =>
      ns.map((n) => (n.id === node.id ? { ...n, data: { ...n.data, _pos: { ...node.position } } } : n)),
    );
  }

  function handleNodesDelete(deleted: FlowNodeType[]) {
    setEdges((es) => es.filter((e) => !deleted.some((n) => n.id === e.source || n.id === e.target)));
    if (selId && deleted.some((n) => n.id === selId)) setSelId(null);
    setMsg({ kind: 'info', text: `已删除 ${deleted.length} 个节点` });
  }

  function handleEdgesDelete(deleted: FlowEdgeType[]) {
    if (edgeDlgId && deleted.some((e) => e.id === edgeDlgId)) setEdgeDlgId(null);
    setMsg({ kind: 'info', text: `已删除 ${deleted.length} 条边` });
  }

  function handlePatch(patch: Partial<FlowNodeData>) {
    if (!selId) return;
    setNodes((ns) => ns.map((n) => (n.id === selId ? { ...n, data: { ...n.data, ...patch } } : n)));
  }

  function handleIdChange(newId: string) {
    if (!selId || !newId || nodes.some((n) => n.id === newId)) return;
    setNodes((ns) => ns.map((n) => (n.id === selId ? { ...n, id: newId } : n)));
    setEdges((es) =>
      es.map((e) => ({
        ...e,
        source: e.source === selId ? newId : e.source,
        target: e.target === selId ? newId : e.target,
      })),
    );
    setSelId(newId);
    setMsg({ kind: 'ok', text: `节点 id 已改为 ${newId}（边引用已同步）` });
  }

  function pickEdgeLabel(when: string | null) {
    setEdges((es) =>
      es.map((e) =>
        e.id === edgeDlgId
          ? {
              ...e,
              label: when || undefined,
              style: edgeStyle(when ?? undefined),
              data: { when: when || undefined },
            }
          : e,
      ),
    );
    setEdgeDlgId(null);
    setMsg({ kind: 'ok', text: when ? `边标签设为「${when}」` : '已清除边标签' });
  }

  function deleteEdgeById(id: string) {
    setEdges((es) => es.filter((e) => e.id !== id));
    setEdgeDlgId(null);
    setMsg({ kind: 'info', text: '已删除连线' });
  }

  // —— 无 workflow 路由的模式面板 ——
  /** 当前路由的策略类型（GET /v1/admin/routes 的 strategy 字段自行解析）。 */
  const planType = useMemo(() => (route ? normalizeStrategy(route.strategy).type : null), [route]);
  /** 面板显示条件：路由无 workflow 且画布为空（用户开始自建/生成后自动让位）。 */
  const showPlanPanel = !!route && route.workflow == null && nodes.every((n) => n.id === TRIGGER_ID);

  /**
   * 「生成等价工作流并编辑」：strategyToWorkflow(strategy, channel_ids, name) 填充画布，
   * 用户保存即落地（不落库，直到点保存）。
   */
  function generateFromStrategy() {
    if (!route) return;
    const st = normalizeStrategy(route.strategy);
    const res = strategyToWorkflow(st, route.channel_ids ?? [], route.name);
    if ('error' in res) {
      setGenErr(res.error);
      return;
    }
    setGenErr('');
    const p = parseWorkflow(res);
    const g = specToGraph(p);
    setNodes(g.nodes);
    setEdges(g.edges);
    setLimits({});
    setParsed(p);
    setSelId(null);
    setOverlay(null);
    setMsg({
      kind: 'ok',
      text: `已生成等价工作流（来自「${STRATEGY_META[st.type].label}」策略），可自由修改；保存后生效`,
    });
    setTimeout(() => fitView({ duration: 200 }), 80);
  }

  // —— 预设库：选择预设 → 填充画布（预设只是起点，保存后与普通工作流无差别）——
  function applyPreset(preset: WorkflowPreset) {
    const bound = route?.channel_ids?.length
      ? route.channel_ids
      : channels.map((c) => c.id);
    const doc = preset.build({ channels: bound.filter((c) => !!c) });
    const p = parseWorkflow(doc);
    const g = specToGraph(p);
    setNodes(g.nodes);
    setEdges(g.edges);
    setLimits({});
    setParsed(p);
    setSelId(null);
    setOverlay(null);
    setPresetOpen(false);
    setMsg({ kind: 'ok', text: `已载入预设「${preset.name}」，可自由修改；保存后与普通工作流无异` });
    setTimeout(() => fitView({ duration: 200 }), 80);
  }

  // —— AI 生成：返回 DSL 填充画布（替换或追加），notes 进提示条 ——
  function applyGenerated(res: GenerateResult, mode: FillMode) {
    try {
      const notes = [...(res.notes ?? [])];
      if (mode === 'replace') {
        const p = parseWorkflow(res.workflow);
        const g = specToGraph(p);
        setNodes(g.nodes);
        setEdges(g.edges);
        setLimits(p.limits ?? {});
        setParsed(p);
      } else {
        const merged = appendGraph(nodes, edges, res.workflow);
        setNodes(merged.nodes);
        setEdges(merged.edges);
        if (merged.renamed.size > 0) {
          notes.push(
            `追加模式：${merged.renamed.size} 个节点 id 与画布冲突已自动改名（如 ${[...merged.renamed.entries()]
              .slice(0, 2)
              .map(([a, b]) => `${a}→${b}`)
              .join('、')}）`,
          );
        }
        const genTrigger = res.workflow.spec?.trigger?.type ?? 'api';
        const curTrigger = parsed?.trigger.type ?? 'api';
        if (genTrigger !== curTrigger) {
          notes.push(`追加模式保留当前触发器（${curTrigger}）；生成的 trigger=${genTrigger} 未并入，如需请替换画布或手动调整`);
        }
      }
      setSelId(null);
      setOverlay(null);
      setAiNotes(notes);
      setAiOpen(false);
      setMsg({
        kind: 'ok',
        text: `AI 生成完成（${res.source === 'llm' ? 'LLM 后端' : '本地规则引擎'}），已${mode === 'replace' ? '替换' : '追加到'}画布；可自由修改，保存后生效`,
      });
      setTimeout(() => fitView({ duration: 200 }), 80);
    } catch (e) {
      setAiOpen(false);
      setMsg({ kind: 'bad', text: '应用生成结果失败: ' + errMsg(e) });
    }
  }

  // —— 「升级链」示例模板：condition → send(await) → error-handler → send 备用 ——
  function fillTemplate() {    const chs = channels.map((c) => c.id);
    const p: ParsedWorkflow = {
      meta: {},
      trigger: { type: 'api' },
      nodes: [
        { id: 'c1', type: 'condition', name: '是否 P1', with: { expr: "payload.severity == 'P1'" } },
        { id: 's1', type: 'send', name: '主发送', with: { channel: chs[0] ?? '', target: '', await: true } },
        { id: 'eh1', type: 'error-handler', name: '失败兜底' },
        { id: 's2', type: 'send', name: '备用发送', with: { channel: chs[1] ?? chs[0] ?? '', target: '', await: false } },
      ],
      edges: [
        { from: 'c1', to: 's1', when: 'true' },
        { from: 'c1', to: 's2', when: 'false' },
        { from: 's1', to: 'eh1', when: 'error' },
        { from: 'eh1', to: 's2' },
      ],
    };
    const g = specToGraph(p);
    setNodes(g.nodes);
    setEdges(g.edges);
    setSelId(null);
    setOverlay(null);
    setMsg({ kind: 'ok', text: '已填充「升级链」示例：condition → send(await) → error-handler → send 备用' });
    setTimeout(() => fitView({ duration: 200 }), 80);
  }

  // —— 叠加结果（点击节点显示 output）——
  const runInfo: NodeRunInfo | undefined = useMemo(() => {
    if (!selId || !overlay) return undefined;
    if (overlay.kind === 'dry') {
      const p = overlay.previews.get(selId);
      if (!p) return undefined;
      const sim = p.simulated === 'fail' ? ' · 模拟失败' : p.simulated === 'success' ? ' · 模拟成功' : '';
      return {
        statusLabel: `干跑状态: ${p.status}${sim}${p.would_send?.length ? ` · 将发送 ${p.would_send.join(', ')}` : ''}`,
        outputText: p.output_preview,
        error: p.error,
      };
    }
    const recs = overlay.records.filter((r) => r.node_id === selId);
    if (recs.length === 0) return undefined;
    const last = recs[recs.length - 1];
    return {
      statusLabel: `运行状态: ${last.status}${recs.length > 1 ? `（共 ${recs.length} 条迭代记录，显示最新）` : ''}${
        last.iteration ? ` · iteration ${last.iteration}` : ''
      }`,
      outputText: last.output != null ? JSON.stringify(last.output, null, 2) : undefined,
      error: last.error,
    };
  }, [overlay, selId]);

  const exportText = useMemo(() => JSON.stringify(assembleDoc(), null, 2), [nodes, edges, limits, route, parsed]);
  // eslint-disable-next-line react-hooks/exhaustive-deps

  // —— 干跑/运行结果表（B.4）：每节点一行 —— 节点名、状态、输出 JSON、would_send ——
  const resultRows: RunResultRow[] = useMemo(() => {
    if (!overlay) return [];
    const nameOf = (id: string) => nodes.find((n) => n.id === id)?.data.name || id;
    const typeOf = (id: string) => nodes.find((n) => n.id === id)?.data.nodeType ?? '';
    if (overlay.kind === 'dry') {
      return [...overlay.previews.values()].map((p) => ({
        id: p.id,
        title: nameOf(p.id),
        nodeType: p.type || typeOf(p.id),
        status: p.status,
        outputText: p.output_preview,
        error: p.error,
        wouldSend: p.would_send,
        simulated: p.simulated,
      }));
    }
    const byNode = new Map<string, NodeRun>();
    for (const r of overlay.records) byNode.set(r.node_id, r);
    return [...byNode.values()].map((r) => ({
      id: r.node_id,
      title: nameOf(r.node_id),
      nodeType: typeOf(r.node_id),
      status: r.status,
      outputText: r.output != null ? JSON.stringify(r.output, null, 2) : undefined,
      error: r.error,
    }));
  }, [overlay, nodes]);

  // 干跑弹层可模拟的节点（画布节点去掉触发器伪节点）。
  const dryNodes: DryNodeOption[] = useMemo(
    () =>
      nodes
        .filter((n) => n.id !== TRIGGER_ID)
        .map((n) => ({ id: n.id, type: n.data.nodeType, name: n.data.name || n.id })),
    [nodes],
  );

  return (
    <div>
      <div className="page-title">
        工作流编排
        <small>拖拽编排 Pipeline DSL，保存为完整文档</small>
      </div>

      <div className="toolbar">
        <select
          value={route?.id ?? ''}
          onChange={(e) => {
            if (e.target.value) loadRoute(e.target.value);
          }}
        >
          <option value="">（选择路由）</option>
          {routes.map((r) => (
            <option key={r.id} value={r.id}>
              {r.id} — {r.name}（{routeModeBadge(r, true).text}）
            </option>
          ))}
        </select>
        <button type="button" onClick={() => setDialog('new')}>
          新建工作流路由
        </button>
        <button type="button" title="打开预设库" onClick={() => setPresetOpen(true)}>
          预设
        </button>
        <button type="button" title="自然语言描述生成工作流（规则引擎 / 可选 LLM）" onClick={() => setAiOpen(true)}>
          AI 生成工作流
        </button>
        <button
          type="button"
          title="撤销（Ctrl+Z）"
          disabled={!history.canUndo}
          onClick={() => history.undo()}
        >
          撤销
        </button>
        <button
          type="button"
          title="重做（Ctrl+Shift+Z）"
          disabled={!history.canRedo}
          onClick={() => history.redo()}
        >
          重做
        </button>
        <button type="button" onClick={() => setHelpOpen(true)}>
          使用指引
        </button>
        <span className="spacer" />
        <div className="toolbar-group">
          <button type="button" className="primary" disabled={busy || !route} onClick={() => save()}>
            保存
          </button>
          <button type="button" disabled={busy} onClick={() => validateDoc()}>
            校验
          </button>
          <button
            type="button"
            disabled={busy || !route}
            title={route ? '干跑预览（先保存再模拟执行）' : '先选择工作流路由'}
            onClick={() => setDialog('dry')}
          >
            干跑
          </button>
          <button type="button" disabled={busy} onClick={() => setDialog('run')}>
            运行叠加
          </button>
          <button type="button" onClick={() => setDialog('io')}>
            导入/导出 JSON
          </button>
          {overlay && (
            <button type="button" onClick={() => clearOverlay()}>
              清除叠加
            </button>
          )}
        </div>
      </div>

      <div className="toolbar flow-status">
        {msg && (
          <span className={`pill ${msg.kind === 'ok' ? 'ok' : msg.kind === 'bad' ? 'bad' : 'info'}`}>
            {msg.kind === 'ok' ? '成功' : msg.kind === 'bad' ? '错误' : '提示'}
          </span>
        )}
        {msg && <span className={`msg-text ${msg.kind}`}>{msg.text}</span>}
        {overlay && (
          <span className="pill info">
            {overlay.kind === 'dry'
              ? `干跑叠加 · ${overlay.previews.size} 节点`
              : `运行叠加 · ${overlay.run.id} · ${overlay.run.status}`}
          </span>
        )}
        {busy && <span className="pill mid">处理中…</span>}
      </div>

      {/* AI 生成 notes 提示条：生成依据 / 渠道槽位说明 / 提示。 */}
      {aiNotes.length > 0 && (
        <div className="toolbar flow-status">
          <span className="pill ok">AI 生成</span>
          <span className="msg-text info">{aiNotes.join(' · ')}</span>
          <button type="button" onClick={() => setAiNotes([])}>
            关闭
          </button>
        </div>
      )}

      <div className="flow-wrap">
        <div className="flow-canvas" ref={wrapRef}>
          <FlowCanvas
            nodes={nodes}
            edges={edges}
            onNodesChange={handleNodesChange}
            onEdgesChange={handleEdgesChange}
            onConnect={handleConnect}
            onNodeClick={handleNodeClick}
            onEdgeClick={handleEdgeClick}
            onPaneClick={() => setSelId(null)}
            onNodesDelete={handleNodesDelete}
            onEdgesDelete={handleEdgesDelete}
            isValidConnection={isValidConnection}
            onNodeDragStop={handleNodeDragStop}
          />
          {/* 无 workflow 路由的模式面板（画布中央）——两种模式都不再是「无法编辑」死路；
              节点调色板仍可用，用户可无视面板直接自建。 */}
          {showPlanPanel && planType && (
            <div className="empty-guide">
              <div className="empty-guide-card strategy-panel">
                {isConvertibleType(planType) ? (
                  <>
                    <div className="eg-title">
                      该路由当前为「{STRATEGY_META[planType].label}」策略模式
                    </div>
                    <div className="eg-steps">
                      「{STRATEGY_META[planType].label}」= 预设工作流：生成的等价节点图与策略语义一致
                      （节流 delay / 去重 / 免打扰仍生效）。点下方按钮生成并编辑，
                      <b>保存即落地</b>；也可以直接从下方节点开始自建。
                    </div>
                    {genErr && (
                      <div className="eg-steps" style={{ color: 'var(--bad)' }}>
                        ⚠ {genErr}
                      </div>
                    )}
                    <div className="eg-actions">
                      <button type="button" className="primary" onClick={generateFromStrategy}>
                        生成等价工作流并编辑
                      </button>
                      <button type="button" onClick={() => setPresetOpen(true)}>
                        从预设库选择其他
                      </button>
                      <button type="button" title="自然语言描述生成工作流" onClick={() => setAiOpen(true)}>
                        AI 生成工作流
                      </button>
                    </div>
                  </>
                ) : (
                  <>
                    <div className="eg-title">
                      该路由为「{STRATEGY_META[planType].label}」引擎模式
                    </div>
                    <div className="eg-steps">
                      「{STRATEGY_META[planType].label}」等引擎模式含随机 / 定数语义，工作流图无法精确表达；
                      请在路由表单调整，或改用广播 / 备选链 / 条件分级 / 自建工作流。
                      也可以直接从下方节点开始自建（保存后由节点图接管投递）。
                    </div>
                    <div className="eg-actions">
                      <button type="button" onClick={() => navigate('/routes')}>
                        返回路由列表
                      </button>
                    </div>
                  </>
                )}
              </div>
            </div>
          )}
          {(() => {
            const empty = nodes.filter((n) => n.id !== TRIGGER_ID).length === 0;
            if (!empty || showPlanPanel) return null;
            return (
              <>
                {/* 空画布入口：AI 生成工作流（工具条之外的第二入口）。 */}
                <button
                  type="button"
                  className="primary"
                  style={{ position: 'absolute', top: 14, right: 14, zIndex: 6 }}
                  title="自然语言描述生成工作流"
                  onClick={() => setAiOpen(true)}
                >
                  ✨ AI 生成工作流
                </button>
                {guideHidden ? (
                  <GuideReopenButton
                    onReopen={() => {
                      setGuideDismissed(false);
                      setGuideHidden(false);
                    }}
                  />
                ) : (
                  <EmptyCanvasGuide
                    onPreset={() => setPresetOpen(true)}
                    onTemplate={fillTemplate}
                    onOpenHelp={() => setHelpOpen(true)}
                    onDismiss={() => {
                      setGuideDismissed(true);
                      setGuideHidden(true);
                    }}
                  />
                )}
              </>
            );
          })()}
        </div>
        <div className="flow-side">
          <Palette onAdd={addNode} />
          <NodeConfigPanel
            node={selectedNode}
            nodes={nodes}
            edges={edges}
            channels={channels}
            limits={limits}
            runInfo={runInfo}
            onPatch={handlePatch}
            onIdChange={handleIdChange}
            onLimitsChange={setLimits}
          />
          <DataProbe
            sample={sample}
            onChange={(patch) => setSample((s) => ({ ...s, ...patch }))}
            routeId={route?.id}
          />
        </div>
      </div>

      {overlay && resultRows.length > 0 && (
        <RunResults
          title={overlay.kind === 'dry' ? '干跑结果' : `运行结果 · ${overlay.run.id}`}
          rows={resultRows}
          pickedId={selId}
          onPick={setSelId}
        />
      )}

      <HelpPanel open={helpOpen} onClose={() => setHelpOpen(false)} />

      <PresetGallery
        open={presetOpen}
        hasContent={nodes.filter((n) => n.id !== TRIGGER_ID).length > 0}
        onUse={applyPreset}
        onClose={() => setPresetOpen(false)}
      />

      {dialog === 'new' && (
        <NewRouteDialog
          onSubmit={(id, name) => createRoute(id, name)}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog === 'dry' && (
        <DryRunDialog
          sample={sample}
          nodes={dryNodes}
          onSubmit={(t, o) => dryRun(t, o)}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog === 'run' && (
        <RunOverlayDialog
          onSubmit={(rid) => {
            setDialog(null);
            lastRunRef.current = rid;
            loadRun(rid);
          }}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog === 'io' && (
        <IoDialog exportText={exportText} onImport={(t) => importText(t)} onClose={() => setDialog(null)} />
      )}
      {aiOpen && (
        <AIGenerateDialog
          routeId={route?.id}
          hasContent={nodes.filter((n) => n.id !== TRIGGER_ID).length > 0}
          onApply={applyGenerated}
          onClose={() => setAiOpen(false)}
        />
      )}
      {dlgEdge && (
        <EdgeLabelDialog
          edge={dlgEdge}
          sourceType={nodes.find((n) => n.id === dlgEdge.source)?.data.nodeType ?? ''}
          targetType={nodes.find((n) => n.id === dlgEdge.target)?.data.nodeType ?? ''}
          sourceId={dlgEdge.source}
          targetId={dlgEdge.target}
          onPick={pickEdgeLabel}
          onDelete={() => deleteEdgeById(dlgEdge.id)}
          onClose={() => setEdgeDlgId(null)}
        />
      )}
    </div>
  );
}
