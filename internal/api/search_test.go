package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// listMessageIDs GET /v1/admin/messages?<query> 并返回 id 列表（裸数组响应）。
func listMessageIDs(t *testing.T, h *harness, query string) []string {
	t.Helper()
	req, err := http.NewRequest("GET", h.ts.URL+"/v1/admin/messages"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := h.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("查询 %s: %d", query, resp.StatusCode)
	}
	var list []map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatalf("解析列表: %v", err)
	}
	ids := make([]string, 0, len(list))
	for _, m := range list {
		id, _ := m["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

// TestSearchQ_API q 检索：payload 文本大小写不敏感子串、% 与 _ 按字面量、
// 与 status/route_id 组合、limit 分页（上限 200 由 pageParams 生效）。
func TestSearchQ_API(t *testing.T) {
	h := newHarness(t, "")
	h.bootstrap(t)

	send := func(payload map[string]any) string {
		t.Helper()
		_, out := h.do(t, "POST", "/v1/notify", map[string]any{
			"route_id": "r-main", "payload": payload,
		})
		id, _ := out["message_id"].(string)
		if id == "" {
			t.Fatalf("发送失败: %v", out)
		}
		return id
	}
	id1 := send(map[string]any{"title": "Deploy Finished", "content": "progress at 100%_done"})
	_ = send(map[string]any{"title": "Disk Alert", "content": "disk usage 92%"})
	id3 := send(map[string]any{"title": "deploy plan", "content": "nothing"})

	contains := func(ids []string, want string) bool {
		for _, id := range ids {
			if id == want {
				return true
			}
		}
		return false
	}

	// 大小写不敏感子串。
	ids := listMessageIDs(t, h, "?q=deploy")
	if len(ids) != 2 || !contains(ids, id1) || !contains(ids, id3) {
		t.Fatalf("q=deploy 应命中 2 条（含 id1/id3）: %v", ids)
	}
	ids = listMessageIDs(t, h, "?q=DEPLOY%20FIN")
	if len(ids) != 1 || ids[0] != id1 {
		t.Fatalf("q=DEPLOY FIN 应只命中 id1: %v", ids)
	}

	// % 与 _ 按字面量（URL 里 %25=%、%5F=_）。
	ids = listMessageIDs(t, h, "?q=100%25_done")
	if len(ids) != 1 || ids[0] != id1 {
		t.Fatalf("q=100%%_done 应字面量命中 id1: %v", ids)
	}
	ids = listMessageIDs(t, h, "?q=92%25x")
	if len(ids) != 0 {
		t.Fatalf("q=92%%x 不应命中（%% 非通配符）: %v", ids)
	}

	// 与 status / route_id 组合。
	ids = listMessageIDs(t, h, "?q=deploy&route_id=r-main&status=queued")
	if len(ids) != 2 {
		t.Fatalf("q+route+status 组合应 2 条: %v", ids)
	}
	ids = listMessageIDs(t, h, "?q=deploy&route_id=r-none")
	if len(ids) != 0 {
		t.Fatalf("route 不匹配应为空: %v", ids)
	}

	// limit 分页。
	ids = listMessageIDs(t, h, "?q=deploy&limit=1")
	if len(ids) != 1 {
		t.Fatalf("limit=1 应只回 1 条: %v", ids)
	}
}
