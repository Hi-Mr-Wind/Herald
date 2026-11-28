// Package retention 实现数据保留策略：按时间（retention_keep_days）或
// 按条数（retention_keep_count）保留历史消息与运行，对过期候选执行三种动作之一：
// delete（清理）/ archive（冷备 JSONL 到本地目录）/ upload（上传 JSONL 到 URL）。
//
// 安全默认：两个保留条件都是 0 时每轮直接跳过，不做任何删除。
// 冷备/上传写入成功（或 HTTP 2xx）才删库行；单条失败不中断整轮，
// 失败候选保留在库里下一轮再试。
package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/store"
)

// 设置键（st.GetSetting 读取，管理面写入）。
const (
	// KeyAction 保留动作：delete | archive | upload（缺省 delete）。
	KeyAction = "retention_action"
	// KeyKeepDays 按时间保留天数：只处理 created_at 早于 now-days 的记录（0=关）。
	KeyKeepDays = "retention_keep_days"
	// KeyKeepCount 按条数保留最新 N 条永不删（0=关）。
	KeyKeepCount = "retention_keep_count"
	// KeyTarget 动作目标：archive=目录路径；upload=POST 的 URL。
	KeyTarget = "retention_target"
	// KeyIntervalMinutes Run 的检查周期（分钟，缺省 60）。
	KeyIntervalMinutes = "retention_interval_minutes"
)

// 保留动作。
const (
	ActionDelete  = "delete"
	ActionArchive = "archive"
	ActionUpload  = "upload"
)

const (
	// batchLimit 每批候选上限（每轮每类最多按此分页拉取）。
	batchLimit = 200
	// defaultInterval 缺省检查周期。
	defaultInterval = 60 * time.Minute
	// uploadTimeout 单次上传 HTTP 超时。
	uploadTimeout = 30 * time.Second
)

// SweepReport 是单轮 Sweep 的结果计数。
type SweepReport struct {
	// Messages 本轮删除的消息条数（级联其 outbox/attempt）。
	Messages int
	// Runs 本轮删除的运行条数（级联其 node_runs）。
	Runs int
	// Skipped 本轮整体跳过数：1=因安全默认（保留条件全 0）/ 设置非法 /
	// 动作目标缺失而未做任何处理；0=正常执行（单条失败不算跳过，见日志）。
	Skipped int
	// Bytes 归档写入文件或上传成功的 JSONL 字节数（delete 动作恒为 0）。
	Bytes int64
}

// Job 是数据保留任务：按设置周期对消息与运行执行保留动作。
type Job struct {
	st     store.Store
	log    *slog.Logger
	now    func() time.Time
	client *http.Client
}

// New 创建保留任务。log 为 nil 时用 slog.Default()。
func New(st store.Store, log *slog.Logger) *Job {
	if log == nil {
		log = slog.Default()
	}
	return &Job{
		st:     st,
		log:    log,
		now:    time.Now,
		client: &http.Client{Timeout: uploadTimeout},
	}
}

// Run 按 retention_interval_minutes 周期执行 Sweep，直到 ctx 取消退出。
// 每轮开始前重读间隔设置（非法或 <=0 回退 60 分钟）；启动时不立即扫描。
func (j *Job) Run(ctx context.Context) {
	for {
		timer := time.NewTimer(j.interval(ctx))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			if _, err := j.Sweep(ctx); err != nil && !errors.Is(err, context.Canceled) {
				j.log.Error("retention: 本轮执行失败", "err", err)
			}
		}
	}
}

// interval 读取检查周期设置；非法或 <=0 回退缺省 60 分钟。
func (j *Job) interval(ctx context.Context) time.Duration {
	raw, err := j.settingString(ctx, KeyIntervalMinutes)
	if err != nil {
		return defaultInterval
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return defaultInterval
	}
	return time.Duration(v) * time.Minute
}

// Sweep 执行一轮保留处理：messages 与 runs 各自按 action 处理候选。
//
// 返回错误仅表示设置读取或候选列表失败；单条处理失败只记日志不中断。
// ctx 取消时结束本轮并返回 ctx.Err()（已处理的计数保留在报告里）。
func (j *Job) Sweep(ctx context.Context) (rep SweepReport, err error) {
	cfg := retentionConfig{action: ActionDelete}
	defer func() {
		j.log.Info("retention: 本轮汇总",
			"action", cfg.action,
			"messages", rep.Messages,
			"runs", rep.Runs,
			"bytes", rep.Bytes,
			"skipped", rep.Skipped,
		)
	}()

	var skip string
	cfg, skip, err = j.readSettings(ctx)
	if err != nil {
		return rep, err
	}
	if skip != "" {
		j.log.Warn("retention: 本轮跳过", "reason", skip)
		rep.Skipped = 1
		return rep, nil
	}

	// olderThan 非零=只处理 created_at 早于它的；keepNewest=最新 N 条永不删。
	// 两者同时配置=先按时间过滤再保最新 N（交集语义，由 store 实现）。
	var olderThan time.Time
	if cfg.keepDays > 0 {
		olderThan = j.now().AddDate(0, 0, -cfg.keepDays)
	}

	var msgN int
	var msgB int64
	switch cfg.action {
	case ActionDelete:
		msgN, msgB, err = j.deleteMessages(ctx, olderThan, cfg.keepCount)
	case ActionArchive:
		msgN, msgB, err = j.archiveMessages(ctx, cfg.target, olderThan, cfg.keepCount)
	case ActionUpload:
		msgN, msgB, err = j.uploadMessages(ctx, cfg.target, olderThan, cfg.keepCount)
	}
	rep.Messages, rep.Bytes = msgN, msgB
	if err != nil {
		return rep, err
	}

	if err = ctx.Err(); err != nil {
		return rep, err
	}

	var runN int
	var runB int64
	switch cfg.action {
	case ActionDelete:
		runN, runB, err = j.deleteRuns(ctx, olderThan, cfg.keepCount)
	case ActionArchive:
		runN, runB, err = j.archiveRuns(ctx, cfg.target, olderThan, cfg.keepCount)
	case ActionUpload:
		runN, runB, err = j.uploadRuns(ctx, cfg.target, olderThan, cfg.keepCount)
	}
	rep.Runs, rep.Bytes = runN, rep.Bytes+runB
	return rep, err
}

// retentionConfig 是校验后的保留设置。
type retentionConfig struct {
	action    string
	target    string
	keepDays  int
	keepCount int
}

// readSettings 读取并校验保留设置。
// skipReason 非空表示本轮应整体跳过（已含原因）；err 仅表示存储读取失败。
//
// 校验顺序：数值非法 → 保留条件全 0（安全默认）→ 动作非法 → 动作目标缺失。
func (j *Job) readSettings(ctx context.Context) (cfg retentionConfig, skipReason string, err error) {
	cfg.action, err = j.settingString(ctx, KeyAction)
	if err != nil {
		return cfg, "", err
	}
	if cfg.action == "" {
		cfg.action = ActionDelete
	}
	rawDays, err := j.settingString(ctx, KeyKeepDays)
	if err != nil {
		return cfg, "", err
	}
	rawCount, err := j.settingString(ctx, KeyKeepCount)
	if err != nil {
		return cfg, "", err
	}
	cfg.target, err = j.settingString(ctx, KeyTarget)
	if err != nil {
		return cfg, "", err
	}

	if perr := parseIntSetting(rawDays, KeyKeepDays, &cfg.keepDays); perr != nil {
		return cfg, perr.Error(), nil
	}
	if perr := parseIntSetting(rawCount, KeyKeepCount, &cfg.keepCount); perr != nil {
		return cfg, perr.Error(), nil
	}

	// 安全默认：两个保留条件都为 0 → 不动任何数据。
	if cfg.keepDays == 0 && cfg.keepCount == 0 {
		return cfg, "保留条件全 0（安全默认，不处理任何数据）", nil
	}

	switch cfg.action {
	case ActionDelete:
	case ActionArchive, ActionUpload:
		if cfg.target == "" {
			return cfg, fmt.Sprintf("retention: %s 动作缺 %s 目标", cfg.action, KeyTarget), nil
		}
	default:
		return cfg, fmt.Sprintf("retention: %s 非法（%q，应为 delete|archive|upload）", KeyAction, cfg.action), nil
	}
	return cfg, "", nil
}

// settingString 读取设置值（缺省空串）。
func (j *Job) settingString(ctx context.Context, key string) (string, error) {
	s, err := j.st.GetSetting(ctx, key)
	if err != nil {
		return "", err
	}
	if s == nil {
		return "", nil
	}
	return strings.TrimSpace(s.Value), nil
}

// parseIntSetting 解析非负整数设置；空串=0；非法或负值返回错误。
func parseIntSetting(raw, key string, out *int) error {
	if raw == "" {
		*out = 0
		return nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("retention: %s 非法（%q）", key, raw)
	}
	if v < 0 {
		return fmt.Errorf("retention: %s 不能为负（%q）", key, raw)
	}
	*out = v
	return nil
}

// listFunc 拉取一页候选 ID。
type listFunc func(ctx context.Context) ([]string, error)

// processFunc 处理一页候选 ID；返回错误则停止继续分页。
type processFunc func(ctx context.Context, ids []string) error

// pageBatches 分页执行保留候选处理：每页最多 batchLimit 个 ID，
// 跳过本轮已处理过的（删除失败的行会再次命中候选，防止死循环），
// 直到取不满一批、没有新候选、ctx 取消，或 process 返回错误。
func pageBatches(ctx context.Context, list listFunc, process processFunc) error {
	seen := make(map[string]struct{})
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ids, err := list(ctx)
		if err != nil {
			return err
		}
		fresh := make([]string, 0, len(ids))
		for _, id := range ids {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				fresh = append(fresh, id)
			}
		}
		if len(fresh) == 0 {
			return nil // 无新候选：本轮结束
		}
		if err := process(ctx, fresh); err != nil {
			return err
		}
		if len(ids) < batchLimit {
			return nil // 不足一批：候选耗尽
		}
	}
}
