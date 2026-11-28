package hosted

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/hi-mr-wind/herald/internal/core"
)

// ---------------------------------------------------------------------------
// Broadcaster —— 跨实例会话广播（可选，Redis pub/sub）
// ---------------------------------------------------------------------------
//
// 多实例部署时，本实例 Broadcast 除写本地会话外，还把信封发布到
// Redis pub/sub（键 herald:hosted:<channel>）；其他实例订阅后把信封写入
// 自己的本地会话。消息携带 origin 实例 id，本实例发出的回环消息在订阅侧
// 丢弃（防回环重发）。未配置 Redis 时 Broadcaster 为 nil，行为与单实例
// 完全一致。

// hostedBusPrefix 是跨实例广播的 pub/sub 键前缀（完整键 = 前缀 + channel）。
const hostedBusPrefix = "herald:hosted:"

// RemoteHandler 处理一条来自其他实例的广播信封（只写本地会话，不得再转发）。
type RemoteHandler func(channel string, envelope []byte)

// Broadcaster 是跨实例广播总线（可选）：
//
//	Publish(channel, envelope)  把本地信封发布给其他实例
//	订阅回环                    收到远端信封交给 RemoteHandler
//
// 实现须按 origin 实例 id 过滤回环消息（本实例发布的不回调 handler）。
type Broadcaster interface {
	// Publish 把信封发布到跨实例总线（键 herald:hosted:<channel>）。
	Publish(channel string, envelope []byte) error
	// Subscribe 订阅远端广播：订阅建立后立即返回，回环在后台运行直到
	// ctx 取消；handler 只收到其他实例发布的信封。
	Subscribe(ctx context.Context, handler RemoteHandler) error
	// Close 释放总线连接（幂等）。
	Close() error
}

// busMessage 是总线上的消息信封：origin 为发布方实例 id（防回环）。
type busMessage struct {
	Origin   string `json:"origin"`
	Envelope []byte `json:"envelope"` // encoding/json 自动 base64
}

// RedisBroadcaster 用 Redis pub/sub 实现 Broadcaster（键 herald:hosted:<channel>）。
type RedisBroadcaster struct {
	client     redis.UniversalClient
	instanceID string
	log        *slog.Logger
	ownsClient bool // NewRedisBroadcasterAddr 创建的 client 由 Close 关闭
}

var _ Broadcaster = (*RedisBroadcaster)(nil)

// NewRedisBroadcaster 返回 Redis 广播总线。instanceID 为空时自动生成；
// client 由调用方持有（Close 不关闭 client，只释放订阅）。
func NewRedisBroadcaster(client redis.UniversalClient, instanceID string, log *slog.Logger) *RedisBroadcaster {
	if strings.TrimSpace(instanceID) == "" {
		instanceID = core.NewID("inst")
	}
	if log == nil {
		log = slog.Default()
	}
	return &RedisBroadcaster{client: client, instanceID: instanceID, log: log}
}

// NewRedisBroadcasterAddr 按连接参数构造（main 一行装配用）。
// 返回的 broadcaster 拥有该 client（Close 时关闭）。
func NewRedisBroadcasterAddr(addr, password string, db int, instanceID string, log *slog.Logger) *RedisBroadcaster {
	client := redis.NewClient(&redis.Options{Addr: addr, Password: password, DB: db})
	b := NewRedisBroadcaster(client, instanceID, log)
	b.ownsClient = true
	return b
}

// Publish 把信封发布到跨实例总线（消息带 origin 实例 id 供对端防回环）。
func (b *RedisBroadcaster) Publish(channel string, envelope []byte) error {
	payload, err := json.Marshal(busMessage{Origin: b.instanceID, Envelope: envelope})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return b.client.Publish(ctx, hostedBusPrefix+channel, payload).Err()
}

// Subscribe 订阅 herald:hosted:*：订阅建立后立即返回，回环在后台运行直到
// ctx 取消。收到本实例发布的消息（origin 相同）直接丢弃（防回环重发）；
// 连接中断自动重订阅（告警，可用性优先）。
func (b *RedisBroadcaster) Subscribe(ctx context.Context, handler RemoteHandler) error {
	pubsub, err := b.subscribeOnce(ctx)
	if err != nil {
		return err
	}
	go b.loop(ctx, pubsub, handler)
	return nil
}

// Close 释放订阅资源。注入外部 client 时不关闭 client（生命周期归调用方）；
// NewRedisBroadcasterAddr 创建的 client 在此关闭。
func (b *RedisBroadcaster) Close() error {
	if b.ownsClient {
		if c, ok := b.client.(interface{ Close() error }); ok {
			return c.Close()
		}
	}
	return nil
}

// subscribeOnce 建立模式订阅并等待订阅确认。
func (b *RedisBroadcaster) subscribeOnce(ctx context.Context) (*redis.PubSub, error) {
	pubsub := b.client.PSubscribe(ctx, hostedBusPrefix+"*")
	if _, err := pubsub.Receive(ctx); err != nil {
		_ = pubsub.Close()
		return nil, err
	}
	return pubsub, nil
}

// loop 是订阅回环：收消息 → 过滤回环 → 交 handler；断线自动重订阅。
func (b *RedisBroadcaster) loop(ctx context.Context, pubsub *redis.PubSub, handler RemoteHandler) {
	defer func() { _ = pubsub.Close() }() // 闭包取最新 pubsub（重订阅后旧的已关）
	for {
		msg, err := pubsub.ReceiveMessage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			b.log.Warn("hosted 广播订阅中断，重订阅中", "err", err)
			time.Sleep(time.Second)
			np, err := b.subscribeOnce(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				b.log.Warn("hosted 广播重订阅失败", "err", err)
				continue
			}
			_ = pubsub.Close()
			pubsub = np
			continue
		}

		var m busMessage
		if err := json.Unmarshal([]byte(msg.Payload), &m); err != nil {
			b.log.Warn("hosted 广播消息解析失败，已丢弃", "err", err)
			continue
		}
		if m.Origin == b.instanceID {
			continue // 回环：本实例已写本地会话，不再重发
		}
		ch := strings.TrimPrefix(msg.Channel, hostedBusPrefix)
		handler(ch, m.Envelope)
	}
}
