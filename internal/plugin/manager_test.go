package plugin

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

// —— 测试基建 ——

// mkZip 用 archive/zip 构造一个 .heraldplugin（zip 字节），files 的键为包内路径。
func mkZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	buf := new(bytes.Buffer)
	zw := zip.NewWriter(buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("创建 zip 条目 %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("写 zip 条目 %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("关闭 zip: %v", err)
	}
	return buf.Bytes()
}

// declarativeFiles 返回一个最小 declarative 插件的文件集合（可整体放进 zip）。
func declarativeFiles(id, version string) map[string]string {
	return map[string]string{
		"plugin.yaml": "id: " + id + "\nname: 演示插件\nversion: " + version + "\n" +
			"runtime: declarative\nentry: declarative.yaml\nconfig_schema: config.schema.json\n" +
			"mode: outbound\ncapabilities: [text]\n" +
			"permissions:\n  http: true\n  crypto: [hmac-sha256]\n  hosts: [\"api.example.com\"]\n",
		"declarative.yaml": `request:
  method: POST
  url: "{{ .config.endpoint }}"
  headers:
    Authorization: "key={{ .config.api_key }}"
  body_template: '{"title": {{ json .msg.payload.title }}}'
response:
  success_when: "status >= 200 && status < 300"
  external_id: "{{ .response.json.id }}"
`,
		"config.schema.json": `{"type":"object","required":["endpoint"],"properties":{"endpoint":{"type":"string"}}}`,
	}
}

// newTestManager 建一个空插件根的 Manager。
func newTestManager(t *testing.T) (*Manager, *Registry, string) {
	t.Helper()
	root := t.TempDir()
	reg := NewRegistry()
	mgr, err := NewManager(root, reg, map[string]Runtime{})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return mgr, reg, root
}

// —— ① 安装：Registry.Get 命中 + List 报 Enabled ——

func TestManagerInstallRegisterAndList(t *testing.T) {
	mgr, reg, root := newTestManager(t)

	p, err := mgr.Install(bytes.NewReader(mkZip(t, declarativeFiles("demo", "1.0.0"))))
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if p.ID() != "demo" || p.Version() != "1.0.0" {
		t.Fatalf("返回的 Provider = %s@%s", p.ID(), p.Version())
	}

	// Registry.Get 命中
	got, ok := reg.Get("demo")
	if !ok || got.Version() != "1.0.0" {
		t.Fatalf("Registry.Get(demo) = %v, %v", got, ok)
	}

	// List 报 Enabled，元信息完整
	infos := mgr.List()
	if len(infos) != 1 {
		t.Fatalf("List 应有 1 项，实际 %d", len(infos))
	}
	info := infos[0]
	if !info.Enabled {
		t.Error("安装后 Enabled 应为 true")
	}
	if info.ID != "demo" || info.Name != "演示插件" || info.Version != "1.0.0" ||
		info.Runtime != "declarative" || info.Mode != "outbound" {
		t.Errorf("元信息错误: %+v", info)
	}
	if len(info.Capabilities) != 1 || info.Capabilities[0] != "text" {
		t.Errorf("Capabilities 期望 [text]，实际 %v", info.Capabilities)
	}
	if info.Permissions["http"] != true {
		t.Errorf("Permissions 应原样保留 http:true，实际 %v", info.Permissions)
	}
	if !strings.Contains(string(info.ConfigSchema), "endpoint") {
		t.Errorf("ConfigSchema 应为 config.schema.json 原文，实际 %s", info.ConfigSchema)
	}
	if gi, ok := mgr.Get("demo"); !ok || !gi.Enabled {
		t.Errorf("Get(demo) = %+v, %v", gi, ok)
	}

	// 原子落盘到 rootDir/<id>/
	if _, err := os.Stat(filepath.Join(root, "demo", "plugin.yaml")); err != nil {
		t.Errorf("插件应落盘到 rootDir/demo/: %v", err)
	}
}

// —— ② 升级：更高版本成功且 Replace 生效 ——

func TestManagerUpgradeReplacesRegistry(t *testing.T) {
	mgr, reg, _ := newTestManager(t)
	if _, err := mgr.Install(bytes.NewReader(mkZip(t, declarativeFiles("demo", "1.0.0")))); err != nil {
		t.Fatalf("首次安装: %v", err)
	}

	p, err := mgr.Install(bytes.NewReader(mkZip(t, declarativeFiles("demo", "1.1.0"))))
	if err != nil {
		t.Fatalf("升级: %v", err)
	}
	if p.Version() != "1.1.0" {
		t.Fatalf("升级返回的版本 = %s", p.Version())
	}
	// Replace 生效：注册表原位覆盖为新版本
	got, ok := reg.Get("demo")
	if !ok || got.Version() != "1.1.0" {
		t.Errorf("升级后 Registry.Get(demo) 版本应为 1.1.0，实际 %v, %v", got, ok)
	}
	if infos := mgr.List(); len(infos) != 1 || infos[0].Version != "1.1.0" {
		t.Errorf("升级后 List 应只有 1 项 1.1.0，实际 %+v", infos)
	}
}

// —— ③ 版本规则：同版本/低版本拒绝 ——

func TestManagerVersionRules(t *testing.T) {
	mgr, reg, _ := newTestManager(t)
	if _, err := mgr.Install(bytes.NewReader(mkZip(t, declarativeFiles("demo", "1.0.0")))); err != nil {
		t.Fatalf("首次安装: %v", err)
	}

	// 同版本 = 重复安装
	_, err := mgr.Install(bytes.NewReader(mkZip(t, declarativeFiles("demo", "1.0.0"))))
	if err == nil {
		t.Fatal("同版本应拒绝")
	}
	if !strings.Contains(err.Error(), "版本") && !strings.Contains(err.Error(), "已安装") {
		t.Errorf("同版本错误应含 版本/已安装（api 据此归 409）: %v", err)
	}

	// 低版本 = 降级
	_, err = mgr.Install(bytes.NewReader(mkZip(t, declarativeFiles("demo", "0.9.0"))))
	if err == nil {
		t.Fatal("低版本应拒绝")
	}
	if !strings.Contains(err.Error(), "版本") {
		t.Errorf("降级错误应含 版本: %v", err)
	}

	// 注册表与登记仍是 1.0.0
	if got, _ := reg.Get("demo"); got.Version() != "1.0.0" {
		t.Errorf("被拒安装不应改变注册表，实际 %s", got.Version())
	}
	if infos := mgr.List(); len(infos) != 1 || infos[0].Version != "1.0.0" {
		t.Errorf("被拒安装不应改变登记，实际 %+v", infos)
	}
}

// —— ④ 禁用：Get 不到、List 仍有（Enabled=false）、重启后仍禁用 ——

func TestManagerDisablePersistsAcrossRestart(t *testing.T) {
	mgr, reg, root := newTestManager(t)
	if _, err := mgr.Install(bytes.NewReader(mkZip(t, declarativeFiles("demo", "1.0.0")))); err != nil {
		t.Fatalf("安装: %v", err)
	}
	if err := mgr.Disable("demo"); err != nil {
		t.Fatalf("Disable: %v", err)
	}

	// 注册表移除 + Get 不到
	if _, ok := reg.Get("demo"); ok {
		t.Error("禁用后 Registry.Get 不应命中")
	}
	if _, ok := mgr.Get("demo"); ok {
		t.Error("禁用后 Get 不应命中")
	}
	// List 仍有（Enabled=false）
	infos := mgr.List()
	if len(infos) != 1 || infos[0].Enabled {
		t.Errorf("禁用后 List 应保留 1 项且 Enabled=false，实际 %+v", infos)
	}
	// .disabled 标记落盘
	if _, err := os.Stat(filepath.Join(root, "demo", disabledMarker)); err != nil {
		t.Errorf("禁用标记应落盘: %v", err)
	}

	// 重启（重新 NewManager）后仍禁用
	reg2 := NewRegistry()
	mgr2, err := NewManager(root, reg2, map[string]Runtime{})
	if err != nil {
		t.Fatalf("重启 NewManager: %v", err)
	}
	infos2 := mgr2.List()
	if len(infos2) != 1 || infos2[0].Enabled {
		t.Errorf("重启后应仍为禁用态，实际 %+v", infos2)
	}
	if _, ok := reg2.Get("demo"); ok {
		t.Error("重启后 Registry.Get 不应命中禁用插件")
	}
}

// —— ⑤ 启用恢复 ——

func TestManagerEnableRestores(t *testing.T) {
	mgr, reg, root := newTestManager(t)
	if _, err := mgr.Install(bytes.NewReader(mkZip(t, declarativeFiles("demo", "1.0.0")))); err != nil {
		t.Fatalf("安装: %v", err)
	}
	if err := mgr.Disable("demo"); err != nil {
		t.Fatalf("Disable: %v", err)
	}

	p, err := mgr.Enable("demo")
	if err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if p.ID() != "demo" {
		t.Errorf("Enable 返回的 Provider ID = %s", p.ID())
	}
	if got, ok := reg.Get("demo"); !ok || got.Version() != "1.0.0" {
		t.Errorf("Enable 后 Registry.Get 应命中，实际 %v, %v", got, ok)
	}
	if gi, ok := mgr.Get("demo"); !ok || !gi.Enabled {
		t.Errorf("Enable 后 Get 应命中，实际 %+v, %v", gi, ok)
	}
	if _, err := os.Stat(filepath.Join(root, "demo", disabledMarker)); !os.IsNotExist(err) {
		t.Errorf("Enable 后禁用标记应删除，实际 err=%v", err)
	}
	// 重复启用幂等
	if _, err := mgr.Enable("demo"); err != nil {
		t.Errorf("重复 Enable 应幂等: %v", err)
	}
}

// —— ⑥ 卸载：目录删除且 Get 不到 ——

func TestManagerUninstall(t *testing.T) {
	mgr, reg, root := newTestManager(t)
	if _, err := mgr.Install(bytes.NewReader(mkZip(t, declarativeFiles("demo", "1.0.0")))); err != nil {
		t.Fatalf("安装: %v", err)
	}
	if err := mgr.Uninstall("demo"); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "demo")); !os.IsNotExist(err) {
		t.Errorf("卸载后目录应删除，实际 err=%v", err)
	}
	if _, ok := reg.Get("demo"); ok {
		t.Error("卸载后 Registry.Get 不应命中")
	}
	if _, ok := mgr.Get("demo"); ok {
		t.Error("卸载后 Get 不应命中")
	}
	if infos := mgr.List(); len(infos) != 0 {
		t.Errorf("卸载后 List 应为空，实际 %+v", infos)
	}

	// 不存在的 id：Uninstall/Enable/Disable 都报未安装（api 据 store.ErrNotFound 归 404）
	if err := mgr.Uninstall("missing"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Uninstall(missing) 应包装 store.ErrNotFound，实际 %v", err)
	}
	if _, err := mgr.Enable("missing"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Enable(missing) 应包装 store.ErrNotFound，实际 %v", err)
	}
	if err := mgr.Disable("missing"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Disable(missing) 应包装 store.ErrNotFound，实际 %v", err)
	}
}

// —— ⑦ zip-slip / 符号链接被拒 ——

func TestManagerRejectsZipSlip(t *testing.T) {
	mgr, _, root := newTestManager(t)

	// ../ 越界条目
	files := declarativeFiles("evil", "1.0.0")
	files["../evil.yaml"] = "x"
	_, err := mgr.Install(bytes.NewReader(mkZip(t, files)))
	if err == nil || !strings.Contains(err.Error(), "zip-slip") {
		t.Fatalf("含 ../ 的条目应被拒（zip-slip），实际 %v", err)
	}

	// 绝对路径条目
	files2 := declarativeFiles("evil2", "1.0.0")
	files2["/abs.yaml"] = "x"
	if _, err := mgr.Install(bytes.NewReader(mkZip(t, files2))); err == nil {
		t.Error("绝对路径条目应被拒")
	}

	// 反斜杠写法的越界条目（Windows 风格）
	files3 := declarativeFiles("evil3", "1.0.0")
	files3[`..\evil.yaml`] = "x"
	if _, err := mgr.Install(bytes.NewReader(mkZip(t, files3))); err == nil {
		t.Error(`含 ..\ 的条目应被拒`)
	}

	// 符号链接条目
	buf := new(bytes.Buffer)
	zw := zip.NewWriter(buf)
	h := &zip.FileHeader{Name: "link", Method: zip.Deflate}
	h.SetMode(os.ModeSymlink | 0o777)
	w, _ := zw.CreateHeader(h)
	_, _ = w.Write([]byte("/etc/passwd"))
	w2, _ := zw.Create("plugin.yaml")
	_, _ = w2.Write([]byte("id: evil4\nversion: 1.0.0\nruntime: declarative\n"))
	_ = zw.Close()
	_, err = mgr.Install(bytes.NewReader(buf.Bytes()))
	if err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("符号链接条目应被拒，实际 %v", err)
	}

	// 被拒安装不落盘
	for _, id := range []string{"evil", "evil2", "evil3", "evil4"} {
		if _, err := os.Stat(filepath.Join(root, id)); !os.IsNotExist(err) {
			t.Errorf("被拒安装的 %s 不应落盘", id)
		}
	}
}

// —— ⑧ 未知 runtime 报错含 runtime 名 ——

func TestManagerUnknownRuntime(t *testing.T) {
	mgr, _, root := newTestManager(t)
	files := map[string]string{
		"plugin.yaml": "id: lua1\nname: Lua 插件\nversion: 1.0.0\nruntime: script-lua\nentry: send.lua\n",
		"send.lua":    "return {}",
	}
	_, err := mgr.Install(bytes.NewReader(mkZip(t, files)))
	if err == nil {
		t.Fatal("未知 runtime 应报错")
	}
	if !strings.Contains(err.Error(), "script-lua") {
		t.Errorf("错误信息应含 runtime 名 script-lua: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "lua1")); !os.IsNotExist(err) {
		t.Error("未知 runtime 的安装不应落盘")
	}
}

// —— ⑨ 声明式 Tester 报告脱敏（Authorization → ***）——

func TestDeclarativeTestSendMasking(t *testing.T) {
	srv, got := startCapture(t, http.StatusOK, `{"id":"req_7"}`)
	p := newTestProvider(t)
	cfg := json.RawMessage(`{"endpoint":"` + srv.URL + `","auth":"Bearer sekrit-token","headers":{"X-Api-Key":"k-123","X-Foo":"bar"}}`)

	// 经 TestProvider 分发到 DeclarativeProvider.TestSend
	report, err := TestProvider(context.Background(), p, sampleMsg(), cfg)
	if err != nil {
		t.Fatalf("TestProvider: %v", err)
	}
	if !report.OK || report.ExternalID != "req_7" {
		t.Errorf("报告应 OK 且带 external_id，实际 %+v", report)
	}

	// Request：方法/URL/脱敏后的头/渲染后的 body
	if !strings.Contains(report.Request, "POST") || !strings.Contains(report.Request, srv.URL) {
		t.Errorf("Request 应含方法与 URL，实际 %q", report.Request)
	}
	if !strings.Contains(report.Request, "Authorization: ***") {
		t.Errorf("Authorization 应打码为 ***，实际 %q", report.Request)
	}
	if strings.Contains(report.Request, "sekrit-token") {
		t.Errorf("Request 泄露了 Authorization 值: %q", report.Request)
	}
	if !strings.Contains(report.Request, "X-Api-Key: ***") || strings.Contains(report.Request, "k-123") {
		t.Errorf("X-Api-Key（含 key）应打码，实际 %q", report.Request)
	}
	if !strings.Contains(report.Request, "X-Foo: bar") {
		t.Errorf("普通头 X-Foo 不应脱敏，实际 %q", report.Request)
	}
	if !strings.Contains(report.Request, `"title"`) {
		t.Errorf("Request 应含渲染后的 body，实际 %q", report.Request)
	}

	// Response：状态码 + 正文
	if !strings.Contains(report.Response, "HTTP 200") || !strings.Contains(report.Response, "req_7") {
		t.Errorf("Response 应含状态码与正文，实际 %q", report.Response)
	}

	// 真发到了服务端
	if got.header.Get("Authorization") != "Bearer sekrit-token" {
		t.Errorf("真实请求不应被脱敏影响，实际 %q", got.header.Get("Authorization"))
	}
}

// TestTestSendNetworkError 网络错误 → TestReport{Error}，error 返回 nil。
func TestTestSendNetworkError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := l.Addr().String()
	_ = l.Close() // 端口已关闭，连接必然被拒

	p := newTestProvider(t)
	report, err := p.TestSend(context.Background(), sampleMsg(), json.RawMessage(`{"endpoint":"http://`+addr+`"}`))
	if err != nil {
		t.Fatalf("网络错误应返回 nil error: %v", err)
	}
	if report.Error == "" {
		t.Error("网络错误应写入 TestReport.Error")
	}
	if report.Request == "" {
		t.Error("网络错误也应保留请求摘要便于排查")
	}
}

// TestTestSendTruncation body/响应摘要按 2KB 截断。
func TestTestSendTruncation(t *testing.T) {
	long := strings.Repeat("长文本内容", 500) // 远超 2KB
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(long))
	}))
	t.Cleanup(srv.Close)

	p := newTestProvider(t)
	msg := &core.Message{ID: "m3", Payload: map[string]any{"title": long}}
	report, err := p.TestSend(context.Background(), msg, json.RawMessage(`{"endpoint":"`+srv.URL+`"}`))
	if err != nil {
		t.Fatalf("TestSend: %v", err)
	}
	if len([]byte(report.Request)) > testBodyBytes+128 { // 2KB body + 摘要头行
		t.Errorf("Request 摘要应截断 body 到 2KB，实际 %d 字节", len([]byte(report.Request)))
	}
	if len([]byte(report.Response)) > testBodyBytes+64 { // "HTTP 200\n" + 2KB
		t.Errorf("Response 摘要应截断正文到 2KB，实际 %d 字节", len([]byte(report.Response)))
	}
}

// —— LoadPluginWith：fake Runtime 验证 manifest → Caps/Limits 映射 ——

// fakeScript 是测试用 ScriptProgram，记录收到的 ScriptMessage。
type fakeScript struct {
	last ScriptMessage
	res  *ScriptResult
	err  error
}

func (f *fakeScript) Send(_ context.Context, msg ScriptMessage, _ json.RawMessage) (*ScriptResult, error) {
	f.last = msg
	return f.res, f.err
}

// fakeTesterScript 额外实现 Tester，用于验证 TestSend 转调。
type fakeTesterScript struct {
	fakeScript
	called bool
}

func (f *fakeTesterScript) TestSend(_ context.Context, _ *core.Message, _ json.RawMessage) (TestReport, error) {
	f.called = true
	return TestReport{OK: true, ExternalID: "from-tester"}, nil
}

// fakeRuntime 是测试用脚本运行时：记录 Compile 收到的参数。
type fakeRuntime struct {
	entry string
	src   []byte
	caps  Caps
	lim   Limits
	prog  ScriptProgram
}

func (f *fakeRuntime) Name() string { return "script-js" }

func (f *fakeRuntime) Compile(entry string, src []byte, caps Caps, lim Limits) (ScriptProgram, error) {
	f.entry, f.src, f.caps, f.lim = entry, append([]byte(nil), src...), caps, lim
	if f.prog == nil {
		f.prog = &fakeScript{res: &ScriptResult{OK: true, ExternalID: "ext-1", Retryable: false}}
	}
	return f.prog, nil
}

// writeScriptPlugin 在 dir 下落一个 script-js 插件（id 固定 s1）。
func writeScriptPlugin(t *testing.T, dir, perms, limits string) {
	t.Helper()
	writeFile(t, filepath.Join(dir, "plugin.yaml"), `
id: s1
name: 脚本插件
version: 1.2.3
runtime: script-js
entry: send.js
config_schema: config.schema.json
mode: outbound
capabilities: [text]
permissions:
`+perms+`
limits:
`+limits)
	writeFile(t, filepath.Join(dir, "send.js"), "function send(msg, cfg, host) { return { ok: true }; }")
	writeFile(t, filepath.Join(dir, "config.schema.json"), `{"type":"object","required":["endpoint"],"properties":{"endpoint":{"type":"string"}}}`)
}

// TestLoadPluginWithScriptRuntime 覆盖 manifest → Caps/Limits 映射与包装 Provider。
func TestLoadPluginWithScriptRuntime(t *testing.T) {
	dir := t.TempDir()
	writeScriptPlugin(t, dir,
		"  http: true\n  crypto: [hmac-sha256]\n  render: true\n  smtp: true\n  hosts: [\"api.example.com\", \"api2.example.com\"]",
		"  timeout_ms: 3000\n  max_steps: 100\n  max_depth: 8\n  max_input_bytes: 4096")
	rt := &fakeRuntime{}
	p, err := LoadPluginWith(dir, map[string]Runtime{"script-js": rt})
	if err != nil {
		t.Fatalf("LoadPluginWith: %v", err)
	}

	// 权限 → Caps：http→HTTP、crypto 非空→Crypto、render→Render、smtp→SMTP、hosts→AllowedHosts
	wantCaps := Caps{
		HTTP:         true,
		Crypto:       true,
		Render:       true,
		SMTP:         true,
		AllowedHosts: []string{"api.example.com", "api2.example.com"},
	}
	if !reflect.DeepEqual(rt.caps, wantCaps) {
		t.Errorf("Caps 映射错误\n期望 %+v\n实际 %+v", wantCaps, rt.caps)
	}
	// limits → Limits：timeout_ms→Timeout，max_steps/max_depth/max_input_bytes 同理
	wantLim := Limits{Timeout: 3 * time.Second, MaxSteps: 100, MaxDepth: 8, MaxInputBytes: 4096}
	if rt.lim != wantLim {
		t.Errorf("Limits 映射错误\n期望 %+v\n实际 %+v", wantLim, rt.lim)
	}
	// Compile 收到 entry 与脚本内容
	if rt.entry != "send.js" || !strings.Contains(string(rt.src), "function send") {
		t.Errorf("Compile 参数错误: entry=%q src=%q", rt.entry, rt.src)
	}

	// 包装 Provider：元信息来自 manifest
	if p.ID() != "s1" || p.Version() != "1.2.3" || p.Mode() != core.ModeOutbound {
		t.Errorf("Provider 元信息错误: %s@%s %s", p.ID(), p.Version(), p.Mode())
	}
	caps := p.Capabilities()
	if len(caps.Capabilities) != 1 || caps.Capabilities[0] != core.CapText {
		t.Errorf("Capabilities 期望 [text]，实际 %v", caps.Capabilities)
	}

	// Validate 走 config.schema.json 轻量校验
	if err := p.Validate(json.RawMessage(`{"endpoint":"http://x"}`)); err != nil {
		t.Errorf("合法配置不应报错: %v", err)
	}
	if err := p.Validate(json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "endpoint") {
		t.Errorf("缺必填应报 endpoint，实际 %v", err)
	}

	// Send 转调 ScriptProgram 并映射结果；消息按脚本边界展开
	msg := &core.Message{
		ID:        "m1",
		Targets:   []core.Target{{Kind: "user", ID: "u1"}},
		Payload:   map[string]any{"title": "hi"},
		Variables: map[string]string{"tenant": "acme"},
		Priority:  core.PriorityHigh,
	}
	res, err := p.Send(context.Background(), msg, json.RawMessage(`{"endpoint":"http://x"}`))
	if err != nil || !res.OK || res.ExternalID != "ext-1" {
		t.Fatalf("Send 映射错误: res=%+v err=%v", res, err)
	}
	fs := rt.prog.(*fakeScript)
	if fs.last.Target != "u1" || fs.last.Priority != "high" || fs.last.Variables["tenant"] != "acme" {
		t.Errorf("ScriptMessage 展开错误: %+v", fs.last)
	}
}

// TestLoadPluginWithCapsZero 未声明的能力不点亮（crypto 空、render/smtp 缺省）。
func TestLoadPluginWithCapsZero(t *testing.T) {
	dir := t.TempDir()
	writeScriptPlugin(t, dir,
		"  http: true\n  crypto: []\n  hosts: []",
		"  timeout_ms: 1000")
	rt := &fakeRuntime{}
	if _, err := LoadPluginWith(dir, map[string]Runtime{"script-js": rt}); err != nil {
		t.Fatalf("LoadPluginWith: %v", err)
	}
	// hosts: [] 解析为空切片而非 nil，语义同为"不限域名"
	want := Caps{HTTP: true, AllowedHosts: []string{}}
	if !reflect.DeepEqual(rt.caps, want) {
		t.Errorf("未声明能力不应点亮: %+v", rt.caps)
	}
	if rt.lim != (Limits{Timeout: time.Second}) {
		t.Errorf("Limits 映射错误: %+v", rt.lim)
	}
}

// TestScriptProviderTestSend 覆盖包装 Provider 的 Tester：优先转调 ScriptProgram。
func TestScriptProviderTestSend(t *testing.T) {
	// ScriptProgram 实现了 Tester → 转调
	dir := t.TempDir()
	writeScriptPlugin(t, dir, "  http: true", "  timeout_ms: 1000")
	ts := &fakeTesterScript{}
	rt := &fakeRuntime{prog: ts}
	p, err := LoadPluginWith(dir, map[string]Runtime{"script-js": rt})
	if err != nil {
		t.Fatalf("LoadPluginWith: %v", err)
	}
	report, err := p.(Tester).TestSend(context.Background(), &core.Message{}, json.RawMessage(`{"endpoint":"http://x"}`))
	if err != nil || !ts.called || report.ExternalID != "from-tester" {
		t.Errorf("应转调 ScriptProgram.TestSend: called=%v report=%+v err=%v", ts.called, report, err)
	}

	// 未实现 Tester → 退回通用逻辑（报告 Send 结果）
	dir2 := t.TempDir()
	writeScriptPlugin(t, dir2, "  http: true", "  timeout_ms: 1000")
	rt2 := &fakeRuntime{prog: &fakeScript{res: &ScriptResult{OK: true, ExternalID: "ext-9"}}}
	p2, err := LoadPluginWith(dir2, map[string]Runtime{"script-js": rt2})
	if err != nil {
		t.Fatalf("LoadPluginWith: %v", err)
	}
	report2, err := p2.(Tester).TestSend(context.Background(), &core.Message{}, json.RawMessage(`{"endpoint":"http://x"}`))
	if err != nil || !report2.OK || report2.ExternalID != "ext-9" {
		t.Errorf("通用分支应报告 Send 结果: %+v err=%v", report2, err)
	}
}

// TestLoadPluginWithUnknownRuntime 未知 runtime 报错含 runtime 名。
func TestLoadPluginWithUnknownRuntime(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "plugin.yaml"), "id: s9\nversion: 1.0.0\nruntime: script-unknown\nentry: send.js\n")
	writeFile(t, filepath.Join(dir, "send.js"), "")
	_, err := LoadPluginWith(dir, map[string]Runtime{"script-js": &fakeRuntime{}})
	if err == nil || !strings.Contains(err.Error(), "script-unknown") {
		t.Fatalf("未知 runtime 错误应含 runtime 名，实际 %v", err)
	}
	// LoadPlugin（旧签名）对非 declarative 仍报"尚未实现"
	if _, err := LoadPlugin(dir); err == nil || !strings.Contains(err.Error(), "尚未实现") {
		t.Errorf("LoadPlugin 保持旧行为，实际 %v", err)
	}
}

// TestLoadDirWith 混合好坏插件：好插件照常返回，坏插件错误汇总。
func TestLoadDirWith(t *testing.T) {
	root := t.TempDir()
	good := filepath.Join(root, "good")
	writeScriptPlugin(t, good, "  http: true", "  timeout_ms: 1000")
	bad := filepath.Join(root, "bad")
	writeFile(t, filepath.Join(bad, "plugin.yaml"), "id: bad\nversion: 1.0.0\nruntime: script-unknown\n")

	providers, err := LoadDirWith(root, map[string]Runtime{"script-js": &fakeRuntime{}})
	if err == nil || !strings.Contains(err.Error(), "script-unknown") {
		t.Fatalf("应汇总坏插件错误，实际 %v", err)
	}
	// 好插件（目录 good，manifest id 固定 s1）照常返回
	if len(providers) != 1 || providers[0].ID() != "s1" {
		t.Errorf("好插件应照常返回，实际 %v", providers)
	}
}

// TestManagerInstallSingleTopDirLayout 包在单个顶层目录里的 zip 也接受并规范化落盘。
func TestManagerInstallSingleTopDirLayout(t *testing.T) {
	mgr, reg, root := newTestManager(t)
	files := declarativeFiles("packed", "1.0.0")
	nested := map[string]string{}
	for name, content := range files {
		nested["packed-plugin/"+name] = content
	}
	if _, err := mgr.Install(bytes.NewReader(mkZip(t, nested))); err != nil {
		t.Fatalf("单顶层目录布局 Install: %v", err)
	}
	if _, ok := reg.Get("packed"); !ok {
		t.Error("Registry.Get(packed) 应命中")
	}
	if _, err := os.Stat(filepath.Join(root, "packed", "plugin.yaml")); err != nil {
		t.Errorf("应规范化落盘到 rootDir/packed/: %v", err)
	}
}

// TestRegistryUnregisterReplace 覆盖 Registry 新增方法的语义。
func TestRegistryUnregisterReplace(t *testing.T) {
	r := NewRegistry()
	a := &fakeProvider{id: "a", version: "1.0.0"}
	if err := r.Register(a); err != nil {
		t.Fatalf("Register: %v", err)
	}
	// Replace 覆盖注册，保持顺序
	b := &fakeProvider{id: "b", version: "1.0.0"}
	_ = r.Register(b)
	a2 := &fakeProvider{id: "a", version: "2.0.0"}
	if err := r.Replace(a2); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	list := r.List()
	if len(list) != 2 || list[0].ID() != "a" || list[0].Version() != "2.0.0" || list[1].ID() != "b" {
		t.Errorf("Replace 应原位覆盖并保持顺序: %+v", list)
	}
	// Replace 不存在的 ID 等价注册
	if err := r.Replace(&fakeProvider{id: "c", version: "1.0.0"}); err != nil {
		t.Errorf("Replace 不存在的 ID 应等价 Register: %v", err)
	}
	// Unregister
	if err := r.Unregister("a"); err != nil {
		t.Fatalf("Unregister: %v", err)
	}
	if _, ok := r.Get("a"); ok {
		t.Error("Unregister 后不应命中")
	}
	// 不存在返回 ErrNotRegistered
	if err := r.Unregister("a"); !errors.Is(err, ErrNotRegistered) {
		t.Errorf("重复 Unregister 应返回 ErrNotRegistered，实际 %v", err)
	}
}

// TestInstallVersionFormatBad 非 x.y.z 的 version 拒绝安装。
func TestInstallVersionFormatBad(t *testing.T) {
	mgr, _, _ := newTestManager(t)
	files := declarativeFiles("vbad", "1.0")
	_, err := mgr.Install(bytes.NewReader(mkZip(t, files)))
	if err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("非 x.y.z 版本应拒绝，实际 %v", err)
	}
	if strings.Contains(err.Error(), "版本") {
		t.Errorf("格式错误不应含「版本」字样（避免 api 误归 409）: %v", err)
	}
}

// TestInstallIDBad 不合法的 id 拒绝安装。
func TestInstallIDBad(t *testing.T) {
	mgr, _, _ := newTestManager(t)
	files := declarativeFiles("Bad_ID", "1.0.0")
	if _, err := mgr.Install(bytes.NewReader(mkZip(t, files))); err == nil {
		t.Error("不合法 id 应拒绝")
	}
	files2 := declarativeFiles("x", "1.0.0") // 只有 1 个字符，不满足 {1,63}
	if _, err := mgr.Install(bytes.NewReader(mkZip(t, files2))); err == nil {
		t.Error("过短 id 应拒绝")
	}
}

// TestInstallMissingSchema 省略 config.schema.json 的最小包可安装（schema 缺省放行）。
func TestInstallMissingSchema(t *testing.T) {
	mgr, reg, _ := newTestManager(t)
	files := map[string]string{
		"plugin.yaml": "id: min1\nversion: 1.0.0\nruntime: declarative\nentry: declarative.yaml\n",
		"declarative.yaml": `request:
  method: POST
  url: "{{ .config.endpoint }}"
response:
  success_when: "status >= 200 && status < 300"
`,
	}
	p, err := mgr.Install(bytes.NewReader(mkZip(t, files)))
	if err != nil {
		t.Fatalf("缺 schema 的最小包应可安装: %v", err)
	}
	if err := p.Validate(json.RawMessage(`{"any":1}`)); err != nil {
		t.Errorf("无 schema 时校验应放行: %v", err)
	}
	if _, ok := reg.Get("min1"); !ok {
		t.Error("Registry.Get(min1) 应命中")
	}
}

// TestInstallTrustedUnsignedPolicy 市场来源放宽的边界：
// 严格 Install 拒绝未签名；InstallTrusted 在 allow=true 时只放宽「缺签名」，
// 带签名但被篡改的包仍然拒绝。
func TestInstallTrustedUnsignedPolicy(t *testing.T) {
	pub, priv := GenerateKeyPair()
	pol := trustOf(pub)
	newMgr := func(allow bool) *Manager {
		mgr, err := NewManager(t.TempDir(), NewRegistry(), map[string]Runtime{},
			WithSignPolicy(pol), WithMarketUnsignedAllowed(allow))
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		return mgr
	}

	unsigned := mkZip(t, declarativeFiles("demo-unsigned", "1.0.0"))
	// 严格安装拒绝未签名。
	mgr := newMgr(true)
	if _, err := mgr.Install(bytes.NewReader(unsigned)); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("严格 Install 应拒绝未签名包，实为 %v", err)
	}
	// 市场来源 + 放宽 → 允许。
	if _, err := mgr.InstallTrusted(bytes.NewReader(unsigned), "https://gitee.com/acme/demo"); err != nil {
		t.Fatalf("InstallTrusted 应允许未签名包: %v", err)
	}

	// 不放宽时，InstallTrusted 仍拒绝未签名。
	mgr2 := newMgr(false)
	other := mkZip(t, declarativeFiles("demo-strict", "1.0.0"))
	if _, err := mgr2.InstallTrusted(bytes.NewReader(other), "https://gitee.com/acme/demo"); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("未放宽时应拒绝未签名包，实为 %v", err)
	}

	// 带签名但被篡改 → 即使放宽也拒绝（不是 ErrUnsigned）。
	signed, err := BuildSignedPackage(writePluginDir(t, declarativeFiles("demo-tampered", "1.0.0")), priv)
	if err != nil {
		t.Fatalf("BuildSignedPackage: %v", err)
	}
	files := unzipMap(t, signed)
	for name := range files {
		if name != SignatureFile {
			files[name] += " "
			break
		}
	}
	mgr3 := newMgr(true)
	if _, err := mgr3.InstallTrusted(bytes.NewReader(mkZip(t, files)), "https://gitee.com/acme/demo"); err == nil || errors.Is(err, ErrUnsigned) {
		t.Fatalf("篡改包不应按未签名放行: %v", err)
	}
}
