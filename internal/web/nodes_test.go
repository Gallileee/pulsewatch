package web

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/cluster"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/metrics"
	"github.com/Gallileee/pulsewatch/internal/monitor"
	"github.com/Gallileee/pulsewatch/internal/store"
)

type fakeCluster struct {
	status cluster.Status
	seen   *[]cluster.Seen
}

func (f *fakeCluster) Status() cluster.Status      { return f.status }
func (f *fakeCluster) Seen(string) *[]cluster.Seen { return f.seen }

func TestThePageOfACluster(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	f := &fakeCluster{
		status: cluster.Status{Node: "prague", Leader: "frankfurt", Majority: true, Since: now, Waiting: 2, Nodes: []cluster.NodeStatus{
			{Name: "prague", Up: true}, {Name: "frankfurt", Up: true, ClockOffset: -42.25, OtherTargets: true}, {Name: "helsinki"},
		}},
		seen: &[]cluster.Seen{{Node: "frankfurt", Status: check.Up, LatencyMs: 31}, {Node: "prague", Status: check.Down, Message: "HTTP 500"}},
	}
	st := store.New()
	st.Record(check.Result{TargetID: "web", At: now, Status: check.Degraded, Message: "down from 1 of 2 locations: HTTP 500"})
	clk := clock.NewFake(now)
	m := metrics.New("test", []metrics.Target{{ID: "web", Name: "Web", Interval: time.Minute}})
	s := &Server{Title: "T", Targets: []config.Target{{ID: "web", Name: "Web", Type: "http"}}, Store: st, Metrics: m, Broker: monitor.NewBroker(), Clock: clk, Cluster: f}
	h := s.Handler()
	get := func(path string) (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w.Code, w.Body.String()
	}
	has := func(path string, wants ...string) {
		t.Helper()
		_, body := get(path)
		body = strings.Join(strings.Fields(body), " ")
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s has no %q", path, want)
			}
		}
	}
	has("/", "Degraded performance", `title="Answers, leads">frankfurt`, `node-silent" title="No word from it">helsinki`,
		"frankfurt 31 ms", `location-down">prague down`,
		"The clocks of prague and frankfurt are 42s apart.", "prague and frankfurt have different targets or intervals in their config files.")
	has("/api/status", `"node": "frankfurt", "status": "up"`, `"majority": true`)
	has("/metrics", `pulsewatch_cluster_node_up{node="helsinki"} 0`, "pulsewatch_cluster_majority 1", "pulsewatch_cluster_leader 0",
		"pulsewatch_cluster_alerts_waiting 2", `pulsewatch_cluster_clock_offset_seconds{node="frankfurt"} -42.25`)
	if code, body := get("/healthz"); code != 200 {
		t.Errorf("healthz %d %s", code, body)
	}

	f.status.Majority, f.status.Leader, f.status.Since = false, "", now
	clk.Advance(5 * time.Minute)
	has("/", "Not up to date", "prague has no leader to follow, so this is how things were 5m ago.")
	f.status.Nodes[1].Up = false
	clk.Advance(time.Second)
	has("/", "prague can&#39;t reach a majority of the nodes, so this is how things were 5m ago.")
	if code, body := get("/healthz"); code != 503 || !strings.Contains(body, "majority") {
		t.Errorf("healthz %d %s", code, body)
	}
	f.status.Joining = true
	clk.Advance(time.Second)
	has("/", "prague has no history yet and waits for the other nodes. The first start needs all of them.")

	s.Cluster = nil
	clk.Advance(time.Second)
	for _, path := range []string{"/", "/api/status", "/metrics"} {
		if _, body := get(path); strings.Contains(body, "cluster") || strings.Contains(body, "Checked from") {
			t.Errorf("%s of a single Pulsewatch says something about a cluster", path)
		}
	}
}
