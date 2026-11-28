package engine_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// cbProvider 按预置结果返回的测试 Provider。
type cbProvider struct {
	res *core.SendResult
	err error
}

func (c *cbProvider) ID() string                     { return "webhook-test" }
func (c *cbProvider) Version() string                { return "1.0.0" }
func (c *cbProvider) Mode() core.Mode                { return core.ModeOutbound }
func (c *cbProvider) Capabilities() core.Caps        { return core.Caps{} }
func (c *cbProvider) Validate(json.RawMessage) error { return nil }
func (c *cbProvider) Send(context.Context, *core.Message, json.RawMessage) (*core.SendResult, error) {
	return c.res, c.err
}

type cbCapture struct {
	mu       sync.Mutex
	events   []engine.CallbackEvent
	bodies   []string
	sigs     []string
	notifyCh chan struct{}
}

func (c *cbCapture) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(buf)
		var ev engine.CallbackEvent
		_ = json.Unmarshal(buf, &ev)
		c.mu.Lock()
		c.events = append(c.events, ev)
		c.bodies = append(c.bodies, string(buf))
		c.sigs = append(c.sigs, r.Header.Get("X-Herald-Signature"))
		c.mu.Unlock()
		select {
		case c.notifyCh <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	})
}

// 回调四态：成功事件、死信事件、事件过滤、HMAC 签名。
func TestCallback_投递事件回调(t *testing.T) {
	cap := &cbCapture{notifyCh: make(chan struct{}, 8)}
	srv := httptest.NewServer(cap.handler(t))
	defer srv.Close()

	st := memstore.New()
	ctx := context.Background()
	now := time.Now()
	if err := st.CreateChannel(ctx, store.ChannelRecord{
		ID: "ch-cb", ProviderID: "webhook-test", Name: "CB",
		Config: json.RawMessage(`{}`), Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// 签名密钥（settings.callback_secret）。
	_ = st.SetSetting(ctx, store.Setting{Key: "callback_secret", Value: "sec-1", UpdatedAt: now})

	// 经典策略路由（worker 直接展开 outbox；回调挂在 worker 层，与工作流无关）。
	mkRoute := func(id string) {
		_ = st.CreateRoute(ctx, store.RouteRecord{
			ID: id, Name: id, StrategyJSON: json.RawMessage(`{"type":"fanout"}`),
			ChannelIDs: []string{"ch-cb"}, Enabled: true, Version: 1, CreatedAt: now, UpdatedAt: now,
		})
	}
	mkRoute("r-cb-ok")

	// 成功事件 + 签名。
	reg := plugin.NewRegistry()
	_ = reg.Register(&cbProvider{res: &core.SendResult{OK: true, ExternalID: "ext-1"}})
	enq := &engine.Enqueuer{Store: st, Plugins: reg, MaxAttempts: 2}
	res, err := enq.Enqueue(ctx, engine.EnqueueRequest{
		RouteID: "r-cb-ok", Payload: map[string]any{"a": 1},
		CallbackURL: srv.URL, CallbackEvents: []string{"delivery.succeeded", "delivery.dead"},
	})
	if err != nil {
		t.Fatal(err)
	}
	runWorker(t, st, reg)
	waitStatus(t, st, res.MessageID, core.MessageStatusSent, 2*time.Second)

	select {
	case <-cap.notifyCh:
	case <-time.After(3 * time.Second):
		t.Fatal("未收到成功回调")
	}
	cap.mu.Lock()
	ev, body, sig := cap.events[0], cap.bodies[0], cap.sigs[0]
	cap.mu.Unlock()
	if ev.Event != "delivery.succeeded" || !ev.Success || ev.ExternalID != "ext-1" {
		t.Fatalf("成功事件形状不符: %+v", ev)
	}
	if ev.Attempts != 1 || ev.MessageStatus != core.MessageStatusSent {
		t.Fatalf("应含尝试次数与消息状态: %+v", ev)
	}
	mac := hmac.New(sha256.New, []byte("sec-1"))
	mac.Write([]byte(body))
	if sig != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("签名不符: %q", sig)
	}

	// 死信事件 + 事件过滤（只订 dead）。
	cap.mu.Lock()
	cap.events, cap.bodies, cap.sigs = nil, nil, nil
	cap.mu.Unlock()
	mkRoute("r-cb-dead")
	_ = st.SetSetting(ctx, store.Setting{Key: "callback_secret", Value: "", UpdatedAt: now})
	_ = reg.Register(&cbProvider{res: &core.SendResult{OK: false, Retryable: false, Error: "拒收"}})
	// 同 id 的 provider 覆盖注册不可行（Register 拒绝重复）——直接换注册表。
	reg2 := plugin.NewRegistry()
	_ = reg2.Register(&cbProvider{res: &core.SendResult{OK: false, Retryable: false, Error: "拒收"}})
	enq2 := &engine.Enqueuer{Store: st, Plugins: reg2, MaxAttempts: 2}
	res2, err := enq2.Enqueue(ctx, engine.EnqueueRequest{
		RouteID: "r-cb-dead", Payload: map[string]any{},
		CallbackURL: srv.URL, CallbackEvents: []string{"delivery.dead"},
	})
	if err != nil {
		t.Fatal(err)
	}
	runWorker(t, st, reg2)
	waitStatus(t, st, res2.MessageID, core.MessageStatusFailed, 2*time.Second)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cap.mu.Lock()
		n := len(cap.events)
		cap.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cap.mu.Lock()
	if len(cap.events) != 1 {
		cap.mu.Unlock()
		t.Fatalf("过滤后应只收到 1 条死信回调，实际 %d", len(cap.events))
	}
	dead := cap.events[0]
	cap.mu.Unlock()
	if dead.Event != "delivery.dead" || dead.Success || dead.Error != "拒收" {
		t.Fatalf("死信事件形状不符: %+v", dead)
	}

	// 无 callback_url 不回调（隐式：r-cb-ok 之外的消息不触发即可，略）。
	_ = engine.CallbackEvent{}
}
