// Package mqtt 提供 MQTT 客户端内核（docs/specs/hosted-and-mqtt.md §1）：
// 按 (host, port, clientID, username[, tls]) 池化 paho 长连接（keepalive 30s、
// AutoReconnect 断线指数退避重连、ConnectRetry 首连重试），首次 Publish/Subscribe
// 时惰性建连。host.mqtt 宿主能力与未来的 MQTT 触发器共用本包。
//
// 错误语义（调用方据此判定 retryable）：
//   - 连接失败 / 超时 / 断线 / PUBACK 超时 → 网络类错误（可重试）；
//   - 鉴权失败 → 包装 ErrAuth（不可重试）；
//   - topic 非法 → 包装 ErrInvalidTopic（不可重试）；
//   - QoS > 1 → 包装 ErrBadQoS（不可重试）。
//
// 本包只依赖 paho 与标准库，不依赖 internal/plugin 等上层包。
package mqtt

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	pahopackets "github.com/eclipse/paho.mqtt.golang/packets"
)

// 内核哨兵错误：调用方用 errors.Is 判定；错误文本同时带固定标记
// （鉴权失败 / topic 非法 / QoS），供脚本插件按文案分类 retryable。
var (
	// ErrClosed 表示客户端已 Close，池内连接全部关闭。
	ErrClosed = errors.New("mqtt: 客户端已关闭")
	// ErrAuth 表示 broker 拒绝连接（鉴权失败 / client id 被拒）。
	ErrAuth = errors.New("mqtt: 鉴权失败")
	// ErrInvalidTopic 表示 topic 非法（空、含通配符、超长等）。
	ErrInvalidTopic = errors.New("mqtt: topic 非法")
	// ErrBadQoS 表示 QoS 超出支持范围（仅 0|1）。
	ErrBadQoS = errors.New("mqtt: 仅支持 QoS 0|1")
)

const (
	// keepAlive 是长连接 keepalive（spec §1.1：30s）。
	keepAlive = 30 * time.Second
	// connectRetryInterval 是 ConnectRetry 首连失败后的重试间隔。
	connectRetryInterval = 2 * time.Second
	// maxTopicLen 是 MQTT topic/filter 的最大字节数（协议上限 65535）。
	maxTopicLen = 65535
)

// PublishOpts 是一次发布的参数（spec §1.1）。
type PublishOpts struct {
	Host     string
	Port     int
	ClientID string
	Username string
	Password string
	TLS      bool // true = MQTT over TLS（ssl://，8883 语义）
	Topic    string
	Payload  string
	QoS      byte // 0|1
	Retain   bool
}

// SubscribeOpts 是一次订阅的参数（连接参数与 PublishOpts 同形）。
type SubscribeOpts struct {
	Host     string
	Port     int
	ClientID string
	Username string
	Password string
	TLS      bool
	Topic    string
	QoS      byte // 0|1
}

// Message 是订阅收到的一条消息。
type Message struct {
	Topic   string
	Payload string
	QoS     byte
	Retain  bool
	At      time.Time
}

// Handler 是订阅回调：内核已 recover，回调内 panic 不会打崩进程。
type Handler func(Message)

// Client 是 MQTT 客户端内核接口。
type Client interface {
	// Publish 发布一条消息。QoS1 语义：成功 = PUBACK 到达；
	// 连接/超时/断线/重试失败返回网络类错误，鉴权失败/topic 非法返回对应哨兵。
	Publish(ctx context.Context, o PublishOpts) error
	// Subscribe 订阅一个 topic filter（可含通配符）。同一连接多 topic 复用。
	// ctx 同时约束建连+SUBSCRIBE 的等待与订阅生命周期：返回后 ctx 取消
	// 等价于调用 cancel（自动退订）。cancel 幂等，可多次调用。
	Subscribe(ctx context.Context, o SubscribeOpts, h Handler) (cancel func(), err error)
	// Close 关闭池内全部连接；幂等，重复调用返回 nil。
	Close() error
}

// New 创建一个连接池客户端。log 为 nil 时用 slog.Default()。
func New(log *slog.Logger) Client {
	if log == nil {
		log = slog.Default()
	}
	return &client{log: log, pool: make(map[string]*conn)}
}

// client 是连接池实现：key → 长连接，惰性建连，Close 全关。
type client struct {
	log    *slog.Logger
	mu     sync.Mutex
	pool   map[string]*conn
	closed bool
}

// connIdentity 是一条长连接的身份（连接池 key 与 paho 配置的来源）。
type connIdentity struct {
	host     string
	port     int
	clientID string // 调用方原始 clientID（可空 → 池内生成稳定随机 id）
	username string
	password string
	tls      bool
}

// poolKey 连接池 key：(host, port, clientID, username)（spec §1.1）+ tls
// （防同端口明文/TLS 串用；不影响"同参数复用一条连接"语义）。
func idKey(id connIdentity) string {
	return strings.Join([]string{
		strings.ToLower(strings.TrimSpace(id.host)),
		strconv.Itoa(id.port),
		id.clientID,
		id.username,
		strconv.FormatBool(id.tls),
	}, "\x00")
}

// acquire 取（或创建）池内连接条目。建连失败的条目会被移出池，下次调用重建。
func (c *client) acquire(id connIdentity) *conn {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := idKey(id)
	if e, ok := c.pool[key]; ok {
		return e
	}
	e := newConn(c.log, id, func() { c.drop(key) })
	c.pool[key] = e
	return e
}

// drop 把条目移出池并关闭（仅在建连失败时由 conn 回调）。
func (c *client) drop(key string) {
	c.mu.Lock()
	e, ok := c.pool[key]
	if ok {
		delete(c.pool, key)
	}
	c.mu.Unlock()
	if ok {
		e.close()
	}
}

// Publish 见 Client。
func (c *client) Publish(ctx context.Context, o PublishOpts) error {
	if err := validatePublish(o); err != nil {
		return err
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ErrClosed
	}

	e := c.acquire(connIdentity{
		host: o.Host, port: o.Port, clientID: o.ClientID,
		username: o.Username, password: o.Password, tls: o.TLS,
	})
	if err := e.ensure(ctx); err != nil {
		return err
	}

	// QoS1：paho token 在 PUBACK 到达后完成，符合"成功=PUBACK 到达"。
	tok := e.cli.Publish(o.Topic, o.QoS, o.Retain, o.Payload)
	select {
	case <-tok.Done():
		if err := tok.Error(); err != nil {
			return fmt.Errorf("mqtt: 发布 %s: %w", o.Topic, err)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("mqtt: 发布 %s: %w", o.Topic, ctx.Err())
	}
}

// Subscribe 见 Client。
func (c *client) Subscribe(ctx context.Context, o SubscribeOpts, h Handler) (func(), error) {
	if h == nil {
		return nil, errors.New("mqtt: handler 不能为空")
	}
	if err := validateConn(o.Host, o.Port); err != nil {
		return nil, err
	}
	if err := validateTopicFilter(o.Topic); err != nil {
		return nil, err
	}
	if o.QoS > 1 {
		return nil, fmt.Errorf("%w，实际 %d", ErrBadQoS, o.QoS)
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return nil, ErrClosed
	}

	e := c.acquire(connIdentity{
		host: o.Host, port: o.Port, clientID: o.ClientID,
		username: o.Username, password: o.Password, tls: o.TLS,
	})
	if err := e.ensure(ctx); err != nil {
		return nil, err
	}

	sub := &subscription{topic: o.Topic, qos: o.QoS, h: h, done: make(chan struct{})}
	if err := e.addSub(ctx, sub); err != nil {
		return nil, err
	}

	// ctx 取消 → 自动退订（等价 cancel）；cancel 先到则退出监视。
	if done := ctx.Done(); done != nil {
		go func() {
			select {
			case <-done:
				e.removeSub(sub)
			case <-sub.done:
			}
		}()
	}
	return func() { e.removeSub(sub) }, nil
}

// Close 见 Client：关闭池内全部连接，幂等。
func (c *client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	conns := make([]*conn, 0, len(c.pool))
	for _, e := range c.pool {
		conns = append(conns, e)
	}
	c.pool = make(map[string]*conn)
	c.mu.Unlock()

	for _, e := range conns {
		e.close()
	}
	return nil
}

// ---------------------------------------------------------------------------
// 参数校验
// ---------------------------------------------------------------------------

func validatePublish(o PublishOpts) error {
	if err := validateConn(o.Host, o.Port); err != nil {
		return err
	}
	if err := validateTopicName(o.Topic); err != nil {
		return err
	}
	if o.QoS > 1 {
		return fmt.Errorf("%w，实际 %d", ErrBadQoS, o.QoS)
	}
	return nil
}

// validateConn 校验连接参数（host 必填、port 1..65535）。
func validateConn(host string, port int) error {
	if strings.TrimSpace(host) == "" {
		return errors.New("mqtt: host 不能为空")
	}
	if port < 1 || port > 65535 {
		return fmt.Errorf("mqtt: 端口无效: %d", port)
	}
	return nil
}

// validateTopicName 校验发布 topic：非空、不超长、不允许通配符 +/#（[MQTT-3.3.2-2]）。
func validateTopicName(topic string) error {
	if topic == "" {
		return fmt.Errorf("%w: 空 topic", ErrInvalidTopic)
	}
	if len(topic) > maxTopicLen {
		return fmt.Errorf("%w: 超过 %d 字节", ErrInvalidTopic, maxTopicLen)
	}
	if strings.ContainsAny(topic, "+#") {
		return fmt.Errorf("%w: 发布 topic 不允许通配符 +/#（%q）", ErrInvalidTopic, topic)
	}
	if strings.ContainsRune(topic, 0) {
		return fmt.Errorf("%w: 含 NUL 字符", ErrInvalidTopic)
	}
	return nil
}

// validateTopicFilter 校验订阅 topic filter：非空、不超长；
// '#' 只能独占一级且在末尾，'+' 只能独占一级（[MQTT-3.8.3]）。
func validateTopicFilter(filter string) error {
	if filter == "" {
		return fmt.Errorf("%w: 空 topic filter", ErrInvalidTopic)
	}
	if len(filter) > maxTopicLen {
		return fmt.Errorf("%w: 超过 %d 字节", ErrInvalidTopic, maxTopicLen)
	}
	levels := strings.Split(filter, "/")
	for i, lvl := range levels {
		if strings.ContainsRune(lvl, 0) {
			return fmt.Errorf("%w: 含 NUL 字符", ErrInvalidTopic)
		}
		if strings.Contains(lvl, "#") && (lvl != "#" || i != len(levels)-1) {
			return fmt.Errorf("%w: '#' 只能独占一级且在末尾（%q）", ErrInvalidTopic, filter)
		}
		if strings.Contains(lvl, "+") && lvl != "+" {
			return fmt.Errorf("%w: '+' 必须独占一级（%q）", ErrInvalidTopic, filter)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// 池内长连接
// ---------------------------------------------------------------------------

// conn 是池内一条 paho 长连接：惰性建连（ConnectRetry 后台重试），
// 断线 AutoReconnect 指数退避重连，多 topic 订阅复用同一条连接。
type conn struct {
	log  *slog.Logger
	id   connIdentity
	addr string
	cli  paho.Client
	// onDead 在建连失败放弃时回调（把条目移出连接池）。
	onDead func()

	// fatal 缓冲 1：鉴权类 CONNACK 拒绝（ConnectRetry 会无限重试，
	// 用通知钩子把致命错误提前抛给 ensure，避免伪装成超时）。
	fatal chan error

	mu      sync.Mutex
	ready   bool // 已成功建连过
	dialing bool // 有建连正在进行
	dialCh  chan struct{}
	closed  bool
	subs    map[string][]*subscription // topic filter → 活跃订阅
}

// subscription 是一个订阅句柄。done 关闭 = 已退订（幂等判定）。
type subscription struct {
	topic string
	qos   byte
	h     Handler
	done  chan struct{}
}

// newConn 构造连接条目并组装 paho 客户端（未建连）。
func newConn(log *slog.Logger, id connIdentity, onDead func()) *conn {
	e := &conn{
		log:    log,
		id:     id,
		addr:   net.JoinHostPort(id.host, strconv.Itoa(id.port)),
		onDead: onDead,
		fatal:  make(chan error, 1),
		subs:   make(map[string][]*subscription),
	}

	clientID := id.clientID
	if clientID == "" {
		clientID = "herald-" + randHex(8)
	}

	scheme := "tcp"
	if id.tls {
		scheme = "ssl"
	}
	opts := paho.NewClientOptions()
	opts.AddBroker(scheme + "://" + e.addr)
	opts.SetClientID(clientID)
	if id.username != "" {
		opts.SetUsername(id.username)
	}
	if id.password != "" {
		opts.SetPassword(id.password)
	}
	opts.SetCleanSession(true)
	opts.SetOrderMatters(false) // 回调并发派发，允许回调内阻塞
	opts.SetKeepAlive(keepAlive)
	opts.SetPingTimeout(10 * time.Second)
	opts.SetAutoReconnect(true) // 断线指数退避重连（reconnect 内置 backoff）
	opts.SetConnectRetry(true)  // 首连失败后台重试，直到 ctx 到期或致命错误
	opts.SetConnectRetryInterval(connectRetryInterval)
	if id.tls {
		opts.SetTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12, ServerName: id.host})
	}

	opts.SetOnConnectHandler(func(paho.Client) {
		// CleanSession=true 时 paho 不会自动重订阅，重连后由我们重放 SUBSCRIBE。
		e.resubscribe()
	})
	opts.SetConnectionLostHandler(func(_ paho.Client, err error) {
		e.log.Warn("mqtt 连接断开，自动重连中", "addr", e.addr, "err", err)
	})
	opts.SetConnectionNotificationHandler(func(_ paho.Client, n paho.ConnectionNotification) {
		f, ok := n.(paho.ConnectionNotificationFailed)
		if !ok || !isAuthConnackErr(f.Reason) {
			return
		}
		select {
		case e.fatal <- f.Reason:
		default:
		}
	})

	e.cli = paho.NewClient(opts)
	return e
}

// ensure 确保连接就绪：并发调用共享同一次建连；失败的条目移出池并丢弃。
func (e *conn) ensure(ctx context.Context) error {
	for {
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return ErrClosed
		}
		if e.ready {
			e.mu.Unlock()
			return nil
		}
		if e.dialing {
			ch := e.dialCh
			e.mu.Unlock()
			select {
			case <-ch:
				continue // 建连结束，重查状态
			case <-ctx.Done():
				return fmt.Errorf("mqtt: 连接 %s: %w", e.addr, ctx.Err())
			}
		}
		e.dialing = true
		e.dialCh = make(chan struct{})
		e.mu.Unlock()

		err := e.dial(ctx)

		e.mu.Lock()
		e.dialing = false
		if err == nil {
			e.ready = true
		}
		close(e.dialCh)
		e.mu.Unlock()

		if err != nil {
			e.onDead() // 建连失败：移出池、放弃此条目（下次调用重建）
			return err
		}
		return nil
	}
}

// dial 执行一次建连：等待 paho Connect token，或提前退出于
// 鉴权类 CONNACK 拒绝（fatal）/ ctx 到期。
func (e *conn) dial(ctx context.Context) error {
	tok := e.cli.Connect()
	select {
	case <-tok.Done():
		if err := tok.Error(); err != nil {
			return classifyConnectErr(e.addr, err)
		}
		return nil
	case ferr := <-e.fatal:
		e.cli.Disconnect(0) // 终止 ConnectRetry 重试循环
		return classifyConnectErr(e.addr, ferr)
	case <-ctx.Done():
		e.cli.Disconnect(0)
		// 期间若已观察到鉴权类拒绝，返回明确的鉴权错误而非超时。
		select {
		case ferr := <-e.fatal:
			return classifyConnectErr(e.addr, ferr)
		default:
		}
		return fmt.Errorf("mqtt: 连接 %s: %w", e.addr, ctx.Err())
	}
}

// close 断开并标记关闭（幂等）。
func (e *conn) close() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	for _, subs := range e.subs {
		for _, s := range subs {
			select {
			case <-s.done:
			default:
				close(s.done)
			}
		}
	}
	e.subs = make(map[string][]*subscription)
	e.mu.Unlock()
	e.cli.Disconnect(250)
}

// ---------------------------------------------------------------------------
// 订阅管理（同一连接多 topic 复用 paho 路由）
// ---------------------------------------------------------------------------

// addSub 登记订阅：首个该 filter 的订阅发起 SUBSCRIBE；同 filter 复用路由，
// QoS 取更高级别补发一次 SUBSCRIBE。失败时回滚登记。
func (e *conn) addSub(ctx context.Context, s *subscription) error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return ErrClosed
	}
	subs := e.subs[s.topic]
	needSubscribe := len(subs) == 0
	var maxQoS byte
	for _, x := range subs {
		if x.qos > maxQoS {
			maxQoS = x.qos
		}
	}
	if s.qos > maxQoS {
		needSubscribe = true // 更高 QoS：补发 SUBSCRIBE 升级
	}
	e.subs[s.topic] = append(subs, s)
	e.mu.Unlock()

	if !needSubscribe {
		return nil
	}
	tok := e.cli.Subscribe(s.topic, s.qos, e.dispatch(s.topic))
	select {
	case <-tok.Done():
		if err := tok.Error(); err != nil {
			e.removeSub(s)
			return fmt.Errorf("mqtt: 订阅 %s: %w", s.topic, err)
		}
		return nil
	case <-ctx.Done():
		e.removeSub(s)
		return fmt.Errorf("mqtt: 订阅 %s: %w", s.topic, ctx.Err())
	}
}

// removeSub 退订单个订阅（幂等）：最后一个同 filter 订阅移除时向 broker UNSUBSCRIBE。
func (e *conn) removeSub(s *subscription) {
	e.mu.Lock()
	select {
	case <-s.done:
		e.mu.Unlock()
		return // 已退订
	default:
	}
	subs := e.subs[s.topic]
	kept := make([]*subscription, 0, len(subs))
	for _, x := range subs {
		if x != s {
			kept = append(kept, x)
		}
	}
	last := len(kept) == 0
	if last {
		delete(e.subs, s.topic)
	} else {
		e.subs[s.topic] = kept
	}
	close(s.done)
	closed := e.closed
	e.mu.Unlock()

	if last && !closed {
		go func() {
			if !e.cli.IsConnectionOpen() {
				return // 连接已断/已关：订阅随连接消亡，无需 UNSUBSCRIBE
			}
			tok := e.cli.Unsubscribe(s.topic)
			tok.Wait()
			if err := tok.Error(); err != nil {
				e.log.Warn("mqtt 退订失败", "addr", e.addr, "topic", s.topic, "err", err)
			}
		}()
	}
}

// resubscribe 在（重）连后对全部活跃 filter 重放 SUBSCRIBE（fire-and-forget）。
func (e *conn) resubscribe() {
	e.mu.Lock()
	batch := make(map[string]byte, len(e.subs))
	for filter, subs := range e.subs {
		var q byte
		for _, s := range subs {
			if s.qos > q {
				q = s.qos
			}
		}
		batch[filter] = q
	}
	e.mu.Unlock()

	for filter, q := range batch {
		tok := e.cli.Subscribe(filter, q, e.dispatch(filter))
		go func(f string, t paho.Token) {
			t.Wait()
			if err := t.Error(); err != nil {
				e.log.Warn("mqtt 重订阅失败", "addr", e.addr, "topic", f, "err", err)
			}
		}(filter, tok)
	}
}

// dispatch 返回某 filter 的 paho 路由 handler：消息扇出到全部活跃订阅，
// 回调 panic 被 recover（不影响其他订阅与进程）。
func (e *conn) dispatch(filter string) paho.MessageHandler {
	return func(_ paho.Client, m paho.Message) {
		msg := Message{
			Topic:   m.Topic(),
			Payload: string(m.Payload()),
			QoS:     m.Qos(),
			Retain:  m.Retained(),
			At:      time.Now(),
		}
		e.mu.Lock()
		subs := append([]*subscription(nil), e.subs[filter]...)
		e.mu.Unlock()
		for _, s := range subs {
			select {
			case <-s.done:
				continue // 已退订
			default:
			}
			e.safeCall(s, msg)
		}
	}
}

// safeCall 执行用户回调，panic 只记日志。
func (e *conn) safeCall(s *subscription, msg Message) {
	defer func() {
		if r := recover(); r != nil {
			e.log.Warn("mqtt 订阅回调 panic", "addr", e.addr, "topic", msg.Topic, "panic", r)
		}
	}()
	s.h(msg)
}

// ---------------------------------------------------------------------------
// 错误分类与杂项
// ---------------------------------------------------------------------------

// classifyConnectErr 把 paho 建连错误映射为内核错误：
// CONNACK 拒绝（鉴权 / client id）→ ErrAuth；其余为网络类错误（可重试）。
func classifyConnectErr(addr string, err error) error {
	if isAuthConnackErr(err) {
		return fmt.Errorf("%w（%s）: %v", ErrAuth, addr, err)
	}
	return fmt.Errorf("mqtt: 连接 %s: %w", addr, err)
}

// isAuthConnackErr 判断是否鉴权类建连失败（paho 哨兵 + 文本兜底）。
func isAuthConnackErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, pahopackets.ErrorRefusedBadUsernameOrPassword) ||
		errors.Is(err, pahopackets.ErrorRefusedNotAuthorised) ||
		errors.Is(err, pahopackets.ErrorRefusedIDRejected) {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "not Authorized") ||
		strings.Contains(s, "bad user name") ||
		strings.Contains(s, "identifier rejected")
}

// randHex 返回 n 字节随机数的 hex 串（client id 生成用）。
func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败在本平台不会发生；兜底用时间戳，不阻塞建连。
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}
