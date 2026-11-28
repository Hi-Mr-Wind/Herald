package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hi-mr-wind/herald/internal/core"
)

// webhookDir 是官方 webhook 插件目录（相对测试包目录）。
const webhookDir = "../../plugins/webhook"

// fakeProvider 用于 Registry 单元测试的最小 Provider。
type fakeProvider struct {
	id      string
	version string
}

func (f *fakeProvider) ID() string      { return f.id }
func (f *fakeProvider) Version() string { return f.version }
func (f *fakeProvider) Mode() core.Mode { return core.ModeOutbound }
func (f *fakeProvider) Capabilities() core.Caps {
	return core.Caps{Modes: []core.Mode{core.ModeOutbound}, Capabilities: []core.Capability{core.CapText}}
}
func (f *fakeProvider) Validate(json.RawMessage) error { return nil }
func (f *fakeProvider) Send(context.Context, *core.Message, json.RawMessage) (*core.SendResult, error) {
	return &core.SendResult{OK: true}, nil
}

// TestRegistry 覆盖 Registry：注册/查找/列表/空 ID/重复注册。
func TestRegistry(t *testing.T) {
	r := NewRegistry()
	a := &fakeProvider{id: "a", version: "1.0.0"}
	if err := r.Register(a); err != nil {
		t.Fatalf("注册 a: %v", err)
	}
	if err := r.Register(&fakeProvider{id: "b", version: "1.0.0"}); err != nil {
		t.Fatalf("注册 b: %v", err)
	}
	// 重复 ID
	if err := r.Register(&fakeProvider{id: "a", version: "2.0.0"}); err == nil {
		t.Error("重复 ID 应报错")
	}
	// 空 ID
	if err := r.Register(&fakeProvider{id: ""}); err == nil {
		t.Error("空 ID 应报错")
	}
	// 查找
	if got, ok := r.Get("a"); !ok || got.Version() != "1.0.0" {
		t.Errorf("Get(a) = %v, %v", got, ok)
	}
	if _, ok := r.Get("missing"); ok {
		t.Error("Get(missing) 不应命中")
	}
	// 列表保持注册顺序
	list := r.List()
	if len(list) != 2 || list[0].ID() != "a" || list[1].ID() != "b" {
		t.Errorf("List 顺序错误: %+v", list)
	}
}

// TestLoadPluginWebhook 加载官方 webhook 插件并注册为 core.Provider。
func TestLoadPluginWebhook(t *testing.T) {
	p, err := LoadPlugin(webhookDir)
	if err != nil {
		t.Fatalf("LoadPlugin(webhook) 报错: %v", err)
	}
	if p.ID() != "webhook" {
		t.Errorf("ID 期望 webhook，实际 %q", p.ID())
	}
	if p.Version() == "" {
		t.Error("Version 不应为空")
	}
	if p.Mode() != core.ModeOutbound {
		t.Errorf("Mode 期望 outbound，实际 %q", p.Mode())
	}
	caps := p.Capabilities()
	if len(caps.Capabilities) != 1 || caps.Capabilities[0] != core.CapText {
		t.Errorf("Capabilities 期望 [text]，实际 %v", caps.Capabilities)
	}

	// 可注册进 Registry
	r := NewRegistry()
	if err := r.Register(p); err != nil {
		t.Fatalf("注册 webhook 失败: %v", err)
	}
	if got, ok := r.Get("webhook"); !ok || got.ID() != "webhook" {
		t.Errorf("Get(webhook) = %v, %v", got, ok)
	}

	// Validate：缺必填 endpoint 报错，完整配置通过
	if err := p.Validate(json.RawMessage(`{"method":"POST"}`)); err == nil || !strings.Contains(err.Error(), "endpoint") {
		t.Errorf("缺 endpoint 应报错，实际 %v", err)
	}
	if err := p.Validate(json.RawMessage(`{"endpoint":"https://example.com/hook","auth":"Bearer t"}`)); err != nil {
		t.Errorf("合法配置不应报错: %v", err)
	}
}

// TestLoadPluginScriptJSUnimplemented script-js 运行时应返回"尚未实现"错误。
func TestLoadPluginScriptJSUnimplemented(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "plugin.yaml"), `
id: s1
name: 脚本插件
version: 1.0.0
runtime: script-js
entry: send.js
config_schema: config.schema.json
mode: outbound
`)
	_, err := LoadPlugin(dir)
	if err == nil || !strings.Contains(err.Error(), "尚未实现") {
		t.Fatalf("期望 runtime 尚未实现 错误，实际 %v", err)
	}
	if !strings.Contains(err.Error(), "script-js") {
		t.Errorf("错误信息应含 runtime 名: %v", err)
	}
}

// TestLoadDirMixed LoadDir 混合好坏插件：好插件照常返回，坏插件错误汇总。
func TestLoadDirMixed(t *testing.T) {
	root := t.TempDir()

	// 好插件：完整 declarative
	good := filepath.Join(root, "good")
	writeDeclarativePlugin(t, good, "good")

	// 坏插件：script-js 尚未实现
	bad := filepath.Join(root, "bad")
	writeFile(t, filepath.Join(bad, "plugin.yaml"), `
id: bad
version: 1.0.0
runtime: script-js
entry: send.js
`)

	// 坏插件：清单缺 id
	ugly := filepath.Join(root, "ugly")
	writeFile(t, filepath.Join(ugly, "plugin.yaml"), "version: 1.0.0\nruntime: declarative\n")

	providers, err := LoadDir(root)
	if err == nil {
		t.Fatal("期望 errors.Join 汇总错误")
	}
	if !strings.Contains(err.Error(), "尚未实现") || !strings.Contains(err.Error(), "id 不能为空") {
		t.Errorf("汇总错误应覆盖两个坏插件: %v", err)
	}
	if len(providers) != 1 {
		t.Fatalf("期望加载 1 个插件，实际 %d", len(providers))
	}
	if providers[0].ID() != "good" {
		t.Errorf("期望 good，实际 %q", providers[0].ID())
	}
}

// TestLoadPluginBadManifest 清单缺失/解析失败的报错。
func TestLoadPluginBadManifest(t *testing.T) {
	// 目录不存在
	if _, err := LoadPlugin(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("目录不存在应报错")
	}
	// 非法 YAML
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "plugin.yaml"), "id: [x")
	if _, err := LoadPlugin(dir); err == nil {
		t.Error("非法 YAML 应报错")
	}
	// 缺 id
	dir2 := t.TempDir()
	writeFile(t, filepath.Join(dir2, "plugin.yaml"), "version: 1.0.0\nruntime: declarative\n")
	if _, err := LoadPlugin(dir2); err == nil {
		t.Error("缺 id 应报错")
	}
}

// writeFile 写出一个测试用文件。
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("建目录: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写文件 %s: %v", path, err)
	}
}

// writeDeclarativePlugin 在 dir 下构造一个最小可用的 declarative 插件。
func writeDeclarativePlugin(t *testing.T, dir, id string) {
	t.Helper()
	writeFile(t, filepath.Join(dir, "plugin.yaml"), "id: "+id+"\nversion: 1.0.0\nruntime: declarative\nentry: declarative.yaml\nconfig_schema: config.schema.json\nmode: outbound\ncapabilities: [text]\n")
	writeFile(t, filepath.Join(dir, "declarative.yaml"), `request:
  method: POST
  url: "{{ .config.endpoint }}"
response:
  success_when: "status >= 200 && status < 300"
`)
	writeFile(t, filepath.Join(dir, "config.schema.json"), `{"type":"object","required":["endpoint"],"properties":{"endpoint":{"type":"string"}}}`)
}
