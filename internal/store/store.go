// Package store 定义存储契约：消息、outbox 投递任务、投递尝试、渠道与路由。
//
// 方言差异（ADR-0003）收敛在实现内，本契约与实现共同遵守：
//   - 不用 RETURNING（MySQL 没有）；insert 后回读或由调用方传 ID；
//   - 布尔以 0/1 整数存储；时间以 Unix 毫秒（BIGINT）存储；JSON 以 TEXT 存储；
//   - 并发取活用 SELECT ... FOR UPDATE SKIP LOCKED（要求 MySQL >= 8.0）；
//   - 唯一约束冲突必须映射为 ErrConflict（幂等键依赖它）。
package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
)

var (
	// ErrNotFound 目标记录不存在。
	ErrNotFound = errors.New("store: not found")
	// ErrConflict 唯一约束冲突（重复的 ID 或幂等键）。
	ErrConflict = errors.New("store: conflict")
)

// 首次 apply 原值审计快照的 metadata 键（值为 JSON 文本，见 Store.UpdateMessageContext）。
// 恢复原值：把这两个键的 JSON 解回 payload / variables 再走一次 UpdateMessageContext 即可。
const (
	MetadataOriginalPayload   = "__original_payload"
	MetadataOriginalVariables = "__original_variables"
)

// OriginalContext 是消息上下文被 apply 前的原始 payload/variables（审计快照，
// 传给 Store.UpdateMessageContext 的 original 参数）。
type OriginalContext struct {
	Payload   map[string]any
	Variables map[string]string
}

// MessageRecord 是消息聚合根的持久化形态。
type MessageRecord struct {
	ID             string
	AppID          string // 幂等键作用域（缺省 "_"），(app_id, idempotency_key) 唯一
	RouteID        string
	IdempotencyKey string // 可空
	Format         string // text|markdown|card|custom（消息形态声明）
	Targets        []core.Target
	Payload        map[string]any
	Variables      map[string]string
	Metadata       map[string]string // 追踪/计费标签，不进业务渲染
	Attachments    []core.Attachment // 引用式附件
	// CallbackURL：投递到达终态时回调的地址（空=不回调）。
	CallbackURL string `json:"callback_url,omitempty"`
	// CallbackEvents：订阅的事件子集（delivery.succeeded / delivery.dead），空=全部。
	CallbackEvents []string `json:"callback_events,omitempty"`
	Priority       core.Priority
	TTL            time.Duration
	ScheduleAt     *time.Time
	// Policy 是入队时固化的策略快照（core.Strategy 的 JSON）。
	// 改路由策略不影响在途消息；failover/quorum 运行时读它。
	Policy    json.RawMessage
	Status    string // core.MessageStatus*
	CreatedAt time.Time
	UpdatedAt time.Time
}

// OutboxRecord 是"一条消息 × 一个渠道"的投递任务。
// ConfigSnapshot 是入队时刻的渠道配置快照 —— 改配置不影响在途投递。
type OutboxRecord struct {
	ID             string
	MessageID      string
	ChannelID      string
	ProviderID     string
	PluginVersion  string
	ConfigSnapshot json.RawMessage
	Target         string // 展开后的接收方（渠道默认目标或消息级覆盖）
	// Seq 是 failover 链上的序号（fanout/quorum 全为 0）；
	// waiting 表示链上未激活，前序彻底失败后由 ActivateNext 转 pending。
	Seq           int
	Status        string // core.OutboxStatus*
	Attempts      int    // 已尝试次数（含正在飞的这一次）
	MaxAttempts   int
	NextAttemptAt time.Time
	LeaseOwner    string
	LeaseUntil    *time.Time
	LastError     string
	ExternalID    string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// AttemptRecord 是一次投递尝试的审计记录。
type AttemptRecord struct {
	ID         string
	OutboxID   string
	Attempt    int
	StartedAt  time.Time
	FinishedAt time.Time
	OK         bool
	Retryable  bool
	Error      string
	ExternalID string
}

// ChannelRecord 是渠道实例（Provider 的配置实例）。
type ChannelRecord struct {
	ID         string
	ProviderID string
	Name       string
	Config     json.RawMessage
	Enabled    bool
	Version    int // 配置版本，每次修改 +1
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// RouteRecord 是简单路由（Pipeline 的退化形态，见 docs/specs/pipeline-dsl.md §8）。
// StrategyJSON 是 core.Strategy 的 JSON（兼容旧字符串 "fanout"）。
// Workflow 非空时为 PipelineSpec JSON（core.PipelineSpec），该路由走工作流执行。
type RouteRecord struct {
	ID           string
	Name         string
	StrategyJSON json.RawMessage
	Workflow     json.RawMessage
	ChannelIDs   []string
	Enabled      bool
	Version      int
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// RunRecord 是一次 Pipeline 执行（durable，断点续跑的锚点）。
// Spec 为入队时固化的 PipelineSpec 快照；Input 为触发输入（payload/variables/…）。
type RunRecord struct {
	ID        string
	RouteID   string
	MessageID string // 消息锚点：send 节点动态追加的 outbox 行挂在它名下
	Spec      json.RawMessage
	Input     json.RawMessage
	Status    string // core.RunStatus*
	Error     string
	// WakeAt：waiting 状态的唤醒时刻（delay/await）。
	WakeAt *time.Time
	// 租约（多实例互斥执行，语义同 outbox 认领）。
	LeaseOwner string
	LeaseUntil *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// NodeRunRecord 是单个节点的执行记录。
// Iteration 对 loop 节点为当前迭代序号（其余为 -1）；Output 为节点输出 JSON。
type NodeRunRecord struct {
	ID         string
	RunID      string
	NodeID     string
	Status     string // core.NodeStatus*
	Output     json.RawMessage
	Error      string
	Iteration  int
	StartedAt  *time.Time
	FinishedAt *time.Time
	UpdatedAt  time.Time
}

// MessageDetail 是 GET /v1/messages/{id} 的聚合视图。
type MessageDetail struct {
	Message    MessageRecord
	Deliveries []OutboxRecord
	// Attempts 按 Outbox ID 分组。
	Attempts map[string][]AttemptRecord
}

// MessageSummary 是消息列表的摘要视图（消息历史页 / 长列表）：
// 只含轻量列，不载 payload / targets / metadata / attachments / policy 等大 TEXT
// （ListMessages 全列 SELECT 在长列表下太肥）；内容明细走 GetMessage。
type MessageSummary struct {
	ID             string
	RouteID        string
	IdempotencyKey string
	Status         string
	Priority       core.Priority
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// OutboxSummary 是 outbox 行的列表摘要（死信列表等只读视图）：
// 不含 config_snapshot（渠道配置快照 TEXT，列表页不需要）；全量行走 GetMessage / Claim。
type OutboxSummary struct {
	ID          string
	MessageID   string
	ChannelID   string
	ProviderID  string
	Status      string
	Attempts    int
	MaxAttempts int
	LastError   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// TimelineBucket 是指标时序回填的一个 60s 时间桶（T = 桶起点 Unix 秒）。
// 近似口径见 Store.DeliveryTimeline 注释（与 obs.Series live 落账映射对齐，由 DB 状态推断）：
// sent/retried/dead 来自尝试行分类，suppressed 来自 suppressed 投递行；
// LatSumMs 累计尝试耗时（finished_at-started_at，毫秒；suppressed 行无耗时记 0）。
type TimelineBucket struct {
	T                               int64
	Sent, Retried, Dead, Suppressed int
	LatSumMs                        float64
}

// TimelineChannel 是回填窗口内按渠道聚合的计数行（channel_id, provider_id）。
// 计数与 LatSumMs 的口径同 TimelineBucket；无时间戳（窗口级聚合）。
type TimelineChannel struct {
	ChannelID, ProviderID           string
	Sent, Retried, Dead, Suppressed int
	LatSumMs                        float64
}

// EnqueueResult 返回入队结果。Created=false 表示幂等键或去重窗口命中已有消息。
type EnqueueResult struct {
	MessageID string
	Created   bool
	// Deduped=true 表示被去重窗口抑制（MessageID 为首条的消息 ID）。
	Deduped bool
	// Status 是入队后的消息状态快照（engine 填充）：正常消息 "queued"，
	// digest 挂起消息 "waiting"（聚合摘要，见 docs/specs/policy-spec.md）。
	Status string
}

// FailRecord 描述一次失败如何落账。Retry=false 或 NextAttemptAt 零值 → 死信；
// Suppress=true → 记为 suppressed（策略性抑制，不算失败，如 quorum 已达标）；
// RefundAttempt=true → 回退认领时的 attempts+1（限流/熔断拦截不烧重试额度）。
type FailRecord struct {
	LastError     string
	Retry         bool
	NextAttemptAt time.Time
	Suppress      bool
	RefundAttempt bool
}

// MessageFilter 是消息历史查询条件。
type MessageFilter struct {
	RouteID string
	// Status 为单个状态或逗号分隔多状态（如 "queued,sending"——积压视图用），空=全部。
	Status string
	// Q 在 payload JSON 文本上做大小写不敏感子串匹配（空=不过滤）。
	// % 与 _ 按字面量匹配（实现负责转义，不当作 LIKE 通配符）。
	// 这是慢检索（SQL 走 CAST(payload AS TEXT) LIKE 全表扫描）：
	// 生产大数据量建议外部检索（ES/Meili 等），勿依赖它做长列表。
	Q      string
	Limit  int // <=0 时取 50
	Offset int
}

// AssetRecord 是附件资产的元数据（内容寻址，见 docs/api.md 附件资产库）。
// ID = "ast_" + sha256 前 32 hex；文件内容存对象目录（由 API 层管理），
// 本表只存元数据。Name 只是展示名（不含路径），MIME 以魔数嗅探为准。
type AssetRecord struct {
	ID     string
	SHA256 string // 完整 64 hex（内容指纹，去重键）
	Name   string // 展示名（仅文件名，不落路径）
	MIME   string // 魔数嗅探得出的 MIME（http.DetectContentType）
	Size   int64
	// CreatedAt 是首次入库时间（重复上传同内容不刷新）。
	CreatedAt time.Time
}

// StatusFilter 把逗号分隔的状态串拆成去空白的 token 列表（空串返回 nil）。
func StatusFilter(s string) []string {
	var out []string
	for _, t := range strings.Split(s, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// User 是管理台登录用户。
type User struct {
	Username           string
	PasswordHash       string // bcrypt
	MustChangePassword bool
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// Session 是 UI 登录会话（Token 以 SHA-256 哈希存储）。
type Session struct {
	TokenHash string
	Username  string
	ExpiresAt time.Time
	CreatedAt time.Time
}

// APIKey 是程序化接入用的密钥（KeyHash=SHA-256，KeyPrefix 前缀用于 UI 识别）。
type APIKey struct {
	ID         string
	Name       string
	KeyHash    string
	KeyPrefix  string
	Revoked    bool
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// Setting 是全局设置键值（熔断/限流/日志级别等）。
type Setting struct {
	Key       string
	Value     string
	UpdatedAt time.Time
}

// PluginSource 是插件市场的 Git 源（GitHub/Gitee 仓库）。
type PluginSource struct {
	ID            string
	URL           string // 用户填写的仓库地址
	Host          string // github | gitee
	Owner         string
	Repo          string
	LastError     string
	LastCheckedAt *time.Time
	// PluginsJSON 是最近一次识别到的插件清单（[]MarketPluginInfo 的 JSON）；
	// 空 = 从未识别过。市场页直接展示缓存，避免每次打开都重新下载仓库归档。
	PluginsJSON string
	CreatedAt   time.Time
}

// AuditRecord 是审计留痕（配置变更/插件操作/发送/重放，policy-spec §8）。
type AuditRecord struct {
	ID         string
	At         time.Time
	Actor      string
	Action     string // channel.create / route.update / plugin.install / notify.send / message.replay …
	TargetType string // channel / route / plugin / message
	TargetID   string
	Detail     string
}

// Store 是持久化契约。所有方法必须是并发安全的。
//
// Complete / Fail 在同一事务内完成三件事：更新 outbox 行、
// 重算消息聚合状态、更新 updated_at —— 调用方无需自行聚合。
//
// 聚合规则（core/status.go 的状态机）：
//   - suppressed 行不参与判定（策略性抑制）；
//   - 全部 succeeded → sent；还有 pending/leased/waiting → sending；
//   - 全结束且有 dead → (有 succeeded ? partially_sent : failed)；
//   - 例外：全结束、succeeded>0 且存在 suppressed → sent
//     （failover 链成功或 quorum 达标后的策略性成功）。
type Store interface {
	// Migrate 幂等建表（内部有迁移台账，重复调用无副作用）。
	Migrate(ctx context.Context) error

	// Enqueue 在同一事务内写入消息 + 全部 outbox 行。
	// 幂等键按 (app_id, idempotency_key) 作用域命中已有消息时返回 (已有ID, false, nil)；
	// 不写入任何 outbox 行。
	Enqueue(ctx context.Context, msg MessageRecord, outs []OutboxRecord) (EnqueueResult, error)

	GetMessage(ctx context.Context, id string) (*MessageDetail, error)

	// ListMessages 按条件列消息（created_at 新→旧，含内容全列，不含投递明细）。
	// 长列表请用 ListMessageSummaries（轻量列）；单条内容明细用 GetMessage。
	ListMessages(ctx context.Context, f MessageFilter) ([]MessageRecord, error)

	// ListMessageSummaries 按条件列消息摘要（created_at 新→旧）：只回
	// id/route/幂等键/status/priority/created/updated 轻量列，不载 payload 等大 TEXT
	// （长列表/大查询性能）。过滤/排序/分页语义与 ListMessages 一致。
	ListMessageSummaries(ctx context.Context, f MessageFilter) ([]MessageSummary, error)

	// AppendAudit 追加审计记录（best-effort 由调用方决定失败处理）。
	AppendAudit(ctx context.Context, a AuditRecord) error
	// ListAudit 分页列审计记录（at 新→旧）。
	// limit<=0 取缺省 50（与 ListMessages 一致）；offset<0 视为 0；offset 越界返回空切片。
	// 第二返回值 total 是无过滤条件下的审计总条数（供前端分页控件使用，
	// 与本次返回的 items 长度独立：total 恒为全量，items 只是当前页）。
	ListAudit(ctx context.Context, limit, offset int) ([]AuditRecord, int, error)

	// Claim 认领一批待投递任务：状态 pending 且 next_attempt_at<=now，
	// 或租约已过期（leased 且 lease_until<now，崩溃回收）。
	// excludeChannels 中的渠道跳过（限流/熔断在认领前拦截，不烧尝试次数）。
	// 认领即 attempts+1、置 leased、写入 lease_owner/lease_until。
	// 返回的记录已提交认领，处理完必须调用 Complete 或 Fail。
	Claim(ctx context.Context, owner string, now time.Time, lease time.Duration, limit int, excludeChannels []string) ([]OutboxRecord, error)

	// Complete 标记投递成功。
	Complete(ctx context.Context, id, externalID string, now time.Time) error

	// Fail 落账一次失败：Retry=true 记入 last_error 并按 NextAttemptAt 重新排队；
	// Retry=false 进死信（dead）；Suppress=true 记为 suppressed（策略性抑制）。
	Fail(ctx context.Context, id string, rec FailRecord, now time.Time) error

	// ActivateNext 把 (messageID, Seq>afterSeq) 中最小的 waiting 行转 pending。
	// 返回是否激活成功（false = 链上已无后备）。
	ActivateNext(ctx context.Context, messageID string, afterSeq int, now time.Time) (bool, error)

	// SuppressWaiting 把该消息所有 waiting 行与未尝试（attempts=0）的 pending 行
	// 转 suppressed。返回抑制条数。failover 成功 / quorum 达标时调用。
	SuppressWaiting(ctx context.Context, messageID string, now time.Time) (int, error)

	// SuppressForDigest 把该消息全部未终态投递行（waiting/pending/leased）转
	// suppressed 并写 last_error=note（如 "已并入摘要 <digest_msg_id>"），同时把
	// 消息状态置 "suppressed"（digest 归并专用：不走聚合重算 —— 并入摘要是策略性
	// 归并，不算失败；见 docs/specs/policy-spec.md「聚合摘要」节）。
	// 返回本次被抑制的行数；消息不存在返回 ErrNotFound；无未终态行时返回 0（幂等，
	// 可安全重试）。
	SuppressForDigest(ctx context.Context, messageID, note string, now time.Time) (int, error)

	// CountSucceeded 统计该消息已成功的投递数（quorum 判定用）。
	CountSucceeded(ctx context.Context, messageID string) (int, error)

	// DeliveryStatsSince 统计窗口内投递结果（告警联动用）：
	// total=已终态投递行（succeeded+dead），dead=死信数，suppressed=策略抑制数。
	DeliveryStatsSince(ctx context.Context, since time.Time) (total, dead, suppressed int, err error)

	// DeliveryTimeline 为指标时序重启回填统计 since 以来的投递结果
	// （obs.Series.Rehydrate 的数据源；回填窗口由调用方定，启动装配传 now-7*24h）。
	//
	// 近似口径（对齐 obs.Series.record() 的 live 映射，但由 DB 状态事后推断，
	// 与 live 落账存在偏差：suppressed 行耗时不可还原、末次失败判定依赖
	// attempt=最终 attempts）：
	//   - 尝试行 delivery_attempts（ok, started_at, finished_at 毫秒）联 outbox
	//     （status, channel_id, provider_id, attempts=最终次数）按 finished_at 入 60s 桶：
	//     ok=1 → sent；
	//     ok=0 且 outbox.status='dead' 且 a.attempt = o.attempts（末次失败）→ dead；
	//     ok=0 其余 → retried；
	//     LatSumMs += (finished_at - started_at)（毫秒）；
	//   - outbox.status='suppressed' 行按 updated_at 入桶 → suppressed（无尝试行，
	//     耗时记 0）；
	//   - 渠道维度同口径 GROUP BY channel_id, provider_id（窗口级聚合，无时间戳）。
	//
	// 返回桶按 T 升序、渠道按 (channel_id, provider_id) 升序；两个切片的
	// 分类计数各自合计一致（同一批事件的两种视图）。
	DeliveryTimeline(ctx context.Context, since time.Time) ([]TimelineBucket, []TimelineChannel, error)

	// ListMessageRetentionCandidates 返回可保留策略清理的消息 ID：
	// olderThan 非零 → 取 created_at 早于它的；keepNewest>0 → 排除最新 N 条后再取。
	// 两者同时给时取交集语义（先按时间过滤，再保最新 N）；limit 批量上限。
	ListMessageRetentionCandidates(ctx context.Context, olderThan time.Time, keepNewest, limit int) ([]string, error)

	// ListRunRetentionCandidates 同上，针对运行（created_at 早于 olderThan）。
	ListRunRetentionCandidates(ctx context.Context, olderThan time.Time, keepNewest, limit int) ([]string, error)

	// DeleteMessageCascade 级联删除消息及其 outbox/attempt 行。
	DeleteMessageCascade(ctx context.Context, id string) error

	// DeleteRunCascade 级联删除运行及其节点记录。
	DeleteRunCascade(ctx context.Context, id string) error

	InsertAttempt(ctx context.Context, a AttemptRecord) error

	// ReplayDead 把一条消息的全部死信投递重置为 pending（attempts 清零）。
	// 返回重置的任务数。消息不存在返回 ErrNotFound。
	ReplayDead(ctx context.Context, messageID string, now time.Time) (int, error)

	// ListDeadDeliveries 分页列死信投递（status='dead' 的 outbox 行，updated_at 新→旧）。
	// limit<=0 取缺省 50；offset<0 视为 0；offset 越界返回空切片。
	// 第二返回值 total 是死信总条数（分页控件用，语义同 ListAudit）。
	// 返回摘要列（不含 config_snapshot 大 TEXT）；全量行走 GetMessage。
	// 死信行属于消息——重放走 ReplayDead/message_replay（整消息语义），本方法只读。
	ListDeadDeliveries(ctx context.Context, limit, offset int) ([]OutboxSummary, int, error)

	// AppendDeliveries 给已有消息动态追加 outbox 行（工作流 send 节点运行时展开）。
	// 不新建消息行；追加后重算消息聚合状态。消息不存在返回 ErrNotFound。
	AppendDeliveries(ctx context.Context, messageID string, outs []OutboxRecord) error

	// UpdateMessageContext 把 script 节点 apply:true 的返回值应用为消息上下文
	// （docs/specs/pipeline-dsl.md §3「script 节点」apply）：
	//   - payload / variables 以传入值**整体替换**（nil 按空 map 处理）——
	//     同消息并发 apply 为 last-write-wins（后写覆盖，不做合并）；
	//   - original 非 nil 时把 apply 前原值按 MetadataOriginalPayload /
	//     MetadataOriginalVariables 键（值 = 各自的 JSON 文本）写入 metadata——
	//     **仅当键不存在时写入**（首次 apply 的原值快照幂等保留，可审计恢复；
	//     original 为 nil 或键已存在则不动 metadata）；
	//   - metadata 其余键原样保留；updated_at 刷新为调用时刻；
	//   - 单事务原子完成（快照合并与替换同事务，含行锁防并发快照竞态）；
	//     消息不存在返回 ErrNotFound。
	UpdateMessageContext(ctx context.Context, id string, payload map[string]any, variables map[string]string, original *OriginalContext) error

	// —— Pipeline 运行持久化（断点续跑）——
	// CreateRun 写入运行行（租约字段按传入值存；正常调用传空租约）。ID 冲突 → ErrConflict。
	CreateRun(ctx context.Context, r RunRecord) error
	GetRun(ctx context.Context, id string) (*RunRecord, error)
	// GetRunDetail 返回运行 + 全部节点运行记录。
	GetRunDetail(ctx context.Context, id string) (*RunRecord, []NodeRunRecord, error)
	// UpdateRun 整行覆盖（状态/唤醒/错误/租约续期都走它）。
	UpdateRun(ctx context.Context, r RunRecord) error
	// ClaimRuns 认领到期的可执行运行：status ∈ (queued, running) 或
	// (waiting 且 wake_at<=now)；租约过期可回收。语义同 Claim。
	ClaimRuns(ctx context.Context, owner string, now time.Time, lease time.Duration, limit int) ([]RunRecord, error)
	// UpsertNodeRun 按 (run_id, node_id, iteration) 幂等写入/更新节点记录。
	UpsertNodeRun(ctx context.Context, n NodeRunRecord) error
	// ListNodeRuns 返回运行的全部节点记录。
	ListNodeRuns(ctx context.Context, runID string) ([]NodeRunRecord, error)
	// ListRuns 按路由列出运行（新→旧）。routeID 为空 = 全部；limit<=0 = 不限量。
	// 分页 + total 请用 ListRunsPage（管理台列表）。
	ListRuns(ctx context.Context, routeID string, limit int) ([]RunRecord, error)
	// ListRunsPage 按路由分页列运行（created_at 新→旧）。
	// limit<=0 取缺省 50；offset<0 视为 0；offset 越界返回空切片；
	// 第二返回值 total 是该路由下的运行总数（routeID 为空 = 全部，语义同 ListAudit）。
	ListRunsPage(ctx context.Context, routeID string, limit, offset int) ([]RunRecord, int, error)

	// QueueDepth 返回投递队列深度快照（首页性能监控用）：
	// depth = status ∈ (pending, waiting) 的 outbox 行数（待发积压，不含在飞 leased）；
	// oldestAgeSeconds = 其中最老待发行的排队时长（now - MIN(next_attempt_at)，秒，
	// 已到期才计，未来调度/空队列按 0）。一条 SQL（COUNT + MIN(next_attempt_at)）。
	QueueDepth(ctx context.Context) (depth int, oldestAgeSeconds int64, err error)

	// —— 管理面：用户 / 会话 / API Key / 设置 / 插件市场源 ——
	UpsertUser(ctx context.Context, u User) error
	GetUser(ctx context.Context, username string) (*User, error)
	CreateSession(ctx context.Context, s Session) error
	// GetSession 按 token 哈希查会话（不存在或过期返回 ErrNotFound）。
	GetSession(ctx context.Context, tokenHash string) (*Session, error)
	DeleteSession(ctx context.Context, tokenHash string) error

	CreateAPIKey(ctx context.Context, k APIKey) error
	ListAPIKeys(ctx context.Context) ([]APIKey, error)
	// GetAPIKeyByHash 按密钥哈希查（含已吊销的也返回，由调用方判 Revoked）。
	GetAPIKeyByHash(ctx context.Context, keyHash string) (*APIKey, error)
	RevokeAPIKey(ctx context.Context, id string) error
	TouchAPIKey(ctx context.Context, id string, at time.Time) error

	// GetSetting 缺失返回 (nil, nil)。
	GetSetting(ctx context.Context, key string) (*Setting, error)
	ListSettings(ctx context.Context) ([]Setting, error)
	SetSetting(ctx context.Context, s Setting) error

	CreatePluginSource(ctx context.Context, p PluginSource) error
	ListPluginSources(ctx context.Context) ([]PluginSource, error)
	GetPluginSource(ctx context.Context, id string) (*PluginSource, error)
	UpdatePluginSource(ctx context.Context, p PluginSource) error
	DeletePluginSource(ctx context.Context, id string) error

	// —— 渠道管理 ——
	CreateChannel(ctx context.Context, c ChannelRecord) error // ID 冲突 → ErrConflict
	GetChannel(ctx context.Context, id string) (*ChannelRecord, error)
	ListChannels(ctx context.Context) ([]ChannelRecord, error)
	UpdateChannel(ctx context.Context, c ChannelRecord) error
	DeleteChannel(ctx context.Context, id string) error

	// —— 路由管理 ——
	CreateRoute(ctx context.Context, r RouteRecord) error // ID 冲突 → ErrConflict
	GetRoute(ctx context.Context, id string) (*RouteRecord, error)
	ListRoutes(ctx context.Context) ([]RouteRecord, error)
	UpdateRoute(ctx context.Context, r RouteRecord) error
	DeleteRoute(ctx context.Context, id string) error

	// —— 附件资产库（内容寻址）——
	// CreateAsset 写入资产元数据。同内容（sha256）重复写入返回已有条目与
	// created=false（不新建行、不改名、不刷新创建时间）；并发重复上传按
	// 唯一约束兜底（ErrConflict → 回读已有条目）。ID/sha256 冲突但内容不同
	// （理论不可达）→ ErrConflict。
	CreateAsset(ctx context.Context, a AssetRecord) (AssetRecord, bool, error)
	// GetAsset 按 ID 取资产元数据；不存在 → ErrNotFound。
	GetAsset(ctx context.Context, id string) (*AssetRecord, error)
	// GetAssetBySHA256 按内容指纹取资产元数据（上传去重用）；不存在 → ErrNotFound。
	GetAssetBySHA256(ctx context.Context, sha string) (*AssetRecord, error)
	// ListAssets 分页列资产（created_at 新→旧）。limit<=0 取缺省 50；
	// offset<0 视为 0；offset 越界返回空切片。第二返回值 total 是资产总数
	// （分页控件用，语义同 ListAudit）。
	ListAssets(ctx context.Context, limit, offset int) ([]AssetRecord, int, error)
	// DeleteAsset 删除资产元数据；不存在 → ErrNotFound。
	// 文件内容由 API 层同步清理（元数据与文件不保证同一事务）。
	DeleteAsset(ctx context.Context, id string) error

	Ping(ctx context.Context) error
}
