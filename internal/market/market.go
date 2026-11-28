// Package market 实现插件市场的 Git 源识别/下载/安装/更新：
//
//   - ParseSourceURL 解析 GitHub/Gitee 公开仓库地址（支持 .git 后缀与 /tree/<branch>）；
//   - Resolve 下载仓库归档扫描 plugin.yaml（凡含 plugin.yaml 的目录 = 一个插件），
//     列出仓库里的插件并对比本机已装版本填 installed_version/up_to_date；
//   - Install 把选中插件目录重打包为根布局 .heraldplugin（zip）交给 plugin.Manager 安装/升级。
//
// 安全约束（SSRF/供应链）：
//   - 仅接受 github.com / gitee.com 仓库地址，owner/repo/branch 限定安全字符集；
//   - 下载仅访问配置端点（默认官方地址，测试可注入 httptest 基址）；
//   - 30s 超时、50MB 归档下载上限、条目数防爆上限；
//   - 默认端点解析到内网/环回地址时拒绝（SSRF 防护），注入端点（测试/代理）不拦截；
//   - 重打包沿用 plugin.Manager 的包体上限：单文件 4MB / 总量 8MB / 200 条目。
package market

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MarketPluginInfo 是仓库中一个插件的识别结果（web/src/api/types.ts 的 MarketPluginInfo）。
type MarketPluginInfo struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Version          string `json:"version"`
	Description      string `json:"description,omitempty"`
	InstalledVersion string `json:"installed_version,omitempty"`
	// UpToDate 仅在插件已安装时给出：已装版本 >= 仓库版本为 true（x.y.z 数字比较）。
	UpToDate *bool `json:"up_to_date,omitempty"`
}

// MarketSourceInfo 是一次仓库识别的结果（MarketSource 形状 + 插件清单）。
type MarketSourceInfo struct {
	URL           string    `json:"url"`
	Host          string    `json:"host"`
	Owner         string    `json:"owner"`
	Repo          string    `json:"repo"`
	Branch        string    `json:"branch"`
	LastCheckedAt time.Time `json:"last_checked_at"`
	// LastError 记录网络/404 等识别失败的可读原因（成功时为空）。
	LastError string             `json:"last_error,omitempty"`
	Plugins   []MarketPluginInfo `json:"plugins,omitempty"`
}

// InstallResult 是安装/升级结果。
type InstallResult struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	// Updated 表示是升级已装插件（false 为全新安装）。
	Updated bool `json:"updated"`
	// Signed 表示插件包带 SIGNATURE（市场来源=源码重打包，通常为 false）。
	Signed bool `json:"signed"`
}

// BatchInstallResult 是批量安装中单个插件的结果；单条失败不影响其它插件。
type BatchInstallResult struct {
	ID      string `json:"id"`
	Version string `json:"version,omitempty"`
	Updated bool   `json:"updated,omitempty"`
	Signed  bool   `json:"signed,omitempty"`
	Error   string `json:"error,omitempty"`
}

// 错误哨兵。
var (
	// ErrNoPlugin 表示仓库归档与根探测都未发现 plugin.yaml。
	ErrNoPlugin = errors.New("未在仓库中发现 plugin.yaml")
)

// 源形态：github / gitee / git（自建 Gitea、GitLab、Gogs 等）。
const (
	HostGitHub = "github"
	HostGitee  = "gitee"
	HostGit    = "git"
)

// 各平台主干默认分支（可用 /tree/<branch> 覆盖）。
const (
	DefaultBranchGitHub = "main"
	DefaultBranchGitee  = "master"
	DefaultBranchGit    = "main"
)

// segmentPattern 是 owner/repo 允许的字符集（首字符字母数字）。
var segmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// branchPattern 是分支允许的字符集（允许 /，如 feature/x）。
var branchPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// SourceRef 是解析后的 Git 源。
type SourceRef struct {
	URL      string // 用户填写的地址（已去首尾空白）
	Kind     string // github | gitee | git
	Base     string // scheme://host[:port]，拼归档/raw 地址用
	HostName string // 主机名（不含端口）
	Owner    string
	Repo     string
	Branch   string
}

// RepoURL 返回仓库根地址（scheme://host/owner/repo）。
func (r SourceRef) RepoURL() string {
	return r.Base + "/" + r.Owner + "/" + r.Repo
}

// ParseSourceURL 解析插件市场仓库地址。
//
// 支持 GitHub、Gitee 与自建 Git（Gitea / GitLab / Gogs 等）：
//   - https://{host}/{owner}/{repo}[.git]
//   - .../tree/<branch>，以及 GitLab 的 /-/tree/<branch>、Gitea 的 /src/branch/<branch>
//
// 可省略协议前缀（默认 https），忽略查询串与片段；省略分支时取平台主干默认名
// （GitHub 与自建 Git 为 main、Gitee 为 master）。
func ParseSourceURL(rawURL string) (SourceRef, error) {
	ref := SourceRef{URL: strings.TrimSpace(rawURL)}
	s := ref.URL
	if s == "" {
		return SourceRef{}, errors.New("仓库地址不能为空")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return SourceRef{}, fmt.Errorf("仓库地址不合法：%w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return SourceRef{}, fmt.Errorf("仓库地址不合法：不支持的协议 %q", u.Scheme)
	}
	if u.User != nil {
		return SourceRef{}, errors.New("仓库地址不合法：不允许携带用户信息")
	}
	ref.HostName = strings.ToLower(u.Hostname())
	if ref.HostName == "" {
		return SourceRef{}, errors.New("仓库地址不合法：缺少主机名")
	}
	ref.Base = scheme + "://" + strings.ToLower(u.Host)
	switch ref.HostName {
	case "github.com":
		ref.Kind = HostGitHub
	case "gitee.com":
		ref.Kind = HostGitee
	default:
		ref.Kind = HostGit
	}

	segs := splitPath(u.Path)
	if len(segs) < 2 {
		return SourceRef{}, errors.New("仓库地址不合法：应形如 https://github.com/{owner}/{repo}")
	}
	ref.Owner = segs[0]
	ref.Repo = strings.TrimSuffix(segs[1], ".git")
	if ref.Repo == "" {
		return SourceRef{}, errors.New("仓库地址不合法：仓库名不能为空")
	}
	if !segmentPattern.MatchString(ref.Owner) || !segmentPattern.MatchString(ref.Repo) {
		return SourceRef{}, errors.New("仓库地址不合法：owner/repo 含非法字符")
	}

	rest := segs[2:]
	switch {
	case len(rest) == 0:
		ref.Branch = defaultBranch(ref.Kind)
	case rest[0] == "tree":
		ref.Branch, err = parseBranch(rest[1:])
	case len(rest) >= 2 && rest[0] == "-" && rest[1] == "tree":
		ref.Branch, err = parseBranch(rest[2:])
	case len(rest) >= 2 && rest[0] == "src" && rest[1] == "branch":
		ref.Branch, err = parseBranch(rest[2:])
	default:
		return SourceRef{}, errors.New("仓库地址不合法：仅支持仓库根地址或 /tree/<branch>")
	}
	if err != nil {
		return SourceRef{}, err
	}
	return ref, nil
}

// splitPath 把 URL 路径切成非空段。
func splitPath(p string) []string {
	var out []string
	for _, s := range strings.Split(strings.Trim(p, "/"), "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// parseBranch 解析 /tree/ 之后的段：多段视为含 / 的分支名（如 release/1.x）。
func parseBranch(segs []string) (string, error) {
	if len(segs) == 0 {
		return "", errors.New("仓库地址不合法：缺少分支名")
	}
	branch := strings.Join(segs, "/")
	if !branchPattern.MatchString(branch) || strings.Contains(branch, "..") || strings.Contains(branch, "//") {
		return "", errors.New("仓库地址不合法：分支名含非法字符")
	}
	return branch, nil
}

// defaultBranch 返回平台主干默认分支名。
func defaultBranch(kind string) string {
	switch kind {
	case HostGitee:
		return DefaultBranchGitee
	case HostGitHub:
		return DefaultBranchGitHub
	}
	return DefaultBranchGit
}

// compareVersions 比较两个 x.y.z 版本：-1 = a<b、0 = 相等、1 = a>b。
// 任一版本不是纯数字三段时 ok=false（不做猜测）。
func compareVersions(a, b string) (int, bool) {
	va, ok := parseXyz(a)
	if !ok {
		return 0, false
	}
	vb, ok := parseXyz(b)
	if !ok {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if va[i] < vb[i] {
			return -1, true
		}
		if va[i] > vb[i] {
			return 1, true
		}
	}
	return 0, true
}

// parseXyz 解析 x.y.z 三段纯数字版本。
func parseXyz(s string) ([3]int, bool) {
	var v [3]int
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, part := range parts {
		if part == "" {
			return v, false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return v, false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}
