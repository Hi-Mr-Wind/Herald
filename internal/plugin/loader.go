// 插件包加载：解析 plugin.yaml 清单，按 runtime 分发到对应实现。
// 当前实现 declarative；script-js 等运行时留待 M2。
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/hi-mr-wind/herald/internal/core"
)

// 插件包内的固定文件名（docs/specs/plugin-spec.md §2）。
const (
	manifestFile     = "plugin.yaml"
	declarativeFile  = "declarative.yaml"
	defaultSchemaKey = "config.schema.json"
)

// manifest 是 plugin.yaml 的解析结构（docs/specs/plugin-spec.md §3）。
type manifest struct {
	ID           string         `yaml:"id"`
	Name         string         `yaml:"name"`
	Version      string         `yaml:"version"`
	Author       string         `yaml:"author"`
	Description  string         `yaml:"description"`
	Runtime      string         `yaml:"runtime"`
	Entry        string         `yaml:"entry"`
	ConfigSchema string         `yaml:"config_schema"`
	Mode         string         `yaml:"mode"`
	Capabilities []string       `yaml:"capabilities"`
	Permissions  permissions    `yaml:"permissions"`
	Limits       manifestLimits `yaml:"limits"`
}

// permissions 是插件权限声明（docs/specs/plugin-spec.md §8）。
// Raw 保留 manifest.permissions 的原样键值，供管理面（Info.Permissions）展示。
type permissions struct {
	HTTP   bool           `yaml:"http"`
	Crypto []string       `yaml:"crypto"`
	Hosts  []string       `yaml:"hosts"`
	Render bool           `yaml:"render"`
	SMTP   bool           `yaml:"smtp"`
	MQTT   bool           `yaml:"mqtt"`
	Raw    map[string]any `yaml:"-"`
}

// UnmarshalYAML 同时解析权限声明的类型化字段与原样键值。
func (p *permissions) UnmarshalYAML(value *yaml.Node) error {
	type plain permissions // 借道新类型避免递归进本方法
	var typed plain
	if err := value.Decode(&typed); err != nil {
		return err
	}
	*p = permissions(typed)
	raw := map[string]any{}
	if err := value.Decode(&raw); err != nil {
		return err
	}
	p.Raw = raw
	return nil
}

// manifestLimits 是插件资源上限（毫秒/执行步数/调用深度/输入字节数）。
type manifestLimits struct {
	TimeoutMs     int `yaml:"timeout_ms"`
	MaxSteps      int `yaml:"max_steps"`
	MaxDepth      int `yaml:"max_depth"`
	MaxInputBytes int `yaml:"max_input_bytes"`
}

// LoadPlugin 加载单个插件目录为 core.Provider。
// 目录内 plugin.yaml 的 runtime 决定具体实现：
//   - declarative：加载同目录 declarative.yaml + config.schema.json；
//   - hosted：加载同目录 hosted.yaml（信封模板）+ config.schema.json；
//   - 其他（script-js 等）：返回"尚未实现"错误，不影响同目录其他插件。
func LoadPlugin(path string) (core.Provider, error) {
	m, err := readManifest(path)
	if err != nil {
		return nil, fmt.Errorf("加载插件 %s: %w", path, err)
	}
	switch m.Runtime {
	case "declarative":
		p, err := loadDeclarative(path, m)
		if err != nil {
			return nil, fmt.Errorf("加载插件 %s: %w", path, err)
		}
		return p, nil
	case "hosted":
		p, err := loadHosted(path, m)
		if err != nil {
			return nil, fmt.Errorf("加载插件 %s: %w", path, err)
		}
		return p, nil
	default:
		return nil, fmt.Errorf("加载插件 %s: runtime %s 尚未实现（M2）", path, m.Runtime)
	}
}

// LoadDir 遍历 dir 下每个一级子目录并逐个加载插件。
// 单个插件失败不阻断其余：能加载的照常返回，失败的错误用 errors.Join 汇总。
func LoadDir(dir string) ([]core.Provider, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("读取插件目录 %s: %w", dir, err)
	}
	var providers []core.Provider
	var errs []error
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue // 只认一级子目录，跳过隐藏目录与散落文件
		}
		p, err := LoadPlugin(filepath.Join(dir, e.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		providers = append(providers, p)
	}
	return providers, errors.Join(errs...)
}

// LoadPluginWith 与 LoadPlugin 同构，但按 manifest.runtime 分发到外部注入的运行时：
//   - declarative：走现有逻辑（declarative.yaml + config.schema.json）；
//   - hosted：走 hosted 插件逻辑（hosted.yaml 信封模板 + config.schema.json）；
//   - 其他（script-js 等）：从 runtimes 取对应实现，按 manifest 的 entry/limits/permissions
//     构造 Caps/Limits 并编译入口脚本，包装成 core.Provider。
//
// runtimes 里没有对应实现（含未知 runtime）时明确报错，错误信息含 runtime 名。
func LoadPluginWith(path string, runtimes map[string]Runtime) (core.Provider, error) {
	m, err := readManifest(path)
	if err != nil {
		return nil, fmt.Errorf("加载插件 %s: %w", path, err)
	}
	if m.Runtime == "declarative" {
		p, err := loadDeclarative(path, m)
		if err != nil {
			return nil, fmt.Errorf("加载插件 %s: %w", path, err)
		}
		return p, nil
	}
	if m.Runtime == "hosted" {
		p, err := loadHosted(path, m)
		if err != nil {
			return nil, fmt.Errorf("加载插件 %s: %w", path, err)
		}
		return p, nil
	}
	rt := runtimes[m.Runtime]
	if rt == nil {
		return nil, fmt.Errorf("加载插件 %s: 未知 runtime %q（既不是 declarative，runtimes 表也没有对应实现）", path, m.Runtime)
	}
	if strings.TrimSpace(m.Entry) == "" {
		return nil, fmt.Errorf("加载插件 %s: runtime %s 必须用 entry 指定入口脚本", path, m.Runtime)
	}
	src, err := os.ReadFile(filepath.Join(path, m.Entry))
	if err != nil {
		return nil, fmt.Errorf("加载插件 %s: 读取入口脚本 %s: %w", path, m.Entry, err)
	}
	prog, err := rt.Compile(m.Entry, src, capsOf(m.Permissions), limitsOf(m.Limits))
	if err != nil {
		return nil, fmt.Errorf("加载插件 %s: 编译入口脚本 %s: %w", path, m.Entry, err)
	}
	schema, err := loadConfigSchema(filepath.Join(path, m.ConfigSchema))
	if err != nil {
		return nil, fmt.Errorf("加载插件 %s: %w", path, err)
	}
	return &scriptProvider{m: m, prog: prog, schema: schema}, nil
}

// LoadDirWith 与 LoadDir 同构：遍历 dir 下每个一级子目录并逐个 LoadPluginWith。
// 单个插件失败不阻断其余：能加载的照常返回，失败的错误用 errors.Join 汇总。
func LoadDirWith(dir string, runtimes map[string]Runtime) ([]core.Provider, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("读取插件目录 %s: %w", dir, err)
	}
	var providers []core.Provider
	var errs []error
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue // 只认一级子目录，跳过隐藏目录与散落文件
		}
		p, err := LoadPluginWith(filepath.Join(dir, e.Name()), runtimes)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		providers = append(providers, p)
	}
	return providers, errors.Join(errs...)
}

// capsOf 把 manifest.permissions 映射为脚本运行时的宿主能力白名单：
// permissions.http→Caps.HTTP、permissions.crypto 非空→Caps.Crypto、
// permissions.render→Caps.Render、permissions.smtp→Caps.SMTP、
// permissions.mqtt→Caps.MQTT、permissions.hosts→Caps.AllowedHosts（空 = 不限域名）。
func capsOf(p permissions) Caps {
	return Caps{
		HTTP:         p.HTTP,
		Crypto:       len(p.Crypto) > 0,
		Render:       p.Render,
		SMTP:         p.SMTP,
		MQTT:         p.MQTT,
		AllowedHosts: p.Hosts,
	}
}

// limitsOf 把 manifest.limits 映射为脚本执行的资源上限：
// limits.timeout_ms→Limits.Timeout，max_steps/max_depth/max_input_bytes 同理。
func limitsOf(l manifestLimits) Limits {
	return Limits{
		Timeout:       time.Duration(l.TimeoutMs) * time.Millisecond,
		MaxSteps:      l.MaxSteps,
		MaxDepth:      l.MaxDepth,
		MaxInputBytes: l.MaxInputBytes,
	}
}

// scriptMessageOf 把 core.Message 展开为脚本边界的数据形状
// （target 取首个；targets 保留全量，供多收件人插件使用）。
func scriptMessageOf(msg *core.Message) ScriptMessage {
	sm := ScriptMessage{}
	if msg == nil {
		return sm
	}
	sm.Targets = msg.Targets
	if len(msg.Targets) > 0 {
		sm.Target = msg.Targets[0].ID
	}
	sm.Format = msg.Format
	sm.Payload = msg.Payload
	sm.Variables = msg.Variables
	sm.Metadata = msg.Metadata
	sm.Attachments = msg.Attachments
	sm.Priority = string(msg.Priority)
	sm.CreatedAt = msg.CreatedAt
	return sm
}

// scriptProvider 把 Runtime 编译出的 ScriptProgram 包装成 core.Provider
// （script-js 等脚本插件，plugin-spec §5）。ID/Version/Mode/Capabilities 来自 manifest。
type scriptProvider struct {
	m      *manifest
	prog   ScriptProgram
	schema *configSchema
}

// ID 返回插件 ID（来自 plugin.yaml）。
func (p *scriptProvider) ID() string { return p.m.ID }

// Version 返回插件版本（来自 plugin.yaml）。
func (p *scriptProvider) Version() string { return p.m.Version }

// Mode 返回 outbound 或 hosted。
func (p *scriptProvider) Mode() core.Mode { return core.Mode(p.m.Mode) }

// Capabilities 返回 plugin.yaml 声明的能力与模式。
func (p *scriptProvider) Capabilities() core.Caps {
	caps := core.Caps{Modes: []core.Mode{core.Mode(p.m.Mode)}}
	for _, c := range p.m.Capabilities {
		caps.Capabilities = append(caps.Capabilities, capabilityOf(c))
	}
	return caps
}

// Validate 用插件目录的 config.schema.json 做轻量校验（与声明式执行器同源）。
func (p *scriptProvider) Validate(cfg json.RawMessage) error {
	return validateConfig(p.schema, cfg)
}

// Send 把消息转调 ScriptProgram 并映射结果。
func (p *scriptProvider) Send(ctx context.Context, msg *core.Message, cfg json.RawMessage) (*core.SendResult, error) {
	res, err := p.prog.Send(ctx, scriptMessageOf(msg), cfg)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, errors.New("脚本返回空结果")
	}
	return &core.SendResult{OK: res.OK, ExternalID: res.ExternalID, Retryable: res.Retryable, Error: res.Error}, nil
}

// TestSend 实现 Tester：ScriptProgram 若也实现 Tester 则转调之，
// 否则退回 TestProvider 的通用分支（不能直接调 TestProvider(p)：
// 本类型实现了 Tester，会递归回这里）。
func (p *scriptProvider) TestSend(ctx context.Context, msg *core.Message, cfg json.RawMessage) (TestReport, error) {
	if t, ok := p.prog.(Tester); ok {
		return t.TestSend(ctx, msg, cfg)
	}
	res, err := p.Send(ctx, msg, cfg)
	if err != nil {
		return TestReport{Error: err.Error()}, nil
	}
	return TestReport{OK: res.OK, ExternalID: res.ExternalID, Error: res.Error}, nil
}

// readManifest 读取并校验插件目录下的 plugin.yaml。
func readManifest(dir string) (*manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, manifestFile))
	if err != nil {
		return nil, fmt.Errorf("读取 %s: %w", manifestFile, err)
	}
	var m manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("解析 %s: %w", manifestFile, err)
	}
	if err := m.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", manifestFile, err)
	}
	return &m, nil
}

// validate 做清单级校验：必填字段 + mode 取值；mode 缺省为 outbound。
func (m *manifest) validate() error {
	var errs []error
	if m.ID == "" {
		errs = append(errs, errors.New("id 不能为空"))
	}
	if m.Version == "" {
		errs = append(errs, errors.New("version 不能为空"))
	}
	if m.Runtime == "" {
		errs = append(errs, errors.New("runtime 不能为空"))
	}
	switch m.Mode {
	case "":
		m.Mode = string(core.ModeOutbound) // 缺省 outbound
	case string(core.ModeOutbound), string(core.ModeHosted):
	default:
		errs = append(errs, fmt.Errorf("mode %q 非法（应为 outbound 或 hosted）", m.Mode))
	}
	if m.ConfigSchema == "" {
		m.ConfigSchema = defaultSchemaKey
	}
	return errors.Join(errs...)
}

// capabilityOf 把 plugin.yaml 的能力字符串映射为 core.Capability；
// 未映射的原样透传，为后续能力清单扩展留口。
func capabilityOf(s string) core.Capability {
	switch s {
	case "text":
		return core.CapText
	case "markdown":
		return core.CapMarkdown
	case "card":
		return core.CapCard
	case "attachment":
		return core.CapAttachment
	case "scheduled":
		return core.CapScheduled
	case "read-receipt":
		return core.CapReadReceipt
	default:
		return core.Capability(s)
	}
}

// InjectChannelID 把渠道记录 ID 注入渠道配置（键 channel），hosted 插件 Send
// 据此把信封广播到 /sse、/ws 的对应渠道（hosted-and-mqtt.md §2.2）。
// 渠道创建/更新写入配置时调用（缺省值 = 渠道记录 id）；用户显式配置的
// channel/channel_id 不覆盖。cfg 为空或非合法 JSON 时原样返回。
func InjectChannelID(cfg json.RawMessage, channelID string) json.RawMessage {
	if len(cfg) == 0 {
		out, _ := json.Marshal(map[string]any{"channel": channelID})
		return out
	}
	var m map[string]any
	if err := json.Unmarshal(cfg, &m); err != nil || m == nil {
		return cfg
	}
	if v, ok := m["channel"].(string); ok && v != "" {
		return cfg
	}
	if v, ok := m["channel_id"].(string); ok && v != "" {
		return cfg
	}
	m["channel"] = channelID
	out, err := json.Marshal(m)
	if err != nil {
		return cfg
	}
	return out
}
