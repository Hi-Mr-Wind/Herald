package plugin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/mqtt"
	"github.com/hi-mr-wind/herald/internal/mqtt/mqtttest"
)

// waitMQTTMsg 等待订阅消息（3s 超时）。
func waitMQTTMsg(t *testing.T, ch <-chan mqtt.Message) mqtt.Message {
	t.Helper()
	select {
	case m := <-ch:
		return m
	case <-time.After(3 * time.Second):
		t.Fatal("等待 MQTT 消息超时")
		return mqtt.Message{}
	}
}

// startMQTTSub 在嵌入 broker 上订阅 topic，返回接收通道（自动清理）。
func startMQTTSub(t *testing.T, b *mqtttest.Broker, topic string) chan mqtt.Message {
	t.Helper()
	sub := mqtt.New(nil)
	t.Cleanup(func() { _ = sub.Close() })
	got := make(chan mqtt.Message, 4)
	subCtx, subCancel := context.WithCancel(context.Background())
	t.Cleanup(subCancel)
	cancel, err := sub.Subscribe(subCtx, mqtt.SubscribeOpts{
		Host: b.Host, Port: b.Port, Topic: topic, QoS: 1,
	}, func(m mqtt.Message) { got <- m })
	if err != nil {
		t.Fatalf("订阅 %s 失败: %v", topic, err)
	}
	t.Cleanup(cancel)
	return got
}

// TestOfficialMqttGeneric 加载 mqtt-generic 插件 + send 打到嵌入 broker：
// 断言 topic（模板带 msg.target）与 payload（JSON 信封），并校验 config schema。
func TestOfficialMqttGeneric(t *testing.T) {
	b := mqtttest.Start(t)
	got := startMQTTSub(t, b, "push/t/1")

	p := loadOfficial(t, "mqtt-generic")
	cfg := fmt.Sprintf(`{"broker":%q,"topic_template":"push/{{ .msg.target }}","qos":1}`, b.Addr())
	if err := p.Validate(json.RawMessage(cfg)); err != nil {
		t.Fatalf("配置校验失败: %v", err)
	}

	msg := &core.Message{
		Targets: []core.Target{{Kind: "user", ID: "t/1"}},
		Format:  "text",
		Payload: map[string]any{"title": "hello"},
	}
	res := mustSend(t, p, msg, cfg)
	if !res.OK || res.Error != "" {
		t.Fatalf("send 应成功: %+v", res)
	}
	if res.ExternalID != "push/t/1/1" {
		t.Fatalf("external_id 应为 topic/qos: %q", res.ExternalID)
	}

	m := waitMQTTMsg(t, got)
	if m.Topic != "push/t/1" {
		t.Fatalf("topic 不符: %q", m.Topic)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(m.Payload), &env); err != nil {
		t.Fatalf("payload 不是 JSON: %v\n%s", err, m.Payload)
	}
	if env["target"] != "t/1" {
		t.Fatalf("信封 target 不符: %v", env["target"])
	}
	if env["format"] != "text" {
		t.Fatalf("信封 format 不符: %v", env["format"])
	}
	body, _ := env["payload"].(map[string]any)
	if body == nil || body["title"] != "hello" {
		t.Fatalf("信封 payload 不符: %v", env["payload"])
	}
}

// TestOfficialMqttGenericPayloadTemplate payload_template 渲染；
// 无 topic_template 时 topic 直接取 msg.target。
func TestOfficialMqttGenericPayloadTemplate(t *testing.T) {
	b := mqtttest.Start(t)
	got := startMQTTSub(t, b, "raw/topic")

	p := loadOfficial(t, "mqtt-generic")
	cfg := fmt.Sprintf(
		`{"host":%q,"port":%d,"payload_template":"title={{ .msg.payload.title }}","qos":0}`,
		b.Host, b.Port,
	)
	msg := &core.Message{
		Targets: []core.Target{{Kind: "device", ID: "raw/topic"}},
		Payload: map[string]any{"title": "world"},
	}
	res := mustSend(t, p, msg, cfg)
	if !res.OK {
		t.Fatalf("send 应成功: %+v", res)
	}
	if res.ExternalID != "raw/topic/0" {
		t.Fatalf("external_id 不符（缺省 qos=0）: %q", res.ExternalID)
	}

	m := waitMQTTMsg(t, got)
	if m.Topic != "raw/topic" {
		t.Fatalf("topic 应取 msg.target: %q", m.Topic)
	}
	if m.Payload != "title=world" {
		t.Fatalf("payload_template 渲染不符: %q", m.Payload)
	}
}

// TestOfficialMqttGenericConfigErrors 配置错误的失败语义：
// 无 broker/host → Send 报错；topic 非法 → 不可重试失败。
func TestOfficialMqttGenericConfigErrors(t *testing.T) {
	b := mqtttest.Start(t)
	p := loadOfficial(t, "mqtt-generic")

	msg := &core.Message{
		Targets: []core.Target{{Kind: "user", ID: "t/2"}},
		Payload: map[string]any{"title": "x"},
	}

	// 缺 broker/host：脚本抛 TypeError → Send 返回 error（适配器配置错误）。
	if _, err := p.Send(context.Background(), msg, json.RawMessage(`{}`)); err == nil {
		t.Fatal("缺 broker/host 应报错")
	} else if !strings.Contains(err.Error(), "broker 或 host") {
		t.Fatalf("错误文本不符: %v", err)
	}

	// topic 非法（模板渲染出通配符）→ 不可重试失败。
	cfg := fmt.Sprintf(`{"broker":%q,"topic_template":"bad/+"}`, b.Addr())
	res := mustSend(t, p, msg, cfg)
	if res.OK || res.Retryable {
		t.Fatalf("非法 topic 应不可重试失败: %+v", res)
	}
	if !strings.Contains(res.Error, "topic 非法") {
		t.Fatalf("错误文本应含\"topic 非法\": %q", res.Error)
	}

	// schema 类型校验：qos 应为数字。
	if err := p.Validate(json.RawMessage(`{"broker":"x","qos":"high"}`)); err == nil {
		t.Fatal("qos 非数字应校验失败")
	}
}
