package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// binaries 是随每个发布包分发的可执行文件（cmd 目录名即包名）。
var binaries = []string{"herald", "herald-mcp", "plugesign"}

// buildWeb 构建前端；产物写入 internal/api/web 供 go:embed 使用。
func buildWeb(root string) error {
	webDir := filepath.Join(root, "web")
	if _, err := os.Stat(filepath.Join(webDir, "node_modules")); err != nil {
		if err := runIn(webDir, npmCommand(), "ci"); err != nil {
			return fmt.Errorf("npm ci: %w", err)
		}
	}
	if err := runIn(webDir, npmCommand(), "run", "build"); err != nil {
		return fmt.Errorf("npm run build: %w", err)
	}
	return nil
}

// buildMatrix 按平台矩阵交叉编译三个二进制。
func buildMatrix(root, binDir string, targets []target, version, commit, buildTime string) error {
	ldflags := strings.Join([]string{
		"-s", "-w",
		"-X", versionPkgPath + ".Version=" + version,
		"-X", versionPkgPath + ".Commit=" + commit,
		"-X", versionPkgPath + ".BuildTime=" + buildTime,
	}, " ")

	for _, t := range targets {
		outDir := filepath.Join(binDir, t.name())
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return err
		}
		for _, bin := range binaries {
			out := filepath.Join(outDir, bin+t.exe())
			args := []string{"build", "-trimpath", "-buildvcs=false", "-ldflags", ldflags, "-o", out, "./cmd/" + bin}
			cmdEnv := []string{"CGO_ENABLED=0", "GOOS=" + t.GOOS, "GOARCH=" + t.GOARCH}
			if t.GOARM != "" {
				cmdEnv = append(cmdEnv, "GOARM="+t.GOARM)
			}
			if err := runWithEnv(root, cmdEnv, "go", args...); err != nil {
				return fmt.Errorf("编译 %s %s: %w", t.name(), bin, err)
			}
		}
		fmt.Printf("  · %-18s herald%s herald-mcp%s plugesign%s\n", t.name(), t.exe(), t.exe(), t.exe())
	}
	return nil
}

// runWithEnv 在指定环境变量叠加下执行命令。
func runWithEnv(dir string, extraEnv []string, name string, args ...string) error {
	return runInEnv(dir, append(os.Environ(), extraEnv...), name, args...)
}

// packageTargets 为每个平台组装目录树并压缩成发布包，返回压缩包路径列表。
func packageTargets(root, staged, binDir string, targets []target, version string) ([]string, error) {
	var archives []string
	for _, t := range targets {
		name := fmt.Sprintf("herald_%s_%s", version, t.name())
		stage := filepath.Join(staged, name)
		if err := os.RemoveAll(stage); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(stage, 0o755); err != nil {
			return nil, err
		}

		// 二进制。
		for _, bin := range binaries {
			src := filepath.Join(binDir, t.name(), bin+t.exe())
			if err := copyFile(src, filepath.Join(stage, bin+t.exe()), 0o755); err != nil {
				return nil, err
			}
		}
		// 许可证与说明。
		for _, f := range []string{"LICENSE", "README.md", "README.zh-CN.md", "config.example.toml", "config.example.yaml"} {
			if err := copyFile(filepath.Join(root, f), filepath.Join(stage, f), 0o644); err != nil {
				return nil, fmt.Errorf("复制 %s: %w", f, err)
			}
		}
		// 文档与官方插件源码目录（开箱即用：默认从 ./plugins 加载）。
		for _, dir := range []string{"docs", "plugins", "community"} {
			src := filepath.Join(root, dir)
			if _, err := os.Stat(src); err != nil {
				continue
			}
			if err := copyTree(src, filepath.Join(stage, dir)); err != nil {
				return nil, fmt.Errorf("复制 %s: %w", dir, err)
			}
		}

		out := filepath.Join(staged, name+t.archiveExt())
		if t.GOOS == "windows" {
			err := zipTree(stage, out)
			if err != nil {
				return nil, err
			}
		} else {
			if err := tarGzTree(stage, out); err != nil {
				return nil, err
			}
		}
		if err := os.RemoveAll(stage); err != nil {
			return nil, err
		}
		archives = append(archives, out)
		fmt.Printf("  · %s\n", filepath.Base(out))
	}
	return archives, nil
}

// buildDocs 构建 VitePress 文档站并打包为独立附件。
func buildDocs(root, staged, version string) (string, error) {
	siteDir := filepath.Join(root, "site")
	if _, err := os.Stat(filepath.Join(siteDir, "node_modules")); err != nil {
		if err := runIn(siteDir, npmCommand(), "ci"); err != nil {
			return "", fmt.Errorf("npm ci: %w", err)
		}
	}
	if err := runIn(siteDir, npmCommand(), "run", "build"); err != nil {
		return "", fmt.Errorf("npm run build: %w", err)
	}
	dist := filepath.Join(siteDir, ".vitepress", "dist")
	out := filepath.Join(staged, fmt.Sprintf("herald_%s_docs.zip", version))
	if err := zipTree(dist, out); err != nil {
		return "", err
	}
	fmt.Printf("  · %s\n", filepath.Base(out))
	return out, nil
}

// writeChecksums 为发布目录内的全部附件生成 SHA256SUMS（相对路径、POSIX 分隔符）。
func writeChecksums(staged, outPath string) error {
	var files []string
	entries, err := os.ReadDir(staged)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || e.Name() == "SHA256SUMS" || e.Name() == "RELEASE_NOTES.md" {
			continue
		}
		files = append(files, e.Name())
	}
	pluginDir := filepath.Join(staged, "plugins")
	if pluginEntries, err := os.ReadDir(pluginDir); err == nil {
		for _, e := range pluginEntries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".heraldplugin") {
				continue
			}
			files = append(files, path.Join("plugins", e.Name()))
		}
	}
	sort.Strings(files)

	var b strings.Builder
	for _, rel := range files {
		sum, err := fileSHA256(filepath.Join(staged, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s  %s\n", sum, rel)
	}
	if err := os.WriteFile(outPath, []byte(b.String()), 0o644); err != nil {
		return err
	}
	fmt.Printf("  · %d 个附件已记录\n", len(files))
	return nil
}

// releaseAssets 汇总要上传的附件（顺序即上传顺序）。
func releaseAssets(staged string, archives []string, plugins []pluginEntry, docsArchive string) []string {
	assets := append([]string{}, archives...)
	assets = append(assets, filepath.Join(staged, "SHA256SUMS"))
	if len(plugins) > 0 {
		assets = append(assets, filepath.Join(staged, "plugins.json"))
		for _, p := range plugins {
			assets = append(assets, filepath.Join(staged, "plugins", p.File))
		}
	}
	if docsArchive != "" {
		assets = append(assets, docsArchive)
	}
	return assets
}

// copyFile 复制单个文件并设置权限。
func copyFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// copyTree 递归复制目录（保留相对结构与文件权限）。
func copyTree(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil // 跳过符号链接等特殊文件
		}
		mode := os.FileMode(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		return copyFile(p, target, mode)
	})
}

// zipTree 把目录打包为 zip（入口含目录名，便于解压出单层目录）。
func zipTree(srcDir, outPath string) error {
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	base := filepath.Base(srcDir)

	err = filepath.Walk(srcDir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		name := path.Join(base, filepath.ToSlash(rel))
		if info.IsDir() {
			_, err := zw.Create(name + "/")
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = name
		hdr.Method = zip.Deflate
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(w, in)
		return err
	})
	if err != nil {
		zw.Close()
		return err
	}
	return zw.Close()
}

// tarGzTree 把目录打包为 .tar.gz（入口含目录名，保留可执行位）。
func tarGzTree(srcDir, outPath string) error {
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	base := filepath.Base(srcDir)

	err = filepath.Walk(srcDir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		link := path.Join(base, filepath.ToSlash(rel))
		if info.IsDir() {
			return tw.WriteHeader(&tar.Header{Name: link + "/", Mode: 0o755, Typeflag: tar.TypeDir, ModTime: info.ModTime()})
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		mode := int64(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{
			Name: link, Mode: mode, Size: info.Size(), Typeflag: tar.TypeReg, ModTime: info.ModTime(),
		}); err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(tw, in)
		return err
	})
	if err != nil {
		tw.Close()
		gw.Close()
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gw.Close()
}

// fileSHA256 返回文件的十六进制 SHA-256。
func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// goosLabel 用于发布说明里的平台展示。
func goosLabel(goos string) string {
	switch goos {
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	case "darwin":
		return "macOS"
	case "freebsd":
		return "FreeBSD"
	}
	return goos
}

// hostArch 返回当前主机架构（构建日志用）。
func hostArch() string {
	return runtime.GOOS + "/" + runtime.GOARCH
}
