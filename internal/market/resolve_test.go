package market

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
)

// —— 测试脚手架：httptest 假 GitHub/Gitee ——

// makeZip 构造 zip 字节（键为条目路径，值为文件内容）。
func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	buf := &bytes.Buffer{}
	zw := zip.NewWriter(buf)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatalf("创建 zip 条目 %s: %v", n, err)
		}
		if _, err := w.Write([]byte(files[n])); err != nil {
			t.Fatalf("写入 zip 条目 %s: %v", n, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("关闭 zip: %v", err)
	}
	return buf.Bytes()
}

// pluginYAML 生成最小 plugin.yaml。
func pluginYAML(id, name, version, desc string) string {
	return fmt.Sprintf("id: %s\nname: %s\nversion: %s\ndescription: %s\n"+
		"runtime: declarative\nentry: declarative.yaml\nconfig_schema: config.schema.json\n",
		id, name, version, desc)
}

// fakeRepo 是假仓库的内容：归档 zip 与根 plugin.yaml（raw），nil 表示 404。
type fakeRepo struct {
	owner, repo, branch string
	archive             []byte
	rawManifest         []byte
}

// client 返回注入 httptest 基址的 Client（github/gitee 两套路径都挂）。
func (f fakeRepo) client(t *testing.T) *Client {
	t.Helper()
	mux := http.NewServeMux()
	serve := func(payload []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			if payload == nil {
				http.NotFound(w, nil)
				return
			}
			_, _ = w.Write(payload)
		}
	}
	// GitHub 形态。
	mux.HandleFunc("/"+f.owner+"/"+f.repo+"/zip/refs/heads/"+f.branch, serve(f.archive))
	mux.HandleFunc("/"+f.owner+"/"+f.repo+"/"+f.branch+"/plugin.yaml", serve(f.rawManifest))
	// Gitee 形态。
	mux.HandleFunc("/"+f.owner+"/"+f.repo+"/repository/archive/"+f.branch+".zip", serve(f.archive))
	mux.HandleFunc("/"+f.owner+"/"+f.repo+"/raw/"+f.branch+"/plugin.yaml", serve(f.rawManifest))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &Client{Endpoints: Endpoints{
		GitHubRaw: srv.URL, GitHubZip: srv.URL, GiteeRaw: srv.URL, GiteeZip: srv.URL,
	}}
}

// deadClient 返回端点指向已关闭服务器的 Client（网络错误）。
func deadClient(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	return &Client{Endpoints: Endpoints{
		GitHubRaw: url, GitHubZip: url, GiteeRaw: url, GiteeZip: url,
	}}
}

// fakeProvider 是 Install 返回的最小 core.Provider。
type fakeProvider struct{ id, version string }

func (f fakeProvider) ID() string                     { return f.id }
func (f fakeProvider) Version() string                { return f.version }
func (f fakeProvider) Mode() core.Mode                { return core.ModeOutbound }
func (f fakeProvider) Capabilities() core.Caps        { return core.Caps{} }
func (f fakeProvider) Validate(json.RawMessage) error { return nil }
func (f fakeProvider) Send(context.Context, *core.Message, json.RawMessage) (*core.SendResult, error) {
	return nil, errors.New("not implemented")
}

// fakeManager 桩掉 plugin.Manager：记录收到的 zip，可注入 Install 错误。
type fakeManager struct {
	installed  []plugin.Info
	received   [][]byte
	installErr error
}

func (f *fakeManager) List() []plugin.Info { return f.installed }

func (f *fakeManager) Install(r io.Reader) (core.Provider, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	f.received = append(f.received, data)
	if f.installErr != nil {
		return nil, f.installErr
	}
	// 从收到的包根读回 plugin.yaml（顺带验证重打包布局：清单必须在根）。
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("收到的插件包不是合法 zip: %w", err)
	}
	for _, zf := range zr.File {
		if zf.Name == manifestFile {
			rc, err := zf.Open()
			if err != nil {
				return nil, err
			}
			raw, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				return nil, err
			}
			m, err := parseManifest(raw, manifestFile)
			if err != nil {
				return nil, err
			}
			return fakeProvider{id: m.ID, version: m.Version}, nil
		}
	}
	return nil, errors.New("收到的插件包根缺少 plugin.yaml")
}

func srcOf(url string) store.PluginSource {
	return store.PluginSource{ID: "src_test", URL: url}
}

// —— 识别（Resolve）——

func TestResolveSinglePlugin(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "demo", branch: "main",
		archive: makeZip(t, map[string]string{
			"demo-main/plugin.yaml":        pluginYAML("demo", "演示插件", "1.2.0", "演示用插件"),
			"demo-main/declarative.yaml":   "request:\n  method: POST\n",
			"demo-main/config.schema.json": "{}",
		}),
	}
	c := repo.client(t)
	info, err := c.Resolve(context.Background(), nil, "https://github.com/acme/demo")
	if err != nil {
		t.Fatalf("Resolve 报错: %v", err)
	}
	if info.Host != "github" || info.Owner != "acme" || info.Repo != "demo" || info.Branch != "main" {
		t.Fatalf("源信息不符: %+v", info)
	}
	if info.LastError != "" {
		t.Fatalf("LastError 应为空，实为 %q", info.LastError)
	}
	if info.LastCheckedAt.IsZero() {
		t.Fatal("LastCheckedAt 应有值")
	}
	if len(info.Plugins) != 1 {
		t.Fatalf("期望 1 个插件，实为 %d: %+v", len(info.Plugins), info.Plugins)
	}
	p := info.Plugins[0]
	if p.ID != "demo" || p.Name != "演示插件" || p.Version != "1.2.0" || p.Description != "演示用插件" {
		t.Fatalf("插件信息不符: %+v", p)
	}
	if p.InstalledVersion != "" || p.UpToDate != nil {
		t.Fatalf("未安装插件不应有 installed_version/up_to_date: %+v", p)
	}
}

func TestResolveGitee(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "demo", branch: "master",
		archive: makeZip(t, map[string]string{
			"demo-master/plugin.yaml": pluginYAML("demo", "演示", "0.1.0", ""),
		}),
	}
	c := repo.client(t)
	info, err := c.Resolve(context.Background(), nil, "https://gitee.com/acme/demo")
	if err != nil {
		t.Fatalf("Resolve 报错: %v", err)
	}
	if info.Host != "gitee" || info.Branch != "master" {
		t.Fatalf("gitee 源信息不符: %+v", info)
	}
	if len(info.Plugins) != 1 || info.Plugins[0].ID != "demo" {
		t.Fatalf("插件清单不符: %+v", info.Plugins)
	}
}

func TestResolveMultiplePlugins(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "mono", branch: "main",
		archive: makeZip(t, map[string]string{
			"mono-main/README.md":               "# mono",
			"mono-main/plugins/foo/plugin.yaml": pluginYAML("foo", "Foo", "2.0.0", "foo 插件"),
			"mono-main/plugins/foo/send.js":     "// foo",
			"mono-main/plugins/bar/plugin.yaml": pluginYAML("bar", "Bar", "0.3.1", "bar 插件"),
			"mono-main/plugins/bar/send.js":     "// bar",
		}),
	}
	c := repo.client(t)
	info, err := c.Resolve(context.Background(), nil, "https://github.com/acme/mono")
	if err != nil {
		t.Fatalf("Resolve 报错: %v", err)
	}
	if len(info.Plugins) != 2 {
		t.Fatalf("期望 2 个插件，实为 %d: %+v", len(info.Plugins), info.Plugins)
	}
	// 按 id 排序：bar, foo。
	if info.Plugins[0].ID != "bar" || info.Plugins[1].ID != "foo" {
		t.Fatalf("插件排序不符: %+v", info.Plugins)
	}
}

func TestResolveInstalledStatus(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "mono", branch: "main",
		archive: makeZip(t, map[string]string{
			"mono-main/plugins/foo/plugin.yaml": pluginYAML("foo", "Foo", "1.1.0", ""),
			"mono-main/plugins/bar/plugin.yaml": pluginYAML("bar", "Bar", "0.9.0", ""),
			"mono-main/plugins/baz/plugin.yaml": pluginYAML("baz", "Baz", "3.0.0", ""),
		}),
	}
	mgr := &fakeManager{installed: []plugin.Info{
		{ID: "foo", Version: "1.0.0"}, // 仓库更新 → 可升级
		{ID: "bar", Version: "0.9.0"}, // 同版本 → 已是最新
	}}
	c := repo.client(t)
	info, err := c.Resolve(context.Background(), mgr, "https://github.com/acme/mono")
	if err != nil {
		t.Fatalf("Resolve 报错: %v", err)
	}
	byID := map[string]MarketPluginInfo{}
	for _, p := range info.Plugins {
		byID[p.ID] = p
	}
	foo := byID["foo"]
	if foo.InstalledVersion != "1.0.0" {
		t.Fatalf("foo installed_version = %q", foo.InstalledVersion)
	}
	if foo.UpToDate == nil || *foo.UpToDate {
		t.Fatalf("foo up_to_date 应为 false: %+v", foo.UpToDate)
	}
	bar := byID["bar"]
	if bar.UpToDate == nil || !*bar.UpToDate {
		t.Fatalf("bar up_to_date 应为 true: %+v", bar.UpToDate)
	}
	baz := byID["baz"]
	if baz.InstalledVersion != "" || baz.UpToDate != nil {
		t.Fatalf("baz 未安装不应填对比字段: %+v", baz)
	}
}

func TestResolveRootManifestFallback(t *testing.T) {
	// 归档里没有 plugin.yaml：回退 raw 根探测（镜像/夹具容错）。
	repo := fakeRepo{
		owner: "acme", repo: "demo", branch: "main",
		archive:     makeZip(t, map[string]string{"demo-main/README.md": "# demo"}),
		rawManifest: []byte(pluginYAML("demo", "演示", "1.0.0", "根插件")),
	}
	c := repo.client(t)
	info, err := c.Resolve(context.Background(), nil, "https://github.com/acme/demo")
	if err != nil {
		t.Fatalf("Resolve 报错: %v", err)
	}
	if len(info.Plugins) != 1 || info.Plugins[0].ID != "demo" || info.Plugins[0].Description != "根插件" {
		t.Fatalf("回退探测结果不符: %+v", info.Plugins)
	}
}

func TestResolveNotFound(t *testing.T) {
	repo := fakeRepo{owner: "acme", repo: "gone", branch: "main"} // 归档与 raw 全 404
	c := repo.client(t)
	info, err := c.Resolve(context.Background(), nil, "https://github.com/acme/gone")
	if err == nil {
		t.Fatal("期望报错")
	}
	if info == nil {
		t.Fatal("识别失败时应返回带 LastError 的结果")
	}
	if !strings.Contains(info.LastError, "404") {
		t.Fatalf("LastError 应含 404，实为 %q", info.LastError)
	}
	if len(info.Plugins) != 0 {
		t.Fatalf("不应有插件: %+v", info.Plugins)
	}
}

func TestResolveNetworkError(t *testing.T) {
	c := deadClient(t)
	info, err := c.Resolve(context.Background(), nil, "https://github.com/acme/demo")
	if err == nil {
		t.Fatal("期望网络错误")
	}
	if info == nil || info.LastError == "" {
		t.Fatalf("网络错误应记录 LastError: %+v", info)
	}
}

func TestResolveNoPlugin(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "empty", branch: "main",
		archive: makeZip(t, map[string]string{"empty-main/README.md": "# 空仓库"}),
	}
	c := repo.client(t)
	_, err := c.Resolve(context.Background(), nil, "https://github.com/acme/empty")
	if !errors.Is(err, ErrNoPlugin) {
		t.Fatalf("期望 ErrNoPlugin，实为 %v", err)
	}
}

func TestResolveDuplicatePluginID(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "mono", branch: "main",
		archive: makeZip(t, map[string]string{
			"mono-main/a/plugin.yaml": pluginYAML("dup", "A", "1.0.0", ""),
			"mono-main/b/plugin.yaml": pluginYAML("dup", "B", "2.0.0", ""),
		}),
	}
	c := repo.client(t)
	if _, err := c.Resolve(context.Background(), nil, "https://github.com/acme/mono"); err == nil ||
		!strings.Contains(err.Error(), "重复") {
		t.Fatalf("期望重复 id 报错，实为 %v", err)
	}
}

// —— 安装（Install）——

func TestInstallSelectsPluginAndRepacks(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "mono", branch: "main",
		archive: makeZip(t, map[string]string{
			"mono-main/plugins/foo/plugin.yaml":        pluginYAML("foo", "Foo", "2.0.0", ""),
			"mono-main/plugins/foo/send.js":            "// foo",
			"mono-main/plugins/foo/config.schema.json": "{}",
			"mono-main/plugins/bar/plugin.yaml":        pluginYAML("bar", "Bar", "0.3.1", ""),
			"mono-main/plugins/bar/send.js":            "// bar",
		}),
	}
	mgr := &fakeManager{}
	c := repo.client(t)
	res, err := c.Install(context.Background(), mgr, srcOf("https://github.com/acme/mono"), "foo")
	if err != nil {
		t.Fatalf("Install 报错: %v", err)
	}
	if res.ID != "foo" || res.Version != "2.0.0" {
		t.Fatalf("安装结果不符: %+v", res)
	}
	if res.Updated {
		t.Fatal("全新安装 updated 应为 false")
	}
	if len(mgr.received) != 1 {
		t.Fatalf("Manager 应收到 1 个包，实为 %d", len(mgr.received))
	}
	// 重打包校验：条目在根、不含 bar 的文件、无目录前缀。
	zr, err := zip.NewReader(bytes.NewReader(mgr.received[0]), int64(len(mgr.received[0])))
	if err != nil {
		t.Fatalf("重打包结果不是合法 zip: %v", err)
	}
	got := map[string]bool{}
	for _, f := range zr.File {
		got[f.Name] = true
	}
	for _, want := range []string{"plugin.yaml", "send.js", "config.schema.json"} {
		if !got[want] {
			t.Fatalf("重打包缺少根条目 %q: %v", want, got)
		}
	}
	for name := range got {
		if strings.Contains(name, "bar") || strings.HasPrefix(name, "plugins/") {
			t.Fatalf("重打包混入了其他插件内容: %q", name)
		}
	}
}

func TestInstallUpdatedFlag(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "demo", branch: "main",
		archive: makeZip(t, map[string]string{
			"demo-main/plugin.yaml": pluginYAML("demo", "演示", "1.1.0", ""),
			"demo-main/send.js":     "// demo",
		}),
	}
	mgr := &fakeManager{installed: []plugin.Info{{ID: "demo", Version: "1.0.0"}}}
	c := repo.client(t)
	res, err := c.Install(context.Background(), mgr, srcOf("https://github.com/acme/demo"), "demo")
	if err != nil {
		t.Fatalf("Install 报错: %v", err)
	}
	if !res.Updated {
		t.Fatal("升级已装插件 updated 应为 true")
	}
	if res.Version != "1.1.0" {
		t.Fatalf("版本不符: %+v", res)
	}
}

func TestInstallVersionRejectedPassthrough(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "demo", branch: "main",
		archive: makeZip(t, map[string]string{
			"demo-main/plugin.yaml": pluginYAML("demo", "演示", "1.0.0", ""),
		}),
	}
	want := errors.New("插件 demo 不允许版本降级：已安装版本 2.0.0，新包版本 1.0.0")
	mgr := &fakeManager{
		installed:  []plugin.Info{{ID: "demo", Version: "2.0.0"}},
		installErr: want,
	}
	c := repo.client(t)
	_, err := c.Install(context.Background(), mgr, srcOf("https://github.com/acme/demo"), "demo")
	if err == nil || err.Error() != want.Error() {
		t.Fatalf("Manager 拒绝应原样透传，实为 %v", err)
	}
}

func TestInstallPluginNotFound(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "demo", branch: "main",
		archive: makeZip(t, map[string]string{
			"demo-main/plugin.yaml": pluginYAML("demo", "演示", "1.0.0", ""),
		}),
	}
	c := repo.client(t)
	_, err := c.Install(context.Background(), &fakeManager{}, srcOf("https://github.com/acme/demo"), "nope")
	if err == nil || !strings.Contains(err.Error(), "未找到插件") {
		t.Fatalf("期望未找到插件错误，实为 %v", err)
	}
}

func TestInstallMissingPluginID(t *testing.T) {
	c := NewClient()
	_, err := c.Install(context.Background(), &fakeManager{}, srcOf("https://github.com/acme/demo"), "  ")
	if err == nil || !strings.Contains(err.Error(), "plugin_id") {
		t.Fatalf("期望缺少 plugin_id 错误，实为 %v", err)
	}
}

func TestInstallNetworkError(t *testing.T) {
	c := deadClient(t)
	_, err := c.Install(context.Background(), &fakeManager{}, srcOf("https://github.com/acme/demo"), "demo")
	if err == nil {
		t.Fatal("期望网络错误")
	}
}

func TestInstallRootLayoutAndNestedExclusion(t *testing.T) {
	// 根布局（plugin.yaml 在归档根）+ 嵌套插件目录：重打包应排除嵌套插件。
	repo := fakeRepo{
		owner: "acme", repo: "demo", branch: "main",
		archive: makeZip(t, map[string]string{
			"plugin.yaml":     pluginYAML("rootp", "根插件", "1.0.0", ""),
			"send.js":         "// rootp",
			"sub/plugin.yaml": pluginYAML("subp", "子插件", "1.0.0", ""),
			"sub/secret.txt":  "不应入包",
			"docs/guide.md":   "文档属于根插件",
		}),
	}
	mgr := &fakeManager{}
	c := repo.client(t)
	res, err := c.Install(context.Background(), mgr, srcOf("https://github.com/acme/demo"), "rootp")
	if err != nil {
		t.Fatalf("Install 报错: %v", err)
	}
	if res.ID != "rootp" {
		t.Fatalf("安装结果不符: %+v", res)
	}
	zr, err := zip.NewReader(bytes.NewReader(mgr.received[0]), int64(len(mgr.received[0])))
	if err != nil {
		t.Fatalf("重打包结果不是合法 zip: %v", err)
	}
	got := map[string]bool{}
	for _, f := range zr.File {
		got[f.Name] = true
	}
	if !got["plugin.yaml"] || !got["send.js"] || !got["docs/guide.md"] {
		t.Fatalf("根插件文件不全: %v", got)
	}
	for name := range got {
		if strings.HasPrefix(name, "sub/") {
			t.Fatalf("嵌套插件文件混入包: %q", name)
		}
	}
}

func TestScanArchiveEntryLimit(t *testing.T) {
	files := map[string]string{}
	for i := 0; i <= maxArchiveEntries; i++ {
		files[fmt.Sprintf("bulk/f%04d.txt", i)] = "x"
	}
	files["bulk/plugin.yaml"] = pluginYAML("bulk", "Bulk", "1.0.0", "")
	if _, err := scanArchive(makeZip(t, files)); err == nil ||
		!strings.Contains(err.Error(), "条目数超过") {
		t.Fatalf("期望条目数上限错误，实为 %v", err)
	}
}

func TestIsForbiddenIP(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.0.0.8", "192.168.1.1", "172.16.3.4", "169.254.1.1", "0.0.0.0", "::1"} {
		ip := parseIP(t, s)
		if !isForbiddenIP(ip) {
			t.Fatalf("%s 应被 SSRF 防护拒绝", s)
		}
	}
	for _, s := range []string{"140.82.112.3", "2001:4860:4860::8888"} {
		ip := parseIP(t, s)
		if isForbiddenIP(ip) {
			t.Fatalf("%s 是公网地址，不应拒绝", s)
		}
	}
}

func parseIP(t *testing.T, s string) net.IP {
	t.Helper()
	ip := net.ParseIP(s)
	if ip == nil {
		t.Fatalf("解析 IP %q 失败", s)
	}
	return ip
}

// —— 默认分支回退与 Gitee 归档 UA ——

// TestResolveFallsBackToAlternateBranch 省略 /tree/<branch> 时，默认分支 404
// 应回退到另一条主干名（GitHub 仓库常把默认分支设成 master）。
func TestResolveFallsBackToAlternateBranch(t *testing.T) {
	archive := makeZip(t, map[string]string{
		"demo-master/plugins/webhook/plugin.yaml": pluginYAML("webhook", "Webhook", "1.0.0", "d"),
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/acme/demo/zip/refs/heads/main", http.NotFound)
	mux.HandleFunc("/acme/demo/zip/refs/heads/master", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := &Client{Endpoints: Endpoints{GitHubZip: srv.URL, GitHubRaw: srv.URL}}
	info, err := c.Resolve(context.Background(), nil, "https://github.com/acme/demo")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(info.Plugins) != 1 || info.Plugins[0].ID != "webhook" {
		t.Fatalf("回退分支后应识别 webhook，实际 %+v", info.Plugins)
	}
}

// TestResolveGiteeSendsDownloaderUA 校验市场请求 UA 含 curl 标识：
// Gitee 匿名归档下载只放行命令行工具 UA，否则返回登录页 HTML。
func TestResolveGiteeSendsDownloaderUA(t *testing.T) {
	archive := makeZip(t, map[string]string{
		"demo-master/plugins/webhook/plugin.yaml": pluginYAML("webhook", "Webhook", "1.0.0", "d"),
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/acme/demo/repository/archive/master.zip", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.UserAgent(), "curl/") {
			_, _ = w.Write([]byte("<html>Login</html>"))
			return
		}
		_, _ = w.Write(archive)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := &Client{Endpoints: Endpoints{GiteeZip: srv.URL, GiteeRaw: srv.URL}}
	info, err := c.Resolve(context.Background(), nil, "https://gitee.com/acme/demo")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(info.Plugins) != 1 || info.Plugins[0].ID != "webhook" {
		t.Fatalf("应识别 webhook，实际 %+v", info.Plugins)
	}
}

// TestInstallManyInstallsAll 批量安装：一次下载归档，逐个安装，重复 id 去重。
func TestInstallManyInstallsAll(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "mono", branch: "main",
		archive: makeZip(t, map[string]string{
			"mono-main/plugins/pa/plugin.yaml": pluginYAML("pa", "A", "1.0.0", "d"),
			"mono-main/plugins/pb/plugin.yaml": pluginYAML("pb", "B", "1.0.0", "d"),
		}),
	}
	c := repo.client(t)
	mgr := &fakeManager{}
	res, err := c.InstallMany(context.Background(), mgr, srcOf("https://github.com/acme/mono"), []string{"pa", "pb", "pa"})
	if err != nil {
		t.Fatalf("InstallMany: %v", err)
	}
	if len(res) != 2 {
		t.Fatalf("重复 id 应去重为 2 条，实际 %d：%+v", len(res), res)
	}
	for _, r := range res {
		if r.Error != "" || r.Version != "1.0.0" {
			t.Fatalf("结果异常: %+v", r)
		}
	}
	if len(mgr.received) != 2 {
		t.Fatalf("应安装 2 个包，实际 %d", len(mgr.received))
	}
}

// TestInstallManyPartialFailure 单个插件失败不影响其它插件，错误记在该条结果里。
func TestInstallManyPartialFailure(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "mono", branch: "main",
		archive: makeZip(t, map[string]string{
			"mono-main/plugins/pa/plugin.yaml": pluginYAML("pa", "A", "1.0.0", "d"),
		}),
	}
	c := repo.client(t)
	mgr := &fakeManager{}
	res, err := c.InstallMany(context.Background(), mgr, srcOf("https://github.com/acme/mono"), []string{"pa", "missing"})
	if err != nil {
		t.Fatalf("InstallMany: %v", err)
	}
	if len(res) != 2 {
		t.Fatalf("应有 2 条结果，实际 %d", len(res))
	}
	if res[0].Error != "" || res[0].Version != "1.0.0" {
		t.Fatalf("第一个应成功: %+v", res[0])
	}
	if res[1].Error == "" {
		t.Fatalf("缺失插件应带错误: %+v", res[1])
	}
}

// fakeTrustedManager 记录市场是否走了「放宽未签名」安装路径。
type fakeTrustedManager struct {
	fakeManager
	origins []string
}

func (f *fakeTrustedManager) InstallTrusted(r io.Reader, origin string) (core.Provider, error) {
	f.origins = append(f.origins, origin)
	return f.fakeManager.Install(r)
}

// TestInstallManyUsesTrustedPath 市场安装应走 InstallTrusted（源码重打包未签名），
// 并如实标记 signed=false。
func TestInstallManyUsesTrustedPath(t *testing.T) {
	repo := fakeRepo{
		owner: "acme", repo: "mono", branch: "main",
		archive: makeZip(t, map[string]string{
			"mono-main/plugins/pa/plugin.yaml": pluginYAML("pa", "A", "1.0.0", "d"),
		}),
	}
	c := repo.client(t)
	mgr := &fakeTrustedManager{}
	res, err := c.InstallMany(context.Background(), mgr, srcOf("https://github.com/acme/mono"), []string{"pa"})
	if err != nil {
		t.Fatalf("InstallMany: %v", err)
	}
	if len(mgr.origins) != 1 || mgr.origins[0] != "https://github.com/acme/mono" {
		t.Fatalf("应通过 InstallTrusted 安装并带来源地址，实际 %v", mgr.origins)
	}
	if res[0].Error != "" {
		t.Fatalf("安装应成功: %+v", res[0])
	}
	if res[0].Signed {
		t.Fatalf("源码归档重打包的包应标记为未签名: %+v", res[0])
	}
}
