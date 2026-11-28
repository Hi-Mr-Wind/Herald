package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/flow"
	"github.com/hi-mr-wind/herald/internal/obs"
)

const testWorkflow = `{
  "apiVersion": "herald/v1alpha1",
  "kind": "Pipeline",
  "spec": {
    "trigger": {"type": "api"},
    "nodes": [
      {"id": "c1", "type": "condition", "with": {"expr": "payload.level == 'high'"}},
      {"id": "s1", "type": "send", "with": {"channel": "ch-w", "await": true}},
      {"id": "s2", "type": "send", "with": {"channel": "ch-w", "await": true}}
    ],
    "edges": [
      {"from": "c1", "to": "s1", "when": "true"},
      {"from": "c1", "to": "s2", "when": "false"}
    ]
  }
}`

func postJSON(t *testing.T, h *harness, path string, body any) (int, map[string]any) {
	t.Helper()
	buf, _ := json.Marshal(body)
	r, err := h.ts.Client().Post(h.ts.URL+path, "application/json", bytes.NewReader(buf))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(r.Body).Decode(&out)
	return r.StatusCode, out
}

func TestM4_工作流全链路与断点续跑(t *testing.T) {
	h := newHarness(t, "")

	// 渠道 + 工作流路由（条件分流 → send await）。
	if code, out := postJSON(t, h, "/v1/admin/channels", map[string]any{
		"id": "ch-w", "provider_id": "webhook-test", "name": "工作流渠道",
		"config": map[string]any{"endpoint": "http://example.invalid"},
	}); code != http.StatusCreated {
		t.Fatalf("建渠道: %d %v", code, out)
	}
	if code, out := postJSON(t, h, "/v1/admin/routes", map[string]any{
		"id": "r-w", "name": "工作流路由",
		"workflow":    json.RawMessage(testWorkflow),
		"channel_ids": []string{},
	}); code != http.StatusCreated {
		t.Fatalf("建工作流路由: %d %v", code, out)
	}

	// notify → 创建消息 + 运行。
	code, out := postJSON(t, h, "/v1/notify", map[string]any{
		"route_id": "r-w", "payload": map[string]any{"level": "high", "title": "w"},
	})
	if code != http.StatusAccepted {
		t.Fatalf("notify: %d %v", code, out)
	}
	msgID, _ := out["message_id"].(string)

	runner := flow.NewRunner(h.st, h.reg, obs.Nop(), slog.Default())
	ctx := context.Background()

	// 执行第一阶段：condition → s1 waiting（outbox 已展开），s2 skipped。
	runs, err := h.st.ListRuns(ctx, "r-w", 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("运行应有 1 个: %v %v", runs, err)
	}
	if err := runner.Execute(ctx, runs[0]); err != nil {
		t.Fatalf("执行第一阶段: %v", err)
	}
	run, nodes, err := h.st.GetRunDetail(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	assertNode := func(nodeID, want string) {
		t.Helper()
		for _, n := range nodes {
			if n.NodeID == nodeID {
				if n.Status != want {
					t.Fatalf("节点 %s 状态 %s，希望 %s", nodeID, n.Status, want)
				}
				return
			}
		}
		t.Fatalf("节点 %s 无记录", nodeID)
	}
	assertNode("c1", core.NodeStatusSucceeded)
	assertNode("s1", core.NodeStatusWaiting) // await：等待投递终态
	assertNode("s2", core.NodeStatusSkipped) // 假分支跳过传播
	if run.Status != core.RunStatusWaiting {
		t.Fatalf("运行应 waiting: %s", run.Status)
	}

	// 消息名下已挂动态展开的投递（send 节点 → AppendDeliveries）。
	d, err := h.st.GetMessage(ctx, msgID)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Deliveries) != 1 {
		t.Fatalf("应动态展开 1 个投递: %d", len(d.Deliveries))
	}

	// 投递完成（复用 worker 全链路）。
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := &engine.Worker{
		Store: h.st, Plugins: h.reg,
		Policy:  engine.RetryPolicy{MaxAttempts: 3, BaseBackoff: time.Millisecond, MaxBackoff: 10 * time.Millisecond},
		Workers: 2, Poll: 5 * time.Millisecond, Lease: 2 * time.Second, Timeout: time.Second,
	}
	go func() { _ = w.Run(wctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if d, _ := h.st.GetMessage(ctx, msgID); d != nil && d.Message.Status == core.MessageStatusSent {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()

	// 执行第二阶段（断点续跑）：s1 终态，运行完成。
	run2, err := h.st.GetRun(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Execute(ctx, *run2); err != nil {
		t.Fatalf("执行第二阶段: %v", err)
	}
	run3, nodes3, err := h.st.GetRunDetail(ctx, runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if run3.Status != core.RunStatusSucceeded {
		t.Fatalf("运行应 succeeded: %s（error=%s）", run3.Status, run3.Error)
	}
	for _, n := range nodes3 {
		if n.NodeID == "s1" && n.Status != core.NodeStatusSucceeded {
			t.Fatalf("s1 应 succeeded: %s", n.Status)
		}
	}

	// 运行查询端点。
	resp, err := h.ts.Client().Get(h.ts.URL + "/v1/admin/runs/" + runs[0].ID)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET runs: %v %d", err, resp.StatusCode)
	}
	resp.Body.Close()
}

func TestM4_干跑与校验拒绝(t *testing.T) {
	h := newHarness(t, "")
	postJSON(t, h, "/v1/admin/channels", map[string]any{
		"id": "ch-w", "provider_id": "webhook-test", "name": "工作流渠道",
		"config": map[string]any{"endpoint": "http://example.invalid"},
	})

	// 干跑预览（不落库）。
	postJSON(t, h, "/v1/admin/routes", map[string]any{
		"id": "r-dry", "name": "干跑路由", "workflow": json.RawMessage(testWorkflow),
	})
	code, out := postJSON(t, h, "/v1/admin/routes/r-dry/dry-run", map[string]any{
		"payload": map[string]any{"level": "high"},
	})
	if code != http.StatusOK {
		t.Fatalf("干跑: %d %v", code, out)
	}
	nodes, _ := out["nodes"].([]any)
	if len(nodes) == 0 {
		t.Fatalf("干跑应有节点预览: %v", out)
	}
	runs, _ := h.st.ListRuns(context.Background(), "r-dry", 10)
	if len(runs) != 0 {
		t.Fatalf("干跑不应落库: %d", len(runs))
	}

	// 未实现节点类型（ai.*）→ 400。
	code, out = postJSON(t, h, "/v1/admin/routes", map[string]any{
		"id": "r-bad", "name": "坏", "workflow": json.RawMessage(`{
		  "apiVersion":"herald/v1alpha1","kind":"Pipeline",
		  "spec":{"trigger":{"type":"api"},
		    "nodes":[{"id":"a1","type":"ai.summarize","with":{"input":"x"}}],"edges":[]}
		}`),
	})
	if code != http.StatusBadRequest {
		t.Fatalf("ai.* 节点应被校验拒绝: %d %v", code, out)
	}
	// 坏表达式 → 400。
	code, _ = postJSON(t, h, "/v1/admin/routes", map[string]any{
		"id": "r-bad2", "name": "坏2", "workflow": json.RawMessage(`{
		  "apiVersion":"herald/v1alpha1","kind":"Pipeline",
		  "spec":{"trigger":{"type":"api"},
		    "nodes":[{"id":"c1","type":"condition","with":{"expr":"payload.["}}],"edges":[]}
		}`),
	})
	if code != http.StatusBadRequest {
		t.Fatalf("坏表达式应被校验拒绝: %d", code)
	}
}
