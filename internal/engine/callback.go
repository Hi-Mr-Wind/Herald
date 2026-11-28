package engine

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
)

// CallbackEvent 是回调载荷：一次投递到达终态的完整情况。
// 事件：delivery.succeeded / delivery.dead。
type CallbackEvent struct {
	Event         string            `json:"event"`
	At            time.Time         `json:"at"`
	MessageID     string            `json:"message_id"`
	MessageStatus string            `json:"message_status"` // 事件发生后的消息聚合状态（尽力读取）
	DeliveryID    string            `json:"delivery_id"`
	ChannelID     string            `json:"channel_id"`
	ProviderID    string            `json:"provider_id"`
	Success       bool              `json:"success"`
	ExternalID    string            `json:"external_id,omitempty"`
	Error         string            `json:"error,omitempty"`
	Attempts      int               `json:"attempts"` // 本次投递累计尝试次数
	MaxAttempts   int               `json:"max_attempts"`
	LastAttempts  []CallbackAttempt `json:"last_attempts,omitempty"` // 尝试轨迹摘要
}

// CallbackAttempt 是尝试轨迹里的一条（回调带全轨迹，解决"拿不到具体情况"）。
type CallbackAttempt struct {
	Attempt    int       `json:"attempt"`
	FinishedAt time.Time `json:"finished_at"`
	OK         bool      `json:"ok"`
	Error      string    `json:"error,omitempty"`
}

// callbackRetryPolicy：回调自身的尽力重试（不影响投递语义）。
var callbackRetryPolicy = RetryPolicy{MaxAttempts: 3, BaseBackoff: 2 * time.Second, MaxBackoff: 30 * time.Second}

// dispatchCallback 异步推送回调（goroutine，3 次退避，失败仅记日志）。
// 事件过滤：msg.CallbackEvents 为空 = 全部；签名：settings 的 callback_secret
// 非空时附 X-Herald-Signature: sha256=<hex(hmac_sha256(secret, body))>。
func (w *Worker) dispatchCallback(msg *store.MessageRecord, ev CallbackEvent) {
	if msg == nil || msg.CallbackURL == "" {
		return
	}
	if !eventSubscribed(msg.CallbackEvents, ev.Event) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		// 日志打码：回调 URL 由调用方提供，可能带 token 等凭证（凭据泄漏防护）。
		logURL := plugin.MaskURLSecrets(msg.CallbackURL)
		body, err := json.Marshal(ev)
		if err != nil {
			w.Log.Error("回调序列化失败", "url", logURL, "err", err)
			return
		}
		sig := ""
		if s, err := w.Store.GetSetting(ctx, "callback_secret"); err == nil && s != nil && s.Value != "" {
			mac := hmac.New(sha256.New, []byte(s.Value))
			mac.Write(body)
			sig = "sha256=" + hex.EncodeToString(mac.Sum(nil))
		}
		var lastErr error
		for attempt := 1; attempt <= callbackRetryPolicy.MaxAttempts; attempt++ {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, msg.CallbackURL, bytes.NewReader(body))
			if err != nil {
				w.Log.Error("回调请求构造失败", "url", logURL, "err", err)
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Herald-Event", ev.Event)
			req.Header.Set("X-Herald-Message-Id", ev.MessageID)
			if sig != "" {
				req.Header.Set("X-Herald-Signature", sig)
			}
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				resp.Body.Close()
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					w.Log.Info("回调送达", "url", logURL, "event", ev.Event, "attempt", attempt)
					return
				}
				lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			} else {
				lastErr = err
			}
			if attempt < callbackRetryPolicy.MaxAttempts {
				time.Sleep(callbackRetryPolicy.NextBackoff(attempt))
			}
		}
		w.Log.Error("回调最终失败（不影响投递）", "url", logURL, "event", ev.Event, "err", plugin.MaskSecretsInText(fmt.Sprintf("%v", lastErr)))
	}()
}

// eventSubscribed 判定事件过滤。
func eventSubscribed(subs []string, event string) bool {
	if len(subs) == 0 {
		return true
	}
	for _, s := range subs {
		if strings.EqualFold(strings.TrimSpace(s), event) || strings.EqualFold(strings.TrimSpace(s), "all") {
			return true
		}
	}
	return false
}

// callbackEvent 组装事件（含尝试轨迹与消息状态的尽力读取）。
func (w *Worker) callbackEvent(ctx context.Context, o store.OutboxRecord, msg *store.MessageRecord,
	event string, success bool, externalID, errMsg string) CallbackEvent {
	ev := CallbackEvent{
		Event: event, At: time.Now(),
		MessageID: o.MessageID, DeliveryID: o.ID,
		ChannelID: o.ChannelID, ProviderID: o.ProviderID,
		Success: success, ExternalID: externalID, Error: errMsg,
		Attempts: o.Attempts, MaxAttempts: o.MaxAttempts,
	}
	if detail, err := w.Store.GetMessage(ctx, o.MessageID); err == nil {
		ev.MessageStatus = detail.Message.Status
		for _, a := range detail.Attempts[o.ID] {
			ev.LastAttempts = append(ev.LastAttempts, CallbackAttempt{
				Attempt: a.Attempt, FinishedAt: a.FinishedAt, OK: a.OK, Error: a.Error,
			})
		}
	}
	return ev
}

// allowPrivateCallbacksEnv 是放行私网/环回回调的环境变量开关（过渡实现）。
// 对应全局设置键 allow_private_callbacks（设置机制接入前用环境变量）：
// 取值 true/1/yes 时 ValidateCallbackURL 跳过私网检查（默认拒绝）。
const allowPrivateCallbacksEnv = "HERALD_ALLOW_PRIVATE_CALLBACKS"

// AllowPrivateCallbacks 报告是否放行私网/环回回调（默认 false）。
func AllowPrivateCallbacks() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(allowPrivateCallbacksEnv))) {
	case "true", "1", "yes":
		return true
	}
	return false
}

// ValidateCallbackURL 校验回调地址：http/https + 主机 + SSRF 防护。
// 默认拒绝私网/环回/链路本地/未指定地址与常见本机主机名（callback_url 是
// 服务端主动外呼的 URL，任意地址等于内网探测/打内部服务的跳板）；
// 仅当 AllowPrivateCallbacks()（allow_private_callbacks=true）为真时放行。
func ValidateCallbackURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("callback_url 不是合法 URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("callback_url 仅支持 http/https")
	}
	if u.Host == "" {
		return fmt.Errorf("callback_url 缺少主机")
	}
	if u.User != nil {
		return fmt.Errorf("callback_url 不允许携带用户信息")
	}
	if !AllowPrivateCallbacks() {
		if err := rejectPrivateCallbackHost(u.Hostname()); err != nil {
			return err
		}
	}
	return nil
}

// rejectPrivateCallbackHost 拒绝私网/环回/链路本地/未指定地址与常见本机名。
// 字面 IP 直接判定；主机名先做后缀黑名单（localhost/.local/.internal 等），
// 再做一次 DNS 解析兜底（解析到内网地址即拒；解析失败不拦截——域名可能
// 暂不可解析，投递失败自会重试放弃。DNS 重绑定残余风险见 docs/security.md）。
func rejectPrivateCallbackHost(host string) error {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	if ip := net.ParseIP(h); ip != nil {
		if isPrivateCallbackIP(ip) {
			return fmt.Errorf("callback_url 指向内网/环回/链路本地地址 %s，已拒绝（SSRF 防护；如确需内网回调请设置 allow_private_callbacks=true）", ip)
		}
		return nil
	}
	switch {
	case h == "localhost", h == "ip6-localhost", h == "ip6-loopback",
		strings.HasSuffix(h, ".localhost"), strings.HasSuffix(h, ".local"),
		strings.HasSuffix(h, ".internal"):
		return fmt.Errorf("callback_url 指向本机/内网主机名 %q，已拒绝（SSRF 防护）", host)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if ips, err := net.DefaultResolver.LookupIPAddr(ctx, h); err == nil {
		for _, ipa := range ips {
			if isPrivateCallbackIP(ipa.IP) {
				return fmt.Errorf("callback_url 主机 %q 解析到内网地址 %s，已拒绝（SSRF 防护）", host, ipa.IP)
			}
		}
	}
	return nil
}

// isPrivateCallbackIP 判断是否内网/环回/链路本地/未指定/组播地址
// （与 market 的 SSRF 防护判定保持一致）。
func isPrivateCallbackIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

// ValidCallbackEvents 合法事件名集合。
var ValidCallbackEvents = map[string]bool{
	"delivery.succeeded": true,
	"delivery.dead":      true,
	"all":                true,
}
