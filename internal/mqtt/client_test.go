package mqtt

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/mqtt/mqtttest"
)

// testCtx 返回 5s 上限的测试上下文。
func testCtx(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(context.Background(), 5*time.Second)
}

func pubOpts(b *mqtttest.Broker, topic, payload string, qos byte) PublishOpts {
	return PublishOpts{Host: b.Host, Port: b.Port, Topic: topic, Payload: payload, QoS: qos}
}

func subOpts(b *mqtttest.Broker, topic string, qos byte) SubscribeOpts {
	return SubscribeOpts{Host: b.Host, Port: b.Port, Topic: topic, QoS: qos}
}

// waitMsg 等待一条订阅消息（3s 超时）。
func waitMsg(t *testing.T, ch <-chan Message) Message {
	t.Helper()
	select {
	case m := <-ch:
		return m
	case <-time.After(3 * time.Second):
		t.Fatal("等待订阅消息超时")
		return Message{}
	}
}

// expectNoMsg 断言窗口期内没有消息到达。
func expectNoMsg(t *testing.T, ch <-chan Message) {
	t.Helper()
	select {
	case m := <-ch:
		t.Fatalf("不应收到消息，实际收到: %+v", m)
	case <-time.After(400 * time.Millisecond):
	}
}

// TestPublishDelivered 端到端：Publish QoS0/1 到达订阅方（QoS1=PUBACK 后才返回成功）。
func TestPublishDelivered(t *testing.T) {
	for _, qos := range []byte{0, 1} {
		t.Run(fmt.Sprintf("qos=%d", qos), func(t *testing.T) {
			b := mqtttest.Start(t)
			c := New(nil)
			defer c.Close()

			got := make(chan Message, 4)
			subCtx, subCancel := context.WithCancel(context.Background())
			defer subCancel()
			cancel, err := c.Subscribe(subCtx, subOpts(b, "t/deliver", 1), func(m Message) { got <- m })
			if err != nil {
				t.Fatalf("订阅失败: %v", err)
			}
			defer cancel()

			ctx, done := testCtx(t)
			defer done()
			if err := c.Publish(ctx, pubOpts(b, "t/deliver", "hello-"+fmt.Sprint(qos), qos)); err != nil {
				t.Fatalf("发布失败: %v", err)
			}

			m := waitMsg(t, got)
			if m.Topic != "t/deliver" {
				t.Fatalf("topic 不符: %q", m.Topic)
			}
			if m.Payload != "hello-"+fmt.Sprint(qos) {
				t.Fatalf("payload 不符: %q", m.Payload)
			}
			if m.QoS != qos {
				t.Fatalf("QoS 不符: 期望 %d 实际 %d", qos, m.QoS)
			}
			if m.At.IsZero() {
				t.Fatal("At 未赋值")
			}
		})
	}
}

// TestSubscribeMultiTopic 同一连接多 topic 复用：两条订阅两条消息各自到达，
// 且 broker 侧只建立一条连接。
func TestSubscribeMultiTopic(t *testing.T) {
	b := mqtttest.Start(t)
	c := New(nil)
	defer c.Close()

	gotA := make(chan Message, 4)
	gotB := make(chan Message, 4)
	subCtx, subCancel := context.WithCancel(context.Background())
	defer subCancel()

	cancelA, err := c.Subscribe(subCtx, subOpts(b, "m/a", 1), func(m Message) { gotA <- m })
	if err != nil {
		t.Fatalf("订阅 m/a 失败: %v", err)
	}
	defer cancelA()
	cancelB, err := c.Subscribe(subCtx, subOpts(b, "m/b", 1), func(m Message) { gotB <- m })
	if err != nil {
		t.Fatalf("订阅 m/b 失败: %v", err)
	}
	defer cancelB()

	if n := b.Connects.Load(); n != 1 {
		t.Fatalf("两条订阅应复用一条连接，broker 侧连接数 = %d", n)
	}

	ctx, done := testCtx(t)
	defer done()
	if err := c.Publish(ctx, pubOpts(b, "m/a", "A", 0)); err != nil {
		t.Fatalf("发布 m/a 失败: %v", err)
	}
	if err := c.Publish(ctx, pubOpts(b, "m/b", "B", 1)); err != nil {
		t.Fatalf("发布 m/b 失败: %v", err)
	}

	if m := waitMsg(t, gotA); m.Topic != "m/a" || m.Payload != "A" {
		t.Fatalf("m/a 收到错误消息: %+v", m)
	}
	if m := waitMsg(t, gotB); m.Topic != "m/b" || m.Payload != "B" {
		t.Fatalf("m/b 收到错误消息: %+v", m)
	}
	if n := b.Connects.Load(); n != 1 {
		t.Fatalf("发布后连接数应保持 1，实际 %d", n)
	}
}

// TestSubscribeCancel cancel 生效：退订后不再收到消息；cancel 幂等。
func TestSubscribeCancel(t *testing.T) {
	b := mqtttest.Start(t)
	c := New(nil)
	defer c.Close()

	got := make(chan Message, 4)
	subCtx, subCancel := context.WithCancel(context.Background())
	defer subCancel()
	cancel, err := c.Subscribe(subCtx, subOpts(b, "c/1", 1), func(m Message) { got <- m })
	if err != nil {
		t.Fatalf("订阅失败: %v", err)
	}

	ctx, done := testCtx(t)
	defer done()
	if err := c.Publish(ctx, pubOpts(b, "c/1", "first", 0)); err != nil {
		t.Fatalf("发布失败: %v", err)
	}
	if m := waitMsg(t, got); m.Payload != "first" {
		t.Fatalf("消息不符: %+v", m)
	}

	cancel()
	cancel() // 幂等
	if err := c.Publish(ctx, pubOpts(b, "c/1", "second", 0)); err != nil {
		t.Fatalf("发布失败: %v", err)
	}
	expectNoMsg(t, got)
}

// TestSubscribeCtxCancel ctx 取消自动退订（等价 cancel）。
func TestSubscribeCtxCancel(t *testing.T) {
	b := mqtttest.Start(t)
	c := New(nil)
	defer c.Close()

	got := make(chan Message, 4)
	subCtx, subCancel := context.WithCancel(context.Background())
	if _, err := c.Subscribe(subCtx, subOpts(b, "c/2", 1), func(m Message) { got <- m }); err != nil {
		t.Fatalf("订阅失败: %v", err)
	}

	ctx, done := testCtx(t)
	defer done()
	if err := c.Publish(ctx, pubOpts(b, "c/2", "alive", 0)); err != nil {
		t.Fatalf("发布失败: %v", err)
	}
	if m := waitMsg(t, got); m.Payload != "alive" {
		t.Fatalf("消息不符: %+v", m)
	}

	subCancel() // 取消订阅生命周期
	if err := c.Publish(ctx, pubOpts(b, "c/2", "dead", 0)); err != nil {
		t.Fatalf("发布失败: %v", err)
	}
	expectNoMsg(t, got)
}

// TestSubscribeRetained retain 消息：保留消息对新订阅立即投递（Retain=true）。
func TestSubscribeRetained(t *testing.T) {
	b := mqtttest.Start(t)
	c := New(nil)
	defer c.Close()

	ctx, done := testCtx(t)
	defer done()
	o := pubOpts(b, "r/1", "kept", 1)
	o.Retain = true
	if err := c.Publish(ctx, o); err != nil {
		t.Fatalf("发布 retain 消息失败: %v", err)
	}

	got := make(chan Message, 4)
	subCtx, subCancel := context.WithCancel(context.Background())
	defer subCancel()
	cancel, err := c.Subscribe(subCtx, subOpts(b, "r/1", 1), func(m Message) { got <- m })
	if err != nil {
		t.Fatalf("订阅失败: %v", err)
	}
	defer cancel()

	m := waitMsg(t, got)
	if m.Payload != "kept" || !m.Retain {
		t.Fatalf("retain 消息不符: %+v", m)
	}
}

// TestPoolReuse 连接池复用：同参数两次 publish 只建一条连接；换 clientID 建新连接。
func TestPoolReuse(t *testing.T) {
	b := mqtttest.Start(t)
	c := New(nil)
	defer c.Close()

	ctx, done := testCtx(t)
	defer done()
	if err := c.Publish(ctx, pubOpts(b, "p/1", "one", 0)); err != nil {
		t.Fatalf("第一次发布失败: %v", err)
	}
	if err := c.Publish(ctx, pubOpts(b, "p/1", "two", 1)); err != nil {
		t.Fatalf("第二次发布失败: %v", err)
	}
	if n := b.Connects.Load(); n != 1 {
		t.Fatalf("同参数两次发布应只建一条连接，实际 %d", n)
	}

	other := pubOpts(b, "p/1", "three", 0)
	other.ClientID = "another-client"
	if err := c.Publish(ctx, other); err != nil {
		t.Fatalf("第三次发布失败: %v", err)
	}
	if n := b.Connects.Load(); n != 2 {
		t.Fatalf("不同 clientID 应新建连接，broker 侧连接数 = %d", n)
	}
}

// TestCloseIdempotent Close 幂等；关闭后发布/订阅返回 ErrClosed；cancel 安全。
func TestCloseIdempotent(t *testing.T) {
	b := mqtttest.Start(t)
	c := New(nil)

	subCtx, subCancel := context.WithCancel(context.Background())
	defer subCancel()
	cancel, err := c.Subscribe(subCtx, subOpts(b, "x/1", 0), func(Message) {})
	if err != nil {
		t.Fatalf("订阅失败: %v", err)
	}

	if err := c.Close(); err != nil {
		t.Fatalf("第一次 Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("第二次 Close 应幂等: %v", err)
	}
	cancel() // 关闭后取消订阅不 panic

	ctx, done := testCtx(t)
	defer done()
	if err := c.Publish(ctx, pubOpts(b, "x/1", "late", 0)); !errors.Is(err, ErrClosed) {
		t.Fatalf("关闭后发布应返回 ErrClosed，实际: %v", err)
	}
	if _, err := c.Subscribe(subCtx, subOpts(b, "x/2", 0), func(Message) {}); !errors.Is(err, ErrClosed) {
		t.Fatalf("关闭后订阅应返回 ErrClosed，实际: %v", err)
	}
}

// TestPublishValidation 参数与 topic/QoS 校验错误文本。
func TestPublishValidation(t *testing.T) {
	b := mqtttest.Start(t)
	c := New(nil)
	defer c.Close()
	ctx, done := testCtx(t)
	defer done()

	cases := []struct {
		name   string
		mutate func(*PublishOpts)
		want   error
		sub    string
	}{
		{"通配符 topic", func(o *PublishOpts) { o.Topic = "a/+/b" }, ErrInvalidTopic, "topic 非法"},
		{"空 topic", func(o *PublishOpts) { o.Topic = "" }, ErrInvalidTopic, "topic 非法"},
		{"QoS2", func(o *PublishOpts) { o.QoS = 2 }, ErrBadQoS, "QoS"},
		{"空 host", func(o *PublishOpts) { o.Host = "" }, nil, "host"},
		{"非法端口", func(o *PublishOpts) { o.Port = 0 }, nil, "端口"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := pubOpts(b, "v/1", "x", 0)
			tc.mutate(&o)
			err := c.Publish(ctx, o)
			if err == nil {
				t.Fatal("期望报错，实际成功")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("期望 %v，实际: %v", tc.want, err)
			}
			if !strings.Contains(err.Error(), tc.sub) {
				t.Fatalf("错误文本应包含 %q，实际: %v", tc.sub, err)
			}
		})
	}

	// 订阅 filter 校验。
	if _, err := c.Subscribe(ctx, subOpts(b, "a/#/b", 0), func(Message) {}); !errors.Is(err, ErrInvalidTopic) {
		t.Fatalf("非法 filter 应返回 ErrInvalidTopic，实际: %v", err)
	}
	if _, err := c.Subscribe(ctx, subOpts(b, "ok/1", 0), nil); err == nil {
		t.Fatal("空 handler 应报错")
	}
}

// TestConnectAuthDenied 鉴权失败 = 明确错误（ErrAuth + 文本"鉴权失败"，不可重试类）。
func TestConnectAuthDenied(t *testing.T) {
	b := mqtttest.Start(t)
	b.SetDenyAuth(true)
	c := New(nil)
	defer c.Close()

	ctx, done := testCtx(t)
	defer done()
	err := c.Publish(ctx, pubOpts(b, "a/1", "x", 0))
	if err == nil {
		t.Fatal("鉴权被拒时发布应报错")
	}
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("应为 ErrAuth，实际: %v", err)
	}
	if !strings.Contains(err.Error(), "鉴权失败") {
		t.Fatalf("错误文本应含\"鉴权失败\"，实际: %v", err)
	}
}
