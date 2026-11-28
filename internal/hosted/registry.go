// Package hosted 是 hosted 渠道的内核运行时（docs/specs/hosted-and-mqtt.md §2）：
// 平台自身是服务端，客户端订阅 /ws/{channel_id} 或 /sse/{channel_id} 收消息。
// 内核管传输（会话注册、心跳、慢消费者断开、发送缓冲），插件管内容（信封模板）。
//
// 可靠性边界（§2.5）：在线表是内存态，单实例准确；多实例需要 sticky 或
// Redis 广播（P3，另行设计）。
package hosted

import (
	"errors"
	"sort"
	"sync"
	"time"
)

// sendBuffer 是每会话发送缓冲条数（慢消费者保护）：满则拒收并断开会话。
const sendBuffer = 64

// ErrSlowConsumer 表示会话发送缓冲已满（客户端消费不过来），调用方应断开该会话。
var ErrSlowConsumer = errors.New("hosted: 会话发送缓冲已满（慢消费者）")

// bufferedSender 是每会话发送缓冲：sendBuffer 条，满则 ErrSlowConsumer
// （慢消费者保护，docs/specs/hosted-and-mqtt.md §2.2）。不关闭底层 channel，
// 与并发 Close 组合无发送已关闭 channel 的风险。
type bufferedSender struct {
	ch chan []byte
}

func newBufferedSender(size int) *bufferedSender {
	return &bufferedSender{ch: make(chan []byte, size)}
}

// send 非阻塞入队；缓冲满返回 ErrSlowConsumer。
func (b *bufferedSender) send(env []byte) error {
	select {
	case b.ch <- env:
		return nil
	default:
		return ErrSlowConsumer
	}
}

// Session 是一个在线会话（一条 SSE 连接或一条 WebSocket 连接）。
// 传输细节（文本帧/事件流、心跳、超时）由各传输实现封装在 Send/Close 里，
// 注册表与广播逻辑对传输无感知。
type Session struct {
	// ID 是会话唯一 ID（连接建立时生成）。
	ID string
	// ChannelID 是会话订阅的渠道（连接端点的 {channel_id}）。
	ChannelID string
	// ConnectedAt 是连接建立时刻（管理台/排查用）。
	ConnectedAt time.Time
	// Send 把信封交给会话发出。失败返回 error（含 ErrSlowConsumer），
	// 调用方（Broadcast）据此把会话计为投递失败并移除。
	Send func(envelope []byte) error
	// Close 关闭会话（幂等）：传输收尾 + 注册表移除。
	Close func()
}

// SessionResult 是一次广播中单个会话的投递结果（逐会话投递可见性）。
type SessionResult struct {
	// SessionID 会话 ID。
	SessionID string
	// OK 写入是否成功。
	OK bool
	// Err 失败原因文本（OK=false 时非空：慢消费者/写错误等）。
	Err string
}

// Registry 是会话注册表：channel_id → 会话集合（内存态，单实例准确）。
type Registry interface {
	// Join 登记一个新会话（连接建立时调用）。
	Join(ch string, s *Session)
	// Leave 移除一个会话（断开时调用，幂等）。
	Leave(ch, sessionID string)
	// Broadcast 把信封写给该渠道全部在线会话：逐会话写，
	// 写失败计入 failed 并移除该会话；返回逐会话结果（按会话 ID 排序，
	// 顺序稳定）与派生计数 online（成功写入数）/failed。
	Broadcast(ch string, envelope []byte) (results []SessionResult, online, failed int)
	// Online 返回渠道当前在线会话数。
	Online(ch string) int
}

// registry 是 Registry 的内存实现：map + RWMutex。
type registry struct {
	mu sync.RWMutex
	m  map[string]map[string]*Session // channelID → sessionID → session
}

// newRegistry 创建一个空会话注册表。
func newRegistry() *registry {
	return &registry{m: make(map[string]map[string]*Session)}
}

// Join 登记会话。同 ID 会话重复登记时原位覆盖。
func (r *registry) Join(ch string, s *Session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sess, ok := r.m[ch]
	if !ok {
		sess = make(map[string]*Session)
		r.m[ch] = sess
	}
	sess[s.ID] = s
}

// Leave 移除会话（幂等）。渠道清空后回收渠道表项。
func (r *registry) Leave(ch, sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sess, ok := r.m[ch]
	if !ok {
		return
	}
	delete(sess, sessionID)
	if len(sess) == 0 {
		delete(r.m, ch)
	}
}

// Broadcast 逐会话写信封：写失败计 failed 并移除断开该会话（慢消费者/写错误），
// 成功计 online。逐会话结果按会话 ID 排序（顺序稳定）。快照遍历，不长期持锁。
func (r *registry) Broadcast(ch string, envelope []byte) (results []SessionResult, online, failed int) {
	r.mu.RLock()
	snap := make([]*Session, 0, len(r.m[ch]))
	for _, s := range r.m[ch] {
		snap = append(snap, s)
	}
	r.mu.RUnlock()

	results = make([]SessionResult, 0, len(snap))
	var dead []*Session
	for _, s := range snap {
		if err := s.Send(envelope); err != nil {
			failed++
			results = append(results, SessionResult{SessionID: s.ID, OK: false, Err: err.Error()})
			dead = append(dead, s)
			continue
		}
		online++
		results = append(results, SessionResult{SessionID: s.ID, OK: true})
	}
	for _, s := range dead {
		r.Leave(ch, s.ID)
		s.Close()
	}
	sort.Slice(results, func(i, j int) bool { return results[i].SessionID < results[j].SessionID })
	return results, online, failed
}

// Online 返回渠道在线会话数。
func (r *registry) Online(ch string) int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.m[ch])
}

// closeAll 关闭全部在线会话（进程关停用）。
func (r *registry) closeAll() {
	r.mu.Lock()
	all := make([]*Session, 0)
	for _, sess := range r.m {
		for _, s := range sess {
			all = append(all, s)
		}
	}
	r.m = make(map[string]map[string]*Session)
	r.mu.Unlock()
	for _, s := range all {
		s.Close()
	}
}
