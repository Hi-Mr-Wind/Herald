package market

import (
	"strings"
	"testing"
)

func TestParseSourceURL(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		kind    string
		owner   string
		repo    string
		branch  string
		base    string
		wantErr string
	}{
		{name: "github 裸仓库", in: "https://github.com/acme/demo", kind: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "github .git 后缀", in: "https://github.com/acme/demo.git", kind: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "github /tree/ 单段分支", in: "https://github.com/acme/demo/tree/dev", kind: "github", owner: "acme", repo: "demo", branch: "dev"},
		{name: "github /tree/ 多段分支", in: "https://github.com/acme/demo.git/tree/release/1.x", kind: "github", owner: "acme", repo: "demo", branch: "release/1.x"},
		{name: "github 尾斜杠", in: "https://github.com/acme/demo/", kind: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "github 忽略查询串", in: "https://github.com/acme/demo?tab=readme-ov-file", kind: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "github 忽略片段", in: "https://github.com/acme/demo#readme", kind: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "省略协议前缀", in: "github.com/acme/demo", kind: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "主机大小写不敏感", in: "https://GitHub.com/acme/demo", kind: "github", owner: "acme", repo: "demo", branch: "main"},
		{name: "gitee 裸仓库", in: "https://gitee.com/acme/demo", kind: "gitee", owner: "acme", repo: "demo", branch: "master"},
		{name: "gitee .git 与 /tree/", in: "https://gitee.com/acme/demo.git/tree/dev", kind: "gitee", owner: "acme", repo: "demo", branch: "dev"},

		// 自建 Git：Gitea / GitLab / Gogs 等，形态降级为 git，默认分支按 main。
		{name: "自建 Gitea 裸仓库", in: "https://git.example.com/acme/demo", kind: "git", owner: "acme", repo: "demo", branch: "main"},
		{name: "自建 Gitea 网页树地址", in: "https://gitea.com/acme/demo/src/branch/dev", kind: "git", owner: "acme", repo: "demo", branch: "dev"},
		{name: "自建 GitLab 网页树地址", in: "https://gitlab.com/acme/demo/-/tree/dev", kind: "git", owner: "acme", repo: "demo", branch: "dev"},
		{name: "自建 Git 带端口", in: "http://git.internal:3000/acme/demo", kind: "git", owner: "acme", repo: "demo", branch: "main", base: "http://git.internal:3000"},
		{name: "子域主机视为自建 Git", in: "https://github.com.evil.com/acme/demo", kind: "git", owner: "acme", repo: "demo", branch: "main"},

		{name: "不支持的协议", in: "ftp://github.com/acme/demo", wantErr: "不支持的协议"},
		{name: "空地址", in: "   ", wantErr: "不能为空"},
		{name: "缺仓库名", in: "https://github.com/acme", wantErr: "应形如"},
		{name: "owner 含非法字符", in: "https://github.com/acme$/demo", wantErr: "含非法字符"},
		{name: "repo 含非法字符", in: "https://github.com/acme/de mo", wantErr: "含非法字符"},
		{name: "多余路径段", in: "https://github.com/acme/demo/extra", wantErr: "仅支持仓库根地址或 /tree/<branch>"},
		{name: "tree 缺分支", in: "https://github.com/acme/demo/tree", wantErr: "缺少分支名"},
		{name: "分支含非法字符", in: "https://github.com/acme/demo/tree/fe ature", wantErr: "分支名含非法字符"},
		{name: "分支越界", in: "https://github.com/acme/demo/tree/..%2F..%2Fetc", wantErr: "分支名含非法字符"},
		{name: "携带用户信息", in: "https://user:pass@github.com/acme/demo", wantErr: "用户信息"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ref, err := ParseSourceURL(tt.in)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("ParseSourceURL(%q) = %+v，期望错误 %q", tt.in, ref, tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseSourceURL(%q) 错误 %q，期望包含 %q", tt.in, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseSourceURL(%q) 报错: %v", tt.in, err)
			}
			if ref.Kind != tt.kind || ref.Owner != tt.owner || ref.Repo != tt.repo || ref.Branch != tt.branch {
				t.Fatalf("ParseSourceURL(%q) = %s/%s/%s/%s，期望 %s/%s/%s/%s",
					tt.in, ref.Kind, ref.Owner, ref.Repo, ref.Branch, tt.kind, tt.owner, tt.repo, tt.branch)
			}
			if tt.base != "" && ref.Base != tt.base {
				t.Fatalf("ParseSourceURL(%q) Base = %q，期望 %q", tt.in, ref.Base, tt.base)
			}
			if tt.base == "" && ref.Base == "" {
				t.Fatalf("ParseSourceURL(%q) 缺少 Base", tt.in)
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

// TestArchiveCandidates 校验按源形态选择归档地址：GitHub/Gitee 走官方路径，
// 自建 Git 依次尝试 Gitea/Gogs 与 GitLab 路径。
func TestArchiveCandidates(t *testing.T) {
	c := Client{}

	gh, err := ParseSourceURL("https://github.com/acme/demo")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.archiveCandidates(gh, "main"); len(got) != 1 || got[0] != "https://codeload.github.com/acme/demo/zip/refs/heads/main" {
		t.Fatalf("github 归档地址 = %v", got)
	}

	ge, err := ParseSourceURL("https://gitee.com/acme/demo")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.archiveCandidates(ge, "master"); len(got) != 1 || got[0] != "https://gitee.com/acme/demo/repository/archive/master.zip" {
		t.Fatalf("gitee 归档地址 = %v", got)
	}

	self, err := ParseSourceURL("https://git.example.com:3000/acme/demo")
	if err != nil {
		t.Fatal(err)
	}
	got := c.archiveCandidates(self, "main")
	want := []string{
		"https://git.example.com:3000/acme/demo/archive/main.zip",
		"https://git.example.com:3000/acme/demo/archive/refs/heads/main.zip",
		"https://git.example.com:3000/acme/demo/-/archive/main/demo-main.zip",
	}
	if len(got) != len(want) {
		t.Fatalf("自建 Git 归档地址数量 = %d，期望 %d：%v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("自建 Git 归档地址[%d] = %q，期望 %q", i, got[i], want[i])
		}
	}

	raws := c.rootManifestCandidates(self, "main")
	if len(raws) != 3 || raws[0] != "https://git.example.com:3000/acme/demo/raw/branch/main/plugin.yaml" {
		t.Fatalf("自建 Git raw 地址 = %v", raws)
	}
}
