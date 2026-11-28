// Command release 打包 Herald 的多平台发行版，并可一键发布到 GitHub 与 Gitee。
//
// 一条命令完成：构建前端 → 交叉编译（Windows / Linux / macOS × amd64 / arm64 / armv7）
// → 组装发布包 → 打包并签名官方插件 → 生成 SHA256SUMS → 发布到两个代码托管平台的
// Release（含附件上传）。
//
// 用法：
//
//	go run ./scripts/release                          # 只在本地产出 dist/ 下的构建物
//	go run ./scripts/release -version v1.0.0 -publish  # 构建并发布到 GitHub + Gitee
//	go run ./scripts/release -dry-run                 # 只打印将要执行的步骤与产物清单
//
// 发布凭据（仅在 -publish 时需要）：
//
//	GITHUB_TOKEN   GitHub PAT（repo 权限）；可用 GH_TOKEN 代替
//	GITEE_TOKEN    Gitee 私人令牌（projects 权限）；可用 GITEE_ACCESS_TOKEN 代替
//
// 插件签名私钥默认取 keys/official.dev.key（不入库）；缺失时跳过插件包并给出提示。
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// 仓库常量：发布目标与构建期注入路径。
const (
	defaultGitHubRepo = "Hi-Mr-Wind/Herald"
	defaultGiteeRepo  = "MR-wind/herald"
	versionPkgPath    = "github.com/hi-mr-wind/herald/internal/version"
)

// target 是一个交叉编译目标。
type target struct {
	GOOS   string
	GOARCH string
	GOARM  string // 仅 linux/arm 使用
}

// name 返回发布包文件名里的平台段，例如 linux_armv7。
func (t target) name() string {
	if t.GOARM != "" {
		return t.GOOS + "_" + t.GOARCH + "v" + t.GOARM
	}
	return t.GOOS + "_" + t.GOARCH
}

// exe 返回二进制后缀。
func (t target) exe() string {
	if t.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// archiveExt 返回发布包扩展名。
func (t target) archiveExt() string {
	if t.GOOS == "windows" {
		return ".zip"
	}
	return ".tar.gz"
}

// allTargets 是默认发布的平台矩阵。
var allTargets = []target{
	{"windows", "amd64", ""},
	{"windows", "arm64", ""},
	{"linux", "amd64", ""},
	{"linux", "arm64", ""},
	{"linux", "arm", "7"},
	{"darwin", "amd64", ""},
	{"darwin", "arm64", ""},
}

// options 汇总命令行开关。
type options struct {
	version   string
	targets   string
	outDir    string
	pluginKey string
	notesFile string
	github    string
	gitee     string
	publish   bool
	dryRun    bool
	skipWeb   bool
	noPlugins bool
	withDocs  bool
}

func main() {
	var o options
	flag.StringVar(&o.version, "version", "", "版本号（如 v1.0.0）；缺省取 git describe --tags --always")
	flag.StringVar(&o.targets, "targets", "all", "目标平台：all 或逗号分隔的 os/arch 列表（如 linux/amd64,darwin/arm64）")
	flag.StringVar(&o.outDir, "out", "dist", "构建产物输出目录")
	flag.StringVar(&o.pluginKey, "plugin-key", filepath.Join("keys", "official.dev.key"), "官方插件签名私钥（缺失则跳过插件包）")
	flag.StringVar(&o.notesFile, "notes", "", "发布说明 Markdown 文件；缺省自动生成")
	flag.StringVar(&o.github, "github-repo", defaultGitHubRepo, "GitHub 仓库（owner/repo）")
	flag.StringVar(&o.gitee, "gitee-repo", defaultGiteeRepo, "Gitee 仓库（owner/repo）")
	flag.BoolVar(&o.publish, "publish", false, "构建完成后上传到 GitHub 与 Gitee Release")
	flag.BoolVar(&o.dryRun, "dry-run", false, "只打印计划，不构建、不上传")
	flag.BoolVar(&o.skipWeb, "skip-web", false, "跳过前端构建（复用已提交的 internal/api/web 产物）")
	flag.BoolVar(&o.noPlugins, "no-plugins", false, "跳过插件打包")
	flag.BoolVar(&o.withDocs, "docs", false, "额外构建文档站并打包为独立附件")
	flag.Parse()

	if err := run(o); err != nil {
		fmt.Fprintf(os.Stderr, "\n发布失败: %v\n", err)
		os.Exit(1)
	}
}

// run 是发布主流程。
func run(o options) error {
	root, err := repoRoot()
	if err != nil {
		return err
	}
	version, err := resolveVersion(root, o.version)
	if err != nil {
		return err
	}
	targets, err := parseTargets(o.targets)
	if err != nil {
		return err
	}
	outDir := filepath.Join(root, o.outDir)

	fmt.Printf("Herald 发布构建\n")
	fmt.Printf("  仓库     %s\n", root)
	fmt.Printf("  版本     %s\n", version)
	fmt.Printf("  平台     %s\n", joinTargets(targets))
	fmt.Printf("  产物目录 %s\n", outDir)

	if o.dryRun {
		fmt.Println("\n[dry-run] 将执行：")
		if !o.skipWeb {
			fmt.Println("  1. npm --prefix web ci && npm --prefix web run build")
		}
		fmt.Println("  2. go build " + joinTargets(targets) + "（herald / herald-mcp / plugesign）")
		fmt.Println("  3. 组装发布包 + SHA256SUMS")
		if !o.noPlugins {
			fmt.Printf("  4. 打包并签名插件（私钥 %s）\n", o.pluginKey)
		}
		if o.withDocs {
			fmt.Println("  5. 构建文档站并打包")
		}
		if o.publish {
			fmt.Printf("  6. 上传 Release：GitHub %s / Gitee %s\n", o.github, o.gitee)
		}
		return nil
	}

	// 1) 前端：产物直接写入 internal/api/web（go:embed 打包进主程序）。
	if !o.skipWeb {
		if err := step("构建前端", func() error { return buildWeb(root) }); err != nil {
			return err
		}
	}

	// 2) 交叉编译。
	staged := filepath.Join(outDir, version)
	binDir := filepath.Join(staged, "_bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return err
	}
	commit, buildTime := gitCommit(root), time.Now().UTC().Format(time.RFC3339)
	if err := step("交叉编译", func() error {
		return buildMatrix(root, binDir, targets, version, commit, buildTime)
	}); err != nil {
		return err
	}

	// 3) 组装发布包。
	var archives []string
	if err := step("组装发布包", func() error {
		var err error
		archives, err = packageTargets(root, staged, binDir, targets, version)
		return err
	}); err != nil {
		return err
	}

	// 4) 插件包。
	var plugins []pluginEntry
	if !o.noPlugins {
		pluginDir := filepath.Join(staged, "plugins")
		if err := step("打包插件", func() error {
			var err error
			plugins, err = buildPlugins(root, pluginDir, filepath.Join(root, o.pluginKey))
			return err
		}); err != nil {
			return err
		}
	}

	// 5) 文档站（可选）。
	var docsArchive string
	if o.withDocs {
		if err := step("构建文档站", func() error {
			var err error
			docsArchive, err = buildDocs(root, staged, version)
			return err
		}); err != nil {
			return err
		}
	}

	// 6) 校验和。
	sumsPath := filepath.Join(staged, "SHA256SUMS")
	if err := step("生成 SHA256SUMS", func() error {
		return writeChecksums(staged, sumsPath)
	}); err != nil {
		return err
	}

	// 7) 发布说明。
	notes, err := resolveNotes(root, o.notesFile, version, commit, buildTime, archives, plugins)
	if err != nil {
		return err
	}
	notesPath := filepath.Join(staged, "RELEASE_NOTES.md")
	if err := os.WriteFile(notesPath, []byte(notes), 0o644); err != nil {
		return err
	}

	fmt.Printf("\n构建完成：%s\n", staged)
	for _, a := range archives {
		fmt.Printf("  · %s\n", filepath.Base(a))
	}
	if len(plugins) > 0 {
		fmt.Printf("  · %d 个插件包 + plugins.json\n", len(plugins))
	}
	if docsArchive != "" {
		fmt.Printf("  · %s\n", filepath.Base(docsArchive))
	}

	// 8) 发布。
	if o.publish {
		assets := releaseAssets(staged, archives, plugins, docsArchive)
		var failures []string
		runPublish := func(host string, fn func() error) {
			fmt.Printf("\n==> 发布到 %s\n", host)
			switch err := fn(); {
			case err == nil:
			case isSkipped(err):
				fmt.Printf("  - %v\n", err)
			default:
				fmt.Fprintf(os.Stderr, "  ! %s 发布失败: %v\n", host, err)
				failures = append(failures, host+": "+err.Error())
			}
		}
		runPublish("GitHub", func() error { return publishGitHub(o.github, version, notes, assets) })
		runPublish("Gitee", func() error { return publishGitee(o.gitee, version, notes, assets) })
		if len(failures) > 0 {
			return errors.New(strings.Join(failures, "；"))
		}
	}
	return nil
}

// step 打印步骤标题并执行动作。
func step(title string, fn func() error) error {
	fmt.Printf("\n==> %s\n", title)
	if err := fn(); err != nil {
		return fmt.Errorf("%s: %w", title, err)
	}
	return nil
}

// repoRoot 从当前目录向上查找 go.mod。
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("未找到 go.mod：请在仓库内运行")
		}
		dir = parent
	}
}

// resolveVersion 取版本号：显式参数 > git describe。
func resolveVersion(root, explicit string) (string, error) {
	if v := strings.TrimSpace(explicit); v != "" {
		return normalizeVersion(v), nil
	}
	out, err := gitOutput(root, "describe", "--tags", "--always", "--dirty")
	if err != nil || strings.TrimSpace(out) == "" {
		return "dev", nil
	}
	return normalizeVersion(out), nil
}

// normalizeVersion 去掉空白与 dirty 标记；以数字开头的版本补 v 前缀，
// 例如 1.2.3 → v1.2.3。git describe 在无 tag 时给出的是裸哈希，原样保留。
func normalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimSuffix(v, "-dirty")
	if v == "" {
		return "dev"
	}
	// 形如 1.2.3 的版本补 v 前缀；裸哈希（git describe --always）原样保留。
	if v[0] >= '0' && v[0] <= '9' && strings.Contains(v, ".") {
		return "v" + v
	}
	return v
}

// parseTargets 解析 -targets。
func parseTargets(spec string) ([]target, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" || spec == "all" {
		return allTargets, nil
	}
	var out []target
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		parts := strings.Split(item, "/")
		if len(parts) != 2 {
			return nil, fmt.Errorf("目标 %q 不是 os/arch 形式", item)
		}
		t := target{GOOS: parts[0], GOARCH: parts[1]}
		if t.GOARCH == "arm" {
			t.GOARM = "7"
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil, errors.New("-targets 没有解析出任何目标")
	}
	return out, nil
}

// joinTargets 拼接平台列表用于日志。
func joinTargets(ts []target) string {
	names := make([]string, len(ts))
	for i, t := range ts {
		names[i] = t.name()
	}
	return strings.Join(names, ", ")
}

// npmCommand 返回当前平台的 npm 可执行名。
func npmCommand() string {
	if runtime.GOOS == "windows" {
		return "npm.cmd"
	}
	return "npm"
}

// runIn 在 dir 下执行命令，输出直连终端。
func runIn(dir, name string, args ...string) error {
	return runInEnv(dir, os.Environ(), name, args...)
}

// runInEnv 在 dir 下以指定环境变量执行命令，输出直连终端。
func runInEnv(dir string, env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = env
	return cmd.Run()
}

// gitOutput 执行 git 并返回 trimmed stdout。
func gitOutput(root string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// gitCommit 返回短提交哈希。
func gitCommit(root string) string {
	out, err := gitOutput(root, "rev-parse", "--short=9", "HEAD")
	if err != nil {
		return "unknown"
	}
	return out
}
