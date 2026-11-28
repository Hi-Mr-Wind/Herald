package memstore

import (
	"context"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// UpdateMessageContext 契约（store.Store.UpdateMessageContext）单测。
// 与 sqlstore/update_context_test.go 同一组断言（两实现一致）：
// 整体替换 / nil→空 map / 数字 JSON 往返同型（float64）/ 首次原值快照幂等保留 /
// 其余 metadata 键保留 / updated_at 推进 / NotFound。
func TestUpdateMessageContext(t *testing.T) {
	m := New()
	ctx := context.Background()
	now := time.Now()
	origPayload := map[string]any{"title": "原", "n": 1}
	origVars := map[string]string{"env": "prod"}
	msg := store.MessageRecord{
		ID:        "msg-uc",
		RouteID:   "route-test",
		Payload:   origPayload,
		Variables: origVars,
		Metadata:  map[string]string{"trace": "t1"},
		Status:    core.MessageStatusQueued,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if _, err := m.Enqueue(ctx, msg, nil); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	// 首次 apply：整体替换 + 快照首次原值。
	time.Sleep(2 * time.Millisecond)
	if err := m.UpdateMessageContext(ctx, "msg-uc",
		map[string]any{"title": "改", "n": 2},
		map[string]string{"env": "prod", "marked": "true"},
		&store.OriginalContext{Payload: origPayload, Variables: origVars}); err != nil {
		t.Fatalf("UpdateMessageContext: %v", err)
	}
	d, err := m.GetMessage(ctx, "msg-uc")
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	got := d.Message
	if got.Payload["title"] != "改" {
		t.Fatalf("payload.title = %v", got.Payload["title"])
	}
	// JSON 往返同型：数字统一 float64（与 sqlstore TEXT 读回一致）。
	if got.Payload["n"] != float64(2) {
		t.Fatalf("payload.n = %v (%T)，期望 float64(2)", got.Payload["n"], got.Payload["n"])
	}
	if got.Variables["marked"] != "true" || got.Variables["env"] != "prod" {
		t.Fatalf("variables = %v", got.Variables)
	}
	// 其余 metadata 键保留 + 首次原值快照（JSON 文本）。
	if got.Metadata["trace"] != "t1" {
		t.Fatalf("metadata.trace 应保留: %v", got.Metadata)
	}
	if got.Metadata[store.MetadataOriginalPayload] != `{"n":1,"title":"原"}` {
		t.Fatalf("__original_payload = %q", got.Metadata[store.MetadataOriginalPayload])
	}
	if got.Metadata[store.MetadataOriginalVariables] != `{"env":"prod"}` {
		t.Fatalf("__original_variables = %q", got.Metadata[store.MetadataOriginalVariables])
	}
	if !got.UpdatedAt.After(now) {
		t.Fatalf("updated_at 未推进: %v", got.UpdatedAt)
	}

	// 二次 apply：后写覆盖（LWW），快照不被覆盖。
	if err := m.UpdateMessageContext(ctx, "msg-uc",
		map[string]any{"title": "再改"},
		map[string]string{"env": "stage"},
		&store.OriginalContext{Payload: map[string]any{"title": "不该写入"}, Variables: map[string]string{"x": "y"}}); err != nil {
		t.Fatalf("UpdateMessageContext #2: %v", err)
	}
	d2, _ := m.GetMessage(ctx, "msg-uc")
	if d2.Message.Payload["title"] != "再改" {
		t.Fatalf("payload = %v，期望后写覆盖", d2.Message.Payload)
	}
	if _, ok := d2.Message.Payload["n"]; ok {
		t.Fatalf("整体替换应移除未再传的键: %v", d2.Message.Payload)
	}
	if d2.Message.Metadata[store.MetadataOriginalPayload] != `{"n":1,"title":"原"}` {
		t.Fatalf("快照应保持首次 apply 原值: %q", d2.Message.Metadata[store.MetadataOriginalPayload])
	}
	if d2.Message.Metadata[store.MetadataOriginalVariables] != `{"env":"prod"}` {
		t.Fatalf("快照应保持首次 apply 原值: %q", d2.Message.Metadata[store.MetadataOriginalVariables])
	}
}

// UpdateMessageContext：original 为 nil 不写快照；nil payload/variables 按空 map；
// 消息不存在 → ErrNotFound。
func TestUpdateMessageContext_nil与NotFound(t *testing.T) {
	m := New()
	ctx := context.Background()
	now := time.Now()
	msg := store.MessageRecord{
		ID: "msg-uc2", RouteID: "route-test",
		Payload: map[string]any{"a": 1}, Variables: map[string]string{"v": "1"},
		Status: core.MessageStatusQueued, CreatedAt: now, UpdatedAt: now,
	}
	if _, err := m.Enqueue(ctx, msg, nil); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	// original=nil：不写快照；nil payload/variables → 空 map。
	if err := m.UpdateMessageContext(ctx, "msg-uc2", nil, nil, nil); err != nil {
		t.Fatalf("UpdateMessageContext: %v", err)
	}
	d, err := m.GetMessage(ctx, "msg-uc2")
	if err != nil {
		t.Fatalf("GetMessage: %v", err)
	}
	if d.Message.Payload == nil || len(d.Message.Payload) != 0 {
		t.Fatalf("payload 应为空 map: %v", d.Message.Payload)
	}
	if d.Message.Variables == nil || len(d.Message.Variables) != 0 {
		t.Fatalf("variables 应为空 map: %v", d.Message.Variables)
	}
	if _, ok := d.Message.Metadata[store.MetadataOriginalPayload]; ok {
		t.Fatalf("original=nil 不应写快照: %v", d.Message.Metadata)
	}

	// 消息不存在 → ErrNotFound。
	if err := m.UpdateMessageContext(ctx, "nope", map[string]any{}, map[string]string{}, nil); err != store.ErrNotFound {
		t.Fatalf("err = %v，期望 ErrNotFound", err)
	}
}
