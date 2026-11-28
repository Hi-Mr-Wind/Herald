package market

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hi-mr-wind/herald/internal/core"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store"
)

// 下载安全上限。
const (
	downloadTimeout   = 30 * time.Second
	maxArchiveBytes   = 50 << 20 // 仓库归档下载上限 50MB
	maxArchiveEntries = 2000     // 仓库归档条目防爆上限
	maxManifestBytes  = 1 << 20  // 单个 plugin.yaml 读取上限
)

// 重打包上限（与 plugin.Manager 的 .heraldplugin 解压上限一致）。
const (
	maxZipFileBytes  = 4 << 20
	maxZipFiles      = 200
	maxZipTotalBytes = 8 << 20
)

// Installed 是本机已装插件查询（*plugin.Manager 满足；测试可桩）。
type Installed interface {
	List() []plugin.Info
}

// Installer 是安装执行口（*plugin.Manager 满足；测试可桩）。
type Installer interface {
	Installed
	Install(r io.Reader) (core.Provider, error)
}

// TrustedInstaller 是支持「市场来源」安装的管理器（*plugin.Manager 实现）：
// 源码仓库现场重打包没有 SIGNATURE，由管理器按市场策略决定是否放宽。
type TrustedInstaller interface {
	Installer
	InstallTrusted(r io.Reader, origin string) (core.Provider, error)
}

// SignPolicyHolder 是安装执行口的可选能力：暴露插件包签名校验策略。
// *plugin.Manager 实现；市场在重打包后、落盘前先行验签（失败原因直达市场语义）。
// 测试桩不实现时市场侧跳过——plugin.Manager.Install 落盘前仍会校验（唯一落盘闸门）。
type SignPolicyHolder interface {
	SignPolicy() *plugin.SignPolicy
}

// Endpoints 是识别/下载用的端点前缀。空字段取官方地址；测试可整体注入 httptest 基址。
type Endpoints struct {
	GitHubRaw string // 默认 https://raw.githubusercontent.com
	GitHubZip string // 默认 https://codeload.github.com
	GiteeRaw  string // 默认 https://gitee.com
	GiteeZip  string // 默认 https://gitee.com
}

// normalized 补齐空端点并去掉尾部斜杠。
func (e Endpoints) normalized() Endpoints {
	e.GitHubRaw = orDefault(e.GitHubRaw, "https://raw.githubusercontent.com")
	e.GitHubZip = orDefault(e.GitHubZip, "https://codeload.github.com")
	e.GiteeRaw = orDefault(e.GiteeRaw, "https://gitee.com")
	e.GiteeZip = orDefault(e.GiteeZip, "https://gitee.com")
	return e
}

func orDefault(v, def string) string {
	v = strings.TrimRight(strings.TrimSpace(v), "/")
	if v == "" {
		return def
	}
	return v
}

// Client 承载识别/下载的网络配置。零值可用（官方端点）。
type Client struct {
	// Endpoints 可覆盖下载/探测端点前缀（测试注入 httptest 基址）。
	Endpoints Endpoints
	// HTTP 可注入自定义客户端；nil 时用内置客户端（30s 超时 + 内网 IP 防护）。
	HTTP *http.Client
}

// NewClient 返回使用官方端点的客户端。
func NewClient() *Client { return &Client{} }

var defaultClient = NewClient()

// Resolve 用默认客户端识别仓库插件（见 Client.Resolve）。
func Resolve(ctx context.Context, st Installed, rawURL string) (*MarketSourceInfo, error) {
	return defaultClient.Resolve(ctx, st, rawURL)
}

// Install 用默认客户端下载并安装插件（见 Client.Install）。
func Install(ctx context.Context, mgr Installer, source store.PluginSource, pluginID string) (*InstallResult, error) {
	return defaultClient.Install(ctx, mgr, source, pluginID)
}

// Resolve 识别一个 Git 源仓库中的插件：
// 下载仓库归档扫描 plugin.yaml（凡含 plugin.yaml 的目录 = 一个插件），
// 归档中未发现插件时回退仓库根 raw 探测；并对比本机已装版本填 installed_version/up_to_date。
// URL 非法直接返回错误；网络/404 等识别失败返回 (带 LastError 的结果, 可读错误)。
func (c *Client) Resolve(ctx context.Context, st Installed, rawURL string) (*MarketSourceInfo, error) {
	ref, err := ParseSourceURL(rawURL)
	if err != nil {
		return nil, err
	}
	info := &MarketSourceInfo{
		URL:           rawURL,
		Host:          ref.Kind,
		Owner:         ref.Owner,
		Repo:          ref.Repo,
		Branch:        ref.Branch,
		LastCheckedAt: time.Now(),
	}
	plugins, err := c.resolvePlugins(ctx, ref)
	if err != nil {
		info.LastError = err.Error()
		return info, err
	}
	applyInstalled(plugins, st)
	info.Plugins = plugins
	return info, nil
}

// resolvePlugins 扫描仓库插件清单：优先下载归档扫描；归档失败或其中无插件时回退根 raw 探测。
func (c *Client) resolvePlugins(ctx context.Context, ref SourceRef) ([]MarketPluginInfo, error) {
	archive, zipErr := c.downloadArchive(ctx, ref)
	if zipErr == nil {
		found, err := scanArchive(archive)
		if err != nil {
			return nil, err
		}
		if len(found) > 0 {
			return toPluginInfos(found), nil
		}
	}
	// 回退：仓库根 plugin.yaml（raw）。
	root, ok, err := c.probeRootManifest(ctx, ref)
	if err != nil {
		if zipErr != nil {
			return nil, zipErr // 归档错误是主因，报它更可读
		}
		return nil, err
	}
	if ok {
		return []MarketPluginInfo{{
			ID: root.ID, Name: root.Name, Version: root.Version, Description: root.Description,
		}}, nil
	}
	if zipErr != nil {
		return nil, zipErr
	}
	return nil, ErrNoPlugin
}

// Install 下载仓库归档、把 pluginID 对应的插件目录重打包为根布局 .heraldplugin（zip），
// 交给 mgr 安装/升级并返回新版本。source.URL 决定仓库与分支；
// 版本低于已装等安装失败原样返回（API 层据此映射 400）。
func (c *Client) Install(ctx context.Context, mgr Installer, source store.PluginSource, pluginID string) (*InstallResult, error) {
	pluginID = strings.TrimSpace(pluginID)
	if pluginID == "" {
		return nil, errors.New("缺少 plugin_id")
	}
	if mgr == nil {
		return nil, errors.New("插件管理器未初始化")
	}
	ref, err := ParseSourceURL(source.URL)
	if err != nil {
		return nil, err
	}
	archive, found, err := c.fetchPlugins(ctx, ref)
	if err != nil {
		return nil, err
	}
	return installScanned(mgr, archive, found, pluginID, source.URL)
}

// InstallMany 一次下载归档、批量安装/更新多个插件：归档与扫描只做一次，
// 单个插件失败只记在该项结果里（不中断其它插件），整体错误仅限下载/解析等致命失败。
func (c *Client) InstallMany(ctx context.Context, mgr Installer, source store.PluginSource, pluginIDs []string) ([]BatchInstallResult, error) {
	if mgr == nil {
		return nil, errors.New("插件管理器未初始化")
	}
	ids := make([]string, 0, len(pluginIDs))
	seen := map[string]bool{}
	for _, raw := range pluginIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, errors.New("plugin_ids 不能为空")
	}
	ref, err := ParseSourceURL(source.URL)
	if err != nil {
		return nil, err
	}
	archive, found, err := c.fetchPlugins(ctx, ref)
	if err != nil {
		return nil, err
	}
	results := make([]BatchInstallResult, 0, len(ids))
	for _, id := range ids {
		res, err := installScanned(mgr, archive, found, id, source.URL)
		if err != nil {
			results = append(results, BatchInstallResult{ID: id, Error: err.Error()})
			continue
		}
		results = append(results, BatchInstallResult{ID: res.ID, Version: res.Version, Updated: res.Updated, Signed: res.Signed})
	}
	return results, nil
}

// fetchPlugins 下载仓库归档并扫描插件清单（Install / InstallMany 共用）。
func (c *Client) fetchPlugins(ctx context.Context, ref SourceRef) ([]byte, []scannedPlugin, error) {
	archive, err := c.downloadArchive(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	found, err := scanArchive(archive)
	if err != nil {
		return nil, nil, err
	}
	return archive, found, nil
}

// installScanned 从已扫描的归档里打包安装单个插件（重打包 → 验签 → 交给 Manager）。
func installScanned(mgr Installer, archive []byte, found []scannedPlugin, pluginID, origin string) (*InstallResult, error) {
	updated := false
	for _, inf := range mgr.List() {
		if inf.ID == pluginID {
			updated = true
			break
		}
	}
	var target *scannedPlugin
	for i := range found {
		if found[i].info.ID != pluginID {
			continue
		}
		if target != nil {
			return nil, fmt.Errorf("插件 id %q 在仓库中重复（%s 与 %s），无法确定安装目录", pluginID, target.dir, found[i].dir)
		}
		target = &found[i]
	}
	if target == nil {
		return nil, fmt.Errorf("仓库中未找到插件 %q", pluginID)
	}

	pkg, err := repackPlugin(archive, target.dir, found)
	if err != nil {
		return nil, err
	}
	// 市场来源的插件是从仓库源码现场重打包的，天然没有 SIGNATURE：
	// 这里只拦截「带签名但校验失败」（哈希不符 / 不受信公钥），缺签名交给
	// Manager 按市场策略决定（InstallTrusted 在策略要求签名时也只放宽 ErrUnsigned）。
	if hp, ok := mgr.(SignPolicyHolder); ok {
		if pol := hp.SignPolicy(); pol != nil {
			if err := plugin.VerifyPackage(pkg, pol); err != nil && !errors.Is(err, plugin.ErrUnsigned) {
				return nil, fmt.Errorf("插件 %s 签名校验不通过: %w", pluginID, err)
			}
		}
	}
	signed := plugin.HasSignature(pkg)
	var p core.Provider
	if ti, ok := mgr.(TrustedInstaller); ok {
		p, err = ti.InstallTrusted(bytes.NewReader(pkg), origin)
	} else {
		p, err = mgr.Install(bytes.NewReader(pkg))
	}
	if err != nil {
		return nil, err
	}
	return &InstallResult{ID: p.ID(), Version: p.Version(), Updated: updated, Signed: signed}, nil
}

// downloadArchive 下载仓库归档：github 走 codeload、gitee 走 repository/archive，
// 自建 Git 依次尝试 Gitea/Gogs 与 GitLab 的归档路径。
// 省略 /tree/<branch> 时按平台默认分支探测；默认分支 404 再回退另一条主干名
// （GitHub 与自建 Git 默认 main、Gitee 默认 master，实际仓库常与之相反）。
func (c *Client) downloadArchive(ctx context.Context, ref SourceRef) ([]byte, error) {
	branches := []string{ref.Branch}
	if ref.Branch == defaultBranch(ref.Kind) {
		branches = append(branches, alternateBranch(ref.Kind))
	}
	var lastErr error
	for _, b := range branches {
		for _, u := range c.archiveCandidates(ref, b) {
			data, status, err := c.fetchGet(ctx, u, maxArchiveBytes)
			if err != nil {
				return nil, err
			}
			if status == http.StatusOK {
				return data, nil
			}
			lastErr = statusError(u, status)
			if status != http.StatusNotFound {
				return nil, lastErr
			}
		}
	}
	return nil, lastErr
}

// alternateBranch 返回另一条常见主干名，用于默认分支回退。
func alternateBranch(kind string) string {
	if kind == HostGitee {
		return "main"
	}
	return "master"
}

// archiveCandidates 构造仓库归档的候选下载地址（按顺序尝试）。
func (c Client) archiveCandidates(ref SourceRef, branch string) []string {
	ep := c.Endpoints.normalized()
	switch ref.Kind {
	case HostGitHub:
		return []string{fmt.Sprintf("%s/%s/%s/zip/refs/heads/%s", ep.GitHubZip, ref.Owner, ref.Repo, branch)}
	case HostGitee:
		return []string{fmt.Sprintf("%s/%s/%s/repository/archive/%s.zip", ep.GiteeZip, ref.Owner, ref.Repo, branch)}
	}
	base := ref.RepoURL()
	return []string{
		fmt.Sprintf("%s/archive/%s.zip", base, url.PathEscape(branch)),                                           // Gitea / Gogs
		fmt.Sprintf("%s/archive/refs/heads/%s.zip", base, url.PathEscape(branch)),                                // Gitea 新路径
		fmt.Sprintf("%s/-/archive/%s/%s-%s.zip", base, url.PathEscape(branch), ref.Repo, url.PathEscape(branch)), // GitLab
	}
}

// rootManifestCandidates 构造仓库根 plugin.yaml 的候选 raw 地址。
func (c Client) rootManifestCandidates(ref SourceRef, branch string) []string {
	ep := c.Endpoints.normalized()
	switch ref.Kind {
	case HostGitHub:
		return []string{fmt.Sprintf("%s/%s/%s/%s/plugin.yaml", ep.GitHubRaw, ref.Owner, ref.Repo, branch)}
	case HostGitee:
		return []string{fmt.Sprintf("%s/%s/%s/raw/%s/plugin.yaml", ep.GiteeRaw, ref.Owner, ref.Repo, branch)}
	}
	base := ref.RepoURL()
	return []string{
		fmt.Sprintf("%s/raw/branch/%s/plugin.yaml", base, url.PathEscape(branch)), // Gitea
		fmt.Sprintf("%s/raw/%s/plugin.yaml", base, url.PathEscape(branch)),        // Gogs
		fmt.Sprintf("%s/-/raw/%s/plugin.yaml", base, url.PathEscape(branch)),      // GitLab
	}
}

// probeRootManifest 用 raw 端点探测仓库根 plugin.yaml。不存在返回 ok=false。
func (c *Client) probeRootManifest(ctx context.Context, ref SourceRef) (pluginManifest, bool, error) {
	var lastErr error
	for _, u := range c.rootManifestCandidates(ref, ref.Branch) {
		data, status, err := c.fetchGet(ctx, u, maxManifestBytes)
		if err != nil {
			return pluginManifest{}, false, err
		}
		switch status {
		case http.StatusOK:
			m, err := parseManifest(data, "plugin.yaml")
			if err != nil {
				return pluginManifest{}, false, err
			}
			return m, true, nil
		case http.StatusNotFound:
			continue
		default:
			lastErr = statusError(u, status)
		}
	}
	return pluginManifest{}, false, lastErr
}

// statusError 把非 200 状态转为可读错误。
func statusError(rawURL string, status int) error {
	if status == http.StatusNotFound {
		return fmt.Errorf("下载 %s 失败: 资源不存在（HTTP 404）", rawURL)
	}
	return fmt.Errorf("下载 %s 失败: HTTP %d", rawURL, status)
}

// requestUserAgent 是市场请求的 UA。Gitee 的匿名归档下载有 UA 白名单：
// 只放行 curl/wget 这类命令行工具，其他 UA 会以 HTTP 200 返回登录页 HTML，
// 表现为"仓库归档不是合法 zip"。UA 里带上 curl 标识即可两个平台通用。
const requestUserAgent = "herald-market/1.0 (curl/8.13.0)"

// fetchGet GET 一个地址并读回正文（maxBytes 上限）；网络错误时 status=0。
func (c *Client) fetchGet(ctx context.Context, rawURL string, maxBytes int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", requestUserAgent)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("下载 %s 失败: %w", rawURL, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("下载 %s 失败: %w", rawURL, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, resp.StatusCode, fmt.Errorf("下载 %s 失败: 内容超过 %d 字节上限", rawURL, maxBytes)
	}
	return data, resp.StatusCode, nil
}

// httpClient 返回注入客户端或内置默认客户端。
func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return defaultHTTPClient
}

// defaultHTTPClient 是内置下载客户端：30s 超时 + 内网 IP 防护。
var defaultHTTPClient = &http.Client{
	Timeout: downloadTimeout,
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           guardedDialContext,
		ForceAttemptHTTP2:     true,
		ResponseHeaderTimeout: downloadTimeout,
	},
}

// officialHosts 是默认端点主机白名单（SSRF 防护仅作用于它们；
// 注入端点/代理地址不受拦截，由部署方自行信任）。
var officialHosts = map[string]bool{
	"github.com":                true,
	"gitee.com":                 true,
	"raw.githubusercontent.com": true,
	"codeload.github.com":       true,
}

// guardedDialContext 建连前把白名单主机解析到的内网/环回地址拒掉（SSRF 防护）。
func guardedDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if !officialHosts[strings.ToLower(host)] {
		return dialer.DialContext(ctx, network, addr)
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("解析主机 %s 失败: %w", host, err)
	}
	for _, ipa := range ips {
		if isForbiddenIP(ipa.IP) {
			return nil, fmt.Errorf("主机 %s 解析到内网地址 %s：已拒绝（SSRF 防护）", host, ipa.IP)
		}
	}
	return dialer.DialContext(ctx, network, addr)
}

// isForbiddenIP 判断是否内网/环回/链路本地/未指定地址。
func isForbiddenIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

// applyInstalled 对比本机已装插件填 installed_version/up_to_date（x.y.z 数字比较）。
func applyInstalled(plugins []MarketPluginInfo, st Installed) {
	if st == nil {
		return
	}
	installed := map[string]string{}
	for _, inf := range st.List() {
		installed[inf.ID] = inf.Version
	}
	for i := range plugins {
		ver, ok := installed[plugins[i].ID]
		if !ok {
			continue
		}
		plugins[i].InstalledVersion = ver
		if cmp, ok := compareVersions(plugins[i].Version, ver); ok {
			up := cmp <= 0
			plugins[i].UpToDate = &up
		}
	}
}
