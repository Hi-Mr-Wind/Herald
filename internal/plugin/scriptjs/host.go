package scriptjs

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"
	"unicode/utf8"

	"github.com/dop251/goja"

	"github.com/hi-mr-wind/herald/internal/mqtt"
	"github.com/hi-mr-wind/herald/internal/plugin"
)

// Logf 是 host.log 的宿主日志出口（已脱敏、已截断），默认写标准 log。
// 测试可替换以断言脱敏行为。
var Logf = log.Printf

// sensitiveWords 是敏感字段名片段：host.log 的字段值打码与
// TestRequest 敏感头脱敏共用（password/token/secret/key/authorization）。
var sensitiveWords = []string{"password", "token", "secret", "key", "authorization"}

// hostEnv 是一次 send() 执行期的宿主上下文，所有宿主函数都是它的方法。
type hostEnv struct {
	vm     *goja.Runtime
	ctx    context.Context // 带超时的执行上下文，传递到 HTTP/SMTP 等阻塞调用
	caps   plugin.Caps
	msg    map[string]any // 注入的 msg
	config map[string]any // 注入的 config
	rec    *recorder      // TestSend 时非 nil：记录出站请求
}

// throw 以 JS 异常形式抛出宿主错误（脚本可 try/catch 捕获后自行决定 retryable，
// 未捕获则由 Send 按适配器异常返回 error）。不返回。
func (h *hostEnv) throw(err error) {
	panic(h.vm.NewGoError(err))
}

// throwType 以 TypeError 形式抛出参数错误。不返回。
// 注意 NewTypeError 的首参是格式串，先本地格式化再以 %s 传入，
// 避免消息里的 % 被二次解读。
func (h *hostEnv) throwType(format string, args ...any) {
	panic(h.vm.NewTypeError("%s", fmt.Sprintf(format, args...)))
}

// hostObject 按 caps 组装 host 对象：未授权的能力组不注入（属性为 undefined，
// 脚本访问得 undefined、调用即 TypeError）。host.json / host.log / host.time 始终注入。
//
//	http   → get/post/put/del/request   （caps.HTTP）
//	crypto → hmac_sha256/hmac_sha1/sha256/sha1/base64_encode/base64_decode/hmac（caps.Crypto）
//	render → render                     （caps.Render）
//	smtp   → send                       （caps.SMTP）
//	mqtt   → publish                    （caps.MQTT）
//	json   → encode/decode              （始终）
//	log    → log                        （始终）
//	time   → now                        （始终）
func (h *hostEnv) hostObject() map[string]any {
	host := map[string]any{
		"json": map[string]any{
			"encode": h.jsonEncode,
			"decode": h.jsonDecode,
		},
		"log":        h.log,
		"time":       map[string]any{"now": h.timeNow},
		"url_encode": h.urlEncode,
	}
	if h.caps.HTTP {
		host["http"] = map[string]any{
			"get":     h.httpGet,
			"post":    h.httpPost,
			"put":     h.httpPut,
			"del":     h.httpDel,
			"request": h.httpRequest,
		}
	}
	if h.caps.Crypto {
		host["crypto"] = map[string]any{
			"hmac_sha256":        h.hmacSHA256,
			"hmac_sha256_base64": h.hmacSHA256Base64,
			"hmac_sha1":          h.hmacSHA1,
			"hmac_sha1_base64":   h.hmacSHA1Base64,
			"sha256":             h.sha256Hex,
			"sha256_base64":      h.sha256Base64,
			"sha1":               h.sha1Hex,
			"hmac":               h.hmac,
			"base64_encode":      h.base64Encode,
			"base64_decode":      h.base64Decode,
		}
	}
	if h.caps.Render {
		host["render"] = h.render
	}
	if h.caps.SMTP {
		host["smtp"] = map[string]any{"send": h.smtpSend}
	}
	if h.caps.MQTT {
		host["mqtt"] = map[string]any{"publish": h.mqttPublish}
	}
	return host
}

// strArg 取第 i 个参数为字符串；缺失或类型不符抛 TypeError。
func (h *hostEnv) strArg(call goja.FunctionCall, i int, fn string) string {
	s, ok := call.Argument(i).Export().(string)
	if !ok {
		h.throwType("%s: 第 %d 个参数必须是字符串", fn, i+1)
	}
	return s
}

// ---------------------------------------------------------------------------
// host.http：脚本碰网络的唯一出口（plugin-spec §5.1）。
// SSRF 语义与 M1 声明式一致：AllowedHosts 空 = 不限域名；
// 非空时精确匹配或 *.example.com 后缀，不匹配抛错；部署级内网防护 M3 统一落地。
// 响应体最多读 1MB；ctx（含 lim.Timeout 与 opts.timeoutMs）传递到请求。
// ---------------------------------------------------------------------------

// httpOpts 是 host.http 各方法的第二参数：
// {headers:{}, json:any, body:string, timeoutMs:int}。
// json 与 body 二选一，json 优先；json 存在时默认补 Content-Type: application/json。
type httpOpts struct {
	headers   map[string]string
	jsonBody  any
	hasJSON   bool
	body      string
	timeoutMs int
}

func (h *hostEnv) httpGet(call goja.FunctionCall) goja.Value {
	return h.doHTTP("GET", call.Argument(0), call.Argument(1))
}

func (h *hostEnv) httpPost(call goja.FunctionCall) goja.Value {
	return h.doHTTP("POST", call.Argument(0), call.Argument(1))
}

func (h *hostEnv) httpPut(call goja.FunctionCall) goja.Value {
	return h.doHTTP("PUT", call.Argument(0), call.Argument(1))
}

func (h *hostEnv) httpDel(call goja.FunctionCall) goja.Value {
	return h.doHTTP("DELETE", call.Argument(0), call.Argument(1))
}

func (h *hostEnv) httpRequest(call goja.FunctionCall) goja.Value {
	method := strings.ToUpper(strings.TrimSpace(h.strArg(call, 0, "http.request")))
	if method == "" {
		h.throwType("http.request: method 不能为空")
	}
	return h.doHTTP(method, call.Argument(1), call.Argument(2))
}

// doHTTP 执行一次 HTTP 调用：
//   - 网络错误/读响应失败 → 抛 JS 异常（脚本可捕获后自行映射 retryable）；
//   - 任何状态码都正常返回 {status, text, json, headers}，成功判定交给脚本。
func (h *hostEnv) doHTTP(method string, urlVal, optsVal goja.Value) goja.Value {
	rawURL := strings.TrimSpace(urlVal.String())
	if rawURL == "" {
		h.throwType("http: URL 不能为空")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		h.throwType("http: 非法 URL %q", rawURL)
	}
	if !hostAllowed(u.Hostname(), h.caps.AllowedHosts) {
		h.throw(fmt.Errorf("目标域名 %s 不在 AllowedHosts 白名单内", u.Hostname()))
	}

	opts := h.parseHTTPOpts(optsVal)
	body := opts.body
	if opts.hasJSON {
		b, err := json.Marshal(opts.jsonBody)
		if err != nil {
			h.throw(fmt.Errorf("http: json 字段编码失败: %w", err))
		}
		body = string(b)
	}

	// opts.timeoutMs 只能缩短本次调用的截止，上限是 send() 的整体超时。
	reqCtx := h.ctx
	if opts.timeoutMs > 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(h.ctx, time.Duration(opts.timeoutMs)*time.Millisecond)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(reqCtx, method, u.String(), strings.NewReader(body))
	if err != nil {
		h.throw(errors.New(plugin.MaskSecretsInText(fmt.Sprintf("http: 构造请求: %v", err))))
	}
	for k, v := range opts.headers {
		req.Header.Set(k, v)
	}
	if opts.hasJSON && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := h.httpClient().Do(req)
	if err != nil {
		h.recordHTTP(method, u.String(), req.Header, body, 0, "", err)
		// 错误文本可能回显完整 URL（*url.Error）——打码后再抛（凭据泄漏防护）。
		h.throw(errors.New(plugin.MaskSecretsInText(fmt.Sprintf("http: %s %s 失败: %v", method, u.String(), err))))
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if err != nil {
		h.recordHTTP(method, u.String(), req.Header, body, resp.StatusCode, "", err)
		h.throw(errors.New(plugin.MaskSecretsInText(fmt.Sprintf("http: 读取响应失败: %v", err))))
	}
	h.recordHTTP(method, u.String(), req.Header, body, resp.StatusCode, string(raw), nil)

	obj := h.vm.NewObject()
	_ = obj.Set("status", resp.StatusCode)
	_ = obj.Set("text", string(raw))
	if parsed, ok := parseJSONAny(raw); ok {
		_ = obj.Set("json", parsed)
	} else {
		// 解析失败为 undefined（脚本用 resp.json 判断）。
		_ = obj.Set("json", goja.Undefined())
	}
	hdr := make(map[string]string, len(resp.Header))
	for k, vs := range resp.Header {
		hdr[k] = strings.Join(vs, ", ")
	}
	_ = obj.Set("headers", hdr)
	return obj
}

// parseHTTPOpts 解析 http 调用第二参数；类型不符抛 TypeError。
func (h *hostEnv) parseHTTPOpts(v goja.Value) httpOpts {
	var o httpOpts
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return o
	}
	var m map[string]any
	if err := h.vm.ExportTo(v, &m); err != nil || m == nil {
		h.throwType("http: opts 必须是对象")
	}
	if raw, ok := m["headers"]; ok && raw != nil {
		hm, ok := raw.(map[string]any)
		if !ok {
			h.throwType("http: opts.headers 必须是对象")
		}
		out := make(map[string]string, len(hm))
		for k, val := range hm {
			s, ok := val.(string)
			if !ok {
				h.throwType("http: opts.headers.%s 必须是字符串", k)
			}
			out[k] = s
		}
		o.headers = out
	}
	if raw, ok := m["json"]; ok && raw != nil {
		o.jsonBody = raw
		o.hasJSON = true
	}
	if raw, ok := m["body"]; ok && raw != nil {
		s, ok := raw.(string)
		if !ok {
			h.throwType("http: opts.body 必须是字符串")
		}
		o.body = s
	}
	if raw, ok := m["timeoutMs"]; ok && raw != nil {
		n, ok := goInt(raw)
		if !ok {
			h.throwType("http: opts.timeoutMs 必须是数字")
		}
		o.timeoutMs = n
	}
	return o
}

// httpClient 与声明式共用默认传输；仅额外在重定向链上复验 AllowedHosts
// （防白名单被 30x 绕过）。SSRF 内网段防护按规划在 M3 统一落地。
func (h *hostEnv) httpClient() *http.Client {
	return &http.Client{
		Transport: http.DefaultTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("重定向次数过多")
			}
			if !hostAllowed(req.URL.Hostname(), h.caps.AllowedHosts) {
				return fmt.Errorf("重定向目标域名 %s 不在 AllowedHosts 白名单内", req.URL.Hostname())
			}
			return nil
		},
	}
}

// recordHTTP 把一次 HTTP 调用记入测试报告（Send 时 rec 为 nil，零开销）。
func (h *hostEnv) recordHTTP(method, rawURL string, header http.Header, body string, status int, respBody string, err error) {
	if h.rec == nil {
		return
	}
	headers := make(map[string]string, len(header))
	for k, vs := range header {
		headers[k] = strings.Join(vs, ", ")
	}
	h.rec.recordHTTP(method, rawURL, headers, body, status, respBody, err)
}

// hostAllowed 校验出站域名白名单：空 = 不限域名（与 M1 声明式一致）；
// 条目支持精确匹配与 *.example.com 后缀（同时匹配 example.com 本身）。
func hostAllowed(hostname string, whitelist []string) bool {
	if len(whitelist) == 0 {
		return true
	}
	h := strings.ToLower(strings.TrimSpace(hostname))
	for _, w := range whitelist {
		w = strings.ToLower(strings.TrimSpace(w))
		if w == "" {
			continue
		}
		if strings.HasPrefix(w, "*.") {
			base := w[2:]
			if h == base || strings.HasSuffix(h, "."+base) {
				return true
			}
			continue
		}
		if h == w {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// host.crypto：签名计算由宿主实现，脚本不自带密码学。参数均为字符串。
// ---------------------------------------------------------------------------

func (h *hostEnv) hmacSHA256(call goja.FunctionCall) goja.Value {
	key := h.strArg(call, 0, "crypto.hmac_sha256")
	msg := h.strArg(call, 1, "crypto.hmac_sha256")
	return h.vm.ToValue(h.hmacEncoded("sha256", key, msg, hmacEncodingOpts{}))
}

// hmacSHA256Base64 返回 HMAC-SHA256 的 Base64（钉钉/飞书加签用；hmac_sha256 的十六进制变体）。
func (h *hostEnv) hmacSHA256Base64(call goja.FunctionCall) goja.Value {
	key := h.strArg(call, 0, "crypto.hmac_sha256_base64")
	msg := h.strArg(call, 1, "crypto.hmac_sha256_base64")
	return h.vm.ToValue(h.hmacEncoded("sha256", key, msg, hmacEncodingOpts{outputEncoding: "base64"}))
}

// hmacSHA1 返回 HMAC-SHA1 的十六进制（阿里云 RPC 签名等旧协议使用）。
func (h *hostEnv) hmacSHA1(call goja.FunctionCall) goja.Value {
	key := h.strArg(call, 0, "crypto.hmac_sha1")
	msg := h.strArg(call, 1, "crypto.hmac_sha1")
	return h.vm.ToValue(h.hmacEncoded("sha1", key, msg, hmacEncodingOpts{}))
}

// hmacSHA1Base64 返回 HMAC-SHA1 的 Base64（阿里云 RPC 签名、七牛签名使用）。
func (h *hostEnv) hmacSHA1Base64(call goja.FunctionCall) goja.Value {
	key := h.strArg(call, 0, "crypto.hmac_sha1_base64")
	msg := h.strArg(call, 1, "crypto.hmac_sha1_base64")
	return h.vm.ToValue(h.hmacEncoded("sha1", key, msg, hmacEncodingOpts{outputEncoding: "base64"}))
}

// hmac 是支持原始密钥链与多种输出的通用 HMAC：
// host.crypto.hmac(alg, key, msg, {key_encoding, output_encoding})。
// alg: sha1|sha256；key_encoding: utf8|hex|base64；output_encoding: hex|base64|base64url。
// 腾讯云 TC3 签名需要把上一轮 HMAC 的原始字节作为下一轮密钥，故提供 base64 密钥输入。
func (h *hostEnv) hmac(call goja.FunctionCall) goja.Value {
	alg := h.strArg(call, 0, "crypto.hmac")
	key := h.strArg(call, 1, "crypto.hmac")
	msg := h.strArg(call, 2, "crypto.hmac")
	opts := h.parseHMACOpts(call.Argument(3))
	return h.vm.ToValue(h.hmacEncoded(alg, key, msg, opts))
}

type hmacEncodingOpts struct {
	keyEncoding    string
	outputEncoding string
}

func (h *hostEnv) parseHMACOpts(v goja.Value) hmacEncodingOpts {
	o := hmacEncodingOpts{keyEncoding: "utf8", outputEncoding: "hex"}
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return o
	}
	var m map[string]any
	if err := h.vm.ExportTo(v, &m); err != nil || m == nil {
		h.throwType("crypto.hmac: opts 必须是对象")
	}
	if raw, ok := m["key_encoding"]; ok && raw != nil {
		s, ok := raw.(string)
		if !ok {
			h.throwType("crypto.hmac: opts.key_encoding 必须是字符串")
		}
		o.keyEncoding = strings.ToLower(s)
	}
	if raw, ok := m["output_encoding"]; ok && raw != nil {
		s, ok := raw.(string)
		if !ok {
			h.throwType("crypto.hmac: opts.output_encoding 必须是字符串")
		}
		o.outputEncoding = strings.ToLower(s)
	}
	return o
}

func (h *hostEnv) hmacEncoded(alg, key, msg string, opts hmacEncodingOpts) string {
	var newHash func() hash.Hash
	switch strings.ToLower(alg) {
	case "sha1":
		newHash = sha1.New
	case "sha256":
		newHash = sha256.New
	default:
		h.throwType("crypto.hmac: 不支持的算法 %q（可选 sha1|sha256）", alg)
	}
	keyBytes := []byte(key)
	switch opts.keyEncoding {
	case "", "utf8":
		// 保持原字符串字节（默认，兼容旧行为）
	case "hex":
		b, err := hex.DecodeString(key)
		if err != nil {
			h.throwType("crypto.hmac: key_encoding=hex 的密钥不是合法 hex: %v", err)
		}
		keyBytes = b
	case "base64":
		b, err := base64.StdEncoding.DecodeString(key)
		if err != nil {
			h.throwType("crypto.hmac: key_encoding=base64 的密钥不是合法 base64: %v", err)
		}
		keyBytes = b
	default:
		h.throwType("crypto.hmac: 不支持的 key_encoding %q（可选 utf8|hex|base64）", opts.keyEncoding)
	}
	mac := hmac.New(newHash, keyBytes)
	_, _ = mac.Write([]byte(msg))
	sum := mac.Sum(nil)
	switch opts.outputEncoding {
	case "", "hex":
		return hex.EncodeToString(sum)
	case "base64":
		return base64.StdEncoding.EncodeToString(sum)
	case "base64url":
		return base64.URLEncoding.EncodeToString(sum)
	default:
		h.throwType("crypto.hmac: 不支持的 output_encoding %q（可选 hex|base64|base64url）", opts.outputEncoding)
	}
	return ""
}

// urlEncode 对字符串做百分号编码（query 参数用；空格编码为 %20，
// 即 JavaScript encodeURIComponent 语义）。
func (h *hostEnv) urlEncode(call goja.FunctionCall) goja.Value {
	s := h.strArg(call, 0, "url_encode")
	return h.vm.ToValue(strings.ReplaceAll(url.QueryEscape(s), "+", "%20"))
}

func (h *hostEnv) sha256Hex(call goja.FunctionCall) goja.Value {
	msg := h.strArg(call, 0, "crypto.sha256")
	sum := sha256.Sum256([]byte(msg))
	return h.vm.ToValue(hex.EncodeToString(sum[:]))
}

// sha256Base64 返回 SHA-256 原始摘要的 Base64（华为云 X-WSSE PasswordDigest 用）。
func (h *hostEnv) sha256Base64(call goja.FunctionCall) goja.Value {
	msg := h.strArg(call, 0, "crypto.sha256_base64")
	sum := sha256.Sum256([]byte(msg))
	return h.vm.ToValue(base64.StdEncoding.EncodeToString(sum[:]))
}

// sha1Hex 返回 SHA-1 的十六进制（网易云信 CheckSum 用）。
func (h *hostEnv) sha1Hex(call goja.FunctionCall) goja.Value {
	msg := h.strArg(call, 0, "crypto.sha1")
	sum := sha1.Sum([]byte(msg))
	return h.vm.ToValue(hex.EncodeToString(sum[:]))
}

func (h *hostEnv) base64Encode(call goja.FunctionCall) goja.Value {
	s := h.strArg(call, 0, "crypto.base64_encode")
	return h.vm.ToValue(base64.StdEncoding.EncodeToString([]byte(s)))
}

func (h *hostEnv) base64Decode(call goja.FunctionCall) goja.Value {
	s := h.strArg(call, 0, "crypto.base64_decode")
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		h.throwType("crypto.base64_decode: %s", err)
	}
	return h.vm.ToValue(string(b))
}

// ---------------------------------------------------------------------------
// host.render：text/template 渲染，FuncMap 与声明式执行器一致
// （json/default/lower/upper/trim），data 缺省为 {msg, config}。
// ---------------------------------------------------------------------------

// renderFuncs 与声明式执行器 tplFuncs 同集（跨包复制，避免改动 internal/plugin）。
var renderFuncs = template.FuncMap{
	"json":    renderJSON,
	"default": renderDefault,
	"lower":   strings.ToLower,
	"upper":   strings.ToUpper,
	"trim":    strings.TrimSpace,
}

// renderJSON 把任意值编码为 JSON 文本。
func renderJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("json 编码失败: %w", err)
	}
	return string(b), nil
}

// renderDefault 实现 {{ default v fallback }}：v 为 nil 或空串时返回 fallback。
func renderDefault(v, fallback any) any {
	if v == nil {
		return fallback
	}
	if s, ok := v.(string); ok && s == "" {
		return fallback
	}
	return v
}

func (h *hostEnv) render(call goja.FunctionCall) goja.Value {
	tpl := h.strArg(call, 0, "render")
	dataVal := call.Argument(1)
	var data any
	if dataVal == nil || goja.IsUndefined(dataVal) || goja.IsNull(dataVal) {
		data = map[string]any{"msg": h.msg, "config": h.config}
	} else {
		data = dataVal.Export()
	}
	t, err := template.New("script").Funcs(renderFuncs).Option("missingkey=zero").Parse(tpl)
	if err != nil {
		h.throw(fmt.Errorf("render: 解析模板: %w", err))
	}
	var sb strings.Builder
	if err := t.Execute(&sb, data); err != nil {
		h.throw(fmt.Errorf("render: 渲染模板: %w", err))
	}
	return h.vm.ToValue(sb.String())
}

// ---------------------------------------------------------------------------
// host.smtp.send：邮件发送（caps.SMTP）。用标准库 net/smtp（PLAIN auth，
// 传输加密由 server.tls 决定：auto|none|starttls|tls）。全部收件人送达 → true；失败抛错。
// opts: {server:{host,port,username,password,tls:"auto|none|starttls|tls"},
//
//	from, to:[], cc:[], subject, text, html}
// ---------------------------------------------------------------------------

func (h *hostEnv) smtpSend(call goja.FunctionCall) goja.Value {
	var m map[string]any
	if err := h.vm.ExportTo(call.Argument(0), &m); err != nil || m == nil {
		h.throwType("smtp.send: opts 必须是对象")
	}
	srv, ok := m["server"].(map[string]any)
	if !ok {
		h.throwType("smtp.send: opts.server 必须是对象")
	}

	server := h.mustString(srv, "host", "smtp.send: opts.server.host")
	port := h.mustInt(srv, "port", "smtp.send: opts.server.port")
	username := h.mustString(srv, "username", "smtp.send: opts.server.username")
	password := h.mustString(srv, "password", "smtp.send: opts.server.password")
	mode := strings.ToLower(h.mustString(srv, "tls", "smtp.send: opts.server.tls"))
	switch mode {
	case "", "auto", "none", "starttls", "tls":
	default:
		h.throwType("smtp.send: opts.server.tls 只能是 auto|none|starttls|tls，实际 %q", mode)
	}

	from := h.mustString(m, "from", "smtp.send: opts.from")
	to := h.mustStringList(m, "to")
	cc := h.mustStringList(m, "cc")
	subject := h.mustString(m, "subject", "smtp.send: opts.subject")
	text := h.mustString(m, "text", "smtp.send: opts.text")
	html := h.mustString(m, "html", "smtp.send: opts.html")
	if server == "" {
		h.throwType("smtp.send: opts.server.host 不能为空")
	}
	if port <= 0 {
		h.throwType("smtp.send: opts.server.port 无效")
	}
	if from == "" {
		h.throwType("smtp.send: opts.from 不能为空")
	}
	if len(to) == 0 {
		h.throwType("smtp.send: opts.to 不能为空")
	}

	c, err := smtpDial(mode, server, port)
	if err != nil {
		h.throw(err)
	}
	defer c.Close()

	if username != "" {
		// PLAIN auth；net/smtp 对非 localhost 的明文连接会拒绝带凭证。
		if err := c.Auth(smtp.PlainAuth("", username, password, server)); err != nil {
			h.throw(fmt.Errorf("smtp: 认证失败: %w", err))
		}
	}
	if err := c.Mail(from); err != nil {
		h.throw(fmt.Errorf("smtp: MAIL FROM %s: %w", from, err))
	}
	recipients := make([]string, 0, len(to)+len(cc))
	recipients = append(recipients, to...)
	recipients = append(recipients, cc...)
	for _, rcpt := range recipients {
		if err := c.Rcpt(rcpt); err != nil {
			h.throw(fmt.Errorf("smtp: RCPT %s: %w", rcpt, err))
		}
	}
	w, err := c.Data()
	if err != nil {
		h.throw(fmt.Errorf("smtp: DATA: %w", err))
	}
	if _, err := w.Write(buildMailMessage(from, to, cc, subject, text, html)); err != nil {
		_ = w.Close()
		h.throw(fmt.Errorf("smtp: 写入邮件体: %w", err))
	}
	if err := w.Close(); err != nil {
		h.throw(fmt.Errorf("smtp: DATA 结束: %w", err))
	}
	if err := c.Quit(); err != nil {
		h.throw(fmt.Errorf("smtp: QUIT: %w", err))
	}
	if h.rec != nil {
		h.rec.recordSMTP(server, port, from, recipients, subject)
	}
	return h.vm.ToValue(true)
}

// mustString 读取 map 中的字符串字段（缺省为空串）；类型不符抛 TypeError。
func (h *hostEnv) mustString(m map[string]any, key, label string) string {
	raw, ok := m[key]
	if !ok || raw == nil {
		return ""
	}
	s, ok := raw.(string)
	if !ok {
		h.throwType("%s 必须是字符串", label)
	}
	return s
}

// mustInt 读取 map 中的整数字段（缺省为 0）；类型不符抛 TypeError。
// goja 导出整数值的 JS 数字为 int64、非整数为 float64，两者都接受。
func (h *hostEnv) mustInt(m map[string]any, key, label string) int {
	raw, ok := m[key]
	if !ok || raw == nil {
		return 0
	}
	n, ok := goInt(raw)
	if !ok {
		h.throwType("%s 必须是数字", label)
	}
	return n
}

// goInt 把 goja 导出的数值（int64/float64）转为 int。
func goInt(v any) (int, bool) {
	switch n := v.(type) {
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	case int:
		return n, true
	}
	return 0, false
}

// mustStringList 读取 map 中的字符串数组字段（缺省为空）；类型不符抛 TypeError。
func (h *hostEnv) mustStringList(m map[string]any, key string) []string {
	raw, ok := m[key]
	if !ok || raw == nil {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		h.throwType("smtp.send: opts.%s 必须是字符串数组", key)
	}
	out := make([]string, 0, len(list))
	for i, v := range list {
		s, ok := v.(string)
		if !ok {
			h.throwType("smtp.send: opts.%s[%d] 必须是字符串", key, i)
		}
		out = append(out, s)
	}
	return out
}

// smtpDial 建立 SMTP 会话；加密方式见 smtpModePlan（auto 按端口推断）。
func smtpDial(mode, server string, port int) (*smtp.Client, error) {
	addr := net.JoinHostPort(server, strconv.Itoa(port))
	tlsCfg := &tls.Config{ServerName: server, MinVersion: tls.VersionTLS12}
	implicitTLS, startTLS := smtpModePlan(mode, port)

	var (
		conn net.Conn
		err  error
	)
	if implicitTLS {
		conn, err = tls.Dial("tcp", addr, tlsCfg)
	} else {
		conn, err = net.Dial("tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("smtp: 连接 %s: %w%s", addr, err, smtpModeHint(mode, port))
	}
	c, err := smtp.NewClient(conn, server)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("smtp: 建立会话 %s: %w%s", addr, err, smtpModeHint(mode, port))
	}
	if startTLS {
		if err := c.StartTLS(tlsCfg); err != nil {
			_ = c.Close()
			return nil, fmt.Errorf("smtp: STARTTLS: %w%s", err, smtpModeHint(mode, port))
		}
	}
	return c, nil
}

// smtpModePlan 把 server.tls 解析成两步动作：是否先隐式 TLS、之后是否 STARTTLS。
// auto（以及缺省）按端口推断：465/994 是隐式 TLS（SMTPS），其余端口明文连接后
// 强制 STARTTLS——auto 永不降级明文，服务端不支持 STARTTLS 就报错，
// 明文必须由调用方显式选 none。
func smtpModePlan(mode string, port int) (implicitTLS, startTLS bool) {
	switch mode {
	case "tls":
		return true, false
	case "none":
		return false, false
	case "starttls":
		return false, true
	default: // "" 与 auto
		if isImplicitTLSPort(port) {
			return true, false
		}
		return false, true
	}
}

// isImplicitTLSPort 判断端口是否为隐式 TLS（SMTPS）常用端口。
func isImplicitTLSPort(port int) bool {
	return port == 465 || port == 994
}

// smtpModeHint 给「端口与 TLS 模式不匹配」这类最常见失败附加排查提示。
// 定位成功时不会调用，所以这里只输出当前取值与常见映射。
func smtpModeHint(mode string, port int) string {
	label := mode
	if label == "" {
		label = "auto"
	}
	if isImplicitTLSPort(port) && label != "tls" && label != "auto" {
		return fmt.Sprintf("（端口 %d 是隐式 TLS：请把 server.tls 设为 tls 或 auto，当前 %s）", port, label)
	}
	if !isImplicitTLSPort(port) && label == "tls" {
		return fmt.Sprintf("（端口 %d 通常是明文+STARTTLS：请把 server.tls 设为 starttls 或 auto，当前 tls）", port)
	}
	return fmt.Sprintf("（当前 server.tls=%s、端口 %d；465 用 tls 隐式 TLS，587/25 用 starttls，不确定用 auto）", label, port)
}

// buildMailMessage 构造邮件体（RFC 5322 头 + MIME 正文）。
// 头按原始 UTF-8 写出（常见 SMTP 服务端接受；如需严格 8 位头可后续加 RFC 2047）。
func buildMailMessage(from string, to, cc []string, subject, text, html string) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", from)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(to, ", "))
	if len(cc) > 0 {
		fmt.Fprintf(&b, "Cc: %s\r\n", strings.Join(cc, ", "))
	}
	fmt.Fprintf(&b, "Subject: %s\r\n", subject)
	b.WriteString("MIME-Version: 1.0\r\n")

	switch {
	case html == "":
		b.WriteString("Content-Type: text/plain; charset=UTF-8\r\n\r\n")
		b.WriteString(text)
	case text == "":
		b.WriteString("Content-Type: text/html; charset=UTF-8\r\n\r\n")
		b.WriteString(html)
	default:
		boundary := fmt.Sprintf("herald-%d", time.Now().UnixNano())
		fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=%q\r\n\r\n", boundary)
		fmt.Fprintf(&b, "--%s\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n", boundary, text)
		fmt.Fprintf(&b, "--%s\r\nContent-Type: text/html; charset=UTF-8\r\n\r\n%s\r\n", boundary, html)
		fmt.Fprintf(&b, "--%s--\r\n", boundary)
	}
	return []byte(b.String())
}

// ---------------------------------------------------------------------------
// host.json / host.log / host.time：始终注入。
// ---------------------------------------------------------------------------

func (h *hostEnv) jsonEncode(call goja.FunctionCall) goja.Value {
	v := call.Argument(0)
	b, err := json.Marshal(v.Export())
	if err != nil {
		h.throw(fmt.Errorf("json.encode: %w", err))
	}
	return h.vm.ToValue(string(b))
}

func (h *hostEnv) jsonDecode(call goja.FunctionCall) goja.Value {
	s := h.strArg(call, 0, "json.decode")
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		h.throwType("json.decode: %s", err)
	}
	return h.vm.ToValue(v)
}

// log 记录一条宿主日志：敏感字段（password/token/secret/key/authorization）
// 的值打码为 ***，整体截断到 2KB。级别只透传（debug/info/warn/error 等）。
func (h *hostEnv) log(call goja.FunctionCall) goja.Value {
	level := call.Argument(0).String()
	var raw any
	if v := call.Argument(1); v != nil && !goja.IsUndefined(v) {
		raw = v.Export()
	}
	Logf("script-js [%s] %s", level, formatLog(raw))
	return goja.Undefined()
}

// formatLog 打码敏感字段值并截断到 2KB；字符串原样（无字段结构，不打码）。
func formatLog(v any) string {
	var s string
	if str, ok := v.(string); ok {
		s = str
	} else if b, err := json.Marshal(maskSecrets(v)); err == nil {
		s = string(b)
	} else {
		s = fmt.Sprintf("%v", maskSecrets(v))
	}
	return truncateBytes(s, logMaxBytes)
}

// maskSecrets 递归打码敏感字段值（命中 sensitiveWords 的键 → ***）。
func maskSecrets(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if isSensitiveName(k) {
				out[k] = "***"
			} else {
				out[k] = maskSecrets(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = maskSecrets(e)
		}
		return out
	default:
		return v
	}
}

// isSensitiveName 判断字段/头名是否命中敏感词（不区分大小写）。
func isSensitiveName(name string) bool {
	lower := strings.ToLower(name)
	for _, w := range sensitiveWords {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

// timeNow 返回当前时间（RFC3339）。
func (h *hostEnv) timeNow(call goja.FunctionCall) goja.Value {
	return h.vm.ToValue(time.Now().Format(time.RFC3339))
}

// ---------------------------------------------------------------------------
// 测试报告记录（plugin.Tester）。
// ---------------------------------------------------------------------------

// recorder 汇总 TestSend 期间宿主实际发出的调用（HTTP/SMTP），
// 供 plugin.TestReport 输出脱敏后的请求与响应摘要。
type recorder struct {
	requests  []string
	responses []string
}

// recordHTTP 记录一次 HTTP 调用；敏感头（Authorization 等）打码为 ***，
// URL 的用户信息与敏感 query 参数值打码（凭据泄漏防护）。
func (r *recorder) recordHTTP(method, rawURL string, headers map[string]string, body string, status int, respBody string, err error) {
	i := len(r.requests) + 1

	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names) // 稳定输出，便于断言
	var hb strings.Builder
	for idx, k := range names {
		v := headers[k]
		if isSensitiveName(k) {
			v = "***"
		}
		if idx > 0 {
			hb.WriteString(", ")
		}
		fmt.Fprintf(&hb, "%s: %s", k, v)
	}

	r.requests = append(r.requests, fmt.Sprintf(
		"[%d] %s %s\nHeaders: {%s}\nBody: %s",
		i, method, plugin.MaskURLSecrets(rawURL), hb.String(), truncateBytes(body, reportTruncateBytes),
	))
	if err != nil {
		r.responses = append(r.responses, fmt.Sprintf("[%d] 错误: %s", i, plugin.MaskSecretsInText(fmt.Sprintf("%v", err))))
		return
	}
	r.responses = append(r.responses, fmt.Sprintf(
		"[%d] HTTP %d\n%s", i, status, truncateBytes(respBody, reportTruncateBytes),
	))
}

// recordSMTP 记录一次 SMTP 发送摘要（不含口令/认证信息）。
func (r *recorder) recordSMTP(server string, port int, from string, recipients []string, subject string) {
	i := len(r.requests) + 1
	r.requests = append(r.requests, fmt.Sprintf(
		"[%d] SMTP %s:%d\nFrom: %s\nTo: %s\nSubject: %s",
		i, server, port, from, strings.Join(recipients, ", "), subject,
	))
	r.responses = append(r.responses, fmt.Sprintf("[%d] SMTP 250 OK", i))
}

// parseJSONAny 尝试把响应体解析为 JSON；失败返回 false。
func parseJSONAny(raw []byte) (any, bool) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, false
	}
	return v, true
}

// truncateBytes 按 UTF-8 边界截断到最多 n 字节。
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// ---------------------------------------------------------------------------
// host.mqtt.publish：MQTT 发布（caps.MQTT）。连接池在 internal/mqtt 内核
// （按 (host,port,clientID,username) 复用 paho 长连接，keepalive 30s、断线自动
// 重连）；QoS1 等到 PUBACK 才返回成功。broker 域名同样受 AllowedHosts 白名单
// 约束（docs/specs/hosted-and-mqtt.md §1.1）。
//
//	opts: {host, port?, client_id?, username?, password?, tls?, topic, payload, qos?, retain?}
//	  - port 缺省：tls 时 8883，否则 1883；
//	  - tls: true/false，兼容 "tls"/"none" 字符串写法（spec §1.1）；
//	  - qos: 0|1（缺省 0）；retain: bool（缺省 false）。
//
// 成功返回 true；失败抛错，脚本可 try/catch 后自行决定 retryable：
// 错误文本含"鉴权失败 / topic 非法 / QoS"为不可重试，连接/超时/断线为可重试。
// ---------------------------------------------------------------------------

// mqttPool 是 scriptjs 包级共享的 MQTT 连接池（进程级单例，跨 send() 复用长连接）。
var mqttPool = mqtt.New(slog.Default())

// mqttPublish 实现 host.mqtt.publish。
func (h *hostEnv) mqttPublish(call goja.FunctionCall) goja.Value {
	var m map[string]any
	if err := h.vm.ExportTo(call.Argument(0), &m); err != nil || m == nil {
		h.throwType("mqtt.publish: opts 必须是对象")
	}

	host := h.mustString(m, "host", "mqtt.publish: opts.host")
	if strings.TrimSpace(host) == "" {
		h.throwType("mqtt.publish: opts.host 不能为空")
	}
	tlsOn := h.optTLS(m, "tls", "mqtt.publish: opts.tls")
	port := h.mustInt(m, "port", "mqtt.publish: opts.port")
	if port == 0 {
		if tlsOn {
			port = 8883
		} else {
			port = 1883
		}
	}
	topic := h.mustString(m, "topic", "mqtt.publish: opts.topic")
	payload := h.mustStringRequired(m, "payload", "mqtt.publish: opts.payload")
	qos := h.mustInt(m, "qos", "mqtt.publish: opts.qos")
	if qos < 0 || qos > 1 {
		h.throwType("mqtt.publish: opts.qos 仅支持 0|1，实际 %d", qos)
	}
	retain := h.optBool(m, "retain", "mqtt.publish: opts.retain")
	clientID := h.mustString(m, "client_id", "mqtt.publish: opts.client_id")
	username := h.mustString(m, "username", "mqtt.publish: opts.username")
	password := h.mustString(m, "password", "mqtt.publish: opts.password")

	// broker 域名受 hosts 白名单约束（与 host.http 同语义）。
	if !hostAllowed(host, h.caps.AllowedHosts) {
		h.throw(fmt.Errorf("mqtt: 目标域名 %s 不在 AllowedHosts 白名单内", host))
	}

	err := mqttPool.Publish(h.ctx, mqtt.PublishOpts{
		Host:     host,
		Port:     port,
		ClientID: clientID,
		Username: username,
		Password: password,
		TLS:      tlsOn,
		Topic:    topic,
		Payload:  payload,
		QoS:      byte(qos),
		Retain:   retain,
	})
	if err != nil {
		h.throw(err)
	}
	if h.rec != nil {
		h.rec.recordMQTT(host, port, topic, qos)
	}
	return h.vm.ToValue(true)
}

// mustStringRequired 读取 map 中必填的字符串字段（允许空串）；
// 缺失或类型不符抛 TypeError。
func (h *hostEnv) mustStringRequired(m map[string]any, key, label string) string {
	raw, ok := m[key]
	if !ok || raw == nil {
		h.throwType("%s 必填（字符串）", label)
	}
	s, ok := raw.(string)
	if !ok {
		h.throwType("%s 必须是字符串", label)
	}
	return s
}

// optBool 读取 map 中的可选布尔字段（缺省 false）；类型不符抛 TypeError。
func (h *hostEnv) optBool(m map[string]any, key, label string) bool {
	raw, ok := m[key]
	if !ok || raw == nil {
		return false
	}
	b, ok := raw.(bool)
	if !ok {
		h.throwType("%s 必须是布尔", label)
	}
	return b
}

// optTLS 读取 tls 字段：布尔，或 "tls"/"none" 字符串（spec §1.1 写法兼容）。
func (h *hostEnv) optTLS(m map[string]any, key, label string) bool {
	raw, ok := m[key]
	if !ok || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "tls":
			return true
		case "none", "":
			return false
		}
	}
	h.throwType("%s 必须是布尔或 \"tls\"/\"none\"", label)
	return false
}

// recordMQTT 记录一次 MQTT 发布摘要（不含凭证）。
func (r *recorder) recordMQTT(host string, port int, topic string, qos int) {
	i := len(r.requests) + 1
	r.requests = append(r.requests, fmt.Sprintf(
		"[%d] MQTT %s:%d\nTopic: %s\nQoS: %d",
		i, host, port, topic, qos,
	))
	r.responses = append(r.responses, fmt.Sprintf("[%d] MQTT PUBACK/OK", i))
}
