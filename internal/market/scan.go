package market

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// manifestFile 是插件清单文件名（与 plugin.Manager 一致）。
const manifestFile = "plugin.yaml"

// scannedPlugin 是归档中一个插件目录的扫描结果。
type scannedPlugin struct {
	dir  string // 插件目录（归档内路径，"" = 归档根）
	info pluginManifest
}

// pluginManifest 是 plugin.yaml 的市场字段子集。
type pluginManifest struct {
	ID          string `yaml:"id"`
	Name        string `yaml:"name"`
	Version     string `yaml:"version"`
	Description string `yaml:"description"`
}

// scanArchive 扫描仓库归档中的 plugin.yaml：凡含 plugin.yaml 的目录 = 一个插件，
// 解析 id/name/version/description，按 id 排序返回。
func scanArchive(data []byte) ([]scannedPlugin, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("仓库归档不是合法 zip: %w", err)
	}
	if len(zr.File) > maxArchiveEntries {
		return nil, fmt.Errorf("仓库归档条目数超过 %d 上限", maxArchiveEntries)
	}
	var out []scannedPlugin
	seen := map[string]string{} // plugin id → dir
	for _, f := range zr.File {
		name, err := normalizeEntry(f.Name)
		if err != nil {
			return nil, fmt.Errorf("仓库归档: %w", err)
		}
		if f.FileInfo().IsDir() || strings.HasSuffix(name, "/") {
			continue
		}
		if path.Base(name) != manifestFile {
			continue
		}
		dir := path.Dir(name)
		if dir == "." {
			dir = ""
		}
		raw, err := readZipEntry(f, maxManifestBytes)
		if err != nil {
			return nil, err
		}
		m, err := parseManifest(raw, name)
		if err != nil {
			return nil, err
		}
		if prev, dup := seen[m.ID]; dup {
			return nil, fmt.Errorf("插件 id %q 在仓库中重复（%s 与 %s）", m.ID, dirLabel(prev), dirLabel(dir))
		}
		seen[m.ID] = dir
		out = append(out, scannedPlugin{dir: dir, info: m})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].info.ID < out[j].info.ID })
	return out, nil
}

// dirLabel 用于错误展示（空目录显示为仓库根）。
func dirLabel(dir string) string {
	if dir == "" {
		return "仓库根"
	}
	return dir
}

// parseManifest 解析 plugin.yaml 的市场字段；id 必填，name 缺省取 id。
func parseManifest(data []byte, entry string) (pluginManifest, error) {
	var m pluginManifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("解析 %s 失败: %w", entry, err)
	}
	m.ID = strings.TrimSpace(m.ID)
	if m.ID == "" {
		return m, fmt.Errorf("解析 %s 失败: 缺少 id", entry)
	}
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" {
		m.Name = m.ID
	}
	return m, nil
}

// toPluginInfos 把扫描结果映射为识别结果。
func toPluginInfos(found []scannedPlugin) []MarketPluginInfo {
	out := make([]MarketPluginInfo, 0, len(found))
	for _, p := range found {
		out = append(out, MarketPluginInfo{
			ID:          p.info.ID,
			Name:        p.info.Name,
			Version:     p.info.Version,
			Description: p.info.Description,
		})
	}
	return out
}

// repackPlugin 把归档内 dir 目录重打包为根布局 .heraldplugin（zip）：
// 条目去掉目录前缀直接放根（plugin.Manager 接受的布局），
// 嵌套插件目录与符号链接不入包。包体上限沿用 plugin.Manager：
// 单文件 4MB、总量 8MB、条目 ≤ 200。
func repackPlugin(data []byte, dir string, found []scannedPlugin) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("仓库归档不是合法 zip: %w", err)
	}
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	// 嵌套插件目录（本插件目录之下还含 plugin.yaml 的目录）不打进包里。
	var nested []string
	for _, p := range found {
		if p.dir == dir {
			continue
		}
		if dir == "" || strings.HasPrefix(p.dir, prefix) {
			nested = append(nested, strings.TrimPrefix(p.dir, prefix)+"/")
		}
	}

	buf := &bytes.Buffer{}
	zw := zip.NewWriter(buf)
	count := 0
	var total int64
	for _, f := range zr.File {
		name, err := normalizeEntry(f.Name)
		if err != nil {
			return nil, fmt.Errorf("仓库归档: %w", err)
		}
		if f.FileInfo().IsDir() || strings.HasSuffix(name, "/") {
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			continue // 符号链接不入包（plugin.Manager 会拒收）
		}
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		rel := strings.TrimPrefix(name, prefix)
		if rel == "" || underAny(rel, nested) {
			continue
		}
		if f.UncompressedSize64 > maxZipFileBytes {
			return nil, fmt.Errorf("插件包文件 %q 超过 %d 字节上限", rel, maxZipFileBytes)
		}
		count++
		if count > maxZipFiles {
			return nil, fmt.Errorf("插件包条目数超过 %d 上限", maxZipFiles)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("读取归档条目 %s: %w", name, err)
		}
		w, err := zw.Create(rel)
		if err != nil {
			_ = rc.Close()
			return nil, fmt.Errorf("写入插件包条目 %s: %w", rel, err)
		}
		n, err := io.Copy(w, io.LimitReader(rc, maxZipFileBytes+1))
		_ = rc.Close()
		if err != nil {
			return nil, fmt.Errorf("读取归档条目 %s: %w", name, err)
		}
		if n > maxZipFileBytes {
			return nil, fmt.Errorf("插件包文件 %q 超过 %d 字节上限", rel, maxZipFileBytes)
		}
		total += n
		if total > maxZipTotalBytes {
			return nil, fmt.Errorf("插件包总量超过 %d 字节上限", maxZipTotalBytes)
		}
	}
	if count == 0 {
		return nil, fmt.Errorf("插件目录 %q 重打包后为空", dirLabel(dir))
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("关闭插件包: %w", err)
	}
	return buf.Bytes(), nil
}

// underAny 判断 rel 是否落在任一前缀目录之下。
func underAny(rel string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(rel, p) {
			return true
		}
	}
	return false
}

// normalizeEntry 校验归档条目路径并返回以 / 分隔的相对路径：
// 拒绝空路径、绝对路径、盘符路径与任何 .. 段（zip-slip）。
func normalizeEntry(name string) (string, error) {
	n := strings.ReplaceAll(name, "\\", "/")
	n = strings.TrimPrefix(n, "./")
	if n == "" {
		return "", fmt.Errorf("归档包含空路径条目 %q", name)
	}
	if strings.HasPrefix(n, "/") {
		return "", fmt.Errorf("归档包含绝对路径条目 %q：已拒绝", name)
	}
	if len(n) >= 2 && n[1] == ':' {
		return "", fmt.Errorf("归档包含盘符路径条目 %q：已拒绝", name)
	}
	for _, seg := range strings.Split(n, "/") {
		if seg == ".." {
			return "", fmt.Errorf("归档包含越界条目 %q（zip-slip）：已拒绝", name)
		}
	}
	return n, nil
}

// readZipEntry 读取归档条目内容（maxBytes 上限）。
func readZipEntry(f *zip.File, maxBytes int64) ([]byte, error) {
	if f.UncompressedSize64 > uint64(maxBytes) {
		return nil, fmt.Errorf("条目 %s 超过 %d 字节上限", f.Name, maxBytes)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("打开条目 %s: %w", f.Name, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取条目 %s: %w", f.Name, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("条目 %s 超过 %d 字节上限", f.Name, maxBytes)
	}
	return data, nil
}
