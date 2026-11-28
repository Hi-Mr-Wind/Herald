package api

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// captureLogger 返回把日志写进 buf 的 logger（slog handler 捕获断言用）。
func captureLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, nil))
}

// TestLoggingMiddleware 断言访问日志行包含 status/dur/actor，/healthz 静默。
func TestLoggingMiddleware(t *testing.T) {
	buf := &bytes.Buffer{}
	s := &Server{Log: captureLogger(buf)}

	t.Run("actor 从 auth context 取", func(t *testing.T) {
		buf.Reset()
		inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(201)
			_, _ = w.Write([]byte("ok"))
		})
		h := s.loggingMiddleware(inner)

		req := httptest.NewRequest("GET", "/v1/test", nil)
		// 模拟 auth 中间件已注入身份（同包私有 context key）
		req = req.WithContext(context.WithValue(req.Context(), authCtxKey{}, authIdentity{Actor: "alice", Kind: "session"}))
		h.ServeHTTP(httptest.NewRecorder(), req)

		line := buf.String()
		for _, want := range []string{"http", "method=GET", "path=/v1/test", "status=201", "dur=", "actor=alice"} {
			if !strings.Contains(line, want) {
				t.Errorf("日志行缺少 %q:\n%s", want, line)
			}
		}
	})

	t.Run("actor 由 auth 回填 actorBox", func(t *testing.T) {
		buf.Reset()
		inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if b, ok := r.Context().Value(actorBoxKey{}).(*actorBox); ok {
				b.actor = "bob"
			}
			_, _ = w.Write([]byte("ok"))
		})
		s.loggingMiddleware(inner).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/notify", nil))

		line := buf.String()
		if !strings.Contains(line, "method=POST") || !strings.Contains(line, "status=200") ||
			!strings.Contains(line, "dur=") || !strings.Contains(line, "actor=bob") {
			t.Errorf("日志行不完整:\n%s", line)
		}
	})

	t.Run("取不到 actor 记 -", func(t *testing.T) {
		buf.Reset()
		inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
		s.loggingMiddleware(inner).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/other", nil))

		line := buf.String()
		if !strings.Contains(line, "status=204") || !strings.Contains(line, "actor=-") {
			t.Errorf("日志行不完整:\n%s", line)
		}
	})

	t.Run("healthz 静默跳过", func(t *testing.T) {
		buf.Reset()
		inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		})
		s.loggingMiddleware(inner).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/healthz", nil))
		if buf.Len() != 0 {
			t.Errorf("/healthz 不应有访问日志:\n%s", buf.String())
		}
	})
}
