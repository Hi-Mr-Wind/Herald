/**
 * StrategyBuilder —— 策略可视化构建器。
 *
 * 取代手填策略 JSON：6 种投递策略卡片 + 按类型动态表单 + 正交投递节流 +
 * 「高级：JSON 视图」双向同步（供极客微调）。
 *
 * 语义与校验与后端严格对齐：
 *  - docs/specs/policy-spec.md §1-§4（策略分类、类型语义、投递节流）
 *  - internal/core/policy.go：Validate()（各类型必填字段）与
 *    ReferencedChannels()（策略引用的渠道必须在路由绑定集内）
 *
 * 组件 API：<StrategyBuilder channels={已绑定渠道} value={Strategy} onChange={...} />
 * channels 是路由当前**已勾选绑定**的渠道（channel_ids 对应的 Channel）：
 * 表单里只能选这些渠道；策略若引用了未勾选渠道（例如先配策略后取消勾选），
 * 会像后端一样提示「策略引用了未绑定的渠道 X」。
 *
 * 顶部有「预设策略 = 官方帮你编好的快捷工作流」心智说明卡（可关闭，
 * 关闭状态记在 localStorage）：让用户把 6 种策略理解成预编译工作流，
 * 与 lib/strategyToWorkflow.ts 的「策略 → 工作流」转换配套。
 */
import { useEffect, useRef, useState } from 'react';
import type { ChangeEvent } from 'react';
import type { Channel, Strategy } from '../api/types';
// 可转换判定与 lib/strategyToWorkflow 同源（两条路焊死：能生成图的类型只有一处事实源）。
import { CONVERT_UNSUPPORTED_TYPES } from '../lib/strategyToWorkflow';
import './routes.css';

export type StrategyType = Strategy['type'];

export interface StrategyTypeMeta {
  /** 中文名（列表徽标、卡片标题） */
  label: string;
  /** 一句话说明（让用户"知道有啥策略"） */
  desc: string;
  /** policy-spec §1：选择类（入队时选渠道）/ 顺序类（运行时定顺序） */
  kind: '选择类' | '顺序类';
  /**
   * 投递模式分组（与工作流预设库同一套心智）：
   *  - workflow = 预设工作流：保存即生成等价工作流图，可在编辑器继续编排；
   *  - engine   = 引擎模式：由策略引擎执行（含随机/定数语义），不生成工作流图。
   */
  mode: 'workflow' | 'engine';
}

export const STRATEGY_META: Record<StrategyType, StrategyTypeMeta> = {
  fanout: { label: '广播', desc: '全部绑定渠道并行投递，互不影响（缺省策略）', kind: '选择类', mode: 'workflow' },
  failover: { label: '备选链', desc: '按顺序逐个发送，前一个彻底失败才发下一个', kind: '顺序类', mode: 'workflow' },
  conditional: { label: '条件分级', desc: '按条件表达式选渠道；优先级路由就是它的特例', kind: '选择类', mode: 'workflow' },
  weighted: { label: '加权分摊', desc: '按权重随机选中一个渠道，跨消息做负载均衡', kind: '选择类', mode: 'engine' },
  canary: { label: '灰度', desc: 'percent% 的流量走灰度渠道，其余走主渠道', kind: '选择类', mode: 'engine' },
  quorum: { label: '定数成功', desc: '全部渠道并行发送，k 个成功即算成功', kind: '顺序类', mode: 'engine' },
};

/** 全部策略类型（卡片按 mode 分两组渲染：先预设工作流组，再引擎模式组）。 */
export const STRATEGY_TYPES: StrategyType[] = [
  'fanout',
  'failover',
  'conditional',
  'weighted',
  'canary',
  'quorum',
];

/** 可转换为工作流图的策略类型（保存即生成等价工作流）——与 strategyToWorkflow 判定同源。 */
export const CONVERTIBLE_TYPES: ReadonlyArray<StrategyType> = STRATEGY_TYPES.filter(
  (t) => !CONVERT_UNSUPPORTED_TYPES.includes(t),
);

/** 是否「预设工作流」模式（广播/备选链/条件分级）：保存即生成工作流图。 */
export function isConvertibleType(t: StrategyType): boolean {
  return CONVERTIBLE_TYPES.includes(t);
}

/** 引擎模式徽标短名（列表/下拉用：引擎模式 · 加权）。 */
const ENGINE_SHORT: Record<StrategyType, string> = {
  fanout: '广播',
  failover: '备选链',
  conditional: '条件分级',
  weighted: '加权',
  canary: '灰度',
  quorum: '定数',
};

/** 投递模式卡片副题（两组各自的心智声明）。 */
export const MODE_SUBTITLE: Record<'workflow' | 'engine', string> = {
  workflow: '= 预设工作流，保存后可在编辑器中修改',
  engine: '由策略引擎执行（含随机/定数语义），不生成工作流图',
};

/** 路由工作流节点数（兼容 PipelineDoc 与裸 PipelineSpec 两种形态）。 */
export function workflowNodeCount(w: unknown): number {
  if (!w || typeof w !== 'object') return 0;
  const spec = ('spec' in w ? (w as { spec?: unknown }).spec : w) as { nodes?: unknown } | undefined;
  return spec && Array.isArray(spec.nodes) ? spec.nodes.length : 0;
}

export interface RouteModeBadge {
  /** workflow = 已生成工作流图；strategy = 预设工作流模式暂无图；engine = 引擎模式。 */
  kind: 'workflow' | 'strategy' | 'engine';
  text: string;
  hover: string;
}

/**
 * 路由模式徽标（列表列与编辑器下拉共用；数据来自 GET /v1/admin/routes 的
 * strategy/workflow 字段自行解析）。
 */
export function routeModeBadge(
  r: { strategy: string | Strategy; workflow?: unknown },
  compact = false,
): RouteModeBadge {
  const st = normalizeStrategy(r.strategy);
  const meta = STRATEGY_META[st.type];
  const n = workflowNodeCount(r.workflow);
  if (r.workflow != null && n > 0) {
    return {
      kind: 'workflow',
      text: compact ? `工作流 ${n} 节点` : `工作流 · ${n} 节点`,
      hover: '已编排工作流图（节点图接管投递），点击进入工作流编辑器',
    };
  }
  if (isConvertibleType(st.type)) {
    return {
      kind: 'strategy',
      text: `策略·${meta.label}`,
      hover: `「${meta.label}」= 预设工作流：保存时自动生成工作流图；点击进入编辑器可生成或自建`,
    };
  }
  return {
    kind: 'engine',
    text: compact ? `引擎·${ENGINE_SHORT[st.type]}` : `引擎模式 · ${ENGINE_SHORT[st.type]}`,
    hover: `「${meta.label}」由策略引擎执行（含随机/定数语义），不生成工作流图；请在路由表单调整`,
  };
}

/** Go time.ParseDuration 的正时长子集（"5m" / "30s" / "1h30m" / "0"）。 */
const DURATION_RE = /^(?:0|\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h)(?:\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h))*)$/;
const HHMM_RE = /^(?:[01]?\d|2[0-3]):[0-5]\d$/;

/** 心智说明卡「不再显示」的 localStorage 键。 */
const MINDCARD_KEY = 'herald.strategy.mindcard.hidden';

function isType(t: unknown): t is StrategyType {
  return typeof t === 'string' && (STRATEGY_TYPES as string[]).includes(t);
}

/** 策略引用到的渠道 —— 与 core.Strategy.ReferencedChannels() 完全一致。 */
export function referencedChannels(s: Strategy): string[] {
  const seen = new Set<string>();
  const add = (ids: (string | undefined)[]) => {
    for (const id of ids) if (id) seen.add(id);
  };
  add(Object.keys(s.weights ?? {}));
  add([s.primary, ...(s.canary ?? [])]);
  for (const c of s.cases ?? []) add(c.channels ?? []);
  add(s.default_channels ?? []);
  add(s.order ?? []);
  return [...seen];
}

/**
 * 策略校验 —— 与 core.Strategy.Validate() + admin.validateRoute 的渠道绑定
 * 校验对齐，返回中文错误列表（空数组 = 通过）。
 */
export function validateStrategy(s: Strategy, boundIds: string[]): string[] {
  const errs: string[] = [];
  switch (s.type) {
    case 'weighted': {
      const entries = Object.entries(s.weights ?? {});
      if (entries.length === 0) errs.push('weighted 策略需要为至少一个渠道设置权重');
      for (const [ch, w] of entries) {
        if (!Number.isInteger(w) || w <= 0) errs.push(`权重必须是 > 0 的整数（${ch}=${w}）`);
      }
      break;
    }
    case 'canary': {
      if (!s.primary) errs.push('canary 策略需要选择主渠道 primary');
      if (!s.canary || s.canary.length === 0) errs.push('canary 策略需要至少一个灰度渠道');
      const p = s.percent ?? 0;
      if (!Number.isInteger(p) || p < 0 || p > 100) errs.push('percent 必须是 0-100 的整数');
      break;
    }
    case 'conditional': {
      const cases = Array.isArray(s.cases) ? s.cases : [];
      if (cases.length === 0) errs.push('conditional 策略至少需要一个条件分支 cases');
      cases.forEach((c, i) => {
        if (!c || !String(c.when ?? '').trim()) errs.push(`cases[${i}].when 条件表达式不能为空`);
        if (!c || !Array.isArray(c.channels) || c.channels.length === 0)
          errs.push(`cases[${i}].channels 分支渠道不能为空`);
      });
      break;
    }
    case 'quorum': {
      const k = s.k ?? 0;
      if (!Number.isInteger(k) || k < 0) errs.push('k 不能为负（0 = 全部成功才算成功）');
      break;
    }
    case 'failover':
    case 'fanout':
      break;
  }
  if (s.delay !== undefined && s.delay !== '') {
    if (s.delay.startsWith('-')) errs.push('delay 不能为负');
    else if (!DURATION_RE.test(s.delay)) errs.push('delay 时长格式如 "5m" / "30s" / "1h30m"');
  }
  if (s.dedup_window !== undefined && s.dedup_window !== '') {
    if (s.dedup_window.startsWith('-')) errs.push('dedup_window 不能为负');
    else if (!DURATION_RE.test(s.dedup_window)) errs.push('dedup_window 时长格式如 "5m" / "30s"');
  }
  const qh = s.quiet_hours;
  if (qh) {
    if (!HHMM_RE.test(qh.start ?? '')) errs.push('quiet_hours.start 需要 HH:MM 格式（如 22:00）');
    if (!HHMM_RE.test(qh.end ?? '')) errs.push('quiet_hours.end 需要 HH:MM 格式（如 08:00）');
    if (qh.behavior && qh.behavior !== 'hold') errs.push('quiet_hours.behavior 仅支持 hold');
  }
  const bound = new Set(boundIds);
  for (const ch of referencedChannels(s)) {
    if (!bound.has(ch)) errs.push('策略引用了未绑定的渠道 ' + ch + '（请在上方勾选绑定，或从策略中移除）');
  }
  return errs;
}

/**
 * 载入并回显现有策略（兼容旧的字符串 "fanout" 形式，与 core.ParseStrategy 一致），
 * 只保留当前类型 + 节流字段，保证表单往返序列化稳定。
 */
export function normalizeStrategy(raw: string | Strategy | undefined | null): Strategy {
  let s: Strategy;
  if (raw === undefined || raw === null || raw === '') {
    s = { type: 'fanout' };
  } else if (typeof raw === 'string') {
    const t = raw.trim();
    if (t.startsWith('{')) {
      try {
        s = JSON.parse(t) as Strategy;
      } catch {
        s = { type: 'fanout' };
      }
    } else {
      const type = t.replace(/^"+|"+$/g, '');
      s = isType(type) ? { type } : { type: 'fanout' };
    }
  } else {
    s = raw;
  }
  const type: StrategyType = isType(s.type) ? s.type : 'fanout';
  const out: Strategy = { type };
  switch (type) {
    case 'failover':
      out.order = (Array.isArray(s.order) ? s.order : []).filter((x) => x);
      break;
    case 'weighted': {
      const w: Record<string, number> = {};
      const src = s.weights && typeof s.weights === 'object' ? s.weights : {};
      for (const [ch, v] of Object.entries(src)) {
        const n = Math.round(Number(v));
        if (Number.isFinite(n)) w[ch] = n;
      }
      out.weights = w;
      break;
    }
    case 'canary':
      out.primary = s.primary ?? '';
      out.canary = (Array.isArray(s.canary) ? s.canary : []).filter((x) => x);
      out.percent = Math.round(Number(s.percent ?? 0)) || 0;
      break;
    case 'quorum':
      out.k = Math.round(Number(s.k ?? 0)) || 0;
      break;
    case 'conditional':
      out.cases = (Array.isArray(s.cases) ? s.cases : []).map((c) => ({
        when: String(c?.when ?? ''),
        channels: (Array.isArray(c?.channels) ? c.channels : []).filter((x) => x),
      }));
      out.default_channels = (Array.isArray(s.default_channels) ? s.default_channels : []).filter((x) => x);
      break;
    case 'fanout':
      break;
  }
  // —— 投递节流（与类型正交，policy-spec §4）——
  if (s.delay) out.delay = s.delay;
  if (s.dedup_window) out.dedup_window = s.dedup_window;
  if (s.dedup_key_expr) out.dedup_key_expr = s.dedup_key_expr;
  const qh = s.quiet_hours;
  if (qh && (qh.start || qh.end)) {
    out.quiet_hours = {
      start: qh.start ?? '',
      end: qh.end ?? '',
      behavior: 'hold',
      tz: qh.tz ?? '',
    };
  }
  return out;
}

/**
 * 序列化为严格符合 core.Strategy JSON 的对象：只输出当前类型的字段 +
 * 非空节流字段（空值/0 与 Go 的 omitempty 对齐，保证 载入→表单→序列化 稳定）。
 */
export function serializeStrategy(s: Strategy): Strategy {
  const out: Strategy = { type: isType(s.type) ? s.type : 'fanout' };
  switch (out.type) {
    case 'failover': {
      const order = Array.isArray(s.order) ? s.order.filter((x) => x) : [];
      if (order.length) out.order = [...order];
      break;
    }
    case 'weighted': {
      const w: Record<string, number> = {};
      const src = s.weights && typeof s.weights === 'object' ? s.weights : {};
      for (const [ch, v] of Object.entries(src)) {
        const n = Math.round(Number(v));
        if (n > 0) w[ch] = n;
      }
      if (Object.keys(w).length) out.weights = w;
      break;
    }
    case 'canary': {
      if (s.primary) out.primary = s.primary;
      const canary = Array.isArray(s.canary) ? s.canary.filter((x) => x) : [];
      if (canary.length) out.canary = [...canary];
      out.percent = Math.round(Number(s.percent ?? 0)) || 0;
      break;
    }
    case 'quorum': {
      const k = Math.round(Number(s.k ?? 0)) || 0;
      if (k > 0) out.k = k; // 0 = 全部成功才算成功，与 omitempty 一致省略
      break;
    }
    case 'conditional': {
      const cases = (Array.isArray(s.cases) ? s.cases : [])
        .filter((c) => c)
        .map((c) => ({
          when: String(c.when ?? ''),
          channels: (Array.isArray(c.channels) ? c.channels : []).filter((x) => x),
        }));
      if (cases.length) out.cases = cases;
      const def = (Array.isArray(s.default_channels) ? s.default_channels : []).filter((x) => x);
      if (def.length) out.default_channels = [...def];
      break;
    }
    case 'fanout':
      break;
  }
  if (s.delay) out.delay = s.delay;
  if (s.dedup_window) out.dedup_window = s.dedup_window;
  if (s.dedup_key_expr) out.dedup_key_expr = s.dedup_key_expr;
  const qh = s.quiet_hours;
  if (qh && qh.start && qh.end) {
    const next: NonNullable<Strategy['quiet_hours']> = { start: qh.start, end: qh.end, behavior: 'hold' };
    if (qh.tz) next.tz = qh.tz;
    out.quiet_hours = next;
  }
  return out;
}

/** 键序无关的紧凑序列化（用于 JSON 视图与表单值的等价比较）。 */
function canon(v: unknown): string {
  if (Array.isArray(v)) return '[' + v.map(canon).join(',') + ']';
  if (v && typeof v === 'object') {
    const o = v as Record<string, unknown>;
    return '{' + Object.keys(o).sort().map((k) => JSON.stringify(k) + ':' + canon(o[k])).join(',') + '}';
  }
  return JSON.stringify(v) ?? 'null';
}

// —— 子部件 ——

interface PickerProps {
  channels: Channel[];
  value: string[];
  onChange: (v: string[]) => void;
  emptyHint?: string;
}

/** 渠道芯片多选（只允许选已绑定渠道；引用了未绑定渠道时红字保留并提示）。 */
function ChannelPicker({ channels, value, onChange, emptyHint }: PickerProps) {
  const bound = new Set(channels.map((c) => c.id));
  const stale = value.filter((id) => !bound.has(id));
  const toggle = (id: string) => {
    onChange(value.includes(id) ? value.filter((x) => x !== id) : [...value, id]);
  };
  return (
    <div className="sb-pick">
      <div className="sb-chips">
        {channels.map((c) => (
          <button
            type="button"
            key={c.id}
            className={'sb-chip' + (value.includes(c.id) ? ' on' : '')}
            onClick={() => toggle(c.id)}
          >
            {c.name}
            <span className="sb-chip-id">{c.id}</span>
          </button>
        ))}
        {stale.map((id) => (
          <span key={id} className="sb-chip stale" title="该渠道不在当前绑定列表中，保存会被后端拒绝">
            {id} ⚠ 未绑定
          </span>
        ))}
        {channels.length === 0 && stale.length === 0 && (
          <span className="muted">{emptyHint ?? '暂无已绑定渠道，请先在上方勾选'}</span>
        )}
      </div>
    </div>
  );
}

interface BuilderProps {
  /** 当前路由已勾选绑定的渠道（channel_ids 对应的 Channel 列表）。 */
  channels: Channel[];
  value: Strategy;
  onChange: (s: Strategy) => void;
}

export function StrategyBuilder({ channels, value, onChange }: BuilderProps) {
  // 「预设策略 = 预编译工作流」心智说明卡：可关闭，关闭状态跨会话保留。
  const [mindHidden, setMindHidden] = useState(() => {
    try {
      return localStorage.getItem(MINDCARD_KEY) === '1';
    } catch {
      return false;
    }
  });
  const dismissMindcard = () => {
    setMindHidden(true);
    try {
      localStorage.setItem(MINDCARD_KEY, '1');
    } catch {
      /* 隐私模式等场景忽略 */
    }
  };

  // 「高级：JSON 视图」的编辑缓冲（双向同步：表单改 → 重写文本；文本合法 → 回写表单）。
  const [jsonText, setJsonText] = useState(() => JSON.stringify(value, null, 2));
  const [jsonErr, setJsonErr] = useState('');
  const sigRef = useRef(canon(value));

  const sig = canon(value);
  useEffect(() => {
    if (sig === sigRef.current) return;
    sigRef.current = sig;
    setJsonText((prev) => {
      try {
        if (canon(JSON.parse(prev)) === sig) return prev; // 等价则保留用户格式
      } catch {
        /* 上一份文本非法 → 用规范 JSON 覆盖 */
      }
      return JSON.stringify(value, null, 2);
    });
    setJsonErr('');
  }, [sig, value]);

  const boundIds = channels.map((c) => c.id);
  const boundSet = new Set(boundIds);
  const nameOf = (id: string) => channels.find((c) => c.id === id)?.name ?? id;
  const issues = validateStrategy(value, boundIds);

  /** 合并补丁；undefined 字段直接删除（与 Go omitempty 往返一致）。 */
  const update = (patch: Partial<Strategy>) => {
    onChange(JSON.parse(JSON.stringify({ ...value, ...patch })) as Strategy);
  };

  const switchType = (t: StrategyType) => {
    if (t === value.type) return;
    // 切换类型：清掉类型专属字段，保留投递节流（两者正交）。
    const next: Strategy = { type: t };
    if (value.delay) next.delay = value.delay;
    if (value.dedup_window) next.dedup_window = value.dedup_window;
    if (value.dedup_key_expr) next.dedup_key_expr = value.dedup_key_expr;
    if (value.quiet_hours) next.quiet_hours = value.quiet_hours;
    onChange(next);
  };

  const onJsonChange = (e: ChangeEvent<HTMLTextAreaElement>) => {
    const text = e.target.value;
    setJsonText(text);
    try {
      const parsed = JSON.parse(text) as unknown;
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
        setJsonErr('策略必须是 JSON 对象');
        return;
      }
      const obj = parsed as Record<string, unknown>;
      const t = obj.type ?? 'fanout';
      if (!isType(t)) {
        setJsonErr('未知的策略 type："' + String(t) + '"，可选：' + STRATEGY_TYPES.join(' / '));
        return;
      }
      setJsonErr('');
      onChange({ ...obj, type: t } as Strategy);
    } catch (err) {
      setJsonErr('JSON 语法错误：' + (err instanceof Error ? err.message : String(err)));
    }
  };

  // —— 各类型动态表单 ——

  const renderFanout = () => (
    <div className="sb-section">
      <div className="sb-hint">
        广播策略无需额外配置：消息将并行投递到全部 {channels.length} 个绑定渠道，互不影响；
        全部成功为 sent，部分成功为 partially_sent，全部失败为 failed。
      </div>
    </div>
  );

  const renderFailover = () => {
    const order = Array.isArray(value.order) ? value.order : [];
    const rest = channels.filter((c) => !order.includes(c.id));
    const move = (i: number, d: number) => {
      const next = [...order];
      const j = i + d;
      [next[i], next[j]] = [next[j], next[i]];
      update({ order: next });
    };
    return (
      <div className="sb-section">
        <label>渠道发送顺序（前一个彻底失败才发下一个）</label>
        {order.map((id, i) => {
          const bound = boundSet.has(id);
          return (
            <div className="sb-order-row" key={id + '@' + i}>
              <span className="sb-order-idx">{i + 1}</span>
              <span className={'sb-order-name' + (bound ? '' : ' stale')}>
                {bound ? nameOf(id) : id}
                <code>{id}</code>
              </span>
              {!bound && <span className="sb-stale">⚠ 未绑定</span>}
              <span className="sb-order-ops">
                <button type="button" className="mini" disabled={i === 0} onClick={() => move(i, -1)}>
                  ↑
                </button>
                <button
                  type="button"
                  className="mini"
                  disabled={i === order.length - 1}
                  onClick={() => move(i, 1)}
                >
                  ↓
                </button>
                <button
                  type="button"
                  className="mini danger"
                  onClick={() => update({ order: order.filter((_, x) => x !== i) })}
                >
                  ✕
                </button>
              </span>
            </div>
          );
        })}
        {order.length === 0 && (
          <div className="sb-hint">未配置顺序时，按路由绑定顺序串成备选链。</div>
        )}
        {rest.length > 0 && (
          <>
            <label>添加渠道（点击加入链尾）</label>
            <ChannelPicker
              channels={rest}
              value={[]}
              onChange={(v) => {
                const add = v.filter((id) => !order.includes(id));
                if (add.length) update({ order: [...order, ...add] });
              }}
            />
          </>
        )}
        <div className="sb-hint">
          只有链首就绪；前序渠道**彻底失败**（不可重试失败或尝试耗尽）才激活下一个；
          任一成功即抑制其余并判定消息 sent。
        </div>
      </div>
    );
  };

  const renderWeighted = () => {
    const weights = value.weights && typeof value.weights === 'object' ? value.weights : {};
    const staleIds = Object.keys(weights).filter((id) => !boundSet.has(id));
    const rows = [...boundIds, ...staleIds];
    const setW = (id: string, text: string) => {
      const next = { ...weights };
      if (text === '') delete next[id];
      else next[id] = Math.round(Number(text));
      update({ weights: next });
    };
    return (
      <div className="sb-section">
        <label>渠道权重（每条消息按权重随机命中一个渠道，跨消息分摊）</label>
        {rows.map((id) => {
          const bound = boundSet.has(id);
          return (
            <div className="sb-weight-row" key={id}>
              <span className="sb-w-name">
                {bound ? nameOf(id) : id}
                <code>{id}</code>
                {!bound && <span className="sb-stale">⚠ 未绑定</span>}
              </span>
              <input
                type="number"
                min={1}
                step={1}
                placeholder="权重"
                value={weights[id] ?? ''}
                onChange={(e) => setW(id, e.target.value)}
              />
            </div>
          );
        })}
        {rows.length === 0 && <div className="sb-hint">暂无渠道，请先在上方勾选绑定。</div>}
        <div className="sb-hint">
          权重必须 &gt; 0 的整数；留空的渠道不参与投递。权重按比例随机选一个渠道，
          被选中渠道不可用时会报错（不会静默换路）。
        </div>
      </div>
    );
  };

  const renderCanary = () => {
    const canary = Array.isArray(value.canary) ? value.canary : [];
    const primary = value.primary ?? '';
    const pct = value.percent ?? 0;
    const stalePrimary = primary && !boundSet.has(primary) ? primary : '';
    return (
      <div className="sb-section">
        <label>主渠道（大部分流量走这里）</label>
        <select value={primary} onChange={(e) => update({ primary: e.target.value })}>
          <option value="">— 选择主渠道 —</option>
          {stalePrimary && <option value={stalePrimary}>{stalePrimary}（⚠ 未绑定）</option>}
          {channels.map((c) => (
            <option key={c.id} value={c.id}>
              {c.name}（{c.id}）
            </option>
          ))}
        </select>
        <label>灰度渠道（percent% 的流量）</label>
        <ChannelPicker channels={channels} value={canary} onChange={(v) => update({ canary: v })} />
        <label>灰度比例</label>
        <div className="sb-slider-row">
          <input
            type="range"
            min={0}
            max={100}
            step={1}
            value={pct}
            onChange={(e) => update({ percent: Number(e.target.value) })}
          />
          <span className="sb-slider-val">{pct}%</span>
        </div>
        <div className="sb-hint">
          0% = 全部走主渠道，100% = 全部走灰度渠道；每条消息按比例随机二选一。
          灰度验证新渠道的标准姿势，配合条件路由可做"按租户灰度"。
        </div>
      </div>
    );
  };

  const renderQuorum = () => {
    const k = value.k ?? 0;
    return (
      <div className="sb-section">
        <label>成功数 k</label>
        <input
          type="number"
          min={0}
          step={1}
          value={k}
          onChange={(e) => update({ k: Math.max(0, Math.round(Number(e.target.value) || 0)) })}
        />
        <div className="sb-hint">
          k 个渠道成功即视为消息发送成功，未尝试的剩余任务会被抑制（suppressed）；
          0 = 全部渠道都成功才算成功（缺省）。当前绑定 {channels.length} 个渠道。
          适合"多通道到达其一即可"的强提醒。
        </div>
      </div>
    );
  };

  const renderConditional = () => {
    const cases = Array.isArray(value.cases) ? value.cases : [];
    const def = Array.isArray(value.default_channels) ? value.default_channels : [];
    const setCase = (i: number, patch: Partial<{ when: string; channels: string[] }>) => {
      update({ cases: cases.map((c, x) => (x === i ? { ...c, ...patch } : c)) });
    };
    const moveCase = (i: number, d: number) => {
      const next = [...cases];
      const j = i + d;
      [next[i], next[j]] = [next[j], next[i]];
      update({ cases: next });
    };
    return (
      <div className="sb-section">
        <label>条件分支（按序求值，首个为真的分支胜出）</label>
        {cases.map((c, i) => (
          <div className="sb-case-card" key={i}>
            <div className="sb-case-head">
              <span>分支 {i + 1}</span>
              <span className="sb-order-ops">
                <button type="button" className="mini" disabled={i === 0} onClick={() => moveCase(i, -1)}>
                  ↑
                </button>
                <button
                  type="button"
                  className="mini"
                  disabled={i === cases.length - 1}
                  onClick={() => moveCase(i, 1)}
                >
                  ↓
                </button>
                <button
                  type="button"
                  className="mini danger"
                  onClick={() => update({ cases: cases.filter((_, x) => x !== i) })}
                >
                  ✕
                </button>
              </span>
            </div>
            <label>条件表达式 when</label>
            <textarea
              rows={2}
              value={c.when}
              placeholder="如 priority == 'urgent' || payload.severity == 'P1'"
              onChange={(e) => setCase(i, { when: e.target.value })}
            />
            <label>命中后投递的渠道</label>
            <ChannelPicker channels={channels} value={c.channels} onChange={(v) => setCase(i, { channels: v })} />
          </div>
        ))}
        <button
          type="button"
          onClick={() => update({ cases: [...cases, { when: '', channels: [] }] })}
        >
          ＋ 添加条件分支
        </button>
        <label>兜底渠道（全部条件都不匹配时）</label>
        <ChannelPicker channels={channels} value={def} onChange={(v) => update({ default_channels: v })} />
        <div className="sb-hint">
          表达式可用变量：<code>payload</code>、<code>variables</code>、<code>priority</code>、<code>target</code>；
          示例：<code>priority == 'urgent' || payload.severity == 'P1'</code>。
          优先级路由就是它的特例。未设置兜底渠道时，全部条件都不匹配的消息将不投递任何渠道。
        </div>
      </div>
    );
  };

  const qh = value.quiet_hours;
  const renderThrottle = () => (
    <details className="sb-fold">
      <summary>高级：投递节流（与策略类型无关，可任意叠加）</summary>
      <div className="sb-fold-body">
        <div className="row">
          <div>
            <label>投递延迟 delay</label>
            <input
              value={value.delay ?? ''}
              placeholder="如 5m / 30s，留空不延迟"
              onChange={(e) => update({ delay: e.target.value || undefined })}
            />
          </div>
          <div>
            <label>去重窗口 dedup_window</label>
            <input
              value={value.dedup_window ?? ''}
              placeholder="如 5m，留空不去重"
              onChange={(e) => update({ dedup_window: e.target.value || undefined })}
            />
          </div>
          <div>
            <label>去重键表达式 dedup_key_expr</label>
            <input
              value={value.dedup_key_expr ?? ''}
              placeholder="如 payload.alert_id（缺省 route_id）"
              onChange={(e) => update({ dedup_key_expr: e.target.value || undefined })}
            />
          </div>
        </div>
        <div className="sb-hint">
          delay：全部投递自入队起延迟（与请求级 schedule_at 取较晚者）。
          dedup_window：同去重键在窗口内只放行首条，重复请求返回首条 message_id（deduped），不产生新投递。
        </div>
        <label className="sb-inline-label">
          <input
            type="checkbox"
            checked={!!qh}
            onChange={(e) =>
              update(
                e.target.checked
                  ? { quiet_hours: { start: '22:00', end: '08:00', behavior: 'hold', tz: '' } }
                  : { quiet_hours: undefined },
              )
            }
          />
          启用免打扰时段 quiet_hours
        </label>
        {qh && (
          <div className="row">
            <div>
              <label>开始 start（HH:MM）</label>
              <input
                value={qh.start}
                placeholder="22:00"
                onChange={(e) => update({ quiet_hours: { ...qh, start: e.target.value } })}
              />
            </div>
            <div>
              <label>结束 end（HH:MM）</label>
              <input
                value={qh.end}
                placeholder="08:00"
                onChange={(e) => update({ quiet_hours: { ...qh, end: e.target.value } })}
              />
            </div>
            <div>
              <label>时区 tz（可空）</label>
              <input
                value={qh.tz ?? ''}
                placeholder="Asia/Shanghai（缺省服务器时区）"
                onChange={(e) => update({ quiet_hours: { ...qh, tz: e.target.value } })}
              />
            </div>
            <div>
              <label>行为 behavior</label>
              <input value="hold（推迟到窗口结束放行）" disabled />
            </div>
          </div>
        )}
        <div className="sb-hint">
          免打扰窗口内到达的投递推迟到窗口结束放行（hold，当前唯一支持的行为）；可跨午夜。
        </div>
      </div>
    </details>
  );

  return (
    <div className="sb">
      <div className="sb-head">
        <h3>投递策略</h3>
        <span className="muted">决定消息发给哪些渠道、以什么规则投递（改策略只影响新消息）</span>
      </div>

      {!mindHidden && (
        <div className="sb-mindcard">
          <div className="sb-mindcard-head">
            <strong>预设策略 = 官方帮你编好的快捷工作流</strong>
            <button type="button" className="mini" title="不再显示" onClick={dismissMindcard}>
              ✕
            </button>
          </div>
          <p>
            投递模式分两组：<b>广播 / 备选链 / 条件分级</b>是「预设工作流」——保存即自动生成
            等价的投递流程图（与策略语义一致，节流仍生效），可在可视化编辑器里继续加条件/循环/延迟/AI；
            <b>加权分摊 / 灰度 / 定数成功</b>是「引擎模式」——由策略引擎执行（含随机/定数语义），
            不生成工作流图。想完全自由编排 → 保存后进工作流编辑器自建。
          </p>
          <div className="sb-mindcard-flows">
            <div>广播：触发 → 同时发 A ✓ + B ✓ → 结束</div>
            <div>备选链：发送 →❌→ 兜底 → 发备用 ✓→ 结束</div>
            <div>条件分级：判断 →✓命中 → 发 A ✓→ 结束（✗→ 兜底）</div>
          </div>
        </div>
      )}

      {/* 类型选择区改版为「投递模式」预设卡（与工作流预设库同一套心智）：
          分组标题/卡片副题用内联样式（routes.css 不在本文件所有权内，不改动）。 */}
      <div
        className="sb-mode-group"
        style={{ margin: '12px 0 6px', fontSize: 12, fontWeight: 700, color: 'var(--acc)' }}
      >
        投递模式 · 预设工作流（保存即生成工作流图）
      </div>
      <div className="sb-grid">
        {STRATEGY_TYPES.filter((t) => STRATEGY_META[t].mode === 'workflow').map((t) => (
          <button
            type="button"
            key={t}
            className={'sb-type-card' + (value.type === t ? ' on' : '')}
            onClick={() => switchType(t)}
          >
            <span className="sb-type-kind">预设工作流</span>
            <span className="sb-type-name">{STRATEGY_META[t].label}</span>
            <code className="sb-type-code">{t}</code>
            <span className="sb-type-desc">{STRATEGY_META[t].desc}</span>
            <span
              className="sb-type-sub"
              style={{ fontSize: 10, lineHeight: 1.5, color: 'var(--acc)', marginTop: 2 }}
            >
              {MODE_SUBTITLE.workflow}
            </span>
          </button>
        ))}
      </div>

      <div
        className="sb-mode-group"
        style={{ margin: '10px 0 6px', fontSize: 12, fontWeight: 700, color: 'var(--dim)' }}
      >
        投递模式 · 引擎模式（策略引擎执行，不生成工作流图）
      </div>
      <div className="sb-grid">
        {STRATEGY_TYPES.filter((t) => STRATEGY_META[t].mode === 'engine').map((t) => (
          <button
            type="button"
            key={t}
            className={'sb-type-card' + (value.type === t ? ' on' : '')}
            onClick={() => switchType(t)}
          >
            <span className="sb-type-kind">引擎模式</span>
            <span className="sb-type-name">{STRATEGY_META[t].label}</span>
            <code className="sb-type-code">{t}</code>
            <span className="sb-type-desc">{STRATEGY_META[t].desc}</span>
            <span
              className="sb-type-sub"
              style={{ fontSize: 10, lineHeight: 1.5, color: 'var(--dim)', marginTop: 2 }}
            >
              {MODE_SUBTITLE.engine}
            </span>
          </button>
        ))}
      </div>

      {issues.length > 0 && (
        <div className="sb-issues">
          {issues.map((x, i) => (
            <div key={i}>⚠ {x}</div>
          ))}
        </div>
      )}

      {value.type === 'fanout' && renderFanout()}
      {value.type === 'failover' && renderFailover()}
      {value.type === 'weighted' && renderWeighted()}
      {value.type === 'canary' && renderCanary()}
      {value.type === 'quorum' && renderQuorum()}
      {value.type === 'conditional' && renderConditional()}

      {renderThrottle()}

      <details className="sb-fold">
        <summary>高级：JSON 视图（与上方表单双向同步，供微调）</summary>
        <div className="sb-fold-body">
          <textarea
            className="sb-json"
            rows={12}
            spellCheck={false}
            value={jsonText}
            onChange={onJsonChange}
          />
          {jsonErr ? (
            <div className="err">{jsonErr}</div>
          ) : (
            <div className="sb-hint">
              直接编辑 JSON 会即时同步到表单；语法错误时表单保持上一份有效配置。
            </div>
          )}
        </div>
      </details>
    </div>
  );
}

export default StrategyBuilder;
