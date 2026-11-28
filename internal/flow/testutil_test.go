package flow

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/obs"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// testProvider：假插件（send 节点查版本用）。
type testProvider struct{ id, version string }

func (p testProvider) ID() string      { return p.id }
func (p testProvider) Version() string { return p.version }
func (p testProvider) Mode() core.Mode { return core.ModeOutbound }
func (p testProvider) Capabilities() core.Caps {
	return core.Caps{Modes: []core.Mode{core.ModeOutbound}}
}
func (p testProvider) Validate(json.RawMessage) error { return nil }
func (p testProvider) Send(context.Context, *core.Message, json.RawMessage) (*core.SendResult, error) {
	return &core.SendResult{OK: true, ExternalID: "ext-test"}, nil
}

// newTestEnv 组装 memstore + 假插件注册 + Runner。
func newTestEnv(t *testing.T) (*memstore.MemStore, *plugin.Registry, *Runner) {
	t.Helper()
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(testProvider{id: "test-provider", version: "1.2.3"}); err != nil {
		t.Fatal(err)
	}
	return st, reg, NewRunner(st, reg, obs.Nop(), slog.Default())
}

// mustSpec 解析裸 PipelineSpec JSON。
func mustSpec(t *testing.T, raw string) core.PipelineSpec {
	t.Helper()
	var spec core.PipelineSpec
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		t.Fatalf("解析 spec: %v", err)
	}
	return spec
}

// mustMessage 在 store 中创建消息（send 节点的锚点）。
func mustMessage(t *testing.T, st store.Store, id string) {
	t.Helper()
	now := time.Now()
	msg := store.MessageRecord{
		ID:        id,
		RouteID:   "route-test",
		Payload:   map[string]any{},
		Status:    core.MessageStatusQueued,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if _, err := st.Enqueue(context.Background(), msg, nil); err != nil {
		t.Fatalf("创建消息: %v", err)
	}
}

// mustChannel 在 store 中创建渠道。
func mustChannel(t *testing.T, st store.Store, id, providerID string) {
	t.Helper()
	now := time.Now()
	if err := st.CreateChannel(context.Background(), store.ChannelRecord{
		ID: id, ProviderID: providerID, Name: id,
		Config:  json.RawMessage(`{"endpoint":"http://example.invalid"}`),
		Enabled: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("创建渠道: %v", err)
	}
}

// mustStart 创建运行并返回记录。
func mustStart(t *testing.T, st store.Store, messageID string, spec core.PipelineSpec, input Input) store.RunRecord {
	t.Helper()
	run, err := StartRun(context.Background(), st, "route-test", messageID, spec, input)
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	return run
}

// fetchRun 重新读取运行行。
func fetchRun(t *testing.T, st store.Store, id string) store.RunRecord {
	t.Helper()
	r, err := st.GetRun(context.Background(), id)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	return *r
}

// nodeRec 读取顶层节点记录（iteration=-1）。
func nodeRec(t *testing.T, st store.Store, runID, nodeID string) store.NodeRunRecord {
	t.Helper()
	recs, err := st.ListNodeRuns(context.Background(), runID)
	if err != nil {
		t.Fatalf("ListNodeRuns: %v", err)
	}
	for _, r := range recs {
		if r.NodeID == nodeID && r.Iteration == -1 {
			return r
		}
	}
	t.Fatalf("节点 %s 无记录", nodeID)
	return store.NodeRunRecord{}
}

// assertNodeStatus 断言顶层节点状态（尚无记录的节点视为 pending）。
func assertNodeStatus(t *testing.T, st store.Store, runID, nodeID, want string) {
	t.Helper()
	recs, err := st.ListNodeRuns(context.Background(), runID)
	if err != nil {
		t.Fatalf("ListNodeRuns: %v", err)
	}
	for _, r := range recs {
		if r.NodeID == nodeID && r.Iteration == -1 {
			if r.Status != want {
				t.Fatalf("节点 %s 状态 = %s，期望 %s（error=%s）", nodeID, r.Status, want, r.Error)
			}
			return
		}
	}
	if want == core.NodeStatusPending {
		return // 未开始执行的节点没有记录，符合预期
	}
	t.Fatalf("节点 %s 无记录（期望 %s）", nodeID, want)
}

// outputAny 反序列化节点输出。
func outputAny(t *testing.T, rec store.NodeRunRecord) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(rec.Output, &v); err != nil {
		t.Fatalf("节点 %s 输出解析: %v（原始 %s）", rec.NodeID, err, rec.Output)
	}
	return v
}

// outputMap 反序列化节点输出为 map。
func outputMap(t *testing.T, rec store.NodeRunRecord) map[string]any {
	t.Helper()
	m, ok := outputAny(t, rec).(map[string]any)
	if !ok {
		t.Fatalf("节点 %s 输出不是 map: %s", rec.NodeID, rec.Output)
	}
	return m
}

// deliveries 读取消息下的全部投递行。
func deliveries(t *testing.T, st store.Store, messageID string) []store.OutboxRecord {
	t.Helper()
	d, err := st.GetMessage(context.Background(), messageID)
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	return d.Deliveries
}

// waitClaimed 轮询 ClaimRuns 直到指定运行被认领（到期唤醒路径）。
func waitClaimed(t *testing.T, st store.Store, runID string) store.RunRecord {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		claimed, err := st.ClaimRuns(context.Background(), "owner-wait", time.Now(), time.Minute, 10)
		if err != nil {
			t.Fatalf("ClaimRuns: %v", err)
		}
		for _, r := range claimed {
			if r.ID == runID {
				return r
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("运行 %s 在 5s 内未到期认领", runID)
	return store.RunRecord{}
}
