package retention

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type capturedRequest struct {
	contentType string
	body        string
}

// 上传：POST NDJSON（消息批+运行批），断言 body/头，2xx 后删库行。
func TestUploadPostsAndDeletes(t *testing.T) {
	j, st := newTestJob(t)
	ctx := context.Background()

	var mu sync.Mutex
	var got []capturedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, capturedRequest{r.Header.Get("Content-Type"), string(b)})
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	for i := 0; i < 3; i++ {
		seedMessage(t, st, fmt.Sprintf("msg_%d", i), fixedNow.AddDate(0, 0, -5))
	}
	seedRun(t, st, "run_old", fixedNow.AddDate(0, 0, -5))
	seedRun(t, st, "run_new", fixedNow.AddDate(0, 0, -1))
	setRetention(t, st, ActionUpload, 3, 0, srv.URL)

	rep, err := j.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if rep.Messages != 3 || rep.Runs != 1 || rep.Skipped != 0 {
		t.Fatalf("report = %+v, want messages=3 runs=1", rep)
	}

	mu.Lock()
	reqs := append([]capturedRequest(nil), got...)
	mu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("请求数 = %d, want 2（消息批 + 运行批）", len(reqs))
	}

	// 头：Content-Type: application/x-ndjson。
	for i, r := range reqs {
		if r.contentType != "application/x-ndjson" {
			t.Fatalf("请求 %d Content-Type = %q", i, r.contentType)
		}
	}

	// body：每批一个请求，body=该批 JSONL。
	msgLines := splitLines(reqs[0].body)
	if len(msgLines) != 3 {
		t.Fatalf("消息批行数 = %d, want 3", len(msgLines))
	}
	for i := 0; i < 3; i++ {
		if !strings.Contains(reqs[0].body, "hello-msg_"+strconv.Itoa(i)) {
			t.Fatalf("消息批缺 msg_%d 的 JSON:\n%s", i, reqs[0].body)
		}
	}
	runLines := splitLines(reqs[1].body)
	if len(runLines) != 1 || !strings.Contains(reqs[1].body, "run_old") {
		t.Fatalf("运行批内容错误:\n%s", reqs[1].body)
	}

	// 上传体同样脱敏。
	for _, secret := range testSecrets {
		if strings.Contains(reqs[0].body, secret) || strings.Contains(reqs[1].body, secret) {
			t.Fatalf("上传体泄露明文凭据 %q", secret)
		}
	}
	if !strings.Contains(reqs[0].body, redactedPlaceholder) {
		t.Fatalf("上传体应含脱敏占位符:\n%s", reqs[0].body)
	}

	// 字节数 = 两个成功批次 body 之和。
	if want := int64(len(reqs[0].body) + len(reqs[1].body)); rep.Bytes != want {
		t.Fatalf("bytes = %d, want %d", rep.Bytes, want)
	}

	// 2xx 后删库行。
	for i := 0; i < 3; i++ {
		mustGoneMessage(t, st, "msg_"+strconv.Itoa(i))
	}
	mustGoneRun(t, st, "run_old")
	mustExistRun(t, st, "run_new")
}

// 上传失败（500）→ 保留库行，下一轮再试。
func TestUploadServerErrorKeepsRows(t *testing.T) {
	j, st := newTestJob(t)
	ctx := context.Background()

	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	seedMessage(t, st, "msg_old", fixedNow.AddDate(0, 0, -5))
	seedRun(t, st, "run_old", fixedNow.AddDate(0, 0, -5))
	setRetention(t, st, ActionUpload, 3, 0, srv.URL)

	rep, err := j.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if rep.Messages != 0 || rep.Runs != 0 || rep.Bytes != 0 {
		t.Fatalf("500 不应删除/计字节: %+v", rep)
	}
	mustExistMessage(t, st, "msg_old")
	mustExistRun(t, st, "run_old")

	mu.Lock()
	n := calls
	mu.Unlock()
	if n != 2 {
		t.Fatalf("请求数 = %d, want 2（消息批与运行批各试一次）", n)
	}
}

// 网络错误（目标不可达）→ 保留库行。
func TestUploadNetworkErrorKeepsRows(t *testing.T) {
	j, st := newTestJob(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // 立刻关掉：连接被拒

	seedMessage(t, st, "msg_old", fixedNow.AddDate(0, 0, -5))
	setRetention(t, st, ActionUpload, 3, 0, url)

	rep, err := j.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if rep.Messages != 0 {
		t.Fatalf("网络错误不应删除: %+v", rep)
	}
	mustExistMessage(t, st, "msg_old")
}
