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
}

// 错误哨兵。
var (
	// ErrUnsupportedHost 表示仓库域名不是 GitHub/Gitee。
	ErrUnsupportedHost = errors.New("暂仅支持 GitHub/Gitee 公开仓库")
	// ErrNoPlugin 表示仓库归档与根探测都未发现 plugin.yaml。
	ErrNoPlugin = errors.New("未在仓库中发现 plugin.yaml")
)

// 受支持的仓库平台。
const (
	HostGitHub = "github"
	HostGitee  = "gitee"
)

// 各平台主干默认分支（可用 /tree/<branch> 覆盖）。
const (
	DefaultBranchGitHub = "main"
	DefaultBranchGitee  = "master"
)

// segmentPattern 是 owner/repo 允许的字符集（首字符字母数字）。
var segmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// branchPattern 是分支允许的字符集（允许 /，如 feature/x）。
var branchPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// ParseSourceURL 解析插件市场仓库地址，返回 host（github|gitee）、owner、repo 与 branch。
// 支持 https://github.com/{owner}/{repo}[.git][/tree/<branch>] 与 https://gitee.com/... 同形
// （可省略协议前缀，忽略查询串与片段）；省略 /tree/ 时 branch 取平台主干默认名
// （GitHub "main"、Gitee "master"）。其余域名返回 ErrUnsupportedHost。
func ParseSourceURL(rawURL string) (host, owner, repo, branch string, err error) {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return "", "", "", "", errors.New("仓库地址不能为空")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", "", "", "", fmt.Errorf("仓库地址不合法：%w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return "", "", "", "", fmt.Errorf("仓库地址不合法：不支持的协议 %q", u.Scheme)
	}
	if u.User != nil {
		return "", "", "", "", errors.New("仓库地址不合法：不允许携带用户信息")
	}
	h := strings.ToLower(u.Hostname())
	switch h {
	case "github.com":
		host = HostGitHub
	case "gitee.com":
		host = HostGitee
	default:
		return "", "", "", "", fmt.Errorf("%w：%q", ErrUnsupportedHost, h)
	}

	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segs) < 2 || segs[0] == "" || segs[1] == "" {
		return "", "", "", "", errors.New("仓库地址不合法：应形如 https://github.com/{owner}/{repo}")
	}
	owner = segs[0]
	repo = strings.TrimSuffix(segs[1], ".git")
	if repo == "" {
		return "", "", "", "", errors.New("仓库地址不合法：仓库名不能为空")
	}
	if !segmentPattern.MatchString(owner) || !segmentPattern.MatchString(repo) {
		return "", "", "", "", errors.New("仓库地址不合法：owner/repo 含非法字符")
	}

	switch {
	case len(segs) == 2:
		branch = defaultBranch(host)
	case len(segs) >= 4 && segs[2] == "tree":
		branch = strings.Join(segs[3:], "/")
		if !branchPattern.MatchString(branch) || strings.Contains(branch, "..") || strings.Contains(branch, "//") {
			return "", "", "", "", errors.New("仓库地址不合法：分支名含非法字符")
		}
	default:
		return "", "", "", "", errors.New("仓库地址不合法：仅支持仓库根地址或 /tree/<branch>")
	}
	return host, owner, repo, branch, nil
}

// defaultBranch 返回平台主干默认分支名。
func defaultBranch(host string) string {
	if host == HostGitee {
		return DefaultBranchGitee
	}
	return DefaultBranchGitHub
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
