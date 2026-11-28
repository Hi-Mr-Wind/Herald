package core

// 消息（聚合根）状态机：
//
//	queued → sending → sent
//	                  → partially_sent（部分渠道成功、部分死信）
//	                  → failed（全部渠道失败）
const (
	MessageStatusQueued        = "queued"
	MessageStatusSending       = "sending"
	MessageStatusSent          = "sent"
	MessageStatusPartiallySent = "partially_sent"
	MessageStatusFailed        = "failed"
	// MessageStatusWaiting：已入队但被挂起未投递（免打扰等待 / digest 窗口聚合中）。
	MessageStatusWaiting = "waiting"
	// MessageStatusSuppressed：不再单独投递（被并入 digest 摘要 / 策略抑制归并）。
	MessageStatusSuppressed = "suppressed"
)

// Outbox（单渠道投递任务）状态机：
//
//	pending → leased → succeeded
//	║                   → pending（可重试失败，退避后再战）
//	║                   → dead（不可重试失败或超过最大尝试次数，进死信）
//	║                   → suppressed（被策略抑制：failover 前序成功 / quorum 达标）
//	└─ waiting（failover 链上未激活的后备任务，前序彻底失败后转 pending）
const (
	OutboxStatusPending    = "pending"
	OutboxStatusWaiting    = "waiting"
	OutboxStatusLeased     = "leased"
	OutboxStatusSucceeded  = "succeeded"
	OutboxStatusDead       = "dead"
	OutboxStatusSuppressed = "suppressed"
)

// Pipeline 运行状态机（docs/specs/pipeline-dsl.md §7）：
//
//	queued → running → succeeded
//	                 → waiting（delay/loop/send-await 休眠，到点续跑）
//	                 → failed / cancelled
const (
	RunStatusQueued    = "queued"
	RunStatusRunning   = "running"
	RunStatusWaiting   = "waiting"
	RunStatusSucceeded = "succeeded"
	RunStatusFailed    = "failed"
	RunStatusCancelled = "cancelled"
)

// 节点运行状态机：
//
//	pending → running → succeeded / failed / waiting
//	分支未命中或上游跳过 → skipped
const (
	NodeStatusPending   = "pending"
	NodeStatusRunning   = "running"
	NodeStatusWaiting   = "waiting"
	NodeStatusSucceeded = "succeeded"
	NodeStatusFailed    = "failed"
	NodeStatusSkipped   = "skipped"
)
