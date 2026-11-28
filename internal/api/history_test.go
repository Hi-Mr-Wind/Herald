package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/hi-mr-wind/herald/internal/store"
)

func TestHistory_消息历史审计与日志端点(t *testing.T) {
	h := newHarness(t, "")

	// 建渠道/路由并发两条通知 → 产生消息与审计。
	post := func(path string, body any) (int, map[string]any) { return postJSON(t, h, path, body) }
	post("/v1/admin/channels", map[string]any{
		"id": "ch-h1", "provider_id": "webhook-test", "name": "H1",
		"config": map[string]any{"endpoint": "http://example.invalid"},
	})
	post("/v1/admin/routes", map[string]any{"id": "r-h1", "name": "H1", "channel_ids": []string{"ch-h1"}})
	post("/v1/notify", map[string]any{"route_id": "r-h1", "payload": map[string]any{"title": "a"}})
	post("/v1/notify", map[string]any{"route_id": "r-h1", "payload": map[string]any{"title": "b"}})

	// 消息历史：过滤 + 列表。
	code, out := post("/v1/admin/messages", nil) // POST 不匹配应 405/404——用 GET
	_ = out
	if code == http.StatusOK {
		t.Fatal("GET-only 端点不应响应 POST")
	}
	resp, err := h.ts.Client().Get(h.ts.URL + "/v1/admin/messages?route_id=r-h1&limit=10")
	if err != nil {
		t.Fatal(err)
	}
	var msgs []map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&msgs)
	resp.Body.Close()
	if len(msgs) != 2 {
		t.Fatalf("应有 2 条消息: %d", len(msgs))
	}
	// 状态过滤：无匹配返回空。
	resp2, _ := h.ts.Client().Get(h.ts.URL + "/v1/admin/messages?status=sent")
	var empty []map[string]any
	_ = json.NewDecoder(resp2.Body).Decode(&empty)
	resp2.Body.Close()
	if len(empty) != 0 {
		t.Fatalf("应无 sent 消息: %d", len(empty))
	}

	// 审计：分页外壳 {items,total,limit,offset}，至少包含 channel.create / route.create / notify.send。
	resp3, _ := h.ts.Client().Get(h.ts.URL + "/v1/admin/audit?limit=50")
	var auditPage struct {
		Items  []map[string]any `json:"items"`
		Total  int              `json:"total"`
		Limit  int              `json:"limit"`
		Offset int              `json:"offset"`
	}
	_ = json.NewDecoder(resp3.Body).Decode(&auditPage)
	resp3.Body.Close()
	actions := map[string]bool{}
	for _, a := range auditPage.Items {
		actions[a["action"].(string)] = true
	}
	for _, want := range []string{"channel.create", "route.create", "notify.send"} {
		if !actions[want] {
			t.Fatalf("审计缺少 %s（现有 %v）", want, actions)
		}
	}
	if auditPage.Total < len(auditPage.Items) || auditPage.Limit != 50 || auditPage.Offset != 0 {
		t.Fatalf("审计分页外壳错误: total=%d limit=%d offset=%d items=%d",
			auditPage.Total, auditPage.Limit, auditPage.Offset, len(auditPage.Items))
	}

	// 审计分页语义：limit=1&offset=1 → 第 2 页 1 条，total 照常。
	respPage, _ := h.ts.Client().Get(h.ts.URL + "/v1/admin/audit?limit=1&offset=1")
	var page2 struct {
		Items  []map[string]any `json:"items"`
		Total  int              `json:"total"`
		Limit  int              `json:"limit"`
		Offset int              `json:"offset"`
	}
	_ = json.NewDecoder(respPage.Body).Decode(&page2)
	respPage.Body.Close()
	if len(page2.Items) != 1 || page2.Total != auditPage.Total || page2.Limit != 1 || page2.Offset != 1 {
		t.Fatalf("审计第 2 页应 1 条且 total 不变, got items=%d total=%d limit=%d offset=%d",
			len(page2.Items), page2.Total, page2.Limit, page2.Offset)
	}
	// offset 越界 → items 空，total 照常。
	respOver, _ := h.ts.Client().Get(h.ts.URL + "/v1/admin/audit?limit=5&offset=999")
	var over struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	_ = json.NewDecoder(respOver.Body).Decode(&over)
	respOver.Body.Close()
	if len(over.Items) != 0 || over.Total != auditPage.Total {
		t.Fatalf("offset 越界应空页且 total 不变, got items=%d total=%d", len(over.Items), over.Total)
	}

	// 日志端点。
	resp4, _ := h.ts.Client().Get(h.ts.URL + "/v1/admin/logs?limit=50")
	var logs map[string][]string
	_ = json.NewDecoder(resp4.Body).Decode(&logs)
	resp4.Body.Close()
	if logs["lines"] == nil {
		t.Fatal("日志端点应返回 lines")
	}
}

// TestDeadLetters_死信列表与分页 制造死信行 → GET /v1/admin/dead-letters 校验
// 字段投影、updated_at 新→旧排序、分页 total 语义；重放仍走整消息 replay。
func TestDeadLetters_死信列表与分页(t *testing.T) {
	h := newHarness(t, "")
	h.bootstrap(t)

	// 两条消息各 1 行投递（notify 新建返回 202）。
	code, out1 := postJSON(t, h, "/v1/notify", map[string]any{
		"route_id": "r-main", "payload": map[string]any{"title": "a"},
	})
	if code != http.StatusAccepted {
		t.Fatalf("notify 1: %d", code)
	}
	code, out2 := postJSON(t, h, "/v1/notify", map[string]any{
		"route_id": "r-main", "payload": map[string]any{"title": "b"},
	})
	if code != http.StatusAccepted {
		t.Fatalf("notify 2: %d", code)
	}
	msg1, _ := out1["message_id"].(string)
	msg2, _ := out2["message_id"].(string)

	// 认领后 Fail(retry=false) 制造死信（attempts=1），updated_at 刻意分先后。
	ctx := context.Background()
	now := time.Now()
	claimed, err := h.st.Claim(ctx, "worker", now, time.Minute, 10, nil)
	if err != nil || len(claimed) != 2 {
		t.Fatalf("Claim 应 2 行: %v err=%v", claimed, err)
	}
	byMsg := map[string]string{}
	for _, ob := range claimed {
		byMsg[ob.MessageID] = ob.ID
	}
	if err := h.st.Fail(ctx, byMsg[msg1], store.FailRecord{LastError: "boom-a", Retry: false}, now.Add(-2*time.Hour)); err != nil {
		t.Fatalf("Fail 1: %v", err)
	}
	if err := h.st.Fail(ctx, byMsg[msg2], store.FailRecord{LastError: "boom-b", Retry: false}, now.Add(-1*time.Hour)); err != nil {
		t.Fatalf("Fail 2: %v", err)
	}

	// 列表：updated_at 新→旧（msg2 的行在前），字段投影齐全。
	resp, _ := h.ts.Client().Get(h.ts.URL + "/v1/admin/dead-letters")
	var page struct {
		Items []struct {
			ID          string    `json:"id"`
			MessageID   string    `json:"message_id"`
			ChannelID   string    `json:"channel_id"`
			ProviderID  string    `json:"provider_id"`
			Attempts    int       `json:"attempts"`
			MaxAttempts int       `json:"max_attempts"`
			LastError   string    `json:"last_error"`
			CreatedAt   time.Time `json:"created_at"`
			UpdatedAt   time.Time `json:"updated_at"`
		} `json:"items"`
		Total  int `json:"total"`
		Limit  int `json:"limit"`
		Offset int `json:"offset"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatalf("解析死信列表: %v", err)
	}
	resp.Body.Close()
	if page.Total != 2 || len(page.Items) != 2 || page.Limit != 50 || page.Offset != 0 {
		t.Fatalf("死信分页外壳错误: total=%d limit=%d offset=%d items=%d",
			page.Total, page.Limit, page.Offset, len(page.Items))
	}
	head, tail := page.Items[0], page.Items[1]
	if head.MessageID != msg2 || head.LastError != "boom-b" {
		t.Fatalf("最新死信应为 %s/boom-b, got %+v", msg2, head)
	}
	if tail.MessageID != msg1 || tail.LastError != "boom-a" {
		t.Fatalf("次新死信应为 %s/boom-a, got %+v", msg1, tail)
	}
	if head.ID == "" || head.ChannelID != "ch-main" || head.ProviderID != "webhook-test" ||
		head.Attempts != 1 || head.MaxAttempts != 3 || head.CreatedAt.IsZero() || head.UpdatedAt.IsZero() {
		t.Fatalf("死信字段投影不全: %+v", head)
	}

	// 分页：limit=1 各页 1 条，total 恒 2。
	resp2, _ := h.ts.Client().Get(h.ts.URL + "/v1/admin/dead-letters?limit=1")
	var p1 struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	_ = json.NewDecoder(resp2.Body).Decode(&p1)
	resp2.Body.Close()
	if len(p1.Items) != 1 || p1.Total != 2 {
		t.Fatalf("死信第 1 页应 1 条 total=2, got %d/%d", len(p1.Items), p1.Total)
	}
	resp3, _ := h.ts.Client().Get(h.ts.URL + "/v1/admin/dead-letters?limit=1&offset=1")
	var p2 struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	_ = json.NewDecoder(resp3.Body).Decode(&p2)
	resp3.Body.Close()
	if len(p2.Items) != 1 || p2.Total != 2 || p2.Items[0]["message_id"] != msg1 {
		t.Fatalf("死信第 2 页应 %s total=2, got %v/%d", msg1, p2.Items, p2.Total)
	}
	resp4, _ := h.ts.Client().Get(h.ts.URL + "/v1/admin/dead-letters?limit=5&offset=99")
	var pOver struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	_ = json.NewDecoder(resp4.Body).Decode(&pOver)
	resp4.Body.Close()
	if len(pOver.Items) != 0 || pOver.Total != 2 {
		t.Fatalf("offset 越界应空页 total=2, got %d/%d", len(pOver.Items), pOver.Total)
	}

	// 重放仍走整消息 replay（死信行随消息重置，列表即清空该消息的行）。
	resp5, err := h.ts.Client().Post(h.ts.URL+"/v1/messages/"+msg2+"/replay", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var replayOut map[string]any
	_ = json.NewDecoder(resp5.Body).Decode(&replayOut)
	resp5.Body.Close()
	if resp5.StatusCode != http.StatusOK || replayOut["replayed"] != float64(1) {
		t.Fatalf("replay 应重置 1 行: %d %v", resp5.StatusCode, replayOut)
	}
	resp6, _ := h.ts.Client().Get(h.ts.URL + "/v1/admin/dead-letters")
	var after struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	_ = json.NewDecoder(resp6.Body).Decode(&after)
	resp6.Body.Close()
	if after.Total != 1 || after.Items[0]["message_id"] != msg1 {
		t.Fatalf("replay 后死信应仅剩 %s, got total=%d %v", msg1, after.Total, after.Items)
	}
}
