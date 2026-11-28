package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// resolveNotes 生成发布说明：-notes 指定文件时原样使用，否则按产物清单自动生成。
func resolveNotes(root, notesFile, version, commit, buildTime string, archives []string, plugins []pluginEntry) (string, error) {
	if notesFile != "" {
		raw, err := os.ReadFile(filepath.Join(root, notesFile))
		if err != nil {
			return "", fmt.Errorf("读取发布说明: %w", err)
		}
		return string(raw), nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Herald %s\n\n", version)
	fmt.Fprintf(&b, "- 构建时间：%s\n", buildTime)
	fmt.Fprintf(&b, "- 提交：`%s`\n", commit)
	fmt.Fprintf(&b, "- 组件：`herald`（服务端）、`herald-mcp`（MCP Server）、`plugesign`（插件打包签名）\n")

	b.WriteString("\n## 下载\n\n按平台选择压缩包，解压即得可执行文件，无运行时依赖（前端已内嵌进单个二进制）。\n\n")
	b.WriteString("| 平台 | 文件 |\n|---|---|\n")
	sorted := append([]string{}, archives...)
	sort.Strings(sorted)
	for _, a := range sorted {
		base := filepath.Base(a)
		platform := platformLabel(base, version)
		fmt.Fprintf(&b, "| %s | `%s` |\n", platform, base)
	}

	b.WriteString("\n## 快速开始\n\n```bash\ncp config.example.toml config.toml   # 填入 [db] 的 driver 与 dsn\n./herald                             # Windows 用 herald.exe\n```\n\n")
	b.WriteString("打开 http://127.0.0.1:8080 ，初始账号 `admin` / `123456`（首次登录强制改密）。\n")

	if len(plugins) > 0 {
		b.WriteString("\n## 插件包\n\n")
		b.WriteString("官方与社区插件同时以 `.heraldplugin` 附件发布，可直接在管理台上传安装；\n")
		b.WriteString("也可以把本仓库地址填进「插件 → 市场」，一次识别全部插件。\n\n")
		b.WriteString("| 插件 | 版本 | 来源 | 文件 |\n|---|---|---|---|\n")
		for _, p := range plugins {
			fmt.Fprintf(&b, "| %s（`%s`） | %s | %s | `%s` |\n", p.Name, p.ID, p.Version, sourceLabel(p.Source), p.File)
		}
		b.WriteString("\n`plugins.json` 为同一批插件的机器可读索引（含 SHA-256）。\n")
	}

	b.WriteString("\n## 校验\n\n```bash\nsha256sum -c SHA256SUMS      # Windows: certutil -hashfile <文件> SHA256\n```\n")

	b.WriteString("\n## 仓库\n\n")
	b.WriteString("- GitHub：https://github.com/" + defaultGitHubRepo + "\n")
	b.WriteString("- Gitee：https://gitee.com/" + defaultGiteeRepo + "\n")
	b.WriteString("\n插件开发与提交社区插件见 `docs/plugin-development.md` 与 `community/README.md`。\n")
	return b.String(), nil
}

// platformLabel 从发布包文件名还原可读平台名。
func platformLabel(archive, version string) string {
	base := strings.TrimSuffix(strings.TrimSuffix(filepath.Base(archive), ".tar.gz"), ".zip")
	base = strings.TrimPrefix(base, "herald_"+version+"_")
	parts := strings.Split(base, "_")
	if len(parts) < 2 {
		return base
	}
	goos, arch := parts[0], parts[1]
	arch = strings.Replace(arch, "armv7", "armv7 (32-bit)", 1)
	return fmt.Sprintf("%s / %s", goosLabel(goos), arch)
}

// sourceLabel 插件来源的中文展示。
func sourceLabel(source string) string {
	if source == "community" {
		return "社区"
	}
	return "官方"
}
