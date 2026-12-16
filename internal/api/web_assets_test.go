package api_test

// 管理台内嵌静态资源：public/ 根级文件（logo/favicon）必须可直接访问。
// 回归背景：只挂 /assets/ 时 /logo-dark.svg 404，部署后登录页与顶栏 logo 全部消失。

import (
	"io"
	"net/http"
	"testing"
)

func TestStaticPublicAssets(t *testing.T) {
	// 配置主密钥（生产形态）：logo/favicon 必须免鉴权可读 —— 登录页拿 token
	// 之前就要显示品牌，浏览器也不会给 <img>/favicon 带 Bearer 头。
	h := newHarness(t, "test-master-key")
	for _, path := range []string{
		"/logo-dark.svg", "/logo.svg", "/icon.svg", "/favicon.svg", "/favicon.ico",
	} {
		resp, err := h.ts.Client().Get(h.ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d，期望 200（静态资源未挂载）", path, resp.StatusCode)
		}
		if len(body) == 0 {
			t.Fatalf("GET %s 返回空内容", path)
		}
	}

	// 首页与管理台入口仍返回 index.html。
	for _, path := range []string{"/", "/admin"} {
		resp, err := h.ts.Client().Get(h.ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("GET %s = %d, len=%d", path, resp.StatusCode, len(body))
		}
	}
}
