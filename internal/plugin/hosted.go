// hosted 插件执行器：mode:hosted 的 Provider（docs/specs/plugin-spec.md §9、
// docs/specs/hosted-and-mqtt.md §2.2「内核管传输，插件管内容」）。
//
// 插件目录声明 hosted.yaml（transport + 信封模板，仅取 declarative 的信封模板
// 部分）；Send = 渲染信封 → hosted.Server.Broadcast(channelID)。
// 渠道 ID 从渠道配置的 channel 键取（写入渠道时由 InjectChannelID 注入渠道记录 id）。
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"text/template"

	"gopkg.in/yaml.v3"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/hosted"
)

// hostedSpecFile 是 hosted 插件的描述文件（对应 manifest.entry）。
const hostedSpecFile = "hosted.yaml"

// HostedSpec 是 hosted.yaml 的解析结构（hosted-and-mqtt.md §2.2）。
type HostedSpec struct {
	Hosted struct {
		// Transport: sse | ws（客户端订阅端点；内核两个端点都开放）。
		Transport string `yaml:"transport"`
	} `yaml:"hosted"`
	Envelope struct {
		// Template 是信封模板（Go template，上下文 .msg/.config，函数集同 declarative）。
		Template string `yaml:"template"`
	} `yaml:"envelope"`
}

// defaultEnvelopeTemplate 是信封缺省模板 = 消息 JSON
// （id/format/payload/attachments/metadata，hosted-and-mqtt.md §2.4）。
const defaultEnvelopeTemplate = `{"id":{{ json .msg.id }},"format":{{ json .msg.format }},"payload":{{ json .msg.payload }},"attachments":{{ json .msg.attachments }},"metadata":{{ json .msg.metadata }},"priority":{{ json .msg.priority }}}`

// hostedServer 是 hosted 运行时的全局注入点（main 启动时调用 SetHostedServer，
// 构造 hosted 插件时 loader 尚无渠道/服务器实例可绑定，故按进程级注入）。
var hostedServer atomic.Pointer[hosted.Server]

// SetHostedServer 注入 hosted 运行时（构造/关闭生命周期在 cmd/herald）。
// 传 nil 清除（测试用）。
func SetHostedServer(s *hosted.Server) {
	hostedServer.Store(s)
}

// HostedProvider 是 hosted.yaml 驱动的 Provider：渲染信封并写给在线会话。
// 模板在加载期编译；Send 只做渲染与广播（无网络 I/O，投递语义为仅在线）。
type HostedProvider struct {
	m      *manifest
	spec   *HostedSpec
	schema *configSchema

	envTpl *template.Template // spec 信封模板；nil 用 defaultEnvelopeTemplate
	server *hosted.Server     // 显式指定（测试）；nil 取 SetHostedServer 注入的实例
}

// loadHosted 从插件目录加载 hosted.yaml + config.schema.json 并构建执行器。
func loadHosted(dir string, m *manifest) (*HostedProvider, error) {
	if m.Mode != string(core.ModeHosted) {
		return nil, fmt.Errorf("加载插件 %s: runtime hosted 要求 mode: hosted（实际 %q）", dir, m.Mode)
	}
	data, err := os.ReadFile(filepath.Join(dir, hostedSpecFile))
	if err != nil {
		return nil, fmt.Errorf("读取 %s: %w", hostedSpecFile, err)
	}
	var spec HostedSpec
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return nil, fmt.Errorf("解析 %s: %w", hostedSpecFile, err)
	}
	schema, err := loadConfigSchema(filepath.Join(dir, m.ConfigSchema))
	if err != nil {
		return nil, err
	}
	return newHostedProvider(m, &spec, schema, hostedServer.Load())
}

// newHostedProvider 校验描述并编译信封模板（供加载器与测试使用）。
func newHostedProvider(m *manifest, spec *HostedSpec, schema *configSchema, srv *hosted.Server) (*HostedProvider, error) {
	switch spec.Hosted.Transport {
	case "sse", "ws":
	case "":
		return nil, fmt.Errorf("%s: hosted.transport 不能为空（sse 或 ws）", hostedSpecFile)
	default:
		return nil, fmt.Errorf("%s: hosted.transport %q 非法（应为 sse 或 ws）", hostedSpecFile, spec.Hosted.Transport)
	}
	p := &HostedProvider{m: m, spec: spec, schema: schema, server: srv}
	if tpl := spec.Envelope.Template; tpl != "" {
		t, err := parseTpl("envelope", tpl)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", hostedSpecFile, err)
		}
		p.envTpl = t
	}
	return p, nil
}

// ID 返回插件 ID（来自 plugin.yaml）。
func (p *HostedProvider) ID() string { return p.m.ID }

// Version 返回插件版本（来自 plugin.yaml）。
func (p *HostedProvider) Version() string { return p.m.Version }

// Mode 恒为 hosted。
func (p *HostedProvider) Mode() core.Mode { return core.Mode(p.m.Mode) }

// Capabilities 返回 plugin.yaml 声明的能力与模式。
func (p *HostedProvider) Capabilities() core.Caps {
	caps := core.Caps{Modes: []core.Mode{core.Mode(p.m.Mode)}}
	for _, c := range p.m.Capabilities {
		caps.Capabilities = append(caps.Capabilities, capabilityOf(c))
	}
	return caps
}

// Validate 用 config.schema.json 轻量校验（与声明式执行器同源）。
func (p *HostedProvider) Validate(cfg json.RawMessage) error {
	return validateConfig(p.schema, cfg)
}

// broadcaster 取 hosted 运行时：显式注入优先，其次全局实例。
func (p *HostedProvider) broadcaster() (*hosted.Server, error) {
	if p.server != nil {
		return p.server, nil
	}
	if s := hostedServer.Load(); s != nil {
		return s, nil
	}
	return nil, errors.New("hosted 运行时未初始化（SetHostedServer 未注入）")
}

// renderEnvelope 渲染信封：config.envelope_template > hosted.yaml 模板 > 内置消息 JSON。
func (p *HostedProvider) renderEnvelope(msg *core.Message, config map[string]any) (string, error) {
	tpl := p.envTpl
	if s, ok := config["envelope_template"].(string); ok && s != "" {
		t, err := parseTpl("envelope_template", s)
		if err != nil {
			return "", fmt.Errorf("解析 config.envelope_template: %w", err)
		}
		tpl = t
	}
	if tpl == nil {
		t, err := parseTpl("default_envelope", defaultEnvelopeTemplate)
		if err != nil {
			return "", err
		}
		tpl = t
	}
	data := map[string]any{"msg": msgMap(msg), "config": config}
	env, err := renderStr(tpl, data)
	if err != nil {
		return "", fmt.Errorf("渲染信封模板: %w", err)
	}
	return env, nil
}

// hostedSendPlan 是 Send/TestSend 共享的广播产物。
type hostedSendPlan struct {
	config        map[string]any
	channelID     string
	envelope      string
	requireOnline bool
}

// plan 执行共享阶段：解析配置、取渠道 ID、渲染信封。
// 渠道 ID 取 config.channel（缺省由 InjectChannelID 在渠道写入时注入渠道记录 id）。
func (p *HostedProvider) plan(msg *core.Message, cfg json.RawMessage) (*hostedSendPlan, error) {
	config, err := parseConfigMap(cfg)
	if err != nil {
		return nil, err
	}
	channelID, _ := config["channel"].(string)
	if channelID == "" {
		channelID, _ = config["channel_id"].(string)
	}
	if channelID == "" {
		return nil, errors.New("渠道配置缺少 channel（渠道 ID：渠道创建/更新时由平台注入）")
	}
	env, err := p.renderEnvelope(msg, config)
	if err != nil {
		return nil, err
	}
	reqOnline, _ := config["require_online"].(bool)
	return &hostedSendPlan{
		config:        config,
		channelID:     channelID,
		envelope:      env,
		requireOnline: reqOnline,
	}, nil
}

// Send 渲染信封并广播给该渠道全部在线会话（hosted-and-mqtt.md §2.3）：
//   - online≥1 或（online=0 且 require_online=false）→ ok:true，external_id="online=N"；
//   - online=0 且 require_online=true → ok:false 且不可重试（进死信可见）；
//   - failed>0 但 online≥1 → ok:true（部分会话失败由内核记日志）。
//
// 逐会话明细写进 SendResult.Log（摘要文本，引擎拼进投递尝试日志），
// external_id 保持 "online=N" 兼容。
func (p *HostedProvider) Send(ctx context.Context, msg *core.Message, cfg json.RawMessage) (*core.SendResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	plan, err := p.plan(msg, cfg)
	if err != nil {
		return nil, err
	}
	srv, err := p.broadcaster()
	if err != nil {
		return nil, err
	}
	// 部分会话失败（failed>0）不影响整体结果：内核已逐会话记日志并断开（§2.3）。
	results, online, _ := srv.Broadcast(plan.channelID, []byte(plan.envelope))
	logSummary := sessionSummary(results)
	if online == 0 && plan.requireOnline {
		return &core.SendResult{OK: false, Retryable: false, Error: "无在线会话", Log: logSummary}, nil
	}
	return &core.SendResult{OK: true, ExternalID: fmt.Sprintf("online=%d", online), Log: logSummary}, nil
}

// TestSend 试发一次真实广播并返回报告（plugin-spec §10）：
// Request 记录渠道与渲染后的信封（≤2KB），Response 记录在线/失败会话数、
// 逐会话摘要（同 SendResult.Log）与逐会话表（截断 20 条）。
func (p *HostedProvider) TestSend(ctx context.Context, msg *core.Message, cfg json.RawMessage) (TestReport, error) {
	plan, err := p.plan(msg, cfg)
	if err != nil {
		return TestReport{Error: err.Error()}, nil
	}
	srv, err := p.broadcaster()
	if err != nil {
		return TestReport{Error: err.Error()}, nil
	}
	results, online, failed := srv.Broadcast(plan.channelID, []byte(plan.envelope))
	report := TestReport{
		Request: fmt.Sprintf("hosted broadcast channel=%s transport=%s\n%s", plan.channelID, p.spec.Hosted.Transport, truncateBytes(plan.envelope, testBodyBytes)),
		Response: fmt.Sprintf("online=%d failed=%d\n%s\n%s", online, failed,
			sessionSummary(results), sessionTable(results)),
	}
	if online == 0 && plan.requireOnline {
		report.Error = "无在线会话"
		return report, nil
	}
	report.OK = true
	report.ExternalID = fmt.Sprintf("online=%d", online)
	return report, nil
}

const (
	// sessionLogFailMax 是摘要里失败明细的最大条数。
	sessionLogFailMax = 10
	// sessionLogMaxBytes 是会话摘要文本的截断上限（字符/字节，UTF-8 安全）。
	sessionLogMaxBytes = 512
	// sessionTableMax 是 TestSend 报告逐会话表的最大行数。
	sessionTableMax = 20
)

// sessionSummary 把逐会话结果汇总成一行摘要（进 SendResult.Log / 投递尝试日志）：
// "sessions: ok=3 failed=1; failed: [s2: write timeout, s5: ...]"。
// 失败明细最多列 sessionLogFailMax 条（超出折叠为计数），
// 整段截断 sessionLogMaxBytes 字符。
func sessionSummary(results []hosted.SessionResult) string {
	okN, failN := 0, 0
	fails := make([]string, 0, sessionLogFailMax)
	for _, r := range results {
		if r.OK {
			okN++
			continue
		}
		failN++
		if len(fails) < sessionLogFailMax {
			fails = append(fails, r.SessionID+": "+r.Err)
		}
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "sessions: ok=%d failed=%d", okN, failN)
	if failN > 0 {
		sb.WriteString("; failed: [")
		sb.WriteString(strings.Join(fails, ", "))
		if failN > len(fails) {
			fmt.Fprintf(&sb, ", …(+%d)", failN-len(fails))
		}
		sb.WriteString("]")
	}
	return truncateBytes(sb.String(), sessionLogMaxBytes)
}

// sessionTable 逐会话明细表（TestSend 报告用）：每行 "s1 ok" / "s2 fail: 原因"，
// 按会话 ID 排序（results 已排序），最多 sessionTableMax 行，超出折叠为计数行。
func sessionTable(results []hosted.SessionResult) string {
	var sb strings.Builder
	sb.WriteString("sessions:\n")
	shown := results
	if len(shown) > sessionTableMax {
		shown = shown[:sessionTableMax]
	}
	for _, r := range shown {
		if r.OK {
			fmt.Fprintf(&sb, "  %s ok\n", r.SessionID)
			continue
		}
		fmt.Fprintf(&sb, "  %s fail: %s\n", r.SessionID, r.Err)
	}
	if len(results) > sessionTableMax {
		fmt.Fprintf(&sb, "  …(+%d more)\n", len(results)-sessionTableMax)
	}
	return sb.String()
}
