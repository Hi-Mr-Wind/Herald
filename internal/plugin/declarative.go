// 声明式执行器：declarative.yaml 驱动的通用 HTTP 通道
// （docs/specs/plugin-spec.md §7）。零代码路径，只做协议适配，
// 重试/路由等调度策略由引擎执行（ADR-0001）。
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/template"
	"time"
	"unicode/utf8"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"
	"gopkg.in/yaml.v3"

	"github.com/hi-mr-wind/herald/internal/core"
)

// maxResponseBytes 响应体最多读 1MB，超出部分丢弃。
const maxResponseBytes = 1 << 20

// DeclarativeSpec 是 declarative.yaml 的解析结构。
type DeclarativeSpec struct {
	Request  RequestSpec  `yaml:"request"`
	Response ResponseSpec `yaml:"response"`
}

// RequestSpec 描述"请求怎么构造"：method/url/headers 的值、body_template 均为模板。
type RequestSpec struct {
	Method       string            `yaml:"method"`
	URL          string            `yaml:"url"`
	Headers      map[string]string `yaml:"headers"`
	BodyTemplate string            `yaml:"body_template"`
}

// ResponseSpec 描述"响应怎么判定"：
// success_when/retryable_when 为 expr 布尔表达式，external_id 为模板。
type ResponseSpec struct {
	SuccessWhen   string `yaml:"success_when"`
	RetryableWhen string `yaml:"retryable_when"`
	ExternalID    string `yaml:"external_id"`
}

// DeclarativeProvider 是 declarative.yaml 驱动的通用 HTTP 执行器，实现 core.Provider。
// 模板与表达式在加载期编译，Send 只做渲染与请求。
type DeclarativeProvider struct {
	m    *manifest
	spec *DeclarativeSpec

	methodTpl  *template.Template            // request.method
	urlTpl     *template.Template            // request.url
	headerTpls map[string]*template.Template // request.headers，值为模板
	bodyTpl    *template.Template            // request.body_template，nil 表示无 body
	extIDTpl   *template.Template            // response.external_id，nil 表示不取

	successExpr *vm.Program // response.success_when
	retryExpr   *vm.Program // response.retryable_when，nil 表示不可重试

	schema *configSchema // config.schema.json 轻量结构
}

// loadDeclarative 从插件目录加载 declarative.yaml + config.schema.json 并构建执行器。
func loadDeclarative(dir string, m *manifest) (*DeclarativeProvider, error) {
	data, err := os.ReadFile(filepath.Join(dir, declarativeFile))
	if err != nil {
		return nil, fmt.Errorf("读取 %s: %w", declarativeFile, err)
	}
	var spec DeclarativeSpec
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return nil, fmt.Errorf("解析 %s: %w", declarativeFile, err)
	}
	schema, err := loadConfigSchema(filepath.Join(dir, m.ConfigSchema))
	if err != nil {
		return nil, err
	}
	return newDeclarativeProvider(m, &spec, schema)
}

// newDeclarativeProvider 编译模板与表达式并组装执行器（供加载器与测试使用）。
func newDeclarativeProvider(m *manifest, spec *DeclarativeSpec, schema *configSchema) (*DeclarativeProvider, error) {
	if strings.TrimSpace(spec.Request.URL) == "" {
		return nil, errors.New("declarative.yaml: request.url 不能为空")
	}
	if strings.TrimSpace(spec.Response.SuccessWhen) == "" {
		return nil, errors.New("declarative.yaml: response.success_when 不能为空")
	}
	p := &DeclarativeProvider{m: m, spec: spec, schema: schema}
	var err error
	if p.methodTpl, err = parseTpl("method", spec.Request.Method); err != nil {
		return nil, err
	}
	if p.urlTpl, err = parseTpl("url", spec.Request.URL); err != nil {
		return nil, err
	}
	p.headerTpls = make(map[string]*template.Template, len(spec.Request.Headers))
	for k, v := range spec.Request.Headers {
		if p.headerTpls[k], err = parseTpl("header "+k, v); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(spec.Request.BodyTemplate) != "" {
		if p.bodyTpl, err = parseTpl("body_template", spec.Request.BodyTemplate); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(spec.Response.ExternalID) != "" {
		if p.extIDTpl, err = parseTpl("external_id", spec.Response.ExternalID); err != nil {
			return nil, err
		}
	}
	if p.successExpr, err = compileExpr("success_when", spec.Response.SuccessWhen); err != nil {
		return nil, err
	}
	if strings.TrimSpace(spec.Response.RetryableWhen) != "" {
		if p.retryExpr, err = compileExpr("retryable_when", spec.Response.RetryableWhen); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// ID 返回插件 ID（来自 plugin.yaml）。
func (p *DeclarativeProvider) ID() string { return p.m.ID }

// Version 返回插件版本（来自 plugin.yaml）。
func (p *DeclarativeProvider) Version() string { return p.m.Version }

// Mode 返回 outbound 或 hosted。
func (p *DeclarativeProvider) Mode() core.Mode { return core.Mode(p.m.Mode) }

// Capabilities 返回 plugin.yaml 声明的能力与模式。
func (p *DeclarativeProvider) Capabilities() core.Caps {
	caps := core.Caps{Modes: []core.Mode{core.Mode(p.m.Mode)}}
	for _, c := range p.m.Capabilities {
		caps.Capabilities = append(caps.Capabilities, capabilityOf(c))
	}
	return caps
}

// Validate 用插件目录的 config.schema.json 做轻量校验：
// required 必填键存在 + properties 基础类型（string/number/bool/object/array）匹配。
func (p *DeclarativeProvider) Validate(cfg json.RawMessage) error {
	return validateConfig(p.schema, cfg)
}

// validateConfig 是 config.schema.json 轻量校验的公共实现
// （声明式执行器与脚本包装共用，见 scriptProvider.Validate）。
func validateConfig(schema *configSchema, cfg json.RawMessage) error {
	var m map[string]any
	if err := json.Unmarshal(cfg, &m); err != nil {
		return fmt.Errorf("配置不是合法 JSON: %w", err)
	}
	if m == nil {
		return errors.New("配置必须是 JSON 对象")
	}
	return schema.validate(m)
}

// requestPlan 是 Send/TestSend 共享的请求渲染产物。
type requestPlan struct {
	config  map[string]any    // 渠道配置 map（超时计算用）
	data    map[string]any    // 模板数据（msg/config，external_id 渲染也用）
	method  string            // 渲染后的请求方法
	url     string            // 渲染后的请求 URL
	headers map[string]string // 渲染合并后的请求头
	body    string            // 渲染后的请求体（hasBody=false 时无意义）
	hasBody bool
}

// renderRequest 执行 Send/TestSend 共享的渲染阶段：
// 解析渠道配置，渲染 request.method/url/headers/body_template。
func (p *DeclarativeProvider) renderRequest(msg *core.Message, cfg json.RawMessage) (*requestPlan, error) {
	config, err := parseConfigMap(cfg)
	if err != nil {
		return nil, err
	}
	data := map[string]any{
		"msg":    msgMap(msg),
		"config": config,
	}

	method, err := renderStr(p.methodTpl, data)
	if err != nil {
		return nil, fmt.Errorf("渲染 request.method: %w", err)
	}
	method = strings.TrimSpace(method)
	if method == "" {
		return nil, errors.New("渲染 request.method: 结果为空")
	}
	url, err := renderStr(p.urlTpl, data)
	if err != nil {
		return nil, fmt.Errorf("渲染 request.url: %w", err)
	}
	url = strings.TrimSpace(url)
	if url == "" {
		return nil, errors.New("渲染 request.url: 结果为空")
	}

	headers, err := p.renderHeaders(data, config)
	if err != nil {
		return nil, err
	}

	plan := &requestPlan{config: config, data: data, method: method, url: url, headers: headers}
	if p.bodyTpl != nil {
		s, err := renderStr(p.bodyTpl, data)
		if err != nil {
			return nil, fmt.Errorf("渲染 request.body_template: %w", err)
		}
		plan.body = s
		plan.hasBody = true
	}
	return plan, nil
}

// Send 渲染请求模板并执行一次 HTTP 调用：
//   - 配置解析 / 模板渲染失败 → 返回 error（适配器自身问题）；
//   - 网络错误 / 超时 → OK=false 且 Retryable=true；
//   - 其余按 success_when / retryable_when 判定。
func (p *DeclarativeProvider) Send(ctx context.Context, msg *core.Message, cfg json.RawMessage) (*core.SendResult, error) {
	plan, err := p.renderRequest(msg, cfg)
	if err != nil {
		return nil, err
	}

	var body io.Reader
	if plan.hasBody {
		body = strings.NewReader(plan.body)
	}

	// 超时：config.timeout_ms 可缩短，limits.timeout_ms 是上限（plugin-spec §8）。
	if to := sendTimeout(plan.config, p.m.Limits); to > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, to)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(ctx, plan.method, plan.url, body) // ctx 到期中断请求
	if err != nil {
		return nil, fmt.Errorf("构造请求: %s", MaskSecretsInText(err.Error()))
	}
	for k, v := range plan.headers {
		req.Header.Set(k, v)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		// 网络错误/超时：按可重试失败处理，重试策略由引擎决定。
		// 错误文本可能回显完整 URL（*url.Error）——先打码再入错误链（凭据泄漏防护）。
		return &core.SendResult{OK: false, Retryable: true, Error: MaskSecretsInText(err.Error())}, nil
	}
	defer resp.Body.Close()

	// 响应体最多读 1MB。
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return &core.SendResult{OK: false, Retryable: true, Error: fmt.Sprintf("读取响应失败: %v", err)}, nil
	}
	text := string(raw)
	parsed := parseJSONBody(raw)

	env := map[string]any{"status": resp.StatusCode, "text": text, "json": parsed}
	ok, err := evalBool(p.successExpr, env)
	if err != nil {
		return nil, fmt.Errorf("执行 response.success_when: %w", err)
	}
	if ok {
		extID := ""
		if p.extIDTpl != nil {
			extData := map[string]any{
				"msg":    plan.data["msg"],
				"config": plan.data["config"],
				"response": map[string]any{
					"status": resp.StatusCode,
					"text":   text,
					"json":   parsed,
				},
			}
			s, err := renderStr(p.extIDTpl, extData)
			if err != nil {
				return nil, fmt.Errorf("渲染 response.external_id: %w", err)
			}
			extID = s
		}
		return &core.SendResult{OK: true, ExternalID: extID}, nil
	}

	retryable := false
	if p.retryExpr != nil {
		if retryable, err = evalBool(p.retryExpr, env); err != nil {
			return nil, fmt.Errorf("执行 response.retryable_when: %w", err)
		}
	}
	return &core.SendResult{
		OK:        false,
		Retryable: retryable,
		Error:     fmt.Sprintf("HTTP %d: %s", resp.StatusCode, truncateRunes(text, 200)),
	}, nil
}

// testBodyBytes 试发报告中 body 摘要的最大字节数（2KB）。
const testBodyBytes = 2 << 10

// TestSend 用样例消息真发一次请求并返回脱敏报告（plugin-spec §10）：
// Request 记录 方法/URL/渲染后的头（Authorization 与名字含 token/secret/key 的头打码 ***）/
// 渲染后的 body（≤2KB）；Response 记录状态码 + 正文前 2KB；external_id 照常渲染。
// 网络错误与渲染失败都写入 TestReport.Error，error 恒为 nil
// （与 TestProvider 的通用分支语义一致）。
func (p *DeclarativeProvider) TestSend(ctx context.Context, msg *core.Message, cfg json.RawMessage) (TestReport, error) {
	plan, err := p.renderRequest(msg, cfg)
	if err != nil {
		return TestReport{Error: err.Error()}, nil
	}
	var body io.Reader
	if plan.hasBody {
		body = strings.NewReader(plan.body)
	}
	if to := sendTimeout(plan.config, p.m.Limits); to > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, to)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, plan.method, plan.url, body)
	if err != nil {
		return TestReport{Error: MaskSecretsInText(fmt.Sprintf("构造请求: %v", err))}, nil
	}
	for k, v := range plan.headers {
		req.Header.Set(k, v)
	}
	reqSummary := formatTestRequest(plan.method, plan.url, plan.headers, plan.body)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		// 网络错误：报告错误本身（打码后），不再向调用方返回 error。
		return TestReport{Request: reqSummary, Error: MaskSecretsInText(err.Error())}, nil
	}
	defer resp.Body.Close()
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	text := string(raw)
	report := TestReport{
		Request:  reqSummary,
		Response: formatTestResponse(resp.StatusCode, text),
	}
	if rerr != nil {
		report.Error = fmt.Sprintf("读取响应失败: %v", rerr)
		return report, nil
	}
	parsed := parseJSONBody(raw)

	env := map[string]any{"status": resp.StatusCode, "text": text, "json": parsed}
	ok, err := evalBool(p.successExpr, env)
	if err != nil {
		report.Error = fmt.Sprintf("执行 response.success_when: %v", err)
		return report, nil
	}
	report.OK = ok
	if ok {
		if p.extIDTpl != nil {
			extData := map[string]any{
				"msg":    plan.data["msg"],
				"config": plan.data["config"],
				"response": map[string]any{
					"status": resp.StatusCode,
					"text":   text,
					"json":   parsed,
				},
			}
			s, err := renderStr(p.extIDTpl, extData)
			if err != nil {
				report.Error = fmt.Sprintf("渲染 response.external_id: %v", err)
				return report, nil
			}
			report.ExternalID = s
		}
		return report, nil
	}
	report.Error = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, truncateRunes(text, 200))
	return report, nil
}

// testSensitiveHeader 判断请求头是否属于凭证类需要脱敏：
// Authorization（含 Proxy-Authorization）以及名字含 token/secret/key 的头。
func testSensitiveHeader(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "authorization") ||
		strings.Contains(n, "token") ||
		strings.Contains(n, "secret") ||
		strings.Contains(n, "key")
}

// formatTestRequest 组装脱敏后的请求摘要：方法/URL/头/body（≤2KB）。
// 凭证类头的值统一打码为 ***；URL 的用户信息与敏感 query 参数值打码；
// 头按名字排序保证报告稳定。
func formatTestRequest(method, url string, headers map[string]string, body string) string {
	var sb strings.Builder
	sb.WriteString(method)
	sb.WriteString(" ")
	sb.WriteString(MaskURLSecrets(url))
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		v := headers[k]
		if testSensitiveHeader(k) {
			v = "***"
		}
		sb.WriteString("\n")
		sb.WriteString(k)
		sb.WriteString(": ")
		sb.WriteString(v)
	}
	if body != "" {
		sb.WriteString("\n\n")
		sb.WriteString(truncateBytes(body, testBodyBytes))
	}
	return sb.String()
}

// formatTestResponse 组装响应摘要：状态码 + 正文前 2KB。
func formatTestResponse(status int, body string) string {
	return fmt.Sprintf("HTTP %d\n%s", status, truncateBytes(body, testBodyBytes))
}

// truncateBytes 按字节截断到 n 并回退避免切断 UTF-8 字符；有截断时补省略号。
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

// renderHeaders 渲染请求头：config.headers（字符串键值）为底，
// declarative.yaml 的渲染结果覆盖之；渲染为空串的键显式删除
// （如空 Authorization 不发头）。
func (p *DeclarativeProvider) renderHeaders(data map[string]any, config map[string]any) (map[string]string, error) {
	out := map[string]string{}
	if raw, ok := config["headers"]; ok && raw != nil {
		hm, ok := raw.(map[string]any)
		if !ok {
			return nil, errors.New("config.headers 必须是对象")
		}
		for k, v := range hm {
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("config.headers.%s 必须是字符串", k)
			}
			out[k] = s
		}
	}
	for k, t := range p.headerTpls {
		s, err := renderStr(t, data)
		if err != nil {
			return nil, fmt.Errorf("渲染 header %s: %w", k, err)
		}
		if s == "" {
			delete(out, k)
			continue
		}
		out[k] = s
	}
	return out, nil
}

// tplFuncs 是模板函数集（plugin-spec §7）：
// json 把值编码为 JSON 文本（配合 {{ json .msg.payload }} 安全嵌入 JSON body），
// default 在值为 nil/空串时回退，另有 lower/upper/trim。
var tplFuncs = template.FuncMap{
	"json":    tplJSON,
	"default": tplDefault,
	"lower":   strings.ToLower,
	"upper":   strings.ToUpper,
	"trim":    strings.TrimSpace,
}

// tplJSON 把任意值编码为 JSON 文本。
func tplJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("json 编码失败: %w", err)
	}
	return string(b), nil
}

// tplDefault 实现 {{ default v fallback }}：v 为 nil 或空串时返回 fallback。
func tplDefault(v, fallback any) any {
	if v == nil {
		return fallback
	}
	if s, ok := v.(string); ok && s == "" {
		return fallback
	}
	return v
}

// parseTpl 解析模板；missingkey=zero 让缺失的 map 键以 nil 参与渲染，
// 配合 default 函数处理可选字段。
func parseTpl(name, text string) (*template.Template, error) {
	t, err := template.New(name).Funcs(tplFuncs).Option("missingkey=zero").Parse(text)
	if err != nil {
		return nil, fmt.Errorf("解析模板 %s: %w", name, err)
	}
	return t, nil
}

// renderStr 渲染模板为字符串。
func renderStr(t *template.Template, data any) (string, error) {
	var sb strings.Builder
	if err := t.Execute(&sb, data); err != nil {
		return "", err
	}
	return sb.String(), nil
}

// exprEnvShape 是表达式编译期的环境形状（仅用于类型检查），
// 与运行期 env（status/text/json）一一对应。
var exprEnvShape = map[string]any{"status": 0, "text": "", "json": map[string]any{}}

// compileExpr 编译 expr 布尔表达式（response.success_when / retryable_when）。
// 运行期 env：{"status": int, "text": string, "json": any（非 JSON 为 nil）}。
func compileExpr(name, src string) (*vm.Program, error) {
	prog, err := expr.Compile(src, expr.AsBool(), expr.Env(exprEnvShape))
	if err != nil {
		return nil, fmt.Errorf("编译表达式 %s: %w", name, err)
	}
	return prog, nil
}

// evalBool 运行已编译的 expr 表达式并取布尔结果。
func evalBool(prog *vm.Program, env map[string]any) (bool, error) {
	out, err := expr.Run(prog, env)
	if err != nil {
		return false, err
	}
	b, ok := out.(bool)
	if !ok {
		return false, fmt.Errorf("表达式结果不是布尔值: %v", out)
	}
	return b, nil
}

// msgMap 把 core.Message 展开为模板数据 map。
// 键：id、target（首个 target 的 ID，无则 ""）、targets、format、payload、
// variables、metadata、attachments、priority、created_at（RFC3339）。
func msgMap(msg *core.Message) map[string]any {
	m := map[string]any{
		"id":          "",
		"target":      "",
		"targets":     []map[string]any{},
		"format":      "",
		"payload":     map[string]any{},
		"variables":   map[string]string{},
		"metadata":    map[string]string{},
		"attachments": []any{},
		"priority":    "",
	}
	if msg == nil {
		return m
	}
	m["id"] = msg.ID
	m["priority"] = string(msg.Priority)
	m["format"] = msg.Format
	m["created_at"] = msg.CreatedAt.Format(time.RFC3339)
	if msg.Payload != nil {
		m["payload"] = msg.Payload
	}
	if msg.Variables != nil {
		m["variables"] = msg.Variables
	}
	if msg.Metadata != nil {
		m["metadata"] = msg.Metadata
	}
	atts := make([]any, 0, len(msg.Attachments))
	for _, a := range msg.Attachments {
		atts = append(atts, a)
	}
	m["attachments"] = atts
	targets := make([]map[string]any, 0, len(msg.Targets))
	for _, t := range msg.Targets {
		targets = append(targets, map[string]any{"kind": t.Kind, "id": t.ID})
	}
	m["targets"] = targets
	if len(msg.Targets) > 0 {
		m["target"] = msg.Targets[0].ID
	}
	return m
}

// parseConfigMap 把渠道配置解析为模板数据 map（必须是 JSON 对象）。
func parseConfigMap(cfg json.RawMessage) (map[string]any, error) {
	if len(cfg) == 0 {
		return nil, errors.New("渠道配置不能为空")
	}
	var m map[string]any
	if err := json.Unmarshal(cfg, &m); err != nil {
		return nil, fmt.Errorf("解析渠道配置: %w", err)
	}
	if m == nil {
		return nil, errors.New("渠道配置必须是 JSON 对象")
	}
	return m, nil
}

// parseJSONBody 尝试把响应体解析为 JSON；非 JSON 返回 nil。
func parseJSONBody(raw []byte) any {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

// sendTimeout 计算本次请求超时：config.timeout_ms 只能缩短，
// limits.timeout_ms 是插件声明的上限；都没有则交给 ctx。
func sendTimeout(config map[string]any, lim manifestLimits) time.Duration {
	to := lim.TimeoutMs
	if v, ok := config["timeout_ms"]; ok {
		if f, ok := v.(float64); ok && f > 0 {
			ms := int(f)
			if to == 0 || ms < to {
				to = ms
			}
		}
	}
	if to <= 0 {
		return 0
	}
	return time.Duration(to) * time.Millisecond
}

// truncateRunes 按 rune 截断字符串，避免错误信息里出现半截 UTF-8。
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// configSchema 是 config.schema.json 的轻量子集（不引入 JSON Schema 依赖）：
// required + properties 基础类型，供 Validate 做保存前校验。
type configSchema struct {
	Title      string                `json:"title"`
	Required   []string              `json:"required"`
	Properties map[string]schemaProp `json:"properties"`
}

// schemaProp 是单个配置字段的轻量描述（title/description 供表单生成）。
type schemaProp struct {
	Type        string `json:"type"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// loadConfigSchema 读取并解析 config.schema.json。
// 文件缺失时返回空 schema（校验放行）：最小插件包可省略 schema，
// 管理面仍可通过 Info.ConfigSchema 感知"暂无约束"。
func loadConfigSchema(path string) (*configSchema, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &configSchema{Properties: map[string]schemaProp{}}, nil
		}
		return nil, fmt.Errorf("读取 %s: %w", filepath.Base(path), err)
	}
	var s configSchema
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("解析 %s: %w", filepath.Base(path), err)
	}
	if s.Properties == nil {
		s.Properties = map[string]schemaProp{}
	}
	return &s, nil
}

// validate 轻量校验配置对象：required 必填键存在（null 视为缺失），
// 出现的键做基础类型匹配；错误信息列出全部问题字段。
func (s *configSchema) validate(cfg map[string]any) error {
	var problems []string
	for _, name := range s.Required {
		if v, ok := cfg[name]; !ok || v == nil {
			problems = append(problems, fmt.Sprintf("缺少必填字段 %s", name))
		}
	}
	for name, v := range cfg {
		prop, known := s.Properties[name]
		if !known || prop.Type == "" {
			continue // 未声明的键不拦，扩展字段自由
		}
		want := normalizeSchemaType(prop.Type)
		if got := jsonTypeOf(v); got != want {
			problems = append(problems, fmt.Sprintf("字段 %s 类型不符：期望 %s，实际 %s", name, want, got))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("配置校验失败：%s", strings.Join(problems, "；"))
	}
	return nil
}

// jsonTypeOf 把 json.Unmarshal 得到的值映射为基础类型名。
func jsonTypeOf(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case bool:
		return "bool"
	case float64:
		return "number"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case nil:
		return "null"
	default:
		return fmt.Sprintf("%T", v)
	}
}

// normalizeSchemaType 兼容 JSON Schema 的 "boolean" 写法。
func normalizeSchemaType(t string) string {
	if t == "boolean" {
		return "bool"
	}
	return t
}
