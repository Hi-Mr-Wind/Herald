// Package mqtttest 提供测试用嵌入式 MQTT broker（mochi-mqtt，纯 Go）。
// 仅供测试引用，不进生产路径；broker 侧统计连接数并支持切换鉴权拒绝，
// 供 internal/mqtt / scriptjs / 插件端到端测试共用。
package mqtttest

import (
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync/atomic"
	"testing"

	mochi "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
)

// Broker 是一个跑在 127.0.0.1 随机端口上的嵌入式 broker。
type Broker struct {
	Host string
	Port int

	// Connects 是 broker 侧连接计数（每收到一次 CONNECT 加一）。
	Connects atomic.Int64

	deny atomic.Bool // true = 拒绝所有连接（CONNACK not authorized）
	srv  *mochi.Server
}

// Start 启动嵌入式 broker 并绑定随机端口；t.Cleanup 自动关闭。
func Start(t testing.TB) *Broker {
	t.Helper()

	srv := mochi.New(&mochi.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	b := &Broker{srv: srv}
	if err := srv.AddHook(&authCountHook{b: b}, nil); err != nil {
		t.Fatalf("mqtttest: 加载钩子: %v", err)
	}

	// 监听 127.0.0.1:0 → AddListener（Init）后即可拿到实际端口。
	l := listeners.NewTCP(listeners.Config{ID: "mqtttest", Address: "127.0.0.1:0"})
	if err := srv.AddListener(l); err != nil {
		t.Fatalf("mqtttest: 监听: %v", err)
	}
	go func() { _ = srv.Serve() }()

	host, portStr, err := net.SplitHostPort(l.Address())
	if err != nil {
		t.Fatalf("mqtttest: 解析监听地址 %q: %v", l.Address(), err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("mqtttest: 解析端口 %q: %v", portStr, err)
	}
	b.Host, b.Port = host, port

	t.Cleanup(func() { _ = srv.Close() })
	return b
}

// SetDenyAuth 开/关鉴权拒绝：开启后所有 CONNECT 被 CONNACK not authorized 拒绝。
func (b *Broker) SetDenyAuth(v bool) { b.deny.Store(v) }

// Addr 返回 host:port。
func (b *Broker) Addr() string { return net.JoinHostPort(b.Host, strconv.Itoa(b.Port)) }

// authCountHook 统计连接数并按开关放行/拒绝鉴权。
// 必须覆写 OnACLCheck（HookBase 默认 false 会挡掉全部发布/订阅）。
type authCountHook struct {
	mochi.HookBase
	b *Broker
}

func (h *authCountHook) ID() string { return "mqtttest-auth-count" }

func (h *authCountHook) Provides(b byte) bool {
	return b == mochi.OnConnectAuthenticate || b == mochi.OnACLCheck || b == mochi.OnConnect
}

func (h *authCountHook) OnConnectAuthenticate(*mochi.Client, packets.Packet) bool {
	return !h.b.deny.Load()
}

func (h *authCountHook) OnACLCheck(*mochi.Client, string, bool) bool { return true }

func (h *authCountHook) OnConnect(*mochi.Client, packets.Packet) error {
	h.b.Connects.Add(1)
	return nil
}
