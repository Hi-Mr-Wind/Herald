// signature_test.go：插件包签名（SIGNATURE / ed25519）的单元与集成测试。
//
// 覆盖：签名/验签往返、清单篡改（改一个字节/加一个文件/删一个文件）、
// SIGNATURE 本身被改、不受信公钥、未签名拒绝 + 逃生阀放行、
// Manager.Install 落盘闸门、plugesign 工具端到端、官方插件批量签名校验、
// 信任表加载与密钥文件往返。
package plugin

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// —— 测试基建 ——

// writePluginDir 把文件集合写进临时目录，返回目录路径。
func writePluginDir(t *testing.T, files map[string]string) string {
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

// signedPkg 用临时密钥对文件集合签名打包，返回 zip 字节与公钥。
func signedPkg(t *testing.T, files map[string]string) ([]byte, ed25519.PublicKey) {
	t.Helper()
	pub, priv := GenerateKeyPair()
	pkg, err := BuildSignedPackage(writePluginDir(t, files), priv)
	if err != nil {
		t.Fatalf("BuildSignedPackage: %v", err)
	}
	return pkg, pub
}

// trustOf 用给定公钥构造信任表策略。
func trustOf(pubs ...ed25519.PublicKey) *SignPolicy {
	ts := NewTrustStore()
	for _, pub := range pubs {
		_ = ts.Add(pub, "test-key")
	}
	return &SignPolicy{Trusted: ts}
}

// unzipMap 把 zip 字节展开为 路径 → 内容（测试篡改用）。
func unzipMap(t *testing.T, pkg []byte) map[string]string {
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

// mustErr 断言 err 命中哨兵 want。
func mustErr(t *testing.T, err error, want error, what string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s：应被拒绝，实际通过", what)
	}
	if !errors.Is(err, want) {
		t.Fatalf("%s：错误应命中 %v，实际: %v", what, want, err)
	}
}

// —— ① 签名/验签往返 ——

func TestSignatureRoundTrip(t *testing.T) {
	files := declarativeFiles("signed-demo", "1.0.0")
	pkg, pub := signedPkg(t, files)
	if err := VerifyPackage(pkg, trustOf(pub)); err != nil {
		t.Fatalf("合法签名包应通过校验: %v", err)
	}
}

// 单顶层目录布局（plugin.yaml 在 <top>/ 内）同样可验。
func TestSignatureRoundTripTopDirLayout(t *testing.T) {
	pub, priv := GenerateKeyPair()
	inner := writePluginDir(t, declarativeFiles("top-demo", "1.0.0"))
	signed, err := BuildSignedPackage(inner, priv)
	if err != nil {
		t.Fatal(err)
	}
	// 人为包一层顶层目录。
	wrapped := map[string]string{}
	for k, v := range unzipMap(t, signed) {
		wrapped["top-demo/"+k] = v
	}
	if err := VerifyPackage(mkZip(t, wrapped), trustOf(pub)); err != nil {
		t.Fatalf("单顶层目录布局应通过校验: %v", err)
	}
}

// —— ② 清单篡改：改一个字节 / 加一个文件 / 删一个文件 ——

func TestSignatureTamperOneByte(t *testing.T) {
	files := declarativeFiles("tamper-demo", "1.0.0")
	pkg, pub := signedPkg(t, files)
	m := unzipMap(t, pkg)
	m["plugin.yaml"] = strings.Replace(m["plugin.yaml"], "tamper-demo", "tamper-dem0", 1) // 改一个字节
	err := VerifyPackage(mkZip(t, m), trustOf(pub))
	mustErr(t, err, ErrHashMismatch, "改一个字节")
}

func TestSignatureAddedFile(t *testing.T) {
	pkg, pub := signedPkg(t, declarativeFiles("add-demo", "1.0.0"))
	m := unzipMap(t, pkg)
	m["evil.js"] = "console.log('extra')"
	mustErr(t, VerifyPackage(mkZip(t, m), trustOf(pub)), ErrHashMismatch, "加一个文件")
}

func TestSignatureRemovedFile(t *testing.T) {
	pkg, pub := signedPkg(t, declarativeFiles("del-demo", "1.0.0"))
	m := unzipMap(t, pkg)
	delete(m, "config.schema.json")
	mustErr(t, VerifyPackage(mkZip(t, m), trustOf(pub)), ErrHashMismatch, "删一个文件")
}

// —— ③ SIGNATURE 本身被改 / 签名伪造 ——

func TestSignatureManifestTampered(t *testing.T) {
	pkg, pub := signedPkg(t, declarativeFiles("mani-demo", "1.0.0"))
	m := unzipMap(t, pkg)
	var doc signatureDoc
	if err := json.Unmarshal([]byte(m[SignatureFile]), &doc); err != nil {
		t.Fatal(err)
	}
	// 改清单里一个哈希（仍 64 hex）→ 验签失败。
	doc.Files["plugin.yaml"] = strings.Repeat("00", 32)
	raw, _ := json.Marshal(doc)
	m[SignatureFile] = string(raw)
	mustErr(t, VerifyPackage(mkZip(t, m), trustOf(pub)), ErrBadSignature, "清单被改")
}

func TestSignatureForgedKeySwap(t *testing.T) {
	pkg, pub := signedPkg(t, declarativeFiles("swap-demo", "1.0.0"))
	m := unzipMap(t, pkg)
	// 把 SIGNATURE 的 public_key 换成另一把不受信的公钥：签名随之不匹配。
	other, _ := GenerateKeyPair()
	var doc signatureDoc
	if err := json.Unmarshal([]byte(m[SignatureFile]), &doc); err != nil {
		t.Fatal(err)
	}
	doc.PublicKey = FormatPublicKeyHex(other)
	raw, _ := json.Marshal(doc)
	m[SignatureFile] = string(raw)
	err := VerifyPackage(mkZip(t, m), trustOf(pub))
	mustErr(t, err, ErrBadSignature, "公钥被换")
}

// —— ④ 不受信公钥 ——

func TestSignatureUntrustedKey(t *testing.T) {
	pkg, _ := signedPkg(t, declarativeFiles("untrusted-demo", "1.0.0"))
	other, _ := GenerateKeyPair()
	mustErr(t, VerifyPackage(pkg, trustOf(other)), ErrUntrustedKey, "不受信公钥")
	// 空信任表同样拒。
	mustErr(t, VerifyPackage(pkg, &SignPolicy{Trusted: NewTrustStore()}), ErrUntrustedKey, "空信任表")
}

// —— ⑤ 未签名拒绝 + 逃生阀放行 ——

func TestSignatureUnsignedRejected(t *testing.T) {
	pkg := mkZip(t, declarativeFiles("unsigned-demo", "1.0.0"))
	mustErr(t, VerifyPackage(pkg, trustOf(mustPub(t))), ErrUnsigned, "未签名包")

	// 逃生阀：AllowUnsigned 放行未签名包。
	if err := VerifyPackage(pkg, &SignPolicy{Trusted: NewTrustStore(), AllowUnsigned: true}); err != nil {
		t.Fatalf("逃生阀应放行未签名包: %v", err)
	}
	// 逃生阀只放行未签名：签名被篡改的照拒。
	pub, priv := GenerateKeyPair()
	signed, err := BuildSignedPackage(writePluginDir(t, declarativeFiles("valve-demo", "1.0.0")), priv)
	if err != nil {
		t.Fatal(err)
	}
	m := unzipMap(t, signed)
	m["declarative.yaml"] += "# tampered\n"
	mustErr(t, VerifyPackage(mkZip(t, m), &SignPolicy{Trusted: trustOf(pub).Trusted, AllowUnsigned: true}),
		ErrHashMismatch, "逃生阀下的篡改包")
}

// mustPub 返回一把随机公钥（构造策略用）。
func mustPub(t *testing.T) ed25519.PublicKey {
	t.Helper()
	pub, _ := GenerateKeyPair()
	return pub
}

// —— ⑥ SIGNATURE 文件不合法 ——

func TestSignatureFileBad(t *testing.T) {
	pub, priv := GenerateKeyPair()
	base, err := BuildSignedPackage(writePluginDir(t, declarativeFiles("bad-demo", "1.0.0")), priv)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(mutate func(map[string]string)) []byte {
		m := unzipMap(t, base)
		if mutate != nil {
			mutate(m)
		}
		return mkZip(t, m)
	}
	pol := trustOf(pub)

	cases := []struct {
		name string
		mut  func(map[string]string)
	}{
		{"非法 JSON", func(m map[string]string) { m[SignatureFile] = "{not json" }},
		{"算法非 ed25519", func(m map[string]string) {
			var doc signatureDoc
			_ = json.Unmarshal([]byte(m[SignatureFile]), &doc)
			doc.Algorithm = "rsa"
			raw, _ := json.Marshal(doc)
			m[SignatureFile] = string(raw)
		}},
		{"公钥非法 hex", func(m map[string]string) {
			var doc signatureDoc
			_ = json.Unmarshal([]byte(m[SignatureFile]), &doc)
			doc.PublicKey = "zz"
			raw, _ := json.Marshal(doc)
			m[SignatureFile] = string(raw)
		}},
		{"签名长度不合法", func(m map[string]string) {
			var doc signatureDoc
			_ = json.Unmarshal([]byte(m[SignatureFile]), &doc)
			doc.Signature = "aabb"
			raw, _ := json.Marshal(doc)
			m[SignatureFile] = string(raw)
		}},
		{"files 为空", func(m map[string]string) {
			var doc signatureDoc
			_ = json.Unmarshal([]byte(m[SignatureFile]), &doc)
			doc.Files = map[string]string{}
			raw, _ := json.Marshal(doc)
			m[SignatureFile] = string(raw)
		}},
		{"清单含 SIGNATURE", func(m map[string]string) {
			var doc signatureDoc
			_ = json.Unmarshal([]byte(m[SignatureFile]), &doc)
			doc.Files[SignatureFile] = strings.Repeat("00", 32)
			raw, _ := json.Marshal(doc)
			m[SignatureFile] = string(raw)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mustErr(t, VerifyPackage(mk(tc.mut), pol), ErrBadSignatureFile, tc.name)
		})
	}
}

// —— ⑦ canonical JSON 稳定性 ——

func TestCanonicalFilesJSONStable(t *testing.T) {
	a := map[string]string{"b.yaml": "22", "a.yaml": "11", "c/d.js": "33"}
	b := map[string]string{"c/d.js": "33", "a.yaml": "11", "b.yaml": "22"}
	ja, err := canonicalFilesJSON(a)
	if err != nil {
		t.Fatal(err)
	}
	jb, err := canonicalFilesJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ja, jb) {
		t.Fatalf("canonical JSON 应与插入顺序无关:\n%s\n%s", ja, jb)
	}
	if want := `{"a.yaml":"11","b.yaml":"22","c/d.js":"33"}`; string(ja) != want {
		t.Fatalf("canonical JSON 形状不符:\ngot  %s\nwant %s", ja, want)
	}
	if strings.Contains(string(ja), " ") {
		t.Fatalf("canonical JSON 不应含空白: %s", ja)
	}
}

// —— ⑧ Manager.Install 落盘闸门 ——

func TestManagerInstallSignatureGate(t *testing.T) {
	pub, priv := GenerateKeyPair()
	files := declarativeFiles("gate-demo", "1.0.0")
	signed, err := BuildSignedPackage(writePluginDir(t, files), priv)
	if err != nil {
		t.Fatal(err)
	}
	unsigned := mkZip(t, files)
	tampered := func() []byte {
		m := unzipMap(t, signed)
		m["declarative.yaml"] = strings.Replace(m["declarative.yaml"], "POST", "PUT", 1)
		return mkZip(t, m)
	}()

	newMgr := func(pol *SignPolicy) (*Manager, *Registry, string) {
		root := t.TempDir()
		reg := NewRegistry()
		mgr, err := NewManager(root, reg, map[string]Runtime{}, WithSignPolicy(pol))
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		return mgr, reg, root
	}

	t.Run("签名包安装成功", func(t *testing.T) {
		mgr, reg, _ := newMgr(trustOf(pub))
		p, err := mgr.Install(bytes.NewReader(signed))
		if err != nil || p == nil {
			t.Fatalf("签名包应安装成功: p=%v err=%v", p, err)
		}
		if _, ok := reg.Get("gate-demo"); !ok {
			t.Fatal("安装后应注册进 Registry")
		}
	})

	t.Run("未签名拒绝且不落盘", func(t *testing.T) {
		mgr, _, root := newMgr(trustOf(pub))
		_, err := mgr.Install(bytes.NewReader(unsigned))
		mustErr(t, err, ErrUnsigned, "未签名安装")
		if _, statErr := os.Stat(filepath.Join(root, "gate-demo")); !os.IsNotExist(statErr) {
			t.Fatalf("被拒插件不应落盘: %v", statErr)
		}
	})

	t.Run("篡改包拒绝", func(t *testing.T) {
		mgr, _, _ := newMgr(trustOf(pub))
		_, err := mgr.Install(bytes.NewReader(tampered))
		mustErr(t, err, ErrHashMismatch, "篡改包安装")
	})

	t.Run("不受信公钥拒绝", func(t *testing.T) {
		mgr, _, _ := newMgr(trustOf(mustPub(t)))
		_, err := mgr.Install(bytes.NewReader(signed))
		mustErr(t, err, ErrUntrustedKey, "不受信公钥安装")
	})

	t.Run("逃生阀放行未签名", func(t *testing.T) {
		mgr, reg, _ := newMgr(&SignPolicy{Trusted: trustOf(pub).Trusted, AllowUnsigned: true})
		p, err := mgr.Install(bytes.NewReader(unsigned))
		if err != nil || p == nil {
			t.Fatalf("逃生阀应放行未签名包: %v", err)
		}
		if _, ok := reg.Get("gate-demo"); !ok {
			t.Fatal("逃生阀安装后应注册进 Registry")
		}
	})

	t.Run("未配置策略不校验（兼容形态）", func(t *testing.T) {
		mgr, _, _ := newMgr(nil)
		if _, err := mgr.Install(bytes.NewReader(unsigned)); err != nil {
			t.Fatalf("nil 策略应保持旧行为: %v", err)
		}
	})
}

// —— ⑨ plugesign 工具端到端：打包签名 → 安装 → 加载成功 ——

func TestPlugesignToolEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("PATH 中无 go 工具链，跳过 plugesign 端到端")
	}
	files := declarativeFiles("tooled-demo", "1.0.0")
	dir := writePluginDir(t, files)
	keyDir := t.TempDir()
	keyPath := filepath.Join(keyDir, "dev.key")
	pub, priv := GenerateKeyPair()
	if err := SavePrivateKey(keyPath, priv); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(keyDir, "tooled-demo.heraldplugin")

	cmd := exec.Command("go", "run", "../../cmd/plugesign", "-key", keyPath, "-out", out, dir)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("plugesign 运行失败: %v\n%s", err, b)
	}
	pkg, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读产物: %v", err)
	}
	if err := VerifyPackage(pkg, trustOf(pub)); err != nil {
		t.Fatalf("plugesign 产物应通过校验: %v", err)
	}

	// 安装 → 加载成功（注册表可取回，版本正确）。
	mgr, reg, _ := func() (*Manager, *Registry, string) {
		root := t.TempDir()
		reg := NewRegistry()
		mgr, err := NewManager(root, reg, map[string]Runtime{}, WithSignPolicy(trustOf(pub)))
		if err != nil {
			t.Fatalf("NewManager: %v", err)
		}
		return mgr, reg, root
	}()
	p, err := mgr.Install(bytes.NewReader(pkg))
	if err != nil {
		t.Fatalf("安装 plugesign 产物失败: %v", err)
	}
	if p.ID() != "tooled-demo" || p.Version() != "1.0.0" {
		t.Fatalf("加载结果不对: id=%s version=%s", p.ID(), p.Version())
	}
	if got, ok := reg.Get("tooled-demo"); !ok || got.Version() != "1.0.0" {
		t.Fatalf("Registry 未取回已安装插件: ok=%v got=%v", ok, got)
	}
}

// —— ⑩ 官方插件批量签名校验（plugins/ 下 10 个）——

// TestOfficialPluginsSignAndVerify 对 plugins/ 逐个打包签名并验签（往返）。
// dist-plugins/ 与 keys/official.pub 存在时，额外校验真实产物（跳过即未生成）。
func TestOfficialPluginsSignAndVerify(t *testing.T) {
	const pluginsDir = "../../plugins"
	entries, err := os.ReadDir(pluginsDir)
	if err != nil {
		t.Fatalf("读取官方插件目录: %v", err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) != 10 {
		t.Fatalf("官方插件应为 10 个，实际 %d: %v", len(names), names)
	}

	pub, priv := GenerateKeyPair()
	pol := trustOf(pub)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			pkg, err := BuildSignedPackage(filepath.Join(pluginsDir, name), priv)
			if err != nil {
				t.Fatalf("批量签名 %s: %v", name, err)
			}
			if err := VerifyPackage(pkg, pol); err != nil {
				t.Fatalf("批量签名校验 %s: %v", name, err)
			}
			// 篡改一个字节必拒（抽查防护有效性）。
			m := unzipMap(t, pkg)
			for k := range m {
				if k != SignatureFile {
					m[k] = m[k] + " "
					break
				}
			}
			mustErr(t, VerifyPackage(mkZip(t, m), pol), ErrHashMismatch, name+" 篡改")
		})
	}

	// 真实产物（gitignore）：发布脚本产出 dist/<version>/plugins，历史约定为 dist-plugins/。
	// 两者都没有时跳过——干净克隆上默认不跑这条发布门禁。
	dist := findPluginDist()
	officialPub := "../../keys/official.pub"
	if dist == "" {
		t.Skip("未找到已签名插件产物（dist-plugins/ 或 dist/*/plugins），跳过真实产物校验")
	}
	if _, err := os.Stat(officialPub); err != nil {
		t.Skip("keys/official.pub 不存在，跳过真实产物校验")
	}
	ts, err := LoadTrustStore(officialPub, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		t.Run("dist/"+name, func(t *testing.T) {
			pkg, err := os.ReadFile(filepath.Join(dist, name+".heraldplugin"))
			if err != nil {
				t.Fatalf("读取产物: %v", err)
			}
			if err := VerifyPackage(pkg, &SignPolicy{Trusted: ts}); err != nil {
				t.Fatalf("官方产物校验 %s: %v", name, err)
			}
		})
	}
}

// —— ⑪ 信任表加载 ——

func TestTrustStoreLoad(t *testing.T) {
	dir := t.TempDir()
	pub1, priv1 := GenerateKeyPair()
	pub2, priv2 := GenerateKeyPair()
	_ = priv1
	_ = priv2
	if err := SavePublicKey(filepath.Join(dir, "official.pub"), pub1); err != nil {
		t.Fatal(err)
	}
	trusted := filepath.Join(dir, "trusted")
	if err := os.MkdirAll(trusted, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := SavePublicKey(filepath.Join(trusted, "acme.pub"), pub2); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trusted, "ignore.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	ts, err := LoadTrustStore(filepath.Join(dir, "official.pub"), trusted)
	if err != nil {
		t.Fatalf("LoadTrustStore: %v", err)
	}
	if ts.Len() != 2 || !ts.Contains(pub1) || !ts.Contains(pub2) {
		t.Fatalf("信任表应含官方 + 第三方两把公钥: len=%d", ts.Len())
	}

	// 官方公钥缺失 → 报错（fail closed）。
	if _, err := LoadTrustStore(filepath.Join(dir, "missing.pub"), trusted); err == nil {
		t.Fatal("官方公钥缺失应报错")
	}
	// 公钥文件损坏 → 报错。
	if err := os.WriteFile(filepath.Join(trusted, "broken.pub"), []byte("zz"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTrustStore(filepath.Join(dir, "official.pub"), trusted); err == nil {
		t.Fatal("损坏的第三方公钥应报错")
	}
}

// —— ⑫ 密钥文件往返 ——

func TestKeyFileRoundTrip(t *testing.T) {
	pub, priv := GenerateKeyPair()
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "dev.key")
	pubPath := filepath.Join(dir, "official.pub")
	if err := SavePrivateKey(keyPath, priv); err != nil {
		t.Fatal(err)
	}
	if err := SavePublicKey(pubPath, pub); err != nil {
		t.Fatal(err)
	}
	gotPriv, err := LoadPrivateKey(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !gotPriv.Equal(priv) {
		t.Fatal("私钥往返不一致")
	}
	gotPub, err := LoadPublicKey(pubPath)
	if err != nil {
		t.Fatal(err)
	}
	if !gotPub.Equal(pub) {
		t.Fatal("公钥往返不一致")
	}
	// seed 形式（64 hex）也可解析出同一把私钥。
	seedHex := hex.EncodeToString(priv.Seed())
	fromSeed, err := ParsePrivateKeyHex(seedHex)
	if err != nil || !fromSeed.Equal(priv) {
		t.Fatalf("seed 解析失败: %v", err)
	}
}

// —— ⑬ DefaultSignPolicy（工作目录 keys/ + 逃生阀环境变量）——

func TestDefaultSignPolicy(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	// 无 keys/official.pub：不启用校验。
	pol, err := DefaultSignPolicy()
	if err != nil || pol != nil {
		t.Fatalf("无 keys/ 时应返回 nil 策略: pol=%v err=%v", pol, err)
	}

	// 有 keys/official.pub：强制校验；逃生阀环境变量生效。
	pub, _ := GenerateKeyPair()
	if err := os.MkdirAll(filepath.Join(dir, "keys", "trusted"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := SavePublicKey(filepath.Join(dir, "keys", "official.pub"), pub); err != nil {
		t.Fatal(err)
	}
	pol, err = DefaultSignPolicy()
	if err != nil || pol == nil {
		t.Fatalf("有 keys/ 时应启用校验: pol=%v err=%v", pol, err)
	}
	if pol.AllowUnsigned || !pol.Trusted.Contains(pub) {
		t.Fatalf("默认策略应强制校验且信任官方公钥: %+v", pol)
	}

	t.Setenv("HERALD_ALLOW_UNSIGNED_PLUGINS", "true")
	pol, err = DefaultSignPolicy()
	if err != nil || pol == nil || !pol.AllowUnsigned {
		t.Fatalf("逃生阀环境变量应生效: pol=%v err=%v", pol, err)
	}

	// 公钥损坏 → fail closed。
	if err := os.WriteFile(filepath.Join(dir, "keys", "official.pub"), []byte("zz"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := DefaultSignPolicy(); err == nil {
		t.Fatal("损坏的官方公钥应报错")
	}
}

// findPluginDist 定位已签名的插件产物目录：HERALD_PLUGIN_DIST > dist-plugins/ > dist/<版本>/plugins。
func findPluginDist() string {
	if p := os.Getenv("HERALD_PLUGIN_DIST"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if _, err := os.Stat("../../dist-plugins"); err == nil {
		return "../../dist-plugins"
	}
	matches, _ := filepath.Glob("../../dist/*/plugins")
	if len(matches) == 0 {
		return ""
	}
	sort.Strings(matches)
	return matches[len(matches)-1]
}
