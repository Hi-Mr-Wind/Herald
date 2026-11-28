package scriptjs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/mqtt"
	"github.com/hi-mr-wind/herald/internal/mqtt/mqtttest"
	"github.com/hi-mr-wind/herald/internal/plugin"
)

// TestHostMQTTPublish host.mqtt.publish 打到嵌入 broker 并收到消息（QoS1）。
func TestHostMQTTPublish(t *testing.T) {
	b := mqtttest.Start(t)

	// 订阅方：internal/mqtt 客户端（顺带验证内核 Subscribe 与 host 互通）。
	sub := mqtt.New(nil)
	defer sub.Close()
	got := make(chan mqtt.Message, 4)
	subCtx, subCancel := context.WithCancel(context.Background())
	defer subCancel()
	cancel, err := sub.Subscribe(subCtx, mqtt.SubscribeOpts{
		Host: b.Host, Port: b.Port, Topic: "t/h1", QoS: 1,
	}, func(m mqtt.Message) { got <- m })
	if err != nil {
		t.Fatalf("订阅失败: %v", err)
	}
	defer cancel()

	src := `
function send(msg, cfg, host) {
    var ok = host.mqtt.publish({
        host: cfg.host, port: cfg.port,
        topic: cfg.topic, payload: cfg.payload,
        qos: 1
    });
    return { ok: ok === true, external_id: cfg.topic };
}`
	p := compile(t, src, plugin.Caps{MQTT: true}, plugin.Limits{Timeout: 5 * time.Second})
	cfg := fmt.Sprintf(`{"host":%q,"port":%d,"topic":"t/h1","payload":"hello-from-script"}`, b.Host, b.Port)
	res := mustSend(t, p, plugin.ScriptMessage{Target: "t/h1"}, cfg)
	if !res.OK || res.Error != "" {
		t.Fatalf("host.mqtt.publish 应成功: %+v", res)
	}

	select {
	case m := <-got:
		if m.Topic != "t/h1" || m.Payload != "hello-from-script" {
			t.Fatalf("收到消息不符: %+v", m)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("等待脚本发布的消息超时")
	}
}

// TestHostMQTTUndefinedWithoutCaps 未授权 permissions.mqtt 时 host.mqtt 为 undefined。
func TestHostMQTTUndefinedWithoutCaps(t *testing.T) {
	src := `
function send() {
    return { ok: typeof host.mqtt === "undefined", external_id: String(typeof host.mqtt) };
}`
	// 完全无 caps。
	p := compile(t, src, plugin.Caps{}, plugin.Limits{Timeout: 2 * time.Second})
	res := mustSend(t, p, plugin.ScriptMessage{}, `{}`)
	if !res.OK || res.ExternalID != "undefined" {
		t.Fatalf("无 caps 时 host.mqtt 应为 undefined: %+v", res)
	}

	// 有 http/render 等其他能力但未声明 mqtt：仍为 undefined。
	p2 := compile(t, src, plugin.Caps{HTTP: true, Render: true}, plugin.Limits{Timeout: 2 * time.Second})
	res2 := mustSend(t, p2, plugin.ScriptMessage{}, `{}`)
	if !res2.OK || res2.ExternalID != "undefined" {
		t.Fatalf("未声明 mqtt 权限时 host.mqtt 应为 undefined: %+v", res2)
	}
}

// TestHostMQTTAllowedHosts 与参数错误：broker 域名受 hosts 白名单约束；
// qos>1 抛 TypeError（脚本可捕获）。
func TestHostMQTTAllowedHosts(t *testing.T) {
	src := `
function send(msg, cfg, host) {
    try {
        host.mqtt.publish({ host: "evil.example.com", port: 1883, topic: "t", payload: "x" });
        return { ok: false, error: "should-throw" };
    } catch (e) {
        return { ok: true, external_id: String(e.message || e) };
    }
}`
	p := compile(t, src, plugin.Caps{MQTT: true, AllowedHosts: []string{"broker.internal"}},
		plugin.Limits{Timeout: 2 * time.Second})
	res := mustSend(t, p, plugin.ScriptMessage{}, `{}`)
	if !res.OK || !strings.Contains(res.ExternalID, "AllowedHosts") {
		t.Fatalf("白名单外域名应抛错，实际: %+v", res)
	}

	src2 := `
function send(msg, cfg, host) {
    try {
        host.mqtt.publish({ host: "127.0.0.1", port: 1883, topic: "t", payload: "x", qos: 2 });
        return { ok: false, error: "should-throw" };
    } catch (e) {
        return { ok: true, external_id: String(e.message || e) };
    }
}`
	p2 := compile(t, src2, plugin.Caps{MQTT: true}, plugin.Limits{Timeout: 2 * time.Second})
	res2 := mustSend(t, p2, plugin.ScriptMessage{}, `{}`)
	if !res2.OK || !strings.Contains(res2.ExternalID, "qos 仅支持") {
		t.Fatalf("qos=2 应抛 TypeError，实际: %+v", res2)
	}
}
