package hosted

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// ---------------------------------------------------------------------------
// Broadcaster —— 多实例会话广播（miniredis）：
// 两个 Server 共享一个 miniredis，A 发布 B 本地会话收到、回环不重发。
// ---------------------------------------------------------------------------

// captureSession 把 Send 的信封记录下来（断言用）。
type captureSession struct {
	mu  sync.Mutex
	got [][]byte
}

func (c *captureSession) send(env []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, append([]byte(nil), env...))
	return nil
}

func (c *captureSession) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.got)
}

func (c *captureSession) last() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.got) == 0 {
		return nil
	}
	return c.got[len(c.got)-1]
}

// waitCount 等待会话收到 n 条（异步广播用）。
func waitCount(t *testing.T, c *captureSession, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c.count() >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待 %d 条信封超时，实际 %d", n, c.count())
}

// newBusServer 构造带 Redis 广播总线的 Server（instanceID 固定便于断言回环）。
func newBusServer(t *testing.T, mr *miniredis.Miniredis, instanceID string) (*Server, context.CancelFunc) {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	srv := NewServer(discardLog())
	srv.Broadcaster = NewRedisBroadcaster(client, instanceID, discardLog())
	ctx, cancel := context.WithCancel(context.Background())
	if err := srv.StartBroadcast(ctx); err != nil {
		cancel()
		t.Fatalf("StartBroadcast: %v", err)
	}
	t.Cleanup(srv.Close)
	return srv, cancel
}

// TestBroadcast_单实例无总线 未配置 Broadcaster 时行为与现状完全一致。
func TestBroadcast_单实例无总线(t *testing.T) {
	srv := NewServer(discardLog())
	cap := &captureSession{}
	srv.Registry.Join("ch", &Session{
		ID: "s1", ChannelID: "ch", Send: cap.send, Close: func() {},
	})

	results, online, failed := srv.Broadcast("ch", []byte("env"))
	if online != 1 || failed != 0 {
		t.Fatalf("无总线广播：online=%d failed=%d，期望 1/0", online, failed)
	}
	if len(results) != 1 || !results[0].OK {
		t.Fatalf("无总线广播结果异常：%+v", results)
	}
	if cap.count() != 1 || !bytes.Equal(cap.last(), []byte("env")) {
		t.Fatalf("无总线本地会话应收 1 条原始信封，实际 %d 条", cap.count())
	}
	if srv.Online("ch") != 1 {
		t.Fatalf("Online 应为 1，实际 %d", srv.Online("ch"))
	}
}

// TestBroadcast_跨实例投递与回环 两个 Server 共享一个 miniredis：
// A 发布 → A 本地会话 1 条（本地直写）、B 本地会话 1 条（总线投递）、无回环重发。
func TestBroadcast_跨实例投递与回环(t *testing.T) {
	mr := miniredis.RunT(t)
	srvA, cancelA := newBusServer(t, mr, "inst-a")
	defer cancelA()
	srvB, cancelB := newBusServer(t, mr, "inst-b")
	defer cancelB()

	capA := &captureSession{}
	capB := &captureSession{}
	srvA.Registry.Join("ch", &Session{ID: "a1", ChannelID: "ch", Send: capA.send, Close: func() {}})
	srvB.Registry.Join("ch", &Session{ID: "b1", ChannelID: "ch", Send: capB.send, Close: func() {}})

	env := []byte(`{"id":"m1","title":"hi"}`)
	if _, online, _ := srvA.Broadcast("ch", env); online != 1 {
		t.Fatalf("A 本地应投递 1 条，实际 %d", online)
	}

	// B 的本地会话经总线收到
	waitCount(t, capB, 1)
	if !bytes.Equal(capB.last(), env) {
		t.Fatalf("B 收到信封不匹配：%q", capB.last())
	}

	// 回环不重发：A 本地只应有 1 条（本地直写），等一段时间确认无第二条
	time.Sleep(300 * time.Millisecond)
	if n := capA.count(); n != 1 {
		t.Fatalf("A 本地应恰好 1 条（回环不重发），实际 %d 条", n)
	}
	// B 侧也不应重复（远端消息只写本地、不再转发）
	if n := capB.count(); n != 1 {
		t.Fatalf("B 应恰好 1 条（远端不转发），实际 %d 条", n)
	}
}

// TestBroadcast_回环按Origin丢弃 本实例发布的消息订阅侧直接丢弃（不回调 handler）。
func TestBroadcast_回环按Origin丢弃(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	bc := NewRedisBroadcaster(client, "inst-self", discardLog())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	called := make(chan string, 4)
	if err := bc.Subscribe(ctx, func(ch string, env []byte) {
		called <- ch
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	// 本实例发布 → 回环消息应被丢弃
	if err := bc.Publish("ch1", []byte("self")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	select {
	case ch := <-called:
		t.Fatalf("回环消息不应触发 handler，实际回调 channel=%s", ch)
	case <-time.After(300 * time.Millisecond):
	}

	// 其他实例发布 → 应触发 handler
	other := NewRedisBroadcaster(client, "inst-other", discardLog())
	if err := other.Publish("ch1", []byte("remote")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	select {
	case ch := <-called:
		if ch != "ch1" {
			t.Fatalf("handler 收到 channel=%s，期望 ch1", ch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("远端消息应触发 handler，超时未收到")
	}
}

// TestEnableRedisBroadcast_一行装配 空 addr = 不启用（单实例行为不变）；
// 非空 addr 接入总线并启动回环。
func TestEnableRedisBroadcast_一行装配(t *testing.T) {
	// 空 addr：不启用，行为与现状一致
	srv := NewServer(discardLog())
	if err := srv.EnableRedisBroadcast(context.Background(), "", "", 0); err != nil {
		t.Fatalf("空 addr 不应报错：%v", err)
	}
	if srv.Broadcaster != nil {
		t.Fatal("空 addr 不应装配 Broadcaster")
	}
	cap := &captureSession{}
	srv.Registry.Join("ch", &Session{ID: "s1", ChannelID: "ch", Send: cap.send, Close: func() {}})
	srv.Broadcast("ch", []byte("env"))
	if cap.count() != 1 {
		t.Fatalf("空 addr 广播应只写本地会话，实际 %d 条", cap.count())
	}

	// 非空 addr：接入 miniredis 总线，端到端收发
	mr := miniredis.RunT(t)
	srv2 := NewServer(discardLog())
	srv3 := NewServer(discardLog())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := srv2.EnableRedisBroadcast(ctx, mr.Addr(), "", 0); err != nil {
		t.Fatalf("EnableRedisBroadcast: %v", err)
	}
	if err := srv3.EnableRedisBroadcast(ctx, mr.Addr(), "", 0); err != nil {
		t.Fatalf("EnableRedisBroadcast: %v", err)
	}
	if srv2.Broadcaster == nil || srv3.Broadcaster == nil {
		t.Fatal("非空 addr 应装配 Broadcaster")
	}

	got := &captureSession{}
	srv3.Registry.Join("ch", &Session{ID: "s3", ChannelID: "ch", Send: got.send, Close: func() {}})
	srv2.Broadcast("ch", []byte("hello"))
	waitCount(t, got, 1)
	if !bytes.Equal(got.last(), []byte("hello")) {
		t.Fatalf("远端会话收到信封不匹配：%q", got.last())
	}
}

// TestBroadcast_远端消息只写本地 会话失败计数照常统计（远端与本地同语义）。
func TestBroadcast_远端消息只写本地(t *testing.T) {
	mr := miniredis.RunT(t)
	srvA, cancelA := newBusServer(t, mr, "inst-a2")
	defer cancelA()
	srvB, cancelB := newBusServer(t, mr, "inst-b2")
	defer cancelB()

	good := &captureSession{}
	// 慢消费者：Send 永远失败 → 远端投递应计 failed 并移除
	srvB.Registry.Join("ch", &Session{
		ID: "b-good", ChannelID: "ch", Send: good.send, Close: func() {},
	})
	srvB.Registry.Join("ch", &Session{
		ID: "b-bad", ChannelID: "ch",
		Send:  func([]byte) error { return ErrSlowConsumer },
		Close: func() {},
	})

	srvA.Broadcast("ch", []byte("env"))
	waitCount(t, good, 1)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if srvB.Online("ch") == 1 {
			return // 坏会话已被移除
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("坏会话应被移除，Online=%d", srvB.Online("ch"))
}
