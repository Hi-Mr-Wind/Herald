package market

import (
	"errors"
	"strings"
	"testing"
)

func TestParseSourceURL(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		host    string
		owner   string
		repo    string
		branch  string
		wantErr string
	}{
		{name: "github 裸仓库", in: "https://github.com/acme/demo", host: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "github .git 后缀", in: "https://github.com/acme/demo.git", host: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "github /tree/ 单段分支", in: "https://github.com/acme/demo/tree/dev", host: "github", owner: "acme", repo: "demo", branch: "dev"},
		{name: "github /tree/ 多段分支", in: "https://github.com/acme/demo.git/tree/release/1.x", host: "github", owner: "acme", repo: "demo", branch: "release/1.x"},
		{name: "github 尾斜杠", in: "https://github.com/acme/demo/", host: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "github 忽略查询串", in: "https://github.com/acme/demo?tab=readme-ov-file", host: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "github 忽略片段", in: "https://github.com/acme/demo#readme", host: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "省略协议前缀", in: "github.com/acme/demo", host: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "主机大小写不敏感", in: "https://GitHub.com/acme/demo", host: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "gitee 裸仓库", in: "https://gitee.com/acme/demo", host: "gitee", owner: "acme", repo: "demo", branch: "master"},
		{name: "gitee .git 与 /tree/", in: "https://gitee.com/acme/demo.git/tree/dev", host: "gitee", owner: "acme", repo: "demo", branch: "dev"},

		{name: "非 github/gitee 域名", in: "https://gitlab.com/acme/demo", wantErr: "暂仅支持 GitHub/Gitee 公开仓库"},
		{name: "带子域伪装", in: "https://github.com.evil.com/acme/demo", wantErr: "暂仅支持 GitHub/Gitee 公开仓库"},
		{name: "不支持的协议", in: "ftp://github.com/acme/demo", wantErr: "不支持的协议"},
		{name: "空地址", in: "   ", wantErr: "不能为空"},
		{name: "缺仓库名", in: "https://github.com/acme", wantErr: "应形如"},
		{name: "owner 含非法字符", in: "https://github.com/acme$/demo", wantErr: "含非法字符"},
		{name: "repo 含非法字符", in: "https://github.com/acme/de mo", wantErr: "含非法字符"},
		{name: "多余路径段", in: "https://github.com/acme/demo/extra", wantErr: "仅支持仓库根地址或 /tree/<branch>"},
		{name: "tree 缺分支", in: "https://github.com/acme/demo/tree", wantErr: "仅支持仓库根地址或 /tree/<branch>"},
		{name: "分支含非法字符", in: "https://github.com/acme/demo/tree/fe ature", wantErr: "分支名含非法字符"},
		{name: "分支越界", in: "https://github.com/acme/demo/tree/..%2F..%2Fetc", wantErr: "分支名含非法字符"},
		{name: "携带用户信息", in: "https://user:pass@github.com/acme/demo", wantErr: "用户信息"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, owner, repo, branch, err := ParseSourceURL(tt.in)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("ParseSourceURL(%q) = %q/%q/%q/%q，期望错误 %q", tt.in, host, owner, repo, branch, tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseSourceURL(%q) 错误 %q，期望包含 %q", tt.in, err, tt.wantErr)
				}
				if strings.Contains(tt.wantErr, "暂仅支持") && !errors.Is(err, ErrUnsupportedHost) {
					t.Fatalf("错误 %q 应包装 ErrUnsupportedHost", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseSourceURL(%q) 报错: %v", tt.in, err)
			}
			if host != tt.host || owner != tt.owner || repo != tt.repo || branch != tt.branch {
				t.Fatalf("ParseSourceURL(%q) = %q/%q/%q/%q，期望 %q/%q/%q/%q",
					tt.in, host, owner, repo, branch, tt.host, tt.owner, tt.repo, tt.branch)
			}
		})
	}
}

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		a, b string
		want int
		ok   bool
	}{
		{"1.2.3", "1.2.3", 0, true},
		{"1.2.3", "1.2.10", -1, true}, // 数字比较而非字典序
		{"2.0.0", "1.9.9", 1, true},
		{"1.10.0", "1.9.9", 1, true},
		{"0.9.0", "1.0.0", -1, true},
		{"1.2", "1.2.0", 0, false},
		{"1.2.x", "1.2.0", 0, false},
		{"v1.2.3", "1.2.3", 0, false},
		{"1.2.3.4", "1.2.3", 0, false},
	}
	for _, tt := range tests {
		got, ok := compareVersions(tt.a, tt.b)
		if ok != tt.ok {
			t.Fatalf("compareVersions(%q, %q) ok = %v，期望 %v", tt.a, tt.b, ok, tt.ok)
		}
		if ok && got != tt.want {
			t.Fatalf("compareVersions(%q, %q) = %d，期望 %d", tt.a, tt.b, got, tt.want)
		}
	}
}
