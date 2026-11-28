// 插件生命周期管理：.heraldplugin（zip）的安装/升级/启停/卸载与启动扫描
// （docs/specs/plugin-spec.md §3.1/§10）。所有操作热生效，不重启进程；
// 在途投递继续使用入队时的插件 id@version + 配置快照，不受升级影响。
package plugin

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/store"
)

const (
	// disabledMarker 是插件目录内的禁用标记文件名（持久化禁用态）。
	disabledMarker = ".disabled"

	// .heraldplugin（zip）解压安全上限（plugin-spec §12）：
	// 单文件 ≤ 4MB、条目总数 ≤ 200、解压总量 ≤ 8MB。
	maxZipFileBytes  = 4 << 20
	maxZipFiles      = 200
	maxZipTotalBytes = 8 << 20
)

// idPattern 是插件 ID 规则（plugin-spec §3.1）：^[a-z][a-z0-9-]{1,63}$。
var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,63}$`)

// Info 是已安装插件的元信息（管理面展示用）。
type Info struct {
	ID, Name, Version, Runtime, Mode string
	Description                      string
	Capabilities                     []string
	Permissions                      map[string]any // manifest.permissions 原样
	Enabled                          bool
	ConfigSchema                     json.RawMessage // config.schema.json 原文（未来 UI 自动表单用）
}

// installedPlugin 是 Manager 对一个已安装插件的登记。
type installedPlugin struct {
	info Info
	dir  string // 落盘目录 rootDir/<id>/
}

// Manager 负责插件生命周期：安装/升级/启停/卸载、启动扫描与热生效。
// 注册表存取在 Registry；落盘布局为 rootDir/<id>/，禁用标记为目录内 .disabled。
type Manager struct {
	mu        sync.Mutex
	rootDir   string
	reg       *Registry
	runtimes  map[string]Runtime
	installed map[string]*installedPlugin
	sign      *SignPolicy // 插件包签名校验策略；nil = 不校验
	// allowMarketUnsigned 允许“市场来源”安装未签名包（仅 InstallTrusted 用）：
	// 源码仓库现场重打包天然没有 SIGNATURE；带签名但校验失败的包仍拒绝。
	allowMarketUnsigned bool
}

// Option 是 Manager 的可选配置（NewManager 的可变参数）。
type Option func(*managerOptions)

// managerOptions 收集 Option 的配置。
type managerOptions struct {
	sign                *SignPolicy
	signSet             bool
	allowMarketUnsigned bool
}

// WithSignPolicy 设置插件包签名校验策略：
// 非 nil 时安装/升级强制校验 SIGNATURE（未签名包默认拒绝，除非
// SignPolicy.AllowUnsigned 逃生阀放行）；显式传 nil = 关闭校验。
// 不调用本选项时取 DefaultSignPolicy()（工作目录存在 keys/official.pub
// 即启用，详见该函数文档）。
func WithSignPolicy(p *SignPolicy) Option {
	return func(o *managerOptions) { o.sign, o.signSet = p, true }
}

// WithMarketUnsignedAllowed 允许「市场来源」安装未签名插件包。
// 只对 InstallTrusted 且错误恰为 ErrUnsigned 时放行；带 SIGNATURE 但校验失败
// （哈希不符 / 不受信公钥）仍然拒绝。默认关闭，由 config 的 market.require_signature 反控。
func WithMarketUnsignedAllowed(allow bool) Option {
	return func(o *managerOptions) { o.allowMarketUnsigned = allow }
}

// NewManager 扫描 rootDir 恢复已安装插件（含禁用态），返回可用的 Manager。
// runtimes 的键是 manifest.runtime（如 "script-js" → 实例由 main 注入，
// 避免循环导入）；"declarative" 由内部处理，不走 runtimes。
// 目录不存在时创建；.disabled 的插件只登记不注册。
// 单个插件目录损坏不阻断其余：能恢复的照常恢复，失败的错误用 errors.Join 汇总
// （Manager 仍可用），rootDir 本身不可读写才是致命错误。
// opts 未显式设置签名校验策略时取 DefaultSignPolicy()（信任表加载失败视为致命错误）。
func NewManager(rootDir string, reg *Registry, runtimes map[string]Runtime, opts ...Option) (*Manager, error) {
	if reg == nil {
		return nil, errors.New("plugin: NewManager：Registry 不能为 nil")
	}
	o := managerOptions{}
	for _, opt := range opts {
		opt(&o)
	}
	sign := o.sign
	if !o.signSet {
		pol, err := DefaultSignPolicy()
		if err != nil {
			return nil, fmt.Errorf("plugin: NewManager：%w", err)
		}
		sign = pol
	}
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		return nil, fmt.Errorf("plugin: NewManager：创建插件目录 %s: %w", rootDir, err)
	}
	m := &Manager{
		rootDir:             rootDir,
		reg:                 reg,
		runtimes:            runtimes,
		installed:           map[string]*installedPlugin{},
		sign:                sign,
		allowMarketUnsigned: o.allowMarketUnsigned,
	}
	dirEntries, err := os.ReadDir(rootDir)
	if err != nil {
		return nil, fmt.Errorf("plugin: NewManager：读取插件目录 %s: %w", rootDir, err)
	}
	var errs []error
	for _, de := range dirEntries {
		// 只认一级子目录；跳过隐藏目录（安装暂存 .install-* / 备份 .<id>.old-*）
		// 与散落文件。
		if !de.IsDir() || strings.HasPrefix(de.Name(), ".") {
			continue
		}
		if err := m.scanOne(filepath.Join(rootDir, de.Name()), de.Name()); err != nil {
			errs = append(errs, err)
		}
	}
	return m, errors.Join(errs...)
}

// Readme 返回插件目录内 README.md 的内容（大小写不敏感；无文档返回空串）。
// 上限 256KB —— 市场来的第三方文档只作展示，不进编译路径。
func (m *Manager) Readme(id string) (string, error) {
	m.mu.Lock()
	e, ok := m.installed[id]
	m.mu.Unlock()
	if !ok {
		return "", store.ErrNotFound
	}
	for _, name := range []string{"README.md", "readme.md", "README.MD", "Readme.md"} {
		b, err := os.ReadFile(filepath.Join(e.dir, name))
		if err == nil {
			if len(b) > 256*1024 {
				b = b[:256*1024]
			}
			return string(b), nil
		}
	}
	return "", nil
}

// scanOne 登记一个插件目录：.disabled 的只登记不注册，其余加载后注册。
func (m *Manager) scanOne(dir, baseName string) error {
	if _, err := os.Stat(filepath.Join(dir, manifestFile)); err != nil {
		if os.IsNotExist(err) {
			return nil // 没有 plugin.yaml：不是插件目录，静默跳过
		}
		return fmt.Errorf("扫描插件 %s: %w", dir, err)
	}
	info, err := infoOf(dir)
	if err != nil {
		return fmt.Errorf("扫描插件 %s: %w", dir, err)
	}
	if info.ID != baseName {
		return fmt.Errorf("扫描插件 %s: 目录名 %q 与 %s 的 id %q 不一致", dir, baseName, manifestFile, info.ID)
	}
	if _, dup := m.installed[info.ID]; dup {
		return fmt.Errorf("扫描插件 %s: 插件 id %q 与已登记插件重复", dir, info.ID)
	}
	if _, err := os.Stat(filepath.Join(dir, disabledMarker)); err == nil {
		// 禁用态：只登记不注册（Enable 时再加载注册）。
		info.Enabled = false
		m.installed[info.ID] = &installedPlugin{info: info, dir: dir}
		return nil
	}
	p, err := LoadPluginWith(dir, m.runtimes)
	if err != nil {
		return err
	}
	info.Enabled = true
	m.installed[info.ID] = &installedPlugin{info: info, dir: dir}
	return m.reg.Register(p)
}

// Install 安装或升级一个 .heraldplugin（zip）：
//  1. 签名校验（SignPolicy 启用时）：验 SIGNATURE → 文件哈希清单逐项核对
//     （防篡改/增删）→ 公钥命中信任表，任一不过即拒绝（不落盘）；
//  2. 安全解压到临时目录（zip-slip / 符号链接 / 体积上限防护）；
//  3. 校验 manifest（id 规则、version 语义化、runtime 已知）；
//  4. 版本规则：同 id 已存在时新版本必须严格更高（同版本=重复安装也拒绝）；
//  5. 加载成功后原子替换 rootDir/<id>/（升级语义），并热生效注册进 Registry。
//
// 被禁用插件的升级保持禁用。渠道引用检查不在 Manager 做（api 层负责）。
func (m *Manager) Install(r io.Reader) (core.Provider, error) {
	return m.install(r, false)
}

// InstallTrusted 安装来自市场源的插件包：源码仓库现场重打包天然没有 SIGNATURE，
// 因此当签名策略要求签名时，只有「缺签名」这一种情况可按 allowMarketUnsigned 放宽；
// 带签名但校验不通过的包一律拒绝。origin 是来源仓库地址（当前仅作语义占位）。
func (m *Manager) InstallTrusted(r io.Reader, _ string) (core.Provider, error) {
	return m.install(r, true)
}

// install 是安装主体；trusted=true 表示市场来源（可能未签名）。
func (m *Manager) install(r io.Reader, trusted bool) (core.Provider, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	data, err := io.ReadAll(io.LimitReader(r, maxZipTotalBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取插件包: %w", err)
	}
	if len(data) > maxZipTotalBytes {
		return nil, fmt.Errorf("插件包超过 %d 字节上限", maxZipTotalBytes)
	}
	// 签名校验先于一切：不通过绝不落盘（未签名/哈希不符/不受信公钥均拒绝，
	// 错误文案含原因；SignPolicy.AllowUnsigned 为逃生阀）。
	if err := VerifyPackage(data, m.sign); err != nil {
		unsignedOK := trusted && m.allowMarketUnsigned && errors.Is(err, ErrUnsigned)
		if !unsignedOK {
			return nil, fmt.Errorf("插件包签名校验不通过: %w", err)
		}
	}

	tmp, err := os.MkdirTemp(m.rootDir, ".install-")
	if err != nil {
		return nil, fmt.Errorf("创建插件临时目录: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	contentDir, err := extractPluginZip(bytes.NewReader(data), tmp)
	if err != nil {
		return nil, err
	}
	mf, err := readManifest(contentDir)
	if err != nil {
		return nil, fmt.Errorf("校验 %s: %w", manifestFile, err)
	}
	if !idPattern.MatchString(mf.ID) {
		return nil, fmt.Errorf("校验 %s: id %q 不合法（规则 ^[a-z][a-z0-9-]{1,63}$）", manifestFile, mf.ID)
	}
	newVer, err := parseVersion(mf.Version)
	if err != nil {
		// 注意文案用 "version" 而非"版本"：api 用"版本/已安装"字样识别版本冲突（409），
		// 格式错误应归为普通校验失败（400）。
		return nil, fmt.Errorf("校验 %s: %w", manifestFile, err)
	}
	if mf.Runtime != "declarative" && mf.Runtime != "hosted" {
		if m.runtimes[mf.Runtime] == nil {
			return nil, fmt.Errorf("校验 %s: 未知 runtime %q：既不是 declarative/hosted，runtimes 表也没有对应实现", manifestFile, mf.Runtime)
		}
	}

	old, exists := m.installed[mf.ID]
	if exists {
		oldVer, err := parseVersion(old.info.Version)
		if err != nil {
			return nil, fmt.Errorf("解析已装插件的 version: %w", err)
		}
		switch cmpVersion(newVer, oldVer) {
		case 0:
			return nil, fmt.Errorf("插件 %s 已安装版本 %s：同版本不允许重复安装", mf.ID, old.info.Version)
		case -1:
			return nil, fmt.Errorf("插件 %s 不允许版本降级：已安装版本 %s，新包版本 %s", mf.ID, old.info.Version, mf.Version)
		}
	}

	// 加载成功才落盘（编译/校验失败不碰现有安装）。
	p, err := LoadPluginWith(contentDir, m.runtimes)
	if err != nil {
		return nil, err
	}

	// 禁用态升级保持禁用：把标记在替换前写进新目录。
	wasDisabled := false
	if exists {
		if _, err := os.Stat(filepath.Join(old.dir, disabledMarker)); err == nil {
			wasDisabled = true
		}
	}
	marker := filepath.Join(contentDir, disabledMarker)
	if wasDisabled {
		if err := os.WriteFile(marker, nil, 0o644); err != nil {
			return nil, fmt.Errorf("保留禁用标记: %w", err)
		}
	} else {
		_ = os.Remove(marker) // 新包自带的标记不生效
	}

	target := filepath.Join(m.rootDir, mf.ID)
	if err := swapDir(contentDir, target); err != nil {
		return nil, err
	}

	info, err := infoOf(target)
	if err != nil {
		return nil, err
	}
	if wasDisabled {
		info.Enabled = false
		if err := m.reg.Unregister(mf.ID); err != nil && !errors.Is(err, ErrNotRegistered) {
			return nil, err
		}
	} else {
		info.Enabled = true
		if exists {
			err = m.reg.Replace(p) // 升级热生效：原位覆盖注册
		} else {
			err = m.reg.Register(p)
		}
		if err != nil {
			return nil, err
		}
	}
	m.installed[mf.ID] = &installedPlugin{info: info, dir: target}
	return p, nil
}

// Enable 启用插件：重新从磁盘加载并注册，删除 .disabled 标记（热生效）。
func (m *Manager) Enable(id string) (core.Provider, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.installed[id]
	if !ok {
		return nil, fmt.Errorf("启用插件 %s: 插件未安装: %w", id, store.ErrNotFound)
	}
	p, err := LoadPluginWith(e.dir, m.runtimes)
	if err != nil {
		return nil, fmt.Errorf("启用插件 %s: %w", id, err)
	}
	if err := m.reg.Replace(p); err != nil {
		return nil, fmt.Errorf("启用插件 %s: %w", id, err)
	}
	if err := os.Remove(filepath.Join(e.dir, disabledMarker)); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("启用插件 %s: 删除禁用标记: %w", id, err)
	}
	e.info.Enabled = true
	return p, nil
}

// Disable 禁用插件：注册表移除 + 在插件目录留 .disabled 标记（持久化），热生效。
// 对已禁用的插件重复调用无副作用。
func (m *Manager) Disable(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.installed[id]
	if !ok {
		return fmt.Errorf("禁用插件 %s: 插件未安装: %w", id, store.ErrNotFound)
	}
	if err := m.reg.Unregister(id); err != nil && !errors.Is(err, ErrNotRegistered) {
		return fmt.Errorf("禁用插件 %s: %w", id, err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, disabledMarker), nil, 0o644); err != nil {
		return fmt.Errorf("禁用插件 %s: 写入禁用标记: %w", id, err)
	}
	e.info.Enabled = false
	return nil
}

// Uninstall 卸载插件：注册表移除 + 删除插件目录。
// 渠道引用检查不在 Manager 做（api 层负责）；id 不存在返回错误。
func (m *Manager) Uninstall(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.installed[id]
	if !ok {
		return fmt.Errorf("卸载插件 %s: 插件未安装: %w", id, store.ErrNotFound)
	}
	if err := m.reg.Unregister(id); err != nil && !errors.Is(err, ErrNotRegistered) {
		return fmt.Errorf("卸载插件 %s: %w", id, err)
	}
	if err := os.RemoveAll(e.dir); err != nil {
		return fmt.Errorf("卸载插件 %s: 删除目录: %w", id, err)
	}
	delete(m.installed, id)
	return nil
}

// List 返回全部已安装插件（含禁用态，Enabled 标记），按 id 排序。
func (m *Manager) List() []Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0, len(m.installed))
	for id := range m.installed {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]Info, 0, len(ids))
	for _, id := range ids {
		out = append(out, copyInfo(m.installed[id].info))
	}
	return out
}

// Get 返回已启用插件的元信息。未安装或已禁用返回 false——
// 与 Registry.Get 的"只看生效插件"语义一致；禁用插件请用 List（Enabled=false）。
func (m *Manager) Get(id string) (Info, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.installed[id]
	if !ok || !e.info.Enabled {
		return Info{}, false
	}
	return copyInfo(e.info), true
}

// SignPolicy 返回当前生效的插件包签名校验策略（nil = 未启用校验）。
// market 安装可据此在重打包后先行验签（落盘前 Manager 还会再验一次）。
func (m *Manager) SignPolicy() *SignPolicy { return m.sign }

// infoOf 读取插件目录的元信息（含 config.schema.json 原文）。
func infoOf(dir string) (Info, error) {
	mf, err := readManifest(dir)
	if err != nil {
		return Info{}, err
	}
	return infoFromManifest(mf, dir), nil
}

// infoFromManifest 由清单构造元信息；config.schema.json 原文缺失时留空。
func infoFromManifest(mf *manifest, dir string) Info {
	info := Info{
		ID:           mf.ID,
		Name:         mf.Name,
		Version:      mf.Version,
		Runtime:      mf.Runtime,
		Mode:         mf.Mode,
		Description:  mf.Description,
		Capabilities: mf.Capabilities,
		Permissions:  mf.Permissions.Raw,
		Enabled:      true, // 调用方按禁用标记覆盖
	}
	if raw, err := os.ReadFile(filepath.Join(dir, mf.ConfigSchema)); err == nil {
		info.ConfigSchema = json.RawMessage(raw)
	}
	return info
}

// copyInfo 返回元信息的安全拷贝（map/切片不与内部状态共享）。
func copyInfo(in Info) Info {
	out := in
	if in.Capabilities != nil {
		out.Capabilities = append([]string(nil), in.Capabilities...)
	}
	if in.Permissions != nil {
		pm := make(map[string]any, len(in.Permissions))
		for k, v := range in.Permissions {
			pm[k] = v
		}
		out.Permissions = pm
	}
	return out
}

// parseVersion 解析 x.y.z 语义化版本为三段非负整数（不引第三方 semver 依赖）。
func parseVersion(s string) ([3]int, error) {
	var v [3]int
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, fmt.Errorf("version %q 不是 x.y.z 格式", s)
	}
	for i, part := range parts {
		if part == "" {
			return v, fmt.Errorf("version %q 不是 x.y.z 格式", s)
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return v, fmt.Errorf("version %q 不是 x.y.z 格式", s)
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return v, fmt.Errorf("version %q 不是 x.y.z 格式", s)
		}
		v[i] = n
	}
	return v, nil
}

// cmpVersion 比较两个版本：-1 = a<b，0 = 相等，1 = a>b。
func cmpVersion(a, b [3]int) int {
	for i := 0; i < 3; i++ {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	return 0
}

// extractPluginZip 把 .heraldplugin（zip）安全解压到 dstDir，返回内容根目录。
// 两种布局都接受：全部文件在根目录（plugin.yaml 在根），或包在单个顶层目录里。
// 防护：zip-slip（..、绝对路径、盘符）、符号链接一律拒绝；
// 单文件 ≤ 4MB、条目总数 ≤ 200、解压总量 ≤ 8MB。
func extractPluginZip(r io.Reader, dstDir string) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxZipTotalBytes+1))
	if err != nil {
		return "", fmt.Errorf("读取插件包: %w", err)
	}
	if len(data) > maxZipTotalBytes {
		return "", fmt.Errorf("插件包超过 %d 字节上限", maxZipTotalBytes)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("不是合法的 .heraldplugin（zip）: %w", err)
	}

	var total int64
	for i, f := range zr.File {
		if i >= maxZipFiles {
			return "", fmt.Errorf("插件包条目数超过 %d 上限", maxZipFiles)
		}
		rel, err := safeZipPath(f.Name)
		if err != nil {
			return "", err
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("插件包含符号链接 %q：已拒绝", f.Name)
		}
		dst := filepath.Join(dstDir, filepath.FromSlash(rel))
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return "", fmt.Errorf("创建目录 %s: %w", rel, err)
			}
			continue
		}
		if f.UncompressedSize64 > maxZipFileBytes {
			return "", fmt.Errorf("插件包文件 %q 超过 %d 字节上限", f.Name, maxZipFileBytes)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", fmt.Errorf("创建目录 %s: %w", filepath.Dir(rel), err)
		}
		if err := extractZipFile(f, dst, &total); err != nil {
			return "", err
		}
	}
	return normalizePluginRoot(dstDir)
}

// extractZipFile 解压单个条目并累计实际写入量（声明大小可能是假的，双重校验）。
func extractZipFile(f *zip.File, dst string, total *int64) error {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("打开条目 %s: %w", f.Name, err)
	}
	defer rc.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("创建文件 %s: %w", f.Name, err)
	}
	defer out.Close()
	n, err := io.Copy(out, io.LimitReader(rc, maxZipFileBytes+1))
	if err != nil {
		return fmt.Errorf("解压条目 %s: %w", f.Name, err)
	}
	if n > maxZipFileBytes {
		return fmt.Errorf("插件包文件 %q 实际超过 %d 字节上限", f.Name, maxZipFileBytes)
	}
	*total += n
	if *total > maxZipTotalBytes {
		return fmt.Errorf("插件包解压总量超过 %d 字节上限", maxZipTotalBytes)
	}
	return nil
}

// safeZipPath 校验 zip 条目路径并返回以 / 分隔的相对路径：
// 拒绝空路径、绝对路径、盘符路径与任何 .. 段（zip-slip）。
func safeZipPath(name string) (string, error) {
	n := strings.ReplaceAll(name, "\\", "/")
	if n == "" {
		return "", errors.New("插件包含空路径条目")
	}
	if strings.HasPrefix(n, "/") {
		return "", fmt.Errorf("插件包含绝对路径条目 %q：已拒绝", name)
	}
	if len(n) >= 2 && n[1] == ':' {
		return "", fmt.Errorf("插件包含盘符路径条目 %q：已拒绝", name)
	}
	for _, seg := range strings.Split(n, "/") {
		if seg == ".." {
			return "", fmt.Errorf("插件包含越界条目 %q（zip-slip）：已拒绝", name)
		}
	}
	return n, nil
}

// normalizePluginRoot 规范化解压结果的内容根：
// plugin.yaml 在根目录时直接用根；包在单层目录里时用该目录。
func normalizePluginRoot(dstDir string) (string, error) {
	if _, err := os.Stat(filepath.Join(dstDir, manifestFile)); err == nil {
		return dstDir, nil
	}
	entries, err := os.ReadDir(dstDir)
	if err != nil {
		return "", fmt.Errorf("读取解压目录: %w", err)
	}
	var found []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dstDir, e.Name(), manifestFile)); err == nil {
			found = append(found, e.Name())
		}
	}
	switch len(found) {
	case 1:
		return filepath.Join(dstDir, found[0]), nil
	case 0:
		return "", fmt.Errorf("插件包缺少 %s（应在根目录或唯一顶层目录内）", manifestFile)
	default:
		return "", fmt.Errorf("插件包多个顶层目录都含 %s，无法确定内容根", manifestFile)
	}
}

// swapDir 原子替换目标目录：先把旧目录挪到隐藏备份，再把新目录移入，最后清理备份。
func swapDir(srcDir, target string) error {
	backup := filepath.Join(filepath.Dir(target),
		fmt.Sprintf(".%s.old-%d", filepath.Base(target), time.Now().UnixNano()))
	_ = os.RemoveAll(backup) // 理论上不存在，防上次崩溃残留
	hadOld := false
	if _, err := os.Stat(target); err == nil {
		if err := os.Rename(target, backup); err != nil {
			return fmt.Errorf("备份旧插件目录: %w", err)
		}
		hadOld = true
	}
	if err := os.Rename(srcDir, target); err != nil {
		if hadOld {
			_ = os.Rename(backup, target) // 回滚旧目录
		}
		return fmt.Errorf("替换插件目录: %w", err)
	}
	if hadOld {
		_ = os.RemoveAll(backup)
	}
	return nil
}
