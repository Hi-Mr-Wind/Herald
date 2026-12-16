import { useCallback, useEffect, useState } from 'react';
import type { ChangeEvent } from 'react';
import { Link } from 'react-router-dom';
import { api } from '../api/client';
import type { SettingEntry } from '../api/types';
import { errOf } from '../lib/util';
import '../components/market.css';
import '../components/settings.css';

/** 设置项定义：键名与后端约定一致（internal/api normalizeSetting），def 为内置默认值。 */
interface FieldDef {
  key: string;
  label: string;
 desc: string;
  def: string;
  kind: 'int' | 'num' | 'select' | 'text' | 'bool';
  options?: string[];
  /** select 选项的展示文案（值仍是 options 原文）。 */
  labels?: Record<string, string>;
  min?: number;
  max?: number;
  /** min 为开区间（严格大于），如熔断冷却秒数需为正数。 */
  minExclusive?: boolean;
  placeholder?: string;
  /** 文本字段的联动校验（v=trim 后的值，all=当前全部值）。 */
  check?: (v: string, all: Record<string, string>) => string;
}

/** 保存/提示消息。 */
type Msg = { kind: 'ok' | 'bad'; text: string };

const CORE_FIELDS: FieldDef[] = [
  {
    key: 'breaker_failure_threshold',
    label: '熔断失败阈值',
    desc: '连续失败达到阈值后熔断该渠道，冷却期内拒发。',
    def: '5',
    kind: 'int',
    min: 1,
  },
  {
    key: 'breaker_cooldown_s',
    label: '熔断冷却秒数',
    desc: '熔断打开后的冷却秒数（可小数），冷却结束后进入半开试探自动恢复。',
    def: '30',
    kind: 'num',
    min: 0,
    minExclusive: true,
  },
  {
    key: 'rate_burst_default',
    label: '限流缺省突发',
    desc: '渠道未单独配置限流时的缺省突发容量（令牌桶上限）。',
    def: '100',
    kind: 'int',
    min: 1,
  },
  {
    key: 'log_level',
    label: '日志级别',
    desc: '运行日志的最低输出级别，保存后立即生效。',
    def: 'info',
    kind: 'select',
    options: ['debug', 'info', 'warn', 'error'],
    labels: {
      debug: 'debug —— 最详细',
      info: 'info —— 常规',
      warn: 'warn —— 警告',
      error: 'error —— 仅错误',
    },
  },
];

/** 告警联动：通知平台失败时给自己报警（死信堆积 / 失败率超阈值走告警路由）。 */
const ALERT_FIELDS: FieldDef[] = [
  {
    key: 'alert_enabled',
    label: '启用告警联动',
    desc: '启用后死信堆积 / 失败率超阈值自动走告警路由发通知。',
    def: 'false',
    kind: 'bool',
  },
  {
    key: 'alert_route_id',
    label: '告警路由 ID',
    desc: '告警消息走的路由 ID（空=不发）。',
    def: '',
    kind: 'text',
    placeholder: '如 default；留空表示不发告警',
  },
  {
    key: 'alert_dead_letter_threshold',
    label: '死信数阈值',
    desc: '窗口内死信数达到该值触发（0=关闭该条件）。',
    def: '5',
    kind: 'int',
    min: 0,
  },
  {
    key: 'alert_failure_rate_threshold',
    label: '失败率阈值（%）',
    desc: '窗口失败率百分比触发（0=关闭该条件）。',
    def: '30',
    kind: 'int',
    min: 0,
    max: 100,
  },
  {
    key: 'alert_window_minutes',
    label: '统计窗口（分钟）',
    desc: '死信数与失败率的统计窗口（分钟）。',
    def: '10',
    kind: 'int',
    min: 1,
  },
  {
    key: 'alert_cooldown_minutes',
    label: '告警冷却（分钟）',
    desc: '同类告警最短间隔（分钟），防刷屏（0=不抑制）。',
    def: '30',
    kind: 'int',
    min: 0,
  },
];

/** 数据保留策略：作用于消息历史与工作流运行记录，冷备/上传成功后才删除原数据。 */
const RETENTION_FIELDS: FieldDef[] = [
  {
    key: 'retention_action',
    label: '清理动作',
    desc: '超期数据的清理动作：删除 / 冷备归档（写 JSONL 文件）/ 上传（POST 到 URL）。',
    def: 'delete',
    kind: 'select',
    options: ['delete', 'archive', 'upload'],
    labels: {
      delete: 'delete —— 直接删除',
      archive: 'archive —— 冷备归档（JSONL）',
      upload: 'upload —— 上传（POST）',
    },
  },
  {
    key: 'retention_keep_days',
    label: '按时间保留（天）',
    desc: '按时间保留天数（0=不按时间）。',
    def: '30',
    kind: 'int',
    min: 0,
  },
  {
    key: 'retention_keep_count',
    label: '按条数保留（条）',
    desc: '按条数保留最新 N 条（0=不按条数）；两者都 0 = 不清理（安全默认）。',
    def: '0',
    kind: 'int',
    min: 0,
  },
  {
    key: 'retention_target',
    label: '清理目标',
    desc: '清理时忽略；冷备=目录路径；上传=URL。',
    def: '',
    kind: 'text',
    // 冷备/上传缺目标时后端会整轮跳过清理，这里提前拦下（对照 retention.readSettings）。
    check: (v, all) => {
      const action = all['retention_action'] ?? 'delete';
      if (action === 'archive') return v === '' ? '冷备动作需要填写目录路径' : '';
      if (action === 'upload') {
        if (v === '') return '上传动作需要填写 URL';
        return /^https?:\/\//i.test(v) ? '' : '需以 http:// 或 https:// 开头';
      }
      return '';
    },
  },
  {
    key: 'retention_interval_minutes',
    label: '检查周期（分钟）',
    desc: '保留策略的检查周期（分钟）。',
    def: '60',
    kind: 'int',
    min: 1,
  },
];

/** 全部设置项：分组渲染、按组保存。def 与后端 DefaultSettings 保持一致。 */
const ALL_FIELDS: FieldDef[] = [...CORE_FIELDS, ...ALERT_FIELDS, ...RETENTION_FIELDS];
const FIELD_BY_KEY: Record<string, FieldDef> = Object.fromEntries(ALL_FIELDS.map((f) => [f.key, f]));

/** retention_target 的 label / placeholder / desc / 置灰随 retention_action 联动。 */
function retentionTargetUi(action: string): {
  label: string;
  placeholder: string;
  desc: string;
  disabled: boolean;
} {
  switch (action) {
    case 'archive':
      return {
        label: '冷备目录路径',
        placeholder: '如 /data/herald/archive',
        desc: '冷备 JSONL 写入的目录路径（必填）。',
        disabled: false,
      };
    case 'upload':
      return {
        label: '上传 URL',
        placeholder: '如 https://example.com/ingest',
        desc: '接收 JSONL 的 POST URL（必填，需 http(s)）。',
        disabled: false,
      };
    default:
      return {
        label: '清理目标（清理时忽略）',
        placeholder: '清理删除无需目标',
        desc: '清理删除忽略此项；切换「清理动作」后再填写。',
        disabled: true,
      };
  }
}

/** MCP 端点开关的全局设置键；值为 "true"/"false"（后端 normalizeSetting 只收这两者，未设置=启用）。 */
const MCP_SETTING_KEY = 'mcp_enabled';

/** MCP 客户端配置示例（HTTP 形态；stdio 形态见 docs/mcp.md）。 */
const MCP_CONFIG = `{
  "mcpServers": {
    "herald": {
      "type": "http",
      "url": "http://localhost:8080/mcp",
      "headers": { "Authorization": "Bearer <API_KEY>" }
    }
  }
}`;

/** curl 示例：默认监听 :8080（config.toml 的 server.addr 可改），鉴权用 Bearer API Key。 */
const CURL_NOTIFY = `curl -X POST http://localhost:8080/v1/notify \\
  -H "Authorization: Bearer <API_KEY>" \\
  -H "Content-Type: application/json" \\
  -d '{"route_id":"<ROUTE_ID>","payload":{"title":"部署完成","content":"服务已上线"}}'`;

const CURL_MESSAGE = `curl http://localhost:8080/v1/messages/<MESSAGE_ID> \\
  -H "Authorization: Bearer <API_KEY>"`;

const CURL_APIKEYS = `curl http://localhost:8080/v1/admin/api-keys \\
  -H "Authorization: Bearer <API_KEY>"`;

// —— AI 模型（工作流 AI 生成的可选 LLM 后端）——

/** LLM 设置键（与后端 internal/api metrics.go 常量一致）。 */
const LLM_KEY_BASE = 'llm_base_url';
const LLM_KEY_SECRET = 'llm_api_key';
const LLM_KEY_TIMEOUT = 'llm_timeout_seconds';
const LLM_KEY_MODEL = 'llm_model';

/** 预置供应商：点选填充 base_url 与模型名（自定义项留空自行填写）。 */
const LLM_PRESETS = [
  {
    name: 'DeepSeek',
    base: 'https://api.deepseek.com',
    model: 'deepseek-flash',
    note: '云端 · 需要 API Key（platform.deepseek.com 创建）',
  },
  {
    name: 'Ollama（本地）',
    base: 'http://127.0.0.1:11434/v1',
    model: 'qwen2.5:14b',
    note: '本地运行 · 无需 API Key',
  },
  {
    name: 'OpenAI 兼容自定义',
    base: '',
    model: '',
    note: '任意 OpenAI 兼容端点（vLLM / LM Studio / One-API…），点选后自行填写',
  },
];

/** POST /v1/admin/llm/test 响应（internal/api workflow.go llmTestResult）。 */
interface LLMTestResult {
  ok: boolean;
  model: string;
  latency_ms: number;
  error?: string;
}

/** 设置值 → 布尔：兼容 true/false/on/off/1/0/yes/no（后端只写 "true"/"false"，未设置=启用）。 */
function parseOnOff(v: string | undefined): boolean {
  const s = (v ?? '').trim().toLowerCase();
  return !['false', 'off', '0', 'no'].includes(s);
}

/** 落库值归一：bool → "true"/"false"，select 小写，其余 trim（与后端 normalizeSetting 同口径）。 */
function normalizeStored(f: FieldDef, raw: string): string {
  const s = raw.trim();
  if (f.kind === 'bool') return parseOnOff(s) ? 'true' : 'false';
  if (f.kind === 'select') return s.toLowerCase();
  return s;
}

/** 单字段完整校验（保存时口径）：int 整数+上下界、num 数字（可小数）+上下界、select 选项、bool 取值、text 联动 check。 */
function fieldError(f: FieldDef, v: string, all: Record<string, string>): string {
  const t = (v ?? '').trim();
  switch (f.kind) {
    case 'int': {
      if (t === '' || !/^-?\d+$/.test(t)) return '请输入整数';
      const n = Number(t);
      if (f.min != null && (f.minExclusive ? n <= f.min : n < f.min)) {
        return f.minExclusive ? '需大于 ' + f.min : '不能小于 ' + f.min;
      }
      if (f.max != null && n > f.max) return '不能大于 ' + f.max;
      return '';
    }
    case 'num': {
      if (t === '' || !/^-?\d+(\.\d+)?$/.test(t)) return '请输入数字（可小数）';
      const n = Number(t);
      if (f.min != null && (f.minExclusive ? n <= f.min : n < f.min)) {
        return f.minExclusive ? '需大于 ' + f.min : '不能小于 ' + f.min;
      }
      if (f.max != null && n > f.max) return '不能大于 ' + f.max;
      return '';
    }
    case 'select':
      return t === '' ? '请选择' : f.options && !f.options.includes(t) ? '取值无效，请重新选择' : '';
    case 'bool':
      return t === 'true' || t === 'false' ? '' : '取值无效';
    case 'text':
      return f.check ? f.check(t, all) : '';
    default:
      return '';
  }
}

/** select 选项：后端历史值不在选项表时补在最前，避免下拉显示空白。 */
function selectOptions(f: FieldDef, v: string): string[] {
  const opts = f.options ?? [];
  return v && !opts.includes(v) ? [v, ...opts] : opts;
}

/** 全局设置：熔断 / 限流 / 日志 + 告警联动 + 数据保留 + MCP 端点 + API 接入说明。
 *  每卡独立保存、独立状态（互不串扰）；保存即热生效，不做整表重载以免覆盖其他卡未保存的编辑。 */
export default function Settings() {
  const [values, setValues] = useState<Record<string, string>>(() => {
    const v: Record<string, string> = {};
    for (const f of ALL_FIELDS) v[f.key] = f.def;
    return v;
  });
  // 最近一次加载/保存成功的值快照：与 values 对比得出「未保存」徽标。
  const [savedValues, setSavedValues] = useState<Record<string, string>>(() => {
    const v: Record<string, string> = {};
    for (const f of ALL_FIELDS) v[f.key] = f.def;
    return v;
  });
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState('');
  // 每卡独立的保存状态与结果消息，多卡各自保存时互不串扰。
  const [saving, setSaving] = useState<Record<string, boolean>>({});
  const [groupMsg, setGroupMsg] = useState<Record<string, Msg | undefined>>({});
  // 输入过程提示（非法字符拦截）与「已失焦 / 已尝试保存」标记（控制空值错误的显示时机）。
  const [hints, setHints] = useState<Record<string, string>>({});
  const [touched, setTouched] = useState<Set<string>>(() => new Set<string>());
  const [attempted, setAttempted] = useState<Record<string, boolean>>({});

  // —— MCP 端点开关（全局设置键 mcp_enabled）——
  const [mcpEnabled, setMcpEnabled] = useState(true); // 待保存的编辑值；后端默认：未设置=启用
  const [mcpSaved, setMcpSaved] = useState<boolean | null>(null); // 已保存值；null=未设置过（按默认启用）
  const [mcpSaving, setMcpSaving] = useState(false);
  const [mcpMsg, setMcpMsg] = useState<Msg | undefined>();

  // —— AI 模型（llm_base_url / llm_api_key / llm_model）——
  const [llmBase, setLlmBase] = useState('');
  const [llmModel, setLlmModel] = useState('');
  const [llmTimeout, setLlmTimeout] = useState('300');
  const [llmSavedTimeout, setLlmSavedTimeout] = useState('300');
  const [llmKeyInput, setLlmKeyInput] = useState(''); // 新 Key 输入（不回显已保存 Key）
  const [llmKeyClear, setLlmKeyClear] = useState(false); // 显式清除已保存 Key（保存生效）
  const [llmKeyMasked, setLlmKeyMasked] = useState(''); // 已保存 Key 打码形态（****+末4位）
  const [llmSavedBase, setLlmSavedBase] = useState('');
  const [llmSavedModel, setLlmSavedModel] = useState('');
  const [llmSaving, setLlmSaving] = useState(false);
  const [llmMsg, setLlmMsg] = useState<Msg | undefined>();
  const [llmTesting, setLlmTesting] = useState(false);
  const [llmTestMsg, setLlmTestMsg] = useState<Msg | undefined>();

  /** 载入全部设置：GET 恒返回全量键（缺失键由后端补默认值），bool / select 归一后写入表单。 */
  const load = useCallback(async () => {
    setLoading(true);
    try {
      const data = await api.get<{ settings: SettingEntry[] }>('/v1/admin/settings');
      const merged: Record<string, string> = {};
      for (const f of ALL_FIELDS) merged[f.key] = f.def;
      let mcp: boolean | null = null;
      let llmBaseV = '';
      let llmModelV = '';
      let llmKeyV = '';
      let llmTimeoutV = '300';
      for (const s of data.settings ?? []) {
        if (!s) continue;
        if (s.key in merged) {
          merged[s.key] = normalizeStored(FIELD_BY_KEY[s.key], String(s.value ?? ''));
        } else if (s.key === MCP_SETTING_KEY) {
          mcp = parseOnOff(s.value);
        } else if (s.key === LLM_KEY_BASE) {
          llmBaseV = String(s.value ?? '').trim();
        } else if (s.key === LLM_KEY_MODEL) {
          llmModelV = String(s.value ?? '').trim();
        } else if (s.key === LLM_KEY_SECRET) {
          llmKeyV = String(s.value ?? '');
        } else if (s.key === LLM_KEY_TIMEOUT) {
          llmTimeoutV = String(s.value ?? '').trim() || '300';
        }
      }
      setValues(merged);
      setSavedValues(merged);
      setMcpSaved(mcp);
      setMcpEnabled(mcp ?? true);
      setLlmBase(llmBaseV);
      setLlmSavedBase(llmBaseV);
      setLlmModel(llmModelV);
      setLlmSavedModel(llmModelV);
      setLlmTimeout(llmTimeoutV);
      setLlmSavedTimeout(llmTimeoutV);
      setLlmKeyMasked(llmKeyV);
      setLlmKeyInput('');
      setLlmKeyClear(false);
      setLlmMsg(undefined);
      setLlmTestMsg(undefined);
      setHints({});
      setTouched(new Set<string>());
      setAttempted({});
      setGroupMsg({});
      setLoadError('');
    } catch (e) {
      setLoadError(errOf(e));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  function markTouched(key: string) {
    setTouched((prev) => {
      if (prev.has(key)) return prev;
      const n = new Set(prev);
      n.add(key);
      return n;
    });
  }

  function setValue(key: string, v: string) {
    setValues((prev) => ({ ...prev, [key]: v }));
    // 清掉该键的拦截提示；换清理动作时同步把「清理目标」标为已触碰（联动必填提示即时出现）。
    setHints((prev) => {
      if (!(key in prev)) return prev;
      const n = { ...prev };
      delete n[key];
      return n;
    });
    if (key === 'retention_action') markTouched('retention_target');
  }

  /** 数字输入：非法字符直接拦截不落值并提示；合法值即时校验上下界。 */
  function onNumInput(f: FieldDef, e: ChangeEvent<HTMLInputElement>) {
    const raw = e.target.value;
    const shape = f.kind === 'int' ? /^-?\d*$/ : /^-?\d*(\.\d*)?$/;
    if (e.target.validity.badInput || (raw !== '' && !shape.test(raw))) {
      setHints((prev) => ({
        ...prev,
        [f.key]: f.kind === 'int' ? '只能输入整数' : '只能输入数字（可小数）',
      }));
      return; // 拦截：不更新值，输入框回显原值
    }
    setValue(f.key, raw);
  }

  /** 当前字段应展示的错误：真实校验错误（空值错误需已失焦或已尝试保存）优先，其次拦截提示。 */
  function displayError(f: FieldDef, group: string): string {
    const v = values[f.key] ?? '';
    const err = fieldError(f, v, values);
    if (err) {
      const blank = v.trim() === '';
      if (!blank || touched.has(f.key) || attempted[group]) return err;
    }
    return hints[f.key] ?? '';
  }

  /** 保存一组设置项：PUT /v1/admin/settings 只写本组键（部分更新）。
   *  成功后不整表重载——避免把其他卡未保存的编辑覆盖掉，也避免并发保存时的读旧值竞态；如需与他人改动对齐用页头「重新加载」。 */
  async function saveGroup(group: string, fields: FieldDef[]) {
    setAttempted((prev) => ({ ...prev, [group]: true }));
    // 保存时以实际值口径重判，清掉本组输入过程中的拦截提示，避免残留误导。
    setHints((prev) => {
      const n = { ...prev };
      for (const f of fields) delete n[f.key];
      return n;
    });
    const hasErr = fields.some((f) => fieldError(f, values[f.key] ?? '', values) !== '');
    if (hasErr) {
      setGroupMsg((prev) => ({ ...prev, [group]: { kind: 'bad', text: '请先修正标红的设置项' } }));
      return;
    }
    setSaving((prev) => ({ ...prev, [group]: true }));
    setGroupMsg((prev) => ({ ...prev, [group]: undefined }));
    try {
      const trimmed: Record<string, string> = {};
      for (const f of fields) trimmed[f.key] = (values[f.key] ?? '').trim();
      const settings: SettingEntry[] = fields.map((f) => ({ key: f.key, value: trimmed[f.key] }));
      await api.put('/v1/admin/settings', { settings });
      setValues((prev) => ({ ...prev, ...trimmed }));
      setSavedValues((prev) => ({ ...prev, ...trimmed }));
      setGroupMsg((prev) => ({ ...prev, [group]: { kind: 'ok', text: '已保存，热生效' } }));
    } catch (e) {
      setGroupMsg((prev) => ({ ...prev, [group]: { kind: 'bad', text: '保存失败：' + errOf(e) } }));
    } finally {
      setSaving((prev) => ({ ...prev, [group]: false }));
    }
  }

  /** 保存 MCP 开关：只写 mcp_enabled 一个键（值 "true"/"false"），成功后徽标同步为已保存状态。 */
  async function saveMcp() {
    setMcpSaving(true);
    setMcpMsg(undefined);
    try {
      await api.put('/v1/admin/settings', {
        settings: [{ key: MCP_SETTING_KEY, value: mcpEnabled ? 'true' : 'false' }],
      });
      setMcpSaved(mcpEnabled);
      setMcpMsg({ kind: 'ok', text: mcpEnabled ? '已保存：MCP 端点已启用' : '已保存：MCP 端点已停用' });
    } catch (e) {
      setMcpMsg({ kind: 'bad', text: '保存失败：' + errOf(e) });
    } finally {
      setMcpSaving(false);
    }
  }

  /** 保存 AI 模型卡：写 llm_base_url/llm_model，Key 按 x-secret 语义处理——
   *  空输入=保持已保存 Key 不覆盖（不发该键）；输入新值=更新；「清除」后才显式写空。
   *  PUT 响应恒含全量键（Key 已打码），直接回写打码快照，无需整表重载。 */
  async function saveLLM() {
    const base = llmBase.trim();
    const model = llmModel.trim();
    const timeout = llmTimeout.trim() || '300';
    if (base !== '' && !/^https?:\/\//i.test(base)) {
      setLlmMsg({ kind: 'bad', text: 'Base URL 需以 http:// 或 https:// 开头' });
      return;
    }
    if (!/^\d+$/.test(timeout)) {
      setLlmMsg({ kind: 'bad', text: '生成超时需为整数秒（0=用内置缺省 300）' });
      return;
    }
    setLlmSaving(true);
    setLlmMsg(undefined);
    try {
      const settings: SettingEntry[] = [
        { key: LLM_KEY_BASE, value: base },
        { key: LLM_KEY_MODEL, value: model },
        { key: LLM_KEY_TIMEOUT, value: timeout },
      ];
      if (llmKeyClear) {
        settings.push({ key: LLM_KEY_SECRET, value: '' });
      } else if (llmKeyInput.trim() !== '') {
        settings.push({ key: LLM_KEY_SECRET, value: llmKeyInput.trim() });
      }
      const res = await api.put<{ settings: SettingEntry[] }>('/v1/admin/settings', { settings });
      const byKey = new Map((res.settings ?? []).map((s) => [s.key, String(s.value ?? '')]));
      setLlmBase(byKey.get(LLM_KEY_BASE) ?? base);
      setLlmSavedBase(byKey.get(LLM_KEY_BASE) ?? base);
      setLlmModel(byKey.get(LLM_KEY_MODEL) ?? model);
      setLlmSavedModel(byKey.get(LLM_KEY_MODEL) ?? model);
      setLlmTimeout(byKey.get(LLM_KEY_TIMEOUT) ?? timeout);
      setLlmSavedTimeout(byKey.get(LLM_KEY_TIMEOUT) ?? timeout);
      setLlmKeyMasked(byKey.get(LLM_KEY_SECRET) ?? '');
      setLlmKeyInput('');
      setLlmKeyClear(false);
      setLlmMsg({ kind: 'ok', text: '已保存，热生效' });
    } catch (e) {
      setLlmMsg({ kind: 'bad', text: '保存失败：' + errOf(e) });
    } finally {
      setLlmSaving(false);
    }
  }

  /** 测试连接：POST /v1/admin/llm/test —— 发最小 chat 请求（max_tokens=1，10s 超时）
   *  验证 /chat/completions 连通性（不做 DSL 校验）。请求体带表单当前值（未保存也可测）；
   *  Key 为空 / 打码形态时后端回退已保存的 Key。 */
  async function testLLM() {
    setLlmTesting(true);
    setLlmTestMsg(undefined);
    try {
      const res = await api.post<LLMTestResult>('/v1/admin/llm/test', {
        base_url: llmBase.trim(),
        api_key: llmKeyClear ? '' : llmKeyInput.trim(),
        model: llmModel.trim(),
      });
      if (res.ok) {
        setLlmTestMsg({ kind: 'ok', text: `连接成功 · ${res.model} · ${res.latency_ms}ms` });
      } else {
        setLlmTestMsg({ kind: 'bad', text: `连接失败：${res.error ?? '未知错误'}` });
      }
    } catch (e) {
      setLlmTestMsg({ kind: 'bad', text: '测试失败：' + errOf(e) });
    } finally {
      setLlmTesting(false);
    }
  }

  /** 卡头状态徽标：保存中 / 保存失败 / 未保存 / 已保存 / 热生效（初始）。 */
  function groupBadge(group: string, fields: FieldDef[]) {
    if (loading) return <span className="pill mk-pill-default">加载中…</span>;
    if (saving[group]) return <span className="pill info">保存中…</span>;
    const m = groupMsg[group];
    if (m && m.kind === 'bad') return <span className="pill bad">保存失败</span>;
    const dirty = fields.some((f) => (values[f.key] ?? '') !== (savedValues[f.key] ?? ''));
    if (dirty) return <span className="pill mid">未保存</span>;
    if (m && m.kind === 'ok') return <span className="pill ok">已保存</span>;
    return <span className="pill info">热生效</span>;
  }

  /** 单个设置项控件：select / text / bool 开关 / number。retention_target 的 label、placeholder、desc、置灰随清理动作联动。 */
  function renderField(f: FieldDef, group: string) {
    const dyn = f.key === 'retention_target' ? retentionTargetUi(values.retention_action ?? 'delete') : null;
    const disabled = loading || !!saving[group] || (dyn ? dyn.disabled : false);
    const err = displayError(f, group);
    const isDefault = !loading && (values[f.key] ?? '') === f.def;
    return (
      <div className={'set-field' + (err ? ' invalid' : '')} key={f.key}>
        <div className="set-head">
          <label htmlFor={'set-' + f.key}>{dyn ? dyn.label : f.label}</label>
          {isDefault ? (
            <span className="pill mk-pill-default" title="与内置默认值一致">
              默认值
            </span>
          ) : null}
        </div>
        <div className="set-desc">{dyn ? dyn.desc : f.desc}</div>
        {f.kind === 'select' ? (
          <select
            id={'set-' + f.key}
            value={values[f.key]}
            disabled={disabled}
            onChange={(e) => setValue(f.key, e.target.value)}
          >
            {selectOptions(f, values[f.key]).map((o) => (
              <option key={o} value={o}>
                {f.labels?.[o] ?? o}
              </option>
            ))}
          </select>
        ) : f.kind === 'text' ? (
          <input
            id={'set-' + f.key}
            type="text"
            placeholder={dyn ? dyn.placeholder : f.placeholder}
            value={values[f.key]}
            disabled={disabled}
            onChange={(e) => setValue(f.key, e.target.value)}
            onBlur={() => markTouched(f.key)}
          />
        ) : f.kind === 'bool' ? (
          <label className="set-bool-row">
            <input
              type="checkbox"
              checked={parseOnOff(values[f.key])}
              disabled={disabled}
              onChange={(e) => setValue(f.key, e.target.checked ? 'true' : 'false')}
            />
            {parseOnOff(values[f.key]) ? '已启用' : '已停用'}
          </label>
        ) : (
          <input
            id={'set-' + f.key}
            type="number"
            inputMode="numeric"
            min={f.min}
            max={f.max}
            step={f.kind === 'num' ? 'any' : 1}
            value={values[f.key]}
            disabled={disabled}
            onChange={(e) => onNumInput(f, e)}
            onBlur={() => markTouched(f.key)}
          />
        )}
        {err ? <div className="set-err">{err}</div> : null}
      </div>
    );
  }

  /** 一张设置卡：统一头部（标题 + 一句副题 + 右侧状态徽标/保存按钮），卡内独立保存结果行 + 字段栅格。 */
  function renderCard(group: string, title: string, sub: string, fields: FieldDef[]) {
    const gm = groupMsg[group];
    return (
      <div className="card" key={group}>
        <div className="set-card-head">
          <div className="set-card-title">
            <h2>{title}</h2>
            <div className="set-sub">{sub}</div>
          </div>
          <div className="set-card-act">
            {groupBadge(group, fields)}
            <button
              className="primary"
              disabled={loading || !!saving[group]}
              onClick={() => void saveGroup(group, fields)}
            >
              {saving[group] ? '保存中…' : '保存'}
            </button>
          </div>
        </div>
        {gm ? (
          <div className="set-msg">
            <span className={'pill ' + gm.kind}>{gm.text}</span>
          </div>
        ) : null}
        <div className="set-grid">{fields.map((f) => renderField(f, group))}</div>
      </div>
    );
  }

  // MCP 卡：已保存状态徽标（保存后同步）+ 未保存提示。
  const mcpSavedEff = mcpSaved ?? true;
  const mcpDirty = mcpEnabled !== mcpSavedEff;

  // AI 模型卡：已保存 Base + 模型均非空才算已配置（与后端 gen.LLMConfig.Configured 同口径）。
  const llmConfigured = llmSavedBase !== '' && llmSavedModel !== '';
  const llmDirty =
    llmBase.trim() !== llmSavedBase || llmModel.trim() !== llmSavedModel || llmTimeout.trim() !== llmSavedTimeout || llmKeyInput.trim() !== '' || llmKeyClear;

  return (
    <div>
      <div className="page-title">
        设置<small>全局运行参数 · 告警联动 · 数据保留 · AI 模型 · MCP / API 接入</small>
      </div>
      <div className="set-page-note">
        <span className="muted">
          全局设置保存即热生效（无需重启）；API 接入示例见 <code>docs/integration.md</code>。
        </span>
        <div className="spacer" />
        <button disabled={loading} onClick={() => void load()}>
          {loading ? '加载中…' : '重新加载'}
        </button>
      </div>
      {loadError && (
        <div className="msg">
          <span className="pill bad">
            加载设置失败：{loadError}（表单暂显内置默认值，请「重新加载」确认后再保存）
          </span>
        </div>
      )}

      <div className="set-stack">
        {/* —— 1. 全局设置：熔断 / 限流 / 日志（日常用得最多，置顶）—— */}
        {renderCard(
          'core',
          '全局设置（熔断 / 限流 / 日志）',
          '渠道未单独配置时的保护参数与运行日志级别，保存即热生效。',
          CORE_FIELDS,
        )}

        {/* —— 2. 告警联动 —— */}
        {renderCard(
          'alert',
          '告警联动',
          '通知平台自身故障时给自己报警：死信堆积 / 失败率超阈值走告警路由。',
          ALERT_FIELDS,
        )}

        {/* —— 3. 数据保留 —— */}
        {renderCard(
          'retention',
          '数据保留',
          '消息历史与运行记录的保留清理；冷备 / 上传成功后才删除原数据。',
          RETENTION_FIELDS,
        )}

        {/* —— 4. MCP 端点 —— */}
        <div className="card">
          <div className="set-card-head">
            <div className="set-card-title">
              <h2>MCP 端点</h2>
              <div className="set-sub">
                AI 助手经 MCP 协议管理平台的 HTTP 端点；工具清单见 <code>docs/mcp.md</code>。
              </div>
            </div>
            <div className="set-card-act">
              {mcpSaving ? (
                <span className="pill info">保存中…</span>
              ) : (
                <span className={'pill ' + (mcpSavedEff ? 'ok' : 'mid')}>
                  {mcpSavedEff ? '已启用' : '已停用'}
                </span>
              )}
              {!mcpSaving && mcpDirty ? <span className="pill mid">未保存</span> : null}
              {!mcpSaving && !mcpDirty && mcpSaved === null ? (
                <span className="pill mk-pill-default" title="与内置默认值一致">
                  默认值
                </span>
              ) : null}
              <button className="primary" disabled={loading || mcpSaving} onClick={() => void saveMcp()}>
                {mcpSaving ? '保存中…' : '保存'}
              </button>
            </div>
          </div>
          {mcpMsg ? (
            <div className="set-msg">
              <span className={'pill ' + mcpMsg.kind}>{mcpMsg.text}</span>
            </div>
          ) : null}
          <label className="set-bool-row">
            <input
              type="checkbox"
              checked={mcpEnabled}
              disabled={loading || mcpSaving}
              onChange={(e) => setMcpEnabled(e.target.checked)}
            />
            启用 MCP 端点
          </label>
          <div className="muted">
            端点 <code>POST /mcp</code>（Bearer = API Key），供 AI 助手（MCP 协议）管理平台；
            关闭后 MCP 请求返回 503，保存即生效。
          </div>
          <span className="mk-curl-label">HTTP 客户端配置示例（stdio 形态见 docs/mcp.md）</span>
          <pre className="out">{MCP_CONFIG}</pre>
          <div className="set-foot">
            <span className="muted">
              写入全局设置键 <code>{MCP_SETTING_KEY}</code>（true / false），保存即热生效。
            </span>
          </div>
        </div>

        {/* —— 5. AI 模型（工作流 AI 生成的可选 LLM 后端）—— */}
        <div className="card">
          <div className="set-card-head">
            <div className="set-card-title">
              <h2>AI 模型</h2>
              <div className="set-sub">
                OpenAI 兼容接口；工作流编辑器「AI 生成」在配置后可选模型生成（未配置时为规则模板生成）。
                逐步接入见 <code>docs/ai.md</code>。
              </div>
            </div>
            <div className="set-card-act">
              {llmSaving ? (
                <span className="pill info">保存中…</span>
              ) : (
                <span className={'pill ' + (llmConfigured ? 'ok' : 'mk-pill-default')}>
                  {llmConfigured ? '已配置' : '未配置'}
                </span>
              )}
              {!llmSaving && llmDirty ? <span className="pill mid">未保存</span> : null}
              <button disabled={loading || llmTesting} onClick={() => void testLLM()}>
                {llmTesting ? '测试中…' : '测试连接'}
              </button>
              <button className="primary" disabled={loading || llmSaving} onClick={() => void saveLLM()}>
                {llmSaving ? '保存中…' : '保存'}
              </button>
            </div>
          </div>
          {llmMsg ? (
            <div className="set-msg">
              <span className={'pill ' + llmMsg.kind}>{llmMsg.text}</span>
            </div>
          ) : null}
          <div className="set-presets">
            <span className="muted">一键填充：</span>
            {LLM_PRESETS.map((p) => (
              <button
                type="button"
                key={p.name}
                title={p.note}
                disabled={loading || llmSaving}
                onClick={() => {
                  setLlmBase(p.base);
                  setLlmModel(p.model);
                  setLlmTestMsg(undefined);
                }}
              >
                {p.name}
              </button>
            ))}
            <span className="muted">点选填充 Base URL 与模型名；自定义端点请自行修改</span>
          </div>
          <div className="set-grid">
            <div className="set-field">
              <div className="set-head">
                <label htmlFor="set-llm-base">Base URL</label>
              </div>
              <div className="set-desc">OpenAI 兼容 API 基地址（/chat/completions 自动拼接）。</div>
              <input
                id="set-llm-base"
                type="text"
                placeholder="https://api.deepseek.com 或 http://127.0.0.1:11434/v1"
                value={llmBase}
                disabled={loading || llmSaving}
                onChange={(e) => {
                  setLlmBase(e.target.value);
                  setLlmTestMsg(undefined);
                }}
              />
            </div>
            <div className="set-field">
              <div className="set-head">
                <label htmlFor="set-llm-key">API Key</label>
              </div>
              <div className="set-desc">
                {llmKeyClear
                  ? '保存后清除已保存的 Key（点「撤销清除」可反悔）。'
                  : llmKeyMasked
                    ? `已保存：${llmKeyMasked}（打码显示）；留空保存 = 保持不变，输入新值 = 更新。`
                    : '未设置（本地 LLM 可留空）；留空保存 = 保持不变。'}
              </div>
              <div className="set-secret-row">
                <input
                  id="set-llm-key"
                  type="password"
                  autoComplete="off"
                  placeholder={llmKeyClear ? '保存后清除' : llmKeyMasked || '未设置（本地 LLM 可留空）'}
                  value={llmKeyInput}
                  disabled={loading || llmSaving || llmKeyClear}
                  onChange={(e) => {
                    setLlmKeyInput(e.target.value);
                    setLlmKeyClear(false);
                    setLlmTestMsg(undefined);
                  }}
                />
                {llmKeyMasked || llmKeyInput ? (
                  <button
                    type="button"
                    className="danger"
                    disabled={loading || llmSaving}
                    onClick={() => {
                      setLlmKeyClear(!llmKeyClear);
                      setLlmKeyInput('');
                    }}
                  >
                    {llmKeyClear ? '撤销清除' : '清除'}
                  </button>
                ) : null}
              </div>
            </div>
            <div className="set-field">
              <div className="set-head">
                <label htmlFor="set-llm-model">模型名</label>
              </div>
              <div className="set-desc">模型 ID（与 base_url 的服务一致；Base 与模型都填写后才启用 AI 生成）。</div>
              <input
                id="set-llm-model"
                type="text"
                placeholder="deepseek-flash / qwen2.5:14b"
                value={llmModel}
                disabled={loading || llmSaving}
                onChange={(e) => {
                  setLlmModel(e.target.value);
                  setLlmTestMsg(undefined);
                }}
              />
            </div>
            <div className="set-field">
              <div className="set-head">
                <label htmlFor="set-llm-timeout">生成超时（秒）</label>
              </div>
              <div className="set-desc">智能体回路总预算；复杂编排或思考型模型调大（0=用内置缺省 300）。</div>
              <input
                id="set-llm-timeout"
                type="number"
                min={0}
                step={30}
                value={llmTimeout}
                disabled={loading || llmSaving}
                onChange={(e) => {
                  setLlmTimeout(e.target.value);
                  setLlmTestMsg(undefined);
                }}
              />
            </div>
          </div>
          {llmTestMsg ? (
            <div className="set-msg">
              <span className={'pill ' + llmTestMsg.kind}>{llmTestMsg.text}</span>
            </div>
          ) : null}
          <div className="set-foot">
            <span className="muted">
              写入全局设置键 <code>llm_base_url</code> / <code>llm_api_key</code> / <code>llm_model</code>；
              Key 只存设置表、读取打码显示（****+末4位），留空保存 = 不覆盖已保存的 Key；请求只发往你配置的
              base_url。「测试连接」发最小 chat 请求（max_tokens=1，10s 超时）验证连通性，不做 DSL 校验。
            </span>
          </div>
        </div>

        {/* —— 6. API 接入（只读示例）—— */}
        <div className="card">
          <div className="set-card-head">
            <div className="set-card-title">
              <h2>API 接入</h2>
              <div className="set-sub">
                API Key 直接调用 HTTP API 发送与查询通知；完整对接指南见 <code>docs/integration.md</code>。
              </div>
            </div>
            <div className="set-card-act">
              <span className="pill info">只读示例</span>
            </div>
          </div>
          <div className="muted">
            默认监听 :8080（config.toml 的 <code>server.addr</code> 可改），鉴权用 Bearer API Key
            （在「<Link to="/account">账号与密钥</Link>」页创建；也可用 config.toml 的 <code>auth.master_key</code>）。
            正文规范键为 <code>title</code> / <code>content</code> / <code>markdown</code> / <code>card</code>——
            低能力渠道靠 <code>content</code> 兜底，建议永远带上。
          </div>
          <span className="mk-curl-label">发送通知（POST /v1/notify）</span>
          <pre className="out">{CURL_NOTIFY}</pre>
          <span className="mk-curl-label">查询消息投递详情（GET /v1/messages/&#123;id&#125;）</span>
          <pre className="out">{CURL_MESSAGE}</pre>
          <span className="mk-curl-label">管理 API Key（GET /v1/admin/api-keys）</span>
          <pre className="out">{CURL_APIKEYS}</pre>
        </div>
      </div>
    </div>
  );
}
