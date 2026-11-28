package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestWeb_控制台与校验端点(t *testing.T) {
	h := newHarness(t, "")

	// SPA 根路径可达且是应用壳（品牌名以 index.html 为准，断言不绑死文案）。
	resp, err := h.ts.Client().Get(h.ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(buf.String(), "<title") {
		t.Fatalf("SPA 根路径: %d", resp.StatusCode)
	}

	// workflow/validate：合法 → valid:true。
	good := map[string]any{"workflow": json.RawMessage(testWorkflow)}
	code, out := postJSON(t, h, "/v1/admin/workflow/validate", good)
	if code != http.StatusOK || out["valid"] != true {
		t.Fatalf("合法工作流应通过: %d %v", code, out)
	}
	// ai.* → 400。
	bad := map[string]any{"workflow": json.RawMessage(`{
	  "apiVersion":"herald/v1alpha1","kind":"Pipeline",
	  "spec":{"trigger":{"type":"api"},"nodes":[{"id":"a1","type":"ai.summarize"}],"edges":[]}
	}`)}
	if code, _ := postJSON(t, h, "/v1/admin/workflow/validate", bad); code != http.StatusBadRequest {
		t.Fatalf("ai.* 应 400")
	}
	// 缺 workflow 字段 → 400。
	if code, _ := postJSON(t, h, "/v1/admin/workflow/validate", map[string]any{}); code != http.StatusBadRequest {
		t.Fatalf("缺字段应 400")
	}
}
