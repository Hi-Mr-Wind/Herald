package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hi-mr-wind/herald/internal/api"
	"github.com/hi-mr-wind/herald/internal/engine"
	"github.com/hi-mr-wind/herald/internal/plugin"
	"github.com/hi-mr-wind/herald/internal/store/memstore"
)

// assetHarness 带独立资产目录的测试服（APIKey 开启鉴权，用于验证公开读免鉴权）。
type assetHarness struct {
	ts  *httptest.Server
	dir string
}

func newAssetHarness(t *testing.T, apiKey string) *assetHarness {
	t.Helper()
	dir := t.TempDir()
	st := memstore.New()
	reg := plugin.NewRegistry()
	if err := reg.Register(fakeProvider{}); err != nil {
		t.Fatal(err)
	}
	srv := &api.Server{
		Store: st, Plugins: reg,
		Enqueuer:  &engine.Enqueuer{Store: st, Plugins: reg, MaxAttempts: 3},
		APIKey:    apiKey,
		AssetsDir: dir,
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &assetHarness{ts: ts, dir: dir}
}

// upload 以 multipart/form-data 上传一个 file 字段（auth 为空则不带 Authorization）。
func (h *assetHarness) upload(t *testing.T, auth, filename string, content []byte) (*http.Response, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("POST", h.ts.URL+"/v1/assets", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

// pngBytes 返回魔数可识别为 image/png 的最小内容。
func pngBytes(seed byte) []byte {
	b := []byte("\x89PNG\r\n\x1a\n")
	return append(b, seed, seed, seed, seed)
}

// TestAssets_上传与魔数校验 魔数嗅探为准：真 PNG 201、HTML/二进制 415、
// 超 5MB 413、空文件 400、缺字段 400；文件名只存展示名（不落路径）。
func TestAssets_上传与魔数校验(t *testing.T) {
	h := newAssetHarness(t, "secret")

	// 合法 PNG → 201 + 元数据。
	resp, out := h.upload(t, "secret", "chart.png", pngBytes(1))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("PNG 上传应 201: %d %v", resp.StatusCode, out)
	}
	id, _ := out["id"].(string)
	if !strings.HasPrefix(id, "ast_") || len(id) != 4+32 {
		t.Fatalf("id 应为 ast_+32hex: %q", id)
	}
	if out["mime"] != "image/png" || out["name"] != "chart.png" {
		t.Fatalf("元数据不符: %v", out)
	}
	if out["url"] != "/v1/assets/"+id {
		t.Fatalf("url 不符: %v", out)
	}

	// 扩展名骗不了魔数：.png 的 HTML → 415。
	resp, out = h.upload(t, "secret", "evil.png", []byte("<html><body>hi</body></html>"))
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("HTML 应 415: %d %v", resp.StatusCode, out)
	}
	// 未知二进制 → 415。
	resp, out = h.upload(t, "secret", "blob.png", []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07})
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("二进制应 415: %d %v", resp.StatusCode, out)
	}
	// 空文件 → 400。
	resp, out = h.upload(t, "secret", "empty.txt", nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("空文件应 400: %d %v", resp.StatusCode, out)
	}
	// 超 5MB → 413。
	resp, out = h.upload(t, "secret", "big.txt", bytes.Repeat([]byte("a"), 5<<20+1))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("超 5MB 应 413: %d %v", resp.StatusCode, out)
	}
	// 缺 file 字段 → 400。
	req, _ := http.NewRequest("POST", h.ts.URL+"/v1/assets", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer secret")
	if resp2, err := h.ts.Client().Do(req); err == nil {
		defer resp2.Body.Close()
		if resp2.StatusCode != http.StatusBadRequest {
			t.Fatalf("缺 file 应 400: %d", resp2.StatusCode)
		}
	}

	// 文件名带路径 → 只存展示名。
	resp, out = h.upload(t, "secret", `..\..\evil.png`, pngBytes(2))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("路径文件名应可上传: %d %v", resp.StatusCode, out)
	}
	if got, _ := out["name"].(string); got != "evil.png" {
		t.Fatalf("文件名应剥离路径部分, got %q", got)
	}
}

// TestAssets_去重 同内容重复上传返回原条目（200 而非 201、原名原时间），
// 目录不重复落文件。
func TestAssets_去重(t *testing.T) {
	h := newAssetHarness(t, "")
	content := pngBytes(7)

	resp, out := h.upload(t, "", "first.png", content)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("首次应 201: %d %v", resp.StatusCode, out)
	}
	id, _ := out["id"].(string)
	created, _ := out["created_at"].(string)

	resp2, out2 := h.upload(t, "", "second.png", content)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("重复上传应 200: %d %v", resp2.StatusCode, out2)
	}
	if out2["id"] != id {
		t.Fatalf("重复上传应返回原 id: %v vs %v", out2["id"], id)
	}
	if got, _ := out2["name"].(string); got != "first.png" {
		t.Fatalf("重复上传应保留原名 first.png, got %q", got)
	}
	if got, _ := out2["created_at"].(string); got != created {
		t.Fatalf("重复上传不应刷新 created_at: %q vs %q", got, created)
	}

	// 列表 total=1。
	req, _ := http.NewRequest("GET", h.ts.URL+"/v1/admin/assets", nil)
	resp3, err := h.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	page := map[string]any{}
	_ = json.NewDecoder(resp3.Body).Decode(&page)
	if page["total"] != float64(1) {
		t.Fatalf("去重后 total 应为 1: %v", page)
	}
}

// TestAssets_公开读免鉴权 GET /v1/assets/{id} 在配置了 APIKey 的服务上仍免鉴权
// （前端 <img> 直连）；POST /v1/assets 与管理端点照常鉴权；缓存头 immutable。
func TestAssets_公开读免鉴权(t *testing.T) {
	h := newAssetHarness(t, "secret")

	// POST 无鉴权 → 401。
	resp, _ := h.upload(t, "", "a.png", pngBytes(3))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST 无鉴权应 401: %d", resp.StatusCode)
	}
	// 有鉴权上传。
	_, out := h.upload(t, "secret", "a.png", pngBytes(3))
	id, _ := out["id"].(string)
	if id == "" {
		t.Fatalf("上传失败: %v", out)
	}

	// GET 公开读（无 Authorization）→ 200 + 正确 Content-Type + 强缓存。
	req, _ := http.NewRequest("GET", h.ts.URL+"/v1/assets/"+id, nil)
	resp2, err := h.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("公开读应 200: %d", resp2.StatusCode)
	}
	if ct := resp2.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type 应为 image/png, got %q", ct)
	}
	if cc := resp2.Header.Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control 不符: %q", cc)
	}
	body, _ := io.ReadAll(resp2.Body)
	if !bytes.HasPrefix(body, []byte("\x89PNG")) {
		t.Fatalf("返回内容应为 PNG 字节: %x", body[:8])
	}

	// 管理端点仍鉴权。
	req3, _ := http.NewRequest("GET", h.ts.URL+"/v1/admin/assets", nil)
	if resp3, err := h.ts.Client().Do(req3); err == nil {
		defer resp3.Body.Close()
		if resp3.StatusCode != http.StatusUnauthorized {
			t.Fatalf("管理列表无鉴权应 401: %d", resp3.StatusCode)
		}
	}
}

// TestAssets_列表与删除 删除后公开读 404、文件落盘清理；非法 id 404/400。
func TestAssets_列表与删除(t *testing.T) {
	h := newAssetHarness(t, "")
	_, out := h.upload(t, "", "gone.png", pngBytes(9))
	id, _ := out["id"].(string)

	// 文件确实落在 <dir>/<id2>/<id>（两级目录）。
	shard := id[4:6]
	path := filepath.Join(h.dir, shard, id)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("文件应落在两级目录 %s: %v", path, err)
	}

	// 列表（默认分页外壳）。
	req, _ := http.NewRequest("GET", h.ts.URL+"/v1/admin/assets?limit=10&offset=0", nil)
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	page := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&page)
	resp.Body.Close()
	items, _ := page["items"].([]any)
	if page["total"] != float64(1) || len(items) != 1 {
		t.Fatalf("列表不符: %v", page)
	}

	// 删除 → 204，文件同步消失。
	req2, _ := http.NewRequest("DELETE", h.ts.URL+"/v1/admin/assets/"+id, nil)
	resp2, err := h.ts.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNoContent {
		t.Fatalf("删除应 204: %d", resp2.StatusCode)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("删除后文件应消失: %v", err)
	}
	// 公开读 404。
	req3, _ := http.NewRequest("GET", h.ts.URL+"/v1/assets/"+id, nil)
	resp3, _ := h.ts.Client().Do(req3)
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusNotFound {
		t.Fatalf("删除后公开读应 404: %d", resp3.StatusCode)
	}
	// 非法 id：公开读 404、管理删除 400。
	req4, _ := http.NewRequest("GET", h.ts.URL+"/v1/assets/../../etc/passwd", nil)
	resp4, _ := h.ts.Client().Do(req4)
	resp4.Body.Close()
	if resp4.StatusCode != http.StatusNotFound {
		t.Fatalf("非法 id 公开读应 404: %d", resp4.StatusCode)
	}
	req5, _ := http.NewRequest("DELETE", h.ts.URL+"/v1/admin/assets/bogus", nil)
	resp5, _ := h.ts.Client().Do(req5)
	resp5.Body.Close()
	if resp5.StatusCode != http.StatusBadRequest {
		t.Fatalf("非法 id 删除应 400: %d", resp5.StatusCode)
	}
}
