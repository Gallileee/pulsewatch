package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/incident"
	"github.com/Gallileee/pulsewatch/internal/notify"
	"github.com/Gallileee/pulsewatch/internal/store"
)

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// lockedBuffer collects the log; serve writes it from another goroutine.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// services answers 200 on /ok and 500 on /down.
func services(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/down" {
			http.Error(w, "broken", http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// webhook collects the alerts posted to it.
type webhook struct {
	mu     sync.Mutex
	alerts []notify.Alert
}

func (h *webhook) ServeHTTP(_ http.ResponseWriter, r *http.Request) {
	var a notify.Alert
	if err := json.NewDecoder(r.Body).Decode(&a); err == nil {
		h.mu.Lock()
		h.alerts = append(h.alerts, a)
		h.mu.Unlock()
	}
}

func (h *webhook) received() []notify.Alert {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.alerts)
}

func parse(t *testing.T, yaml string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func get(t *testing.T, h http.Handler, path string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d", path, rec.Code)
	}
	return rec.Body.String()
}

func newTestRunner(t *testing.T, cfg *config.Config, log io.Writer) *runner {
	t.Helper()
	r, err := newRunner(cfg, store.New(), nil, "test", clock.NewFake(t0), slog.New(slog.NewTextHandler(log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// checkAll checks every target once, in order, outside the monitor's schedule.
func checkAll(r *runner) {
	for _, target := range r.mon.Targets {
		r.mon.CheckOnce(context.Background(), target)
	}
}

func TestReloadKeepsHistoryIncidentsAndStreams(t *testing.T) {
	base := services(t)
	hook := &webhook{}
	hookServer := httptest.NewServer(hook)
	defer hookServer.Close()
	t.Setenv("BASE", base)
	t.Setenv("HOOK", hookServer.URL)

	var log lockedBuffer
	r := newTestRunner(t, parse(t, `
title: Before
incidents: {failures_to_open: 1, successes_to_resolve: 1}
targets:
  - {name: API, url: "${BASE}/down"}
  - {name: Website, url: "${BASE}/ok"}
  - {name: Old, url: "${BASE}/ok"}
`), &log)
	// A done context: the monitors started by start and reload check nothing on their own, so
	// the test decides when each check happens.
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	r.start(stopped)
	checkAll(r)
	before, ok := r.store.OpenIncident("api")
	if !ok {
		t.Fatal("no incident for API before the reload")
	}
	events, unsubscribe := r.broker.Subscribe()
	defer unsubscribe()
	handler := r.site.Handler()

	// API is fixed under the same name, Old goes, Database comes, and an alert is added.
	next := parse(t, `
title: After
incidents: {failures_to_open: 1, successes_to_resolve: 1}
alerts:
  - {name: Hook, format: webhook, url: "${HOOK}"}
targets:
  - {name: API, url: "${BASE}/ok"}
  - {name: Website, url: "${BASE}/ok"}
  - {name: Database, url: "${BASE}/ok"}
`)
	if err := r.reload(stopped, next); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), `msg="config reloaded" targets=3 added=[Database] removed=[Old]`) {
		t.Errorf("log:\n%s", log.String())
	}
	if _, ok := r.store.Last("old"); ok {
		t.Error("the removed target's history is kept")
	}
	if _, ok := r.store.Last("website"); !ok {
		t.Error("Website's history is gone")
	}

	checkAll(r)
	r.dispatcher.Wait()
	alerts := hook.received()
	if len(alerts) != 1 || alerts[0].Kind != notify.KindRecovered || alerts[0].Incident.ID != before.ID {
		t.Fatalf("alerts after the reload: %+v (incident before: %s)", alerts, before.ID)
	}
	select {
	case e := <-events:
		if e.TargetID != "api" {
			t.Errorf("first event after the reload: %+v", e)
		}
	default:
		t.Error("the event stream opened before the reload got nothing")
	}

	page := get(t, handler, "/api/status")
	for _, want := range []string{`"title": "After"`, `"name": "Database"`} {
		if !strings.Contains(page, want) {
			t.Errorf("status has no %s", want)
		}
	}
	if strings.Contains(page, `"name": "Old"`) {
		t.Error("status still has Old")
	}
	metrics := get(t, handler, "/metrics")
	for _, want := range []string{
		`pulsewatch_checks_total{target="website",status="up"} 2`, // counted before and after
		`pulsewatch_checks_total{target="database",status="up"} 1`,
		`pulsewatch_incident_open{target="api"} 0`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics have no %s", want)
		}
	}
	if strings.Contains(metrics, `target="old"`) {
		t.Error("metrics still have Old")
	}
	r.stop()
}

func TestReloadLeavesListenAndDataFileForARestart(t *testing.T) {
	t.Setenv("BASE", services(t))
	var log lockedBuffer
	r := newTestRunner(t, parse(t, `
listen: "127.0.0.1:8090"
data_file: one.json
targets: [{name: API, url: "${BASE}/ok"}]
`), &log)
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	r.start(stopped)
	next := parse(t, `
listen: "127.0.0.1:9999"
data_file: two.json
targets: [{name: API, url: "${BASE}/ok"}]
`)
	if err := r.reload(stopped, next); err != nil {
		t.Fatal(err)
	}
	if r.cfg.Listen != "127.0.0.1:8090" || r.cfg.DataFile != "one.json" {
		t.Errorf("listen %q, data_file %q", r.cfg.Listen, r.cfg.DataFile)
	}
	for _, want := range []string{"listen changed: restart", "data_file changed: restart"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("no %q in the log:\n%s", want, log.String())
		}
	}
	r.stop()
}

func TestServeReloadsOnSignalAndKeepsABrokenConfigOut(t *testing.T) {
	t.Setenv("BASE", services(t))
	var log lockedBuffer
	r := newTestRunner(t, parse(t, `
title: Before
targets: [{name: API, url: "${BASE}/ok"}]
`), &log)
	results := []func() (*config.Config, error){
		func() (*config.Config, error) { return nil, errors.New("line 3: mapping values are not allowed here") },
		func() (*config.Config, error) {
			return parse(t, "title: After\ntargets: [{name: API, url: \"${BASE}/ok\"}]\n"), nil
		},
	}
	var loads int
	load := func() (*config.Config, error) {
		f := results[loads]
		loads++
		return f()
	}
	reloads := make(chan os.Signal)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.serve(ctx, reloads, load)
		close(done)
	}()

	title := func() string {
		var status struct{ Title string }
		_ = json.Unmarshal([]byte(get(t, r.site.Handler(), "/api/status")), &status)
		return status.Title
	}
	reloads <- syscall.SIGHUP // the unbuffered send waits for serve to take it
	waitFor(t, &log, "config not reloaded, the running one stays")
	if got := title(); got != "Before" {
		t.Errorf("title after a broken config: %q", got)
	}
	reloads <- syscall.SIGHUP
	waitFor(t, &log, "config reloaded")
	if got := title(); got != "After" {
		t.Errorf("title after the reload: %q", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("serve didn't stop")
	}
}

func waitFor(t *testing.T, log *lockedBuffer, text string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(log.String(), text) {
		if time.Now().After(deadline) {
			t.Fatalf("no %q in the log:\n%s", text, log.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestTargetChanges(t *testing.T) {
	old := []config.Target{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}}
	next := []config.Target{{ID: "b", Name: "B"}, {ID: "c", Name: "C"}}
	added, removed := targetChanges(old, next)
	if !slices.Equal(added, []string{"C"}) || !slices.Equal(removed, []string{"A"}) {
		t.Errorf("added %v, removed %v", added, removed)
	}
	if added, removed := targetChanges(old, old); added != nil || removed != nil {
		t.Errorf("no change: added %v, removed %v", added, removed)
	}
}

func TestRemovingADownTargetClosesItsIncident(t *testing.T) {
	base := services(t)
	hook := &webhook{}
	hookServer := httptest.NewServer(hook)
	defer hookServer.Close()
	t.Setenv("BASE", base)
	t.Setenv("HOOK", hookServer.URL)

	var log lockedBuffer
	// Checks are stamped with the real time, so the fake clock starts there.
	clk := clock.NewFake(time.Now())
	r, err := newRunner(parse(t, `
incidents: {failures_to_open: 1, successes_to_resolve: 1}
alerts:
  - {name: Hook, format: webhook, url: "${HOOK}"}
targets:
  - {name: Legacy, url: "${BASE}/down"}
  - {name: Website, url: "${BASE}/ok"}
`), store.New(), nil, "test", clk, slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	r.start(stopped)
	checkAll(r)
	r.dispatcher.Wait()
	open, ok := r.store.OpenIncident("legacy")
	if !ok {
		t.Fatal("no incident for Legacy")
	}

	clk.Set(open.Started.Add(30 * time.Minute))
	if err := r.reload(stopped, parse(t, `
incidents: {failures_to_open: 1, successes_to_resolve: 1}
alerts:
  - {name: Hook, format: webhook, url: "${HOOK}"}
targets:
  - {name: Website, url: "${BASE}/ok"}
`)); err != nil {
		t.Fatal(err)
	}
	r.stop()
	if _, ok := r.store.OpenIncident("legacy"); ok {
		t.Fatal("the removed target's incident is still open")
	}
	closed := r.store.Incidents()[0]
	if closed.ID != open.ID || !closed.Removed || !closed.Resolved.Equal(open.Started.Add(30*time.Minute)) {
		t.Errorf("closed incident: %+v", closed)
	}
	if !strings.Contains(log.String(), "its open incident is closed") || !strings.Contains(log.String(), "target=legacy") {
		t.Errorf("log:\n%s", log.String())
	}
	r.dispatcher.Wait()
	for _, a := range hook.received() {
		if a.Kind != notify.KindDown {
			t.Errorf("an alert after the removal: %+v", a)
		}
	}
	page := get(t, r.site.Handler(), "/")
	for _, want := range []string{`class="pill pill-closed"`, "down for 30m", "removed from the monitoring"} {
		if !strings.Contains(page, want) {
			t.Errorf("page has no %q", want)
		}
	}
}

func TestStartingWithoutADownTargetClosesItsIncident(t *testing.T) {
	st := store.New()
	st.SaveIncident(incident.Incident{ID: "legacy-1", TargetID: "legacy", TargetName: "Legacy", Started: t0.Add(-time.Hour), Checks: 3})
	st.SetTracker("legacy", incident.State{Failures: 3})
	var log lockedBuffer
	t.Setenv("BASE", services(t))
	_, err := newRunner(parse(t, `
targets:
  - {name: Website, url: "${BASE}/ok"}
`), st, nil, "test", clock.NewFake(t0), slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	inc := st.Incidents()[0]
	if inc.Open() || !inc.Removed || !inc.Resolved.Equal(t0) {
		t.Errorf("after a restart without the target: %+v", inc)
	}
	if _, ok := st.Tracker("legacy"); ok {
		t.Error("the removed target's tracker is kept")
	}
	if !strings.Contains(log.String(), "target=legacy") {
		t.Errorf("log:\n%s", log.String())
	}
}

// metricLine returns the sample of name for a target, or "" when /metrics has none.
func metricLine(metrics, name, target string) string {
	prefix := name + `{target="` + target + `"} `
	for _, line := range strings.Split(metrics, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

// PulsewatchChecksStalled compares the last check with the interval. After a reload a kept
// target keeps its last check (it is only as recent as the check before the reload) and takes
// the new interval; a removed target has no series left that would look stalled forever, and
// an added one gets them with its first check.
func TestReloadLeavesNoStaleLastCheck(t *testing.T) {
	t.Setenv("BASE", services(t))
	var log lockedBuffer
	r := newTestRunner(t, parse(t, `
targets:
  - {name: Website, url: "${BASE}/ok", interval: 1m}
  - {name: Old, url: "${BASE}/ok", interval: 30s}
`), &log)
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	r.start(stopped)
	checkAll(r)
	handler := r.site.Handler()
	before := get(t, handler, "/metrics")
	website := metricLine(before, "pulsewatch_last_check_timestamp_seconds", "website")
	for _, want := range []string{
		website,
		metricLine(before, "pulsewatch_last_check_timestamp_seconds", "old"),
		`pulsewatch_check_interval_seconds{target="website"} 60`,
		`pulsewatch_check_interval_seconds{target="old"} 30`,
	} {
		if want == "" || !strings.Contains(before, want+"\n") {
			t.Fatalf("before the reload: no %q in\n%s", want, before)
		}
	}

	if err := r.reload(stopped, parse(t, `
targets:
  - {name: Website, url: "${BASE}/ok", interval: 5m}
  - {name: Added, url: "${BASE}/ok", interval: 1m}
`)); err != nil {
		t.Fatal(err)
	}
	after := get(t, handler, "/metrics")
	if got := metricLine(after, "pulsewatch_last_check_timestamp_seconds", "website"); got != website {
		t.Errorf("Website's last check after the reload: %q, want %q", got, website)
	}
	if !strings.Contains(after, `pulsewatch_check_interval_seconds{target="website"} 300`+"\n") {
		t.Errorf("Website's new interval missing in\n%s", after)
	}
	for _, gone := range []string{"old", "added"} {
		for _, name := range []string{"pulsewatch_last_check_timestamp_seconds", "pulsewatch_check_interval_seconds"} {
			if line := metricLine(after, name, gone); line != "" {
				t.Errorf("after the reload: %s", line)
			}
		}
	}

	checkAll(r)
	after = get(t, handler, "/metrics")
	if metricLine(after, "pulsewatch_last_check_timestamp_seconds", "added") == "" ||
		!strings.Contains(after, `pulsewatch_check_interval_seconds{target="added"} 60`+"\n") {
		t.Errorf("Added after its first check:\n%s", after)
	}
	r.stop()
}
