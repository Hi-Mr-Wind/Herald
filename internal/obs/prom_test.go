package obs

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestProm_NotifyReceived(t *testing.T) {
	p := NewProm(prometheus.NewRegistry())

	p.NotifyReceived("route-a")
	p.NotifyReceived("route-a")
	p.NotifyReceived("route-b")

	if got := testutil.ToFloat64(p.notifyReceived.WithLabelValues("route-a")); got != 2 {
		t.Fatalf("route-a: want 2, got %f", got)
	}
	if got := testutil.ToFloat64(p.notifyReceived.WithLabelValues("route-b")); got != 1 {
		t.Fatalf("route-b: want 1, got %f", got)
	}
}

func TestProm_DeliveryAttempt(t *testing.T) {
	p := NewProm(prometheus.NewRegistry())

	p.DeliveryAttempt("ch1", "wx", OutcomeOK, 100*time.Millisecond)
	p.DeliveryAttempt("ch1", "wx", OutcomeOK, 200*time.Millisecond)
	p.DeliveryAttempt("ch1", "wx", OutcomeError, 50*time.Millisecond)

	if got := testutil.ToFloat64(p.deliveryAttempts.WithLabelValues("ch1", "wx", "ok")); got != 2 {
		t.Fatalf("attempts ok: want 2, got %f", got)
	}
	if got := testutil.ToFloat64(p.deliveryAttempts.WithLabelValues("ch1", "wx", "error")); got != 1 {
		t.Fatalf("attempts error: want 1, got %f", got)
	}

	// histogram count (label combination)
	count := testutil.CollectAndCount(p.deliveryDuration)
	if count < 1 {
		t.Fatalf("histogram: want >= 1 series, got %d", count)
	}
}

func TestProm_RateLimited(t *testing.T) {
	p := NewProm(prometheus.NewRegistry())

	p.RateLimited("ch1")
	p.RateLimited("ch1")

	if got := testutil.ToFloat64(p.rateLimited.WithLabelValues("ch1")); got != 2 {
		t.Fatalf("rate_limited: want 2, got %f", got)
	}
}

func TestProm_BreakerTransition(t *testing.T) {
	p := NewProm(prometheus.NewRegistry())

	p.BreakerTransition("ch1", "closed", "open")
	p.BreakerTransition("ch1", "open", "half-open")

	if got := testutil.ToFloat64(p.breakerTransitions.WithLabelValues("ch1", "closed", "open")); got != 1 {
		t.Fatalf("closed→open: want 1, got %f", got)
	}
	if got := testutil.ToFloat64(p.breakerTransitions.WithLabelValues("ch1", "open", "half-open")); got != 1 {
		t.Fatalf("open→half-open: want 1, got %f", got)
	}
}

func TestProm_StrategySuppressed(t *testing.T) {
	p := NewProm(prometheus.NewRegistry())

	p.StrategySuppressed("route-a", "dedup")
	p.StrategySuppressed("route-a", "quiet")

	if got := testutil.ToFloat64(p.strategySuppressed.WithLabelValues("route-a", "dedup")); got != 1 {
		t.Fatalf("dedup: want 1, got %f", got)
	}
	if got := testutil.ToFloat64(p.strategySuppressed.WithLabelValues("route-a", "quiet")); got != 1 {
		t.Fatalf("quiet: want 1, got %f", got)
	}
}

func TestProm_Handler(t *testing.T) {
	p := NewProm(prometheus.NewRegistry())
	p.NotifyReceived("test-route")

	h := p.Handler()
	req := httptest.NewRequest("GET", "/metrics", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("Handler: want 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "herald_notify_received_total") {
		t.Fatalf("Handler body: want herald_notify_received_total, got:\n%s", body)
	}
}
