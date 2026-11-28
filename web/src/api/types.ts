// API 数据类型 —— 与 internal/api/*.go 的 DTO 对齐（以 Go 侧为准）。

export interface Channel {
  id: string;
  provider_id: string;
  name: string;
  config: Record<string, unknown>;
  enabled: boolean;
  version: number;
  created_at: string;
  updated_at: string;
}

export interface PluginInfo {
  id: string;
  name: string;
  version: string;
  runtime: string;
  mode: string;
  description?: string;
  capabilities?: string[];
  permissions?: Record<string, unknown>;
  enabled: boolean;
  config_schema?: unknown;
}

export interface Strategy {
  type: 'fanout' | 'failover' | 'weighted' | 'canary' | 'quorum' | 'conditional';
  weights?: Record<string, number>;
  percent?: number;
  primary?: string;
  canary?: string[];
  k?: number;
  cases?: { when: string; channels: string[] }[];
  default_channels?: string[];
  order?: string[];
  delay?: string;
  dedup_window?: string;
  dedup_key_expr?: string;
  quiet_hours?: { start: string; end: string; behavior?: string; tz?: string };
}

export interface Route {
  id: string;
  name: string;
  strategy: string | Strategy;
  workflow?: PipelineDoc | PipelineSpec;
  channel_ids: string[];
  enabled: boolean;
  version: number;
  created_at: string;
  updated_at: string;
}

export interface Attempt {
  attempt: number;
  started_at: string;
  finished_at: string;
  ok: boolean;
  retryable: boolean;
  error?: string;
  external_id?: string;
}

export interface Delivery {
  id: string;
  channel_id: string;
  provider_id: string;
  plugin_version: string;
  target?: string;
  status: string;
  attempts: number;
  max_attempts: number;
  next_attempt_at: string;
  last_error?: string;
  external_id?: string;
  created_at: string;
  updated_at: string;
  attempt_logs: Attempt[];
}

export interface Attachment {
  type: 'image' | 'audio' | 'video' | 'file' | 'link';
  url: string;
  name?: string;
  mime?: string;
  size?: number;
}

export interface MessageDetail {
  id: string;
  app_id?: string;
  route_id: string;
  idempotency_key?: string;
  format?: string;
  targets?: { kind: string; id: string }[];
  payload: Record<string, unknown>;
  variables?: Record<string, string>;
  metadata?: Record<string, string>;
  attachments?: Attachment[];
  priority: string;
  status: string;
  schedule_at?: string;
  created_at: string;
  updated_at: string;
  deliveries: Delivery[];
}

export interface Run {
  id: string;
  route_id: string;
  message_id: string;
  status: string;
  error?: string;
  wake_at?: string;
  input?: unknown;
  created_at: string;
  updated_at: string;
}

export interface NodeRun {
  node_id: string;
  status: string;
  iteration: number;
  output?: unknown;
  error?: string;
  started_at?: string;
  finished_at?: string;
}

export interface RunDetail {
  run: Run;
  nodes: NodeRun[];
}

export interface TestReport {
  ok: boolean;
  request?: string;
  response?: string;
  external_id?: string;
  error?: string;
}

export interface NotifyResult {
  message_id: string;
  status?: string;
  created: boolean;
  deduped?: boolean;
}

export interface BreakerSnapshot {
  state: 'closed' | 'open' | 'half-open';
  consecutive_failures: number;
  opened_at?: string;
  last_outcome?: string;
}

export interface ChannelHealth {
  channel_id: string;
  provider_id: string;
  enabled: boolean;
  breaker: BreakerSnapshot;
}

// —— Pipeline DSL（docs/specs/pipeline-dsl.md，与 internal/core/pipeline.go 对齐）——

export interface PipelineDoc {
  apiVersion: string;
  kind: string;
  metadata?: { id?: string; name?: string; version?: number };
  spec: PipelineSpec;
}

export interface PipelineSpec {
  trigger: { type: string; config?: Record<string, unknown> };
  params?: { name: string; type: string; required?: boolean; default?: unknown }[];
  nodes: NodeSpec[];
  edges: EdgeSpec[];
  limits?: { maxLoopIterations?: number; maxParallel?: number; deadline?: string };
}

export interface NodeSpec {
  id: string;
  type: string;
  name?: string;
  with?: Record<string, unknown>;
}

export interface EdgeSpec {
  from: string;
  to: string;
  when?: string;
}

export interface NodePreview {
  id: string;
  type: string;
  status: string;
  output_preview?: string;
  error?: string;
  would_send?: string[];
  /** 干跑注入的模拟结果：fail=模拟失败、success=模拟成功；空=真实逻辑推演。 */
  simulated?: 'fail' | 'success';
}

export interface DryRunPreview {
  nodes: NodePreview[];
}

// —— 消息历史 / 审计 / 日志（管理台数据页）——

export interface MessageSummary {
  id: string;
  route_id: string;
  status: string;
  priority: string;
  idempotency_key?: string;
  created_at: string;
  updated_at: string;
}

export interface AuditRecord {
  id: string;
  at: string;
  actor: string;
  action: string;
  target_type: string;
  target_id: string;
  detail?: string;
}

export interface LogLines {
  lines: string[];
}

// —— 插件 config.schema.json 的子集（渠道配置表单自动渲染用）——

export interface JsonSchemaField {
  type: 'string' | 'number' | 'integer' | 'boolean' | 'object' | 'array';
  title?: string;
  description?: string;
  default?: unknown;
  enum?: (string | number)[];
  'x-secret'?: boolean;
  'x-ui'?: 'textarea' | 'code' | 'select';
  properties?: Record<string, JsonSchemaField>;
}

export interface JsonSchema {
  type?: string;
  title?: string;
  description?: string;
  required?: string[];
  properties?: Record<string, JsonSchemaField>;
}

// —— 登录 / API Key / 设置 / 插件市场 / 指标 ——

export interface LoginResult {
  token: string;
  username: string;
  must_change_password: boolean;
}

export interface ApiKeyInfo {
  id: string;
  name: string;
  key_prefix: string;
  revoked: boolean;
  created_at: string;
  last_used_at?: string;
}

export interface SettingEntry {
  key: string;
  value: string;
}

export interface MarketPluginInfo {
  id: string;
  name: string;
  version: string;
  description?: string;
  installed_version?: string;
  up_to_date?: boolean;
}

export interface MarketBatchResult {
  id: string;
  version?: string;
  updated?: boolean;
  /** 插件包是否带 SIGNATURE（市场来源=源码重打包，通常为 false）。 */
  signed?: boolean;
  error?: string;
}

export interface MarketSource {
  id: string;
  url: string;
  host: string;
  owner: string;
  repo: string;
  last_error?: string;
  last_checked_at?: string;
  created_at: string;
  plugins?: MarketPluginInfo[];
}

export interface MetricsBucket {
  t: number; // Unix 秒，桶起点
  sent: number;
  retried: number;
  dead: number;
}

export interface MetricsChannelRow {
  channel_id: string;
  sent: number;
  dead: number;
  success_rate: number;
  avg_latency_ms: number;
}

export interface MetricsSummary {
  window: string;
  totals: { sent: number; retried: number; dead: number; suppressed: number };
  success_rate: number;
  avg_latency_ms: number;
  buckets: MetricsBucket[];
  channels: MetricsChannelRow[];
}

// —— notify 扩展（format/attachments/metadata/params/dry_run）——

export interface NotifyEx {
  app_id?: string;
  format?: 'text' | 'markdown' | 'card' | 'custom';
  metadata?: Record<string, string>;
  attachments?: Attachment[];
  callback_url?: string;
  callback_events?: ('delivery.succeeded' | 'delivery.dead' | 'all')[];
  params?: Record<string, unknown>;
  ttl?: string;
  schedule_at?: string;
  dry_run?: boolean;
}

export interface DryChannel {
  id: string;
  provider_id?: string;
  target?: string;
}

// —— notify 的 dry_run 预演（与工作流干跑 DryRunPreview 是两种形状，勿混用）——
export interface NotifyPreview {
  route_id: string;
  strategy_type: string;
  workflow: boolean;
  channels?: DryChannel[];
  scheduled_at?: string;
  notes?: string[];
}

// —— 死信（DLQ）与 MCP ——

export interface DeadLetter {
  id: string;
  message_id: string;
  channel_id: string;
  provider_id: string;
  attempts: number;
  max_attempts: number;
  last_error?: string;
  created_at: string;
  updated_at: string;
}
