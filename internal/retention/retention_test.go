package retention

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// fixedNow 是测试固定时间：Job.now 固定到它，文件名与相对天数都可断言。
var fixedNow = time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

// testConfigSnapshot 是含敏感键的渠道配置快照（脱敏断言用）。
const testConfigSnapshot = `{"api_key":"sk-super-secret","password":"hunter2","nested":{"access_token":"tok-123"},"region":"cn"}`

// testSecrets 是不得出现在冷备/上传产物里的明文凭据。
var testSecrets = []string{"sk-super-secret", "hunter2", "tok-123"}

func newTestJob(t *testing.T) (*Job, *memstore.MemStore) {
	t.Helper()
	st := memstore.New()
	j := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.now = func() time.Time { return fixedNow }
	return j, st
}

func setSetting(t *testing.T, st store.Store, key, val string) {
	t.Helper()
	if err := st.SetSetting(context.Background(), store.Setting{Key: key, Value: val}); err != nil {
		t.Fatalf("SetSetting(%s): %v", key, err)
	}
}

// setRetention 一次写入一组保留设置。
func setRetention(t *testing.T, st store.Store, action string, days, count int, target string) {
	t.Helper()
	setSetting(t, st, KeyAction, action)
	setSetting(t, st, KeyKeepDays, strconv.Itoa(days))
	setSetting(t, st, KeyKeepCount, strconv.Itoa(count))
	setSetting(t, st, KeyTarget, target)
}

// seedMessage 写入一条消息 + 一条投递（config_snapshot 含敏感键）+ 一次尝试。
func seedMessage(t *testing.T, st store.Store, id string, created time.Time) {
	t.Helper()
	ctx := context.Background()
	_, err := st.Enqueue(ctx, store.MessageRecord{
		ID:        id,
		RouteID:   "route-1",
		Format:    "text",
		Targets:   []core.Target{{Kind: "user", ID: "u1"}},
		Payload:   map[string]any{"title": "title-" + id, "body": "hello-" + id},
		Priority:  core.PriorityNormal,
		Status:    core.MessageStatusSent,
		CreatedAt: created,
		UpdatedAt: created,
	}, []store.OutboxRecord{{
		ID:             "ob-" + id,
		ChannelID:      "ch-1",
		ProviderID:     "test",
		PluginVersion:  "1.0.0",
		ConfigSnapshot: json.RawMessage(testConfigSnapshot),
		Target:         "user:u1",
		Status:         core.OutboxStatusDead,
		Attempts:       1,
		MaxAttempts:    3,
		CreatedAt:      created,
		UpdatedAt:      created,
	}})
	if err != nil {
		t.Fatalf("Enqueue(%s): %v", id, err)
	}
	if err := st.InsertAttempt(ctx, store.AttemptRecord{
		ID: "att-" + id, OutboxID: "ob-" + id, Attempt: 1,
		StartedAt: created, FinishedAt: created,
		OK: false, Retryable: false, Error: "boom-" + id,
	}); err != nil {
		t.Fatalf("InsertAttempt(%s): %v", id, err)
	}
}

// seedRun 写入一条运行 + 一条节点记录。
func seedRun(t *testing.T, st store.Store, id string, created time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateRun(ctx, store.RunRecord{
		ID:        id,
		RouteID:   "route-1",
		MessageID: "msg-anchor",
		Spec:      json.RawMessage(`{"nodes":[{"id":"n1"}]}`),
		Input:     json.RawMessage(`{"payload":{"k":"v"}}`),
		Status:    core.RunStatusSucceeded,
		CreatedAt: created,
		UpdatedAt: created,
	}); err != nil {
		t.Fatalf("CreateRun(%s): %v", id, err)
	}
	started := created
	if err := st.UpsertNodeRun(ctx, store.NodeRunRecord{
		ID: "nr-" + id, RunID: id, NodeID: "n1",
		Status: core.NodeStatusSucceeded, Iteration: -1,
		StartedAt: &started, FinishedAt: &started, UpdatedAt: created,
	}); err != nil {
		t.Fatalf("UpsertNodeRun(%s): %v", id, err)
	}
}

func mustExistMessage(t *testing.T, st store.Store, id string) {
	t.Helper()
	if _, err := st.GetMessage(context.Background(), id); err != nil {
		t.Fatalf("消息 %s 应保留: %v", id, err)
	}
}

func mustGoneMessage(t *testing.T, st store.Store, id string) {
	t.Helper()
	if _, err := st.GetMessage(context.Background(), id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("消息 %s 应已删除, got err=%v", id, err)
	}
}

func mustExistRun(t *testing.T, st store.Store, id string) {
	t.Helper()
	if _, err := st.GetRun(context.Background(), id); err != nil {
		t.Fatalf("运行 %s 应保留: %v", id, err)
	}
}

func mustGoneRun(t *testing.T, st store.Store, id string) {
	t.Helper()
	if _, err := st.GetRun(context.Background(), id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("运行 %s 应已删除, got err=%v", id, err)
	}
}

// readJSONL 读取 JSONL 文件的非空行。
func readJSONL(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s: %v", path, err)
	}
	return splitLines(string(b))
}

func splitLines(s string) []string {
	var lines []string
	for _, ln := range strings.Split(s, "\n") {
		if strings.TrimSpace(ln) != "" {
			lines = append(lines, ln)
		}
	}
	return lines
}

// ---------------------------------------------------------------------------
// delete 动作：按时间 / 按条数 / 叠加语义 / 安全默认
// ---------------------------------------------------------------------------

// 按时间保留：只删 created_at 早于 now-days 的，消息与运行同语义。
func TestSweepDeleteByDays(t *testing.T) {
	j, st := newTestJob(t)
	ctx := context.Background()
	ages := []int{10, 8, 6, 4, 2} // 天
	for i, age := range ages {
		seedMessage(t, st, fmt.Sprintf("msg_%d", i), fixedNow.AddDate(0, 0, -age))
		seedRun(t, st, fmt.Sprintf("run_%d", i), fixedNow.AddDate(0, 0, -age))
	}
	setRetention(t, st, ActionDelete, 3, 0, "")

	rep, err := j.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if rep.Messages != 4 || rep.Runs != 4 || rep.Skipped != 0 || rep.Bytes != 0 {
		t.Fatalf("report = %+v, want messages=4 runs=4 skipped=0 bytes=0", rep)
	}
	for i, age := range ages {
		if age <= 3 {
			mustExistMessage(t, st, fmt.Sprintf("msg_%d", i))
			mustExistRun(t, st, fmt.Sprintf("run_%d", i))
		} else {
			mustGoneMessage(t, st, fmt.Sprintf("msg_%d", i))
			mustGoneRun(t, st, fmt.Sprintf("run_%d", i))
		}
	}
}

// 按条数保留：最新 N 条永不删，其余清理。
func TestSweepKeepNewestCount(t *testing.T) {
	j, st := newTestJob(t)
	ctx := context.Background()
	ages := []int{10, 8, 6, 4, 2}
	for i, age := range ages {
		seedMessage(t, st, fmt.Sprintf("msg_%d", i), fixedNow.AddDate(0, 0, -age))
		seedRun(t, st, fmt.Sprintf("run_%d", i), fixedNow.AddDate(0, 0, -age))
	}
	setRetention(t, st, ActionDelete, 0, 2, "")

	rep, err := j.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if rep.Messages != 3 || rep.Runs != 3 {
		t.Fatalf("report = %+v, want messages=3 runs=3", rep)
	}
	for i, age := range ages {
		if age <= 4 { // 最新 2 条（2/4 天）保留
			mustExistMessage(t, st, fmt.Sprintf("msg_%d", i))
			mustExistRun(t, st, fmt.Sprintf("run_%d", i))
		} else {
			mustGoneMessage(t, st, fmt.Sprintf("msg_%d", i))
			mustGoneRun(t, st, fmt.Sprintf("run_%d", i))
		}
	}
}

// 叠加语义：先按时间过滤，再在过滤结果里保最新 N 条（交集语义，store 实现）。
func TestSweepDaysAndCountCombined(t *testing.T) {
	j, st := newTestJob(t)
	ctx := context.Background()
	ages := []int{10, 8, 6, 4, 2}
	for i, age := range ages {
		seedMessage(t, st, fmt.Sprintf("msg_%d", i), fixedNow.AddDate(0, 0, -age))
		seedRun(t, st, fmt.Sprintf("run_%d", i), fixedNow.AddDate(0, 0, -age))
	}
	// 时间过滤剩 {10,8} 天两条；保最新 1 条（8 天）→ 只删 10 天的。
	setRetention(t, st, ActionDelete, 7, 1, "")

	rep, err := j.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if rep.Messages != 1 || rep.Runs != 1 {
		t.Fatalf("report = %+v, want messages=1 runs=1", rep)
	}
	mustGoneMessage(t, st, "msg_0") // 10 天
	mustGoneRun(t, st, "run_0")
	for i := 1; i < len(ages); i++ {
		mustExistMessage(t, st, fmt.Sprintf("msg_%d", i))
		mustExistRun(t, st, fmt.Sprintf("run_%d", i))
	}
}

// 安全默认：days/count 全 0 → 每轮跳过，绝不误删。
func TestSweepSkipsWhenBothZero(t *testing.T) {
	j, st := newTestJob(t)
	ctx := context.Background()
	seedMessage(t, st, "msg_old", fixedNow.AddDate(0, 0, -365))
	seedRun(t, st, "run_old", fixedNow.AddDate(0, 0, -365))
	setRetention(t, st, ActionDelete, 0, 0, "")

	rep, err := j.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if rep.Skipped != 1 || rep.Messages != 0 || rep.Runs != 0 {
		t.Fatalf("report = %+v, want skipped=1 其余 0", rep)
	}
	mustExistMessage(t, st, "msg_old")
	mustExistRun(t, st, "run_old")
}

// 设置非法（动作/数值）→ 记日志跳过，不动数据。
func TestSweepInvalidSettingsSkip(t *testing.T) {
	cases := []struct {
		name   string
		action string
		days   string
		count  string
	}{
		{"非法动作", "rotate", "5", "0"},
		{"非法天数", "delete", "abc", "10"},
		{"负条数", "delete", "5", "-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j, st := newTestJob(t)
			seedMessage(t, st, "msg_old", fixedNow.AddDate(0, 0, -30))
			seedRun(t, st, "run_old", fixedNow.AddDate(0, 0, -30))
			setSetting(t, st, KeyAction, tc.action)
			setSetting(t, st, KeyKeepDays, tc.days)
			setSetting(t, st, KeyKeepCount, tc.count)

			rep, err := j.Sweep(context.Background())
			if err != nil {
				t.Fatalf("Sweep: %v", err)
			}
			if rep.Skipped != 1 || rep.Messages != 0 || rep.Runs != 0 {
				t.Fatalf("report = %+v, want skipped=1 其余 0", rep)
			}
			mustExistMessage(t, st, "msg_old")
			mustExistRun(t, st, "run_old")
		})
	}
}

// 级联：消息删除后 outbox/attempt 也没了。
func TestDeleteCascadeRemovesDeliveries(t *testing.T) {
	j, st := newTestJob(t)
	ctx := context.Background()
	seedMessage(t, st, "msg_old", fixedNow.AddDate(0, 0, -10))

	// 前置：死信投递存在（outbox 行可观察）。
	if _, total, err := st.ListDeadDeliveries(ctx, 50, 0); err != nil || total != 1 {
		t.Fatalf("前置死信投递 = %d err=%v, want 1", total, err)
	}

	setRetention(t, st, ActionDelete, 3, 0, "")
	if _, err := j.Sweep(ctx); err != nil {
		t.Fatalf("Sweep: %v", err)
	}

	// 消息 + outbox + attempts 全部不可达。
	mustGoneMessage(t, st, "msg_old")
	if _, total, err := st.ListDeadDeliveries(ctx, 50, 0); err != nil || total != 0 {
		t.Fatalf("删除后死信投递 = %d err=%v, want 0", total, err)
	}
}

// 分页：候选多于一批（200/批）时循环直到取尽，全部处理。
func TestSweepPaginatesBatches(t *testing.T) {
	j, st := newTestJob(t)
	ctx := context.Background()
	const n = 450
	for i := 0; i < n; i++ {
		seedMessage(t, st, fmt.Sprintf("msg_%03d", i), fixedNow.AddDate(0, 0, -10))
	}
	setRetention(t, st, ActionDelete, 1, 0, "")

	rep, err := j.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if rep.Messages != n {
		t.Fatalf("删除计数 = %d, want %d", rep.Messages, n)
	}
	mustGoneMessage(t, st, "msg_000")
	mustGoneMessage(t, st, fmt.Sprintf("msg_%03d", n-1))
}

// Run 的检查周期读设置，非法/非正回退 60 分钟。
func TestIntervalSetting(t *testing.T) {
	j, st := newTestJob(t)
	ctx := context.Background()
	if got := j.interval(ctx); got != 60*time.Minute {
		t.Fatalf("缺省 interval = %v, want 60m", got)
	}
	setSetting(t, st, KeyIntervalMinutes, "5")
	if got := j.interval(ctx); got != 5*time.Minute {
		t.Fatalf("interval = %v, want 5m", got)
	}
	setSetting(t, st, KeyIntervalMinutes, "abc")
	if got := j.interval(ctx); got != 60*time.Minute {
		t.Fatalf("非法 interval = %v, want 60m", got)
	}
	setSetting(t, st, KeyIntervalMinutes, "0")
	if got := j.interval(ctx); got != 60*time.Minute {
		t.Fatalf("0 interval = %v, want 60m", got)
	}
}

// 脱敏规则单测：敏感键（含嵌套/数组）替换为 ***，非敏感键保留。
func TestRedactJSON(t *testing.T) {
	raw := json.RawMessage(`{
		"api_key":"sk-1","SecretValue":"s2","ACCESS_TOKEN":"t3","db_password":"p4",
		"monkey":"keep-me","region":"cn","nested":{"inner_key":"x","ok":"y"},
		"list":[{"token":"z"},"plain",42]
	}`)
	var m map[string]any
	if err := json.Unmarshal(redactJSON(raw), &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if m["api_key"] != "***" || m["SecretValue"] != "***" || m["ACCESS_TOKEN"] != "***" || m["db_password"] != "***" {
		t.Fatalf("敏感键未脱敏: %v", m)
	}
	// "monkey" 虽含 "key" 子串仍按规则脱敏（键名含 key 即替换）。
	if m["monkey"] != "***" {
		t.Fatalf("键名含 key 应脱敏: %v", m)
	}
	if m["region"] != "cn" {
		t.Fatalf("非敏感键不应动: %v", m)
	}
	nested, _ := m["nested"].(map[string]any)
	if nested == nil || nested["inner_key"] != "***" || nested["ok"] != "y" {
		t.Fatalf("嵌套脱敏错误: %v", nested)
	}
	list, _ := m["list"].([]any)
	if len(list) != 3 {
		t.Fatalf("数组长度 = %d", len(list))
	}
	if item, _ := list[0].(map[string]any); item == nil || item["token"] != "***" {
		t.Fatalf("数组内对象未脱敏: %v", list[0])
	}
	if list[1] != "plain" || list[2] != float64(42) {
		t.Fatalf("数组标量被误改: %v", list)
	}
}

// 非法 JSON 整体脱敏（防泄凭据优先）。
func TestRedactJSONInvalid(t *testing.T) {
	got := redactJSON(json.RawMessage(`not-json`))
	if string(got) != `"***"` {
		t.Fatalf("非法 JSON 脱敏 = %s, want \"***\"", got)
	}
}
