// 插件包签名：.heraldplugin（zip）内的 SIGNATURE 文件（ed25519）与安装期校验。
//
// 签名格式（包内 SIGNATURE 文件，JSON）：
//
//		{
//		  "algorithm": "ed25519",
//		  "public_key": "<64 hex>",
//		  "signature": "<128 hex>",
//		  "files": { "<相对路径>": "<sha256hex>", ... }
//		}
//
//	  - files 覆盖包内除 SIGNATURE 外全部文件的内容 sha256（路径相对插件根，/ 分隔）；
//	  - signature 覆盖 files 清单的 canonical JSON：RFC 8259 紧凑序列化、键按字节序
//	    升序、字符串不做 HTML 转义、结尾无换行（canonicalFilesJSON）；
//	  - 由于清单逐文件比对哈希，改一个字节 / 增一个文件 / 删一个文件都会被拒；
//	  - public_key 自声明，但必须命中信任表（keys/official.pub + keys/trusted/*.pub）
//	    才被信任——信任锚在运维放置的公钥表，不在包内。
//
// 签名只覆盖文件内容（不覆盖 zip 元数据），因此市场重打包（换压缩/条目顺序）
// 不破坏签名，同一份签名包可经市场安装。
package plugin

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// 插件包签名常量。
const (
	// SignatureFile 是插件包内的签名文件名（位于插件根，不参与哈希清单）。
	SignatureFile = "SIGNATURE"

	// AlgorithmEd25519 是当前唯一接受的签名算法。
	AlgorithmEd25519 = "ed25519"

	// maxSignatureBytes 是 SIGNATURE 文件大小上限
	// （200 条目清单约 20KB，留足余量；zip 炸弹防护沿用既有上限）。
	maxSignatureBytes = 256 << 10
)

// 签名校验的哨兵错误：安装拒绝时用 errors.Is 可分辨原因。
var (
	// ErrUnsigned 表示插件包缺少 SIGNATURE（未签名）。
	ErrUnsigned = errors.New("未签名：插件包缺少 SIGNATURE 文件")
	// ErrBadSignatureFile 表示 SIGNATURE 文件本身不合法（JSON/hex/算法/清单形状）。
	ErrBadSignatureFile = errors.New("SIGNATURE 文件不合法")
	// ErrBadSignature 表示 ed25519 验签失败（清单被改或签名伪造）。
	ErrBadSignature = errors.New("签名校验失败：签名与清单不匹配")
	// ErrHashMismatch 表示包内文件与清单不符（内容被改/文件增删）。
	ErrHashMismatch = errors.New("文件哈希与清单不符（插件包被篡改）")
	// ErrUntrustedKey 表示签名公钥不在信任表内。
	ErrUntrustedKey = errors.New("签名公钥不在信任表中（不受信）")
)

// signatureDoc 是 SIGNATURE 文件的解析结构。
type signatureDoc struct {
	Algorithm string            `json:"algorithm"`
	PublicKey string            `json:"public_key"`
	Signature string            `json:"signature"`
	Files     map[string]string `json:"files"`
}

// —— 密钥生成与文件读写 ——

// GenerateKeyPair 生成一对 ed25519 密钥（随机源失败视为不可恢复，直接 panic）。
func GenerateKeyPair() (ed25519.PublicKey, ed25519.PrivateKey) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic("plugin: 生成 ed25519 密钥失败: " + err.Error())
	}
	return pub, priv
}

// FormatPrivateKeyHex 把 ed25519 私钥编码为 128 hex（64 字节完整私钥）。
func FormatPrivateKeyHex(priv ed25519.PrivateKey) string {
	return hex.EncodeToString(priv)
}

// FormatPublicKeyHex 把 ed25519 公钥编码为 64 hex（32 字节）。
func FormatPublicKeyHex(pub ed25519.PublicKey) string {
	return hex.EncodeToString(pub)
}

// ParsePrivateKeyHex 解析 hex 私钥：64 hex = 32 字节 seed（展开为完整私钥）、
// 128 hex = 64 字节完整私钥。容忍首尾空白/换行。
func ParsePrivateKeyHex(s string) (ed25519.PrivateKey, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, fmt.Errorf("私钥不是合法 hex: %w", err)
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(raw), nil
	default:
		return nil, fmt.Errorf("私钥 hex 解出 %d 字节：应为 %d 字节 seed 或 %d 字节私钥",
			len(raw), ed25519.SeedSize, ed25519.PrivateKeySize)
	}
}

// ParsePublicKeyHex 解析 hex 公钥（64 hex = 32 字节）。容忍首尾空白/换行。
func ParsePublicKeyHex(s string) (ed25519.PublicKey, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, fmt.Errorf("公钥不是合法 hex: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("公钥 hex 解出 %d 字节：应为 %d 字节", len(raw), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(raw), nil
}

// LoadPrivateKey 读取单行 hex 私钥文件（见 ParsePrivateKeyHex）。
func LoadPrivateKey(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取私钥文件 %s: %w", path, err)
	}
	key, err := ParsePrivateKeyHex(string(b))
	if err != nil {
		return nil, fmt.Errorf("私钥文件 %s: %w", path, err)
	}
	return key, nil
}

// LoadPublicKey 读取单行 hex 公钥文件（见 ParsePublicKeyHex）。
func LoadPublicKey(path string) (ed25519.PublicKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取公钥文件 %s: %w", path, err)
	}
	key, err := ParsePublicKeyHex(string(b))
	if err != nil {
		return nil, fmt.Errorf("公钥文件 %s: %w", path, err)
	}
	return key, nil
}

// SavePrivateKey 写单行 hex 私钥文件（0600）。
func SavePrivateKey(path string, priv ed25519.PrivateKey) error {
	if len(priv) != ed25519.PrivateKeySize {
		return errors.New("私钥长度不合法（应为 ed25519 64 字节私钥）")
	}
	if err := os.WriteFile(path, []byte(FormatPrivateKeyHex(priv)+"\n"), 0o600); err != nil {
		return fmt.Errorf("写入私钥文件 %s: %w", path, err)
	}
	return nil
}

// SavePublicKey 写单行 hex 公钥文件（0644）。
func SavePublicKey(path string, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize {
		return errors.New("公钥长度不合法（应为 ed25519 32 字节公钥）")
	}
	if err := os.WriteFile(path, []byte(FormatPublicKeyHex(pub)+"\n"), 0o644); err != nil {
		return fmt.Errorf("写入公钥文件 %s: %w", path, err)
	}
	return nil
}

// —— 信任表 ——

// TrustStore 是插件签名的信任公钥表：官方公钥（keys/official.pub）+
// 运维放置的第三方公钥（keys/trusted/<name>.pub）。启动时加载，变更需重启生效。
type TrustStore struct {
	keys map[[ed25519.PublicKeySize]byte]string // 公钥 → 来源标签
}

// NewTrustStore 返回空信任表（可用 Add/AddHex 填充，测试与自定义部署用）。
func NewTrustStore() *TrustStore {
	return &TrustStore{keys: map[[ed25519.PublicKeySize]byte]string{}}
}

// Add 登记一把公钥（32 字节）；同一公钥重复登记视为配置错误。
func (t *TrustStore) Add(pub ed25519.PublicKey, label string) error {
	if t == nil {
		return errors.New("信任表未初始化")
	}
	if len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("公钥长度不合法：%d 字节", len(pub))
	}
	var k [ed25519.PublicKeySize]byte
	copy(k[:], pub)
	if prev, dup := t.keys[k]; dup {
		return fmt.Errorf("公钥 %s 重复登记（已登记为 %q，又以 %q 登记）",
			FormatPublicKeyHex(pub), prev, label)
	}
	t.keys[k] = label
	return nil
}

// AddHex 登记一把 hex 公钥。
func (t *TrustStore) AddHex(hexKey, label string) error {
	pub, err := ParsePublicKeyHex(hexKey)
	if err != nil {
		return err
	}
	return t.Add(pub, label)
}

// Contains 判断公钥是否在信任表内（nil 表 = 不信任任何公钥）。
func (t *TrustStore) Contains(pub ed25519.PublicKey) bool {
	if t == nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	var k [ed25519.PublicKeySize]byte
	copy(k[:], pub)
	_, ok := t.keys[k]
	return ok
}

// Len 返回信任表中的公钥数。
func (t *TrustStore) Len() int {
	if t == nil {
		return 0
	}
	return len(t.keys)
}

// LoadTrustStore 加载信任表：
//
//	officialPubPath 官方公钥（单行 hex，必须存在）
//	trustedDir      第三方公钥目录（每个 <name>.pub，目录可缺失；其余文件忽略）
//
// 公钥文件损坏一律报错（fail closed）；同一公钥在多处出现报配置错误。
func LoadTrustStore(officialPubPath, trustedDir string) (*TrustStore, error) {
	t := NewTrustStore()
	pub, err := LoadPublicKey(officialPubPath)
	if err != nil {
		return nil, err
	}
	if err := t.Add(pub, "official:"+filepath.Base(officialPubPath)); err != nil {
		return nil, fmt.Errorf("%s: %w", officialPubPath, err)
	}
	entries, err := os.ReadDir(trustedDir)
	if err != nil {
		if os.IsNotExist(err) {
			return t, nil // 无第三方公钥目录：仅信任官方
		}
		return nil, fmt.Errorf("读取信任表目录 %s: %w", trustedDir, err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".pub") {
			continue
		}
		p := filepath.Join(trustedDir, e.Name())
		key, err := LoadPublicKey(p)
		if err != nil {
			return nil, err
		}
		if err := t.Add(key, "trusted:"+e.Name()); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
	}
	return t, nil
}

// SignPolicy 是插件包签名校验策略（Manager 选项）。
type SignPolicy struct {
	// Trusted 是信任公钥表；nil 时任何签名都不受信（fail closed）。
	Trusted *TrustStore
	// AllowUnsigned 是逃生阀：放行未签名包（签名包仍照常校验）。
	// 对应环境变量 HERALD_ALLOW_UNSIGNED_PLUGINS（见 DefaultSignPolicy）。
	AllowUnsigned bool
}

// DefaultSignPolicy 从进程工作目录装载默认信任链（部署形态）：
//
//	keys/official.pub   官方公钥（单行 hex）
//	keys/trusted/*.pub  第三方公钥（运维放置）
//
// keys/official.pub 不存在时返回 (nil, nil)——不启用签名校验（开发/测试形态，
// 与历史行为兼容）；存在即强制校验：未签名包默认拒绝，除非环境变量
// HERALD_ALLOW_UNSIGNED_PLUGINS 为 true/1（逃生阀）。公钥文件损坏视为致命错误。
func DefaultSignPolicy() (*SignPolicy, error) {
	const official = "keys/official.pub"
	if _, err := os.Stat(official); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("读取 %s: %w", official, err)
	}
	ts, err := LoadTrustStore(official, "keys/trusted")
	if err != nil {
		return nil, fmt.Errorf("加载插件签名信任表: %w", err)
	}
	return &SignPolicy{Trusted: ts, AllowUnsigned: envBool("HERALD_ALLOW_UNSIGNED_PLUGINS")}, nil
}

// envBool 解析环境变量布尔值（strconv.ParseBool 语义；未设/非法 = false）。
func envBool(name string) bool {
	v, err := strconv.ParseBool(strings.TrimSpace(os.Getenv(name)))
	return err == nil && v
}

// —— canonical JSON ——

// canonicalFilesJSON 生成签名消息 = files 清单的 canonical JSON：
// RFC 8259 紧凑序列化（无空白）、键按字节序升序、字符串不做 HTML 转义、结尾无换行。
// 签名与校验两侧都必须经由本函数构造消息，第三方实现按此规格对齐。
func canonicalFilesJSON(files map[string]string) ([]byte, error) {
	if files == nil {
		files = map[string]string{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(files); err != nil {
		return nil, fmt.Errorf("清单 canonical JSON 编码: %w", err)
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// —— 打包签名 ——

// BuildSignedPackage 把插件目录打成带 SIGNATURE 的根布局 .heraldplugin（zip 字节）：
// 目录内全部文件入包（跳过根部旧 SIGNATURE 与 .disabled 标记），逐文件流式
// sha256 构造清单，ed25519 签名后写入 SIGNATURE。沿用安装上限（单文件 4MB /
// 200 条目 / 总量 8MB），产物必然能通过安装侧的解压防护。
func BuildSignedPackage(dir string, priv ed25519.PrivateKey) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("签名私钥长度不合法（应为 ed25519 64 字节私钥）")
	}
	files, err := collectPluginFiles(dir)
	if err != nil {
		return nil, err
	}

	// 逐文件流式哈希（不整包载入内存）。
	hashes := make(map[string]string, len(files))
	names := make([]string, 0, len(files))
	for rel := range files {
		names = append(names, rel)
	}
	sort.Strings(names)
	var total int64
	for _, rel := range names {
		sum, n, err := hashFile(files[rel])
		if err != nil {
			return nil, err
		}
		total += n
		if total > maxZipTotalBytes {
			return nil, fmt.Errorf("插件目录总量超过 %d 字节上限", maxZipTotalBytes)
		}
		hashes[rel] = sum
	}

	msg, err := canonicalFilesJSON(hashes)
	if err != nil {
		return nil, err
	}
	doc := signatureDoc{
		Algorithm: AlgorithmEd25519,
		PublicKey: FormatPublicKeyHex(priv.Public().(ed25519.PublicKey)),
		Signature: hex.EncodeToString(ed25519.Sign(priv, msg)),
		Files:     hashes,
	}
	sigJSON, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("编码 SIGNATURE: %w", err)
	}

	buf := &bytes.Buffer{}
	zw := zip.NewWriter(buf)
	for _, rel := range names {
		if err := writeZipFile(zw, rel, files[rel]); err != nil {
			return nil, err
		}
	}
	w, err := zw.Create(SignatureFile)
	if err != nil {
		return nil, fmt.Errorf("写入 %s: %w", SignatureFile, err)
	}
	if _, err := w.Write(append(sigJSON, '\n')); err != nil {
		return nil, fmt.Errorf("写入 %s: %w", SignatureFile, err)
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("关闭插件包: %w", err)
	}
	return buf.Bytes(), nil
}

// collectPluginFiles 收集插件目录下的全部普通文件（rel slash 路径 → 绝对路径）：
// 跳过根部 SIGNATURE/.disabled（安装期产物）；拒绝符号链接；套用包体上限。
func collectPluginFiles(dir string) (map[string]string, error) {
	st, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("读取插件目录 %s: %w", dir, err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("插件目录 %s 不是目录", dir)
	}
	out := map[string]string{}
	var total int64
	err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			return nil
		}
		if rel == SignatureFile || rel == disabledMarker {
			return nil // 重签名/安装期标记不入包
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("插件目录含符号链接 %q：已拒绝", rel)
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("读取文件信息 %s: %w", rel, err)
		}
		if info.Size() > maxZipFileBytes {
			return fmt.Errorf("插件文件 %q 超过 %d 字节上限", rel, maxZipFileBytes)
		}
		if _, dup := out[rel]; dup {
			return fmt.Errorf("插件文件 %q 重复", rel)
		}
		if len(out) >= maxZipFiles {
			return fmt.Errorf("插件文件数超过 %d 上限", maxZipFiles)
		}
		total += info.Size()
		if total > maxZipTotalBytes {
			return fmt.Errorf("插件目录总量超过 %d 字节上限", maxZipTotalBytes)
		}
		out[rel] = p
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("扫描插件目录 %s: %w", dir, err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("插件目录 %s 为空", dir)
	}
	return out, nil
}

// hashFile 流式计算文件 sha256（hex），返回摘要与字节数。
func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, fmt.Errorf("打开文件 %s: %w", path, err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxZipFileBytes+1))
	if err != nil {
		return "", 0, fmt.Errorf("读取文件 %s: %w", path, err)
	}
	if n > maxZipFileBytes {
		return "", 0, fmt.Errorf("文件 %s 超过 %d 字节上限", path, maxZipFileBytes)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// writeZipFile 把单个文件写入 zip（流式拷贝）。
func writeZipFile(zw *zip.Writer, rel, abs string) error {
	w, err := zw.Create(rel)
	if err != nil {
		return fmt.Errorf("写入插件包条目 %s: %w", rel, err)
	}
	f, err := os.Open(abs)
	if err != nil {
		return fmt.Errorf("打开文件 %s: %w", abs, err)
	}
	defer f.Close()
	if _, err := io.Copy(w, io.LimitReader(f, maxZipFileBytes+1)); err != nil {
		return fmt.Errorf("写入插件包条目 %s: %w", rel, err)
	}
	return nil
}

// —— 安装期校验 ——

// VerifyPackage 校验 .heraldplugin（zip 字节）的签名与文件清单（安装期唯一落盘闸门）：
//  1. 读取并解析 SIGNATURE（缺失 = 未签名；AllowUnsigned 时放行）；
//  2. ed25519 验签（签名覆盖 files 清单的 canonical JSON）；
//  3. 清单逐项核对包内文件的流式 sha256 —— 内容改动 / 文件增删都会被拒；
//  4. 签名公钥必须命中信任表（官方 + 第三方）。
//
// HasSignature 报告插件包是否带 SIGNATURE 文件（只判断存在性，不校验内容）。
func HasSignature(pkg []byte) bool {
	zr, err := zip.NewReader(bytes.NewReader(pkg), int64(len(pkg)))
	if err != nil {
		return false
	}
	for _, f := range zr.File {
		if f.Name == SignatureFile {
			return true
		}
	}
	return false
}

// pol 为 nil 时不校验（开发/测试形态）；校验失败返回可 errors.Is 的哨兵错误，
// 文案含具体原因（未签名 / 哈希不符 / 不受信公钥 …）。
func VerifyPackage(pkg []byte, pol *SignPolicy) error {
	if pol == nil {
		return nil // 未启用签名校验
	}
	zr, err := zip.NewReader(bytes.NewReader(pkg), int64(len(pkg)))
	if err != nil {
		return fmt.Errorf("%w: 不是合法的 .heraldplugin（zip）: %v", ErrBadSignatureFile, err)
	}

	// 收集文件条目（跳过目录），路径安全校验 + 重复条目拒绝。
	entries := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			continue
		}
		rel, err := safeZipPath(f.Name)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrBadSignatureFile, err)
		}
		if _, dup := entries[rel]; dup {
			return fmt.Errorf("%w: 包内条目 %q 重复", ErrHashMismatch, rel)
		}
		entries[rel] = f
	}

	// 内容根前缀：plugin.yaml 在根 → ""；包在单层目录 → "<top>/"。
	prefix, err := zipRootPrefix(entries)
	if err != nil {
		return err
	}

	// ① SIGNATURE：缺失 = 未签名（逃生阀放行）。
	sigEntry := prefix + SignatureFile
	sigFile, ok := entries[sigEntry]
	if !ok {
		if pol.AllowUnsigned {
			return nil
		}
		return ErrUnsigned
	}
	doc, pub, sig, err := parseSignature(sigFile)
	if err != nil {
		return err
	}

	// ② 验签：消息 = files 清单的 canonical JSON。
	msg, err := canonicalFilesJSON(doc.Files)
	if err != nil {
		return err
	}
	if !ed25519.Verify(pub, msg, sig) {
		return ErrBadSignature
	}

	// ③ 清单逐项核对（防篡改/增删）：双向比对，流式哈希。
	for _, rel := range sortedKeys(doc.Files) {
		want := strings.ToLower(doc.Files[rel])
		f, ok := entries[prefix+rel]
		if !ok {
			return fmt.Errorf("%w: 清单文件 %q 在包内缺失（文件被删？）", ErrHashMismatch, rel)
		}
		got, err := hashZipEntry(f)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("%w: 文件 %q 内容与清单不符（内容被改？）", ErrHashMismatch, rel)
		}
	}
	for rel := range entries {
		if rel == sigEntry {
			continue
		}
		inner := strings.TrimPrefix(rel, prefix)
		if _, ok := doc.Files[inner]; !ok {
			return fmt.Errorf("%w: 文件 %q 未列入清单（文件被增？）", ErrHashMismatch, inner)
		}
	}

	// ④ 信任表：公钥自声明，命中信任锚才可信。
	if !pol.Trusted.Contains(pub) {
		return fmt.Errorf("%w: %s（如确属可信发布方，把公钥放入 keys/trusted/ 后重启）",
			ErrUntrustedKey, doc.PublicKey)
	}
	return nil
}

// parseSignature 解析并形状校验 SIGNATURE 条目，返回清单、公钥与签名。
func parseSignature(f *zip.File) (*signatureDoc, ed25519.PublicKey, []byte, error) {
	if f.UncompressedSize64 > maxSignatureBytes {
		return nil, nil, nil, fmt.Errorf("%w: %s 超过 %d 字节上限", ErrBadSignatureFile, SignatureFile, maxSignatureBytes)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: 打开 %s: %v", ErrBadSignatureFile, SignatureFile, err)
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, maxSignatureBytes+1))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: 读取 %s: %v", ErrBadSignatureFile, SignatureFile, err)
	}
	if len(raw) > maxSignatureBytes {
		return nil, nil, nil, fmt.Errorf("%w: %s 超过 %d 字节上限", ErrBadSignatureFile, SignatureFile, maxSignatureBytes)
	}
	var doc signatureDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, nil, fmt.Errorf("%w: %s 不是合法 JSON: %v", ErrBadSignatureFile, SignatureFile, err)
	}
	if doc.Algorithm != AlgorithmEd25519 {
		return nil, nil, nil, fmt.Errorf("%w: 不支持的算法 %q（仅支持 %s）", ErrBadSignatureFile, doc.Algorithm, AlgorithmEd25519)
	}
	pub, err := ParsePublicKeyHex(doc.PublicKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: %v", ErrBadSignatureFile, err)
	}
	sig, err := hex.DecodeString(strings.TrimSpace(doc.Signature))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: signature 不是合法 hex: %v", ErrBadSignatureFile, err)
	}
	if len(sig) != ed25519.SignatureSize {
		return nil, nil, nil, fmt.Errorf("%w: signature 解出 %d 字节：应为 %d 字节",
			ErrBadSignatureFile, len(sig), ed25519.SignatureSize)
	}
	if len(doc.Files) == 0 {
		return nil, nil, nil, fmt.Errorf("%w: files 清单不能为空", ErrBadSignatureFile)
	}
	for rel, sum := range doc.Files {
		if rel == SignatureFile {
			return nil, nil, nil, fmt.Errorf("%w: %s 不得列入 files 清单", ErrBadSignatureFile, SignatureFile)
		}
		if _, err := safeZipPath(rel); err != nil {
			return nil, nil, nil, fmt.Errorf("%w: 清单路径 %q 不合法", ErrBadSignatureFile, rel)
		}
		if len(strings.TrimSpace(sum)) != sha256.Size*2 {
			return nil, nil, nil, fmt.Errorf("%w: 清单文件 %q 的哈希长度不合法", ErrBadSignatureFile, rel)
		}
		if _, err := hex.DecodeString(strings.TrimSpace(sum)); err != nil {
			return nil, nil, nil, fmt.Errorf("%w: 清单文件 %q 的哈希不是合法 hex", ErrBadSignatureFile, rel)
		}
	}
	return &doc, pub, sig, nil
}

// zipRootPrefix 确定 zip 内插件内容根的前缀（与解压侧 normalizePluginRoot 一致）：
// plugin.yaml 在根 → ""；仅在单个顶层目录内 → "<top>/"。
func zipRootPrefix(entries map[string]*zip.File) (string, error) {
	if _, ok := entries[manifestFile]; ok {
		return "", nil
	}
	found := map[string]bool{}
	for rel := range entries {
		parts := strings.SplitN(rel, "/", 2)
		if len(parts) == 2 && parts[1] == manifestFile {
			found[parts[0]] = true
		}
	}
	switch len(found) {
	case 1:
		for top := range found {
			return top + "/", nil
		}
	case 0:
		return "", fmt.Errorf("插件包缺少 %s（应在根目录或唯一顶层目录内）", manifestFile)
	default:
		return "", fmt.Errorf("插件包多个顶层目录都含 %s，无法确定内容根", manifestFile)
	}
	return "", nil
}

// hashZipEntry 流式计算 zip 条目内容 sha256（hex）。
func hashZipEntry(f *zip.File) (string, error) {
	rc, err := f.Open()
	if err != nil {
		return "", fmt.Errorf("打开条目 %s: %w", f.Name, err)
	}
	defer rc.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(rc, maxZipFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("读取条目 %s: %w", f.Name, err)
	}
	if n > maxZipFileBytes {
		return "", fmt.Errorf("条目 %s 超过 %d 字节上限", f.Name, maxZipFileBytes)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// sortedKeys 返回 map 键的升序切片（错误文案与核对顺序稳定）。
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
