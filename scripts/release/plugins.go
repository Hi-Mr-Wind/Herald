package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"gopkg.in/yaml.v3"

	"github.com/hi-mr-wind/herald/internal/plugin"
)

// pluginEntry 是 plugins.json 里的一条插件记录（社区插件索引的机器可读形态）。
type pluginEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Author      string `json:"author"`
	Description string `json:"description"`
	Runtime     string `json:"runtime"`
	Source      string `json:"source"` // plugins=官方，community=社区
	File        string `json:"file"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
}

// pluginManifest 是 plugin.yaml 中发布流程关心的字段子集。
type pluginManifest struct {
	ID          string `yaml:"id"`
	Name        string `yaml:"name"`
	Version     string `yaml:"version"`
	Author      string `yaml:"author"`
	Description string `yaml:"description"`
	Runtime     string `yaml:"runtime"`
}

// buildPlugins 打包 plugins/ 与 community/ 下的全部插件并生成 plugins.json。
// 私钥缺失时跳过（不产出未签名包：默认安装策略要求签名）。
func buildPlugins(root, outDir, keyPath string) ([]pluginEntry, error) {
	if _, err := os.Stat(keyPath); err != nil {
		fmt.Printf("  ! 未找到签名私钥 %s，跳过插件打包\n", keyPath)
		fmt.Println("    需要插件包时：go run ./cmd/plugesign -genkey -key keys/official.dev.key -pub keys/official.pub")
		return nil, nil
	}
	priv, err := plugin.LoadPrivateKey(keyPath)
	if err != nil {
		return nil, fmt.Errorf("读取私钥: %w", err)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}

	entries, err := discoverPlugins(root)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, nil
	}

	var out []pluginEntry
	seen := map[string]string{}
	for _, e := range entries {
		if prev, dup := seen[e.plugin.ID]; dup {
			return nil, fmt.Errorf("插件 id %q 重复：%s 与 %s", e.plugin.ID, prev, e.dir)
		}
		seen[e.plugin.ID] = e.dir

		pkg, err := plugin.BuildSignedPackage(e.dir, priv)
		if err != nil {
			return nil, fmt.Errorf("打包 %s: %w", e.plugin.ID, err)
		}
		file := e.plugin.ID + ".heraldplugin"
		full := filepath.Join(outDir, file)
		if err := os.WriteFile(full, pkg, 0o644); err != nil {
			return nil, err
		}
		sum, err := fileSHA256(full)
		if err != nil {
			return nil, err
		}
		out = append(out, pluginEntry{
			ID:          e.plugin.ID,
			Name:        e.plugin.Name,
			Version:     e.plugin.Version,
			Author:      e.plugin.Author,
			Description: e.plugin.Description,
			Runtime:     e.plugin.Runtime,
			Source:      e.source,
			File:        file,
			SHA256:      sum,
			Size:        int64(len(pkg)),
		})
		fmt.Printf("  · %-22s %-8s %s\n", e.plugin.ID, e.plugin.Version, file)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	catalog := map[string]any{
		"schema":  "herald.plugins/v1",
		"plugins": out,
	}
	raw, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		return nil, err
	}
	catalogPath := filepath.Join(filepath.Dir(outDir), "plugins.json")
	if err := os.WriteFile(catalogPath, append(raw, '\n'), 0o644); err != nil {
		return nil, err
	}
	return out, nil
}

// discovered 是一个待打包的插件目录。
type discovered struct {
	dir    string
	source string
	plugin pluginManifest
}

// discoverPlugins 扫描 plugins/ 与 community/ 下含 plugin.yaml 的目录。
func discoverPlugins(root string) ([]discovered, error) {
	var out []discovered
	for _, source := range []string{"plugins", "community"} {
		base := filepath.Join(root, source)
		entries, err := os.ReadDir(base)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			dir := filepath.Join(base, e.Name())
			manifestPath := filepath.Join(dir, "plugin.yaml")
			raw, err := os.ReadFile(manifestPath)
			if err != nil {
				continue // 无 plugin.yaml 的目录不算插件
			}
			var m pluginManifest
			if err := yaml.Unmarshal(raw, &m); err != nil {
				return nil, fmt.Errorf("解析 %s: %w", manifestPath, err)
			}
			if m.ID == "" {
				return nil, fmt.Errorf("%s 缺少 id", manifestPath)
			}
			out = append(out, discovered{dir: dir, source: source, plugin: m})
		}
	}
	return out, nil
}
