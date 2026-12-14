package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/metrics"
	"github.com/Gallileee/pulsewatch/internal/monitor"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// healthServer has three targets, watched since now: web checked every minute, db every
// hour, new with no check yet (interval 30s, so the 2-minute floor applies).
func healthServer() (*Server, *clock.Fake) {
	clk := clock.NewFake(now)
	m := metrics.New("test", []metrics.Target{
		{ID: "web", Name: "Website", Interval: time.Minute},
		{ID: "db", Name: "Database", Interval: time.Hour},
		{ID: "new", Name: "New one", Interval: 30 * time.Second},
	})
	m.Watching(now)
	for _, id := range []string{"web", "db"} {
		m.Observe(check.Result{TargetID: id, Status: check.Up, At: now.Add(-time.Second), Latency: time.Second})
	}
	return &Server{Title: "t", Targets: targets, Store: store.New(), Metrics: m, Broker: monitor.NewBroker(), Clock: clk}, clk
}

func TestHealthzOKWhileEveryTargetIsChecked(t *testing.T) {
	s, clk := healthServer()
	clk.Advance(2 * time.Minute) // new: exactly at its limit
	rec := get(t, s.Handler(), "/healthz")
	if rec.Code != 200 || rec.Body.String() != "ok\n" {
		t.Errorf("%d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control %q", rec.Header().Get("Cache-Control"))
	}
}

func TestHealthzFailsWhenATargetIsOverdue(t *testing.T) {
	s, clk := healthServer()
	h := s.Handler()

	clk.Advance(2*time.Minute + time.Second)
	rec := get(t, h, "/healthz")
	want := "overdue: New one (new): no check in 2m since Pulsewatch started watching it, limit 2m\n"
	if rec.Code != 503 || rec.Body.String() != want {
		t.Errorf("%d %q, want 503 %q", rec.Code, rec.Body.String(), want)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type %q", ct)
	}

	clk.Advance(7 * time.Minute)
	rec = get(t, h, "/healthz")
	want = "overdue: Website (web): latest check 9m ago, limit 3m\n" +
		"overdue: New one (new): no check in 9m since Pulsewatch started watching it, limit 2m\n"
	if rec.Code != 503 || rec.Body.String() != want {
		t.Errorf("%d %q, want 503 %q", rec.Code, rec.Body.String(), want)
	}

	// HEAD, as some uptime checkers send, gets the same status.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/healthz", nil))
	if rec.Code != 503 {
		t.Errorf("HEAD: %d", rec.Code)
	}
}
