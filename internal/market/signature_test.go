// signature_test.go：market.Install 安装期签名校验（重打包后、落盘前）测试。
//
// 覆盖：签名仓库插件安装成功、未签名默认拒绝、篡改内容拒绝、
// 未启用校验时保持旧行为（兼容）。落盘闸门在 plugin.Manager.Install
// （internal/plugin/signature_test.go 已覆盖），此处验证市场侧先行验签。
package market

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hi-mr-wind/herald/internal/plugin"
)

// marketTestFiles 返回一个最小合法 declarative 插件的文件集合。
func marketTestFiles(id, version string) map[string]string {
	return map[string]string{
		"plugin.yaml": pluginYAML(id, "市场签名测试插件", version, "market 签名校验测试用") +
			"mode: outbound\npermissions:\n  http: true\n",
		"declarative.yaml": `request:
  method: POST
  url: "{{ .config.endpoint }}"
  body_template: '{"title": {{ json .msg.payload.title }}}'
response:
  success_when: "status >= 200 && status < 300"
`,
		"config.schema.json": `{"type":"object","required":["endpoint"],"properties":{"endpoint":{"type":"string"}}}`,
	}
}

// writeDir 把文件集合写进临时目录。
func writeDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// signedRepoArchive 构造「仓库归档」：把插件目录签名后包进 demo/ 顶层目录，
// mutate 可在签名后篡改/删减条目。返回归档字节与签名公钥。
func signedRepoArchive(t *testing.T, id, version string, sign bool, mutate func(map[string]string)) ([]byte, ed25519.PublicKey) {
	t.Helper()
	files := marketTestFiles(id, version)
	var pub ed25519.PublicKey
	entries := map[string]string{}
	if sign {
		var priv ed25519.PrivateKey
		pub, priv = plugin.GenerateKeyPair()
		pkg, err := plugin.BuildSignedPackage(writeDir(t, files), priv)
		if err != nil {
			t.Fatalf("BuildSignedPackage: %v", err)
		}
		entries = unzipEntries(t, pkg)
	} else {
		for k, v := range files {
			entries[k] = v
		}
	}
	if mutate != nil {
		mutate(entries)
	}
	wrapped := make(map[string]string, len(entries))
	for k, v := range entries {
		wrapped["demo/"+k] = v
	}
	return makeZip(t, wrapped), pub
}

// unzipEntries 把 zip 字节展开为 路径 → 内容。
func unzipEntries(t *testing.T, pkg []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(pkg), int64(len(pkg)))
	if err != nil {
		t.Fatalf("解 zip: %v", err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			_ = rc.Close()
			t.Fatal(err)
		}
		_ = rc.Close()
		out[f.Name] = buf.String()
	}
	return out
}

// signedManager 返回启用签名校验的真实 plugin.Manager（信任 pub）。
func signedManager(t *testing.T, pub ed25519.PublicKey, allowUnsigned bool) *plugin.Manager {
	t.Helper()
	ts := plugin.NewTrustStore()
	if err := ts.Add(pub, "market-test"); err != nil {
		t.Fatal(err)
	}
	mgr, err := plugin.NewManager(t.TempDir(), plugin.NewRegistry(), map[string]plugin.Runtime{},
		plugin.WithSignPolicy(&plugin.SignPolicy{Trusted: ts, AllowUnsigned: allowUnsigned}))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return mgr
}

// —— 市场安装期校验 ——

func TestMarketInstallSignedPlugin(t *testing.T) {
	archive, pub := signedRepoArchive(t, "signed-demo", "1.0.0", true, nil)
	repo := fakeRepo{owner: "acme", repo: "demo", branch: "main", archive: archive}
	mgr := signedManager(t, pub, false)

	res, err := repo.client(t).Install(t.Context(), mgr, srcOf("https://github.com/acme/demo"), "signed-demo")
	if err != nil {
		t.Fatalf("签名仓库插件应安装成功: %v", err)
	}
	if res.ID != "signed-demo" || res.Version != "1.0.0" || res.Updated {
		t.Fatalf("安装结果不对: %+v", res)
	}
}

func TestMarketInstallUnsignedRejected(t *testing.T) {
	archive, _ := signedRepoArchive(t, "unsigned-demo", "1.0.0", false, nil)
	repo := fakeRepo{owner: "acme", repo: "demo", branch: "main", archive: archive}
	trustKey, _ := plugin.GenerateKeyPair()
	mgr := signedManager(t, trustKey, false)

	_, err := repo.client(t).Install(t.Context(), mgr, srcOf("https://github.com/acme/demo"), "unsigned-demo")
	if err == nil || !errors.Is(err, plugin.ErrUnsigned) {
		t.Fatalf("未签名包应被拒绝（ErrUnsigned），实际: %v", err)
	}
	if got := mgr.List(); len(got) != 0 {
		t.Fatalf("被拒插件不应登记: %+v", got)
	}
}

func TestMarketInstallTamperedRejected(t *testing.T) {
	archive, pub := signedRepoArchive(t, "tamper-demo", "1.0.0", true, func(m map[string]string) {
		m["declarative.yaml"] = strings.Replace(m["declarative.yaml"], "POST", "PUT", 1) // 改一个字节语义
	})
	repo := fakeRepo{owner: "acme", repo: "demo", branch: "main", archive: archive}
	mgr := signedManager(t, pub, false)

	_, err := repo.client(t).Install(t.Context(), mgr, srcOf("https://github.com/acme/demo"), "tamper-demo")
	if err == nil || !errors.Is(err, plugin.ErrHashMismatch) {
		t.Fatalf("篡改包应被拒绝（ErrHashMismatch），实际: %v", err)
	}
}

func TestMarketInstallUntrustedKeyRejected(t *testing.T) {
	archive, _ := signedRepoArchive(t, "evil-demo", "1.0.0", true, nil)
	repo := fakeRepo{owner: "acme", repo: "demo", branch: "main", archive: archive}
	other, _ := plugin.GenerateKeyPair()
	mgr := signedManager(t, other, false) // 信任表里是另一把公钥

	_, err := repo.client(t).Install(t.Context(), mgr, srcOf("https://github.com/acme/demo"), "evil-demo")
	if err == nil || !errors.Is(err, plugin.ErrUntrustedKey) {
		t.Fatalf("不受信公钥应被拒绝（ErrUntrustedKey），实际: %v", err)
	}
}

func TestMarketInstallEscapeHatchAllowsUnsigned(t *testing.T) {
	archive, _ := signedRepoArchive(t, "valve-demo", "1.0.0", false, nil)
	repo := fakeRepo{owner: "acme", repo: "demo", branch: "main", archive: archive}
	trustKey, _ := plugin.GenerateKeyPair()
	mgr := signedManager(t, trustKey, true) // 逃生阀

	res, err := repo.client(t).Install(t.Context(), mgr, srcOf("https://github.com/acme/demo"), "valve-demo")
	if err != nil {
		t.Fatalf("逃生阀应放行未签名包: %v", err)
	}
	if res.ID != "valve-demo" {
		t.Fatalf("安装结果不对: %+v", res)
	}
}

// 未启用签名校验（WithSignPolicy(nil) / 测试桩）保持旧行为。
func TestMarketInstallNoPolicyKeepsLegacyBehavior(t *testing.T) {
	archive, _ := signedRepoArchive(t, "legacy-demo", "1.0.0", false, nil)
	repo := fakeRepo{owner: "acme", repo: "demo", branch: "main", archive: archive}
	mgr, err := plugin.NewManager(t.TempDir(), plugin.NewRegistry(), map[string]plugin.Runtime{},
		plugin.WithSignPolicy(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.client(t).Install(t.Context(), mgr, srcOf("https://github.com/acme/demo"), "legacy-demo"); err != nil {
		t.Fatalf("未启用校验时不应拒装: %v", err)
	}
	// fakeManager（无 SignPolicyHolder）也不受影响。
	archive2, _ := signedRepoArchive(t, "fake-demo", "1.0.0", false, nil)
	repo2 := fakeRepo{owner: "acme", repo: "demo", branch: "main", archive: archive2}
	if _, err := repo2.client(t).Install(t.Context(), &fakeManager{}, srcOf("https://github.com/acme/demo"), "fake-demo"); err != nil {
		t.Fatalf("测试桩路径不应受影响: %v", err)
	}
}
