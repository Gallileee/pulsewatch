package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// takenPort listens on a free port of 127.0.0.1 until the test ends.
func takenPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String()
}

// freePort returns an address nothing listens on (any more).
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// countingTarget is a service that counts the requests it gets.
func countingTarget(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)
	return srv.URL, &hits
}

// runWith calls run with command line arguments.
func runWith(t *testing.T, args ...string) error {
	t.Helper()
	oldArgs, oldFlags := os.Args, flag.CommandLine
	t.Cleanup(func() { os.Args, flag.CommandLine = oldArgs, oldFlags })
	os.Args = append([]string{"pulsewatch"}, args...)
	flag.CommandLine = flag.NewFlagSet("pulsewatch", flag.ContinueOnError)
	return run()
}

// configFile writes a config with one target and a history file, and returns both paths.
func configFile(t *testing.T, listen, target string) (configPath, history string) {
	t.Helper()
	dir := t.TempDir()
	configPath, history = filepath.Join(dir, "pulsewatch.yaml"), filepath.Join(dir, "history.json")
	yaml := fmt.Sprintf("listen: %q\ndata_file: %q\ntargets: [{name: API, url: %q}]\n", listen, filepath.ToSlash(history), target)
	if err := os.WriteFile(configPath, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return configPath, history
}

// When the port is taken (a second Pulsewatch, say), Pulsewatch ends with an error before it
// checks anything, so it can't send alerts or write over the history of the first one.
func TestATakenPortStopsPulsewatchBeforeTheFirstCheck(t *testing.T) {
	url, hits := countingTarget(t)
	addr := takenPort(t)
	configPath, history := configFile(t, addr, url)
	err := runWith(t, "-config", configPath)
	if err == nil || !strings.Contains(err.Error(), "web server") || !strings.Contains(err.Error(), addr) {
		t.Errorf("error %v, want one about the web server on %s", err, addr)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("%d checks were made", n)
	}
	if _, err := os.Stat(history); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the history was written (%v)", err)
	}
}

// -once (the scheduled status page) has no web server, so a taken port is no problem.
func TestOnceDoesNotListen(t *testing.T) {
	url, hits := countingTarget(t)
	configPath, history := configFile(t, takenPort(t), url)
	site := filepath.Join(t.TempDir(), "site")
	if err := runWith(t, "-once", "-config", configPath, "-site", site); err != nil {
		t.Fatal(err)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("%d checks, want 1", n)
	}
	for _, f := range []string{history, filepath.Join(site, "index.html")} {
		if _, err := os.Stat(f); err != nil {
			t.Error(err)
		}
	}
}

// -once with the history file v0.9.0 wrote: the incident open in it is resolved by this check,
// and the site's feed has both ends of it.
func TestOnceWritesTheFeedFromAnExistingHistory(t *testing.T) {
	url, _ := countingTarget(t)
	configPath, history := configFile(t, freePort(t), url)
	incident := `{"id":"api-1797900000","target":"api","target_name":"API","started":"2026-12-22T00:40:00Z","cause":"HTTP 500","last_message":"HTTP 502","failed_checks":9}`
	old := `{"version":1,"series":{"api":{"last":{"target":"api","at":"2026-12-22T01:20:00Z","status":"down","latency_ns":1000,"message":"HTTP 502"},"recent":[],"hours":[]}},` +
		`"incidents":[` + incident + `],"trackers":{"api":{"failures":0,"successes":1,"first_success":"2026-12-22T01:25:00Z","current":` + incident + `}}}`
	if err := os.WriteFile(history, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	site := filepath.Join(t.TempDir(), "site")
	if err := runWith(t, "-once", "-config", configPath, "-site", site); err != nil {
		t.Fatal(err)
	}
	feed, err := os.ReadFile(filepath.Join(site, "incidents.atom"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<title>Down: API</title>", "<published>2026-12-22T00:40:00Z</published>",
		"<title>Resolved: API</title>", "<published>2026-12-22T01:25:00Z</published>"} {
		if !strings.Contains(string(feed), want) {
			t.Errorf("missing %s in:\n%s", want, feed)
		}
	}
}

// A target's URL may hold a token, and a v0.9.0 history file does if a check failed: neither
// gets into the site, the log's check line or the file saved again.
func TestOnceNeverPublishesTheURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			conn.Close()
		}
	}))
	defer srv.Close()
	configPath, history := configFile(t, freePort(t), srv.URL+"/private?token=S3CRET")
	message := `Get \"http://127.0.0.1:1/private?token=S3CRET\": EOF`
	incident := func(id, more string) string {
		return `{"id":"` + id + `","target":"api","target_name":"API","started":"2026-12-22T00:40:00Z","cause":"` + message + `","last_message":"` + message + `","failed_checks":9` + more + `}`
	}
	last := `{"target":"api","at":"2026-12-22T01:20:00Z","status":"down","latency_ns":1000,"message":"` + message + `"}`
	old := `{"version":1,"series":{"api":{"last":` + last + `,"recent":[],"hours":[]},"other":{"last":` + last + `,"recent":[],"hours":[]}},` +
		`"incidents":[` + incident("api-1", `,"resolved":"2026-12-22T00:50:00Z"`) + `,` + incident("api-2", "") + `],` +
		`"trackers":{"api":{"failures":9,"successes":0,"first_failure":` + last + `,"current":` + incident("api-2", "") + `}}}`
	if err := os.WriteFile(history, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	site := filepath.Join(t.TempDir(), "site")
	if err := runWith(t, "-once", "-config", configPath, "-site", site); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"index.html", "status.json", "incidents.atom", "badge/api.json", history} {
		if !filepath.IsAbs(f) {
			f = filepath.Join(site, f)
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "S3CRET") || strings.Contains(string(data), "127.0.0.1") {
			t.Errorf("%s has the target's URL:\n%s", filepath.Base(f), data)
		}
		if !strings.Contains(f, "badge") && !strings.Contains(string(data), "EOF") {
			t.Errorf("%s doesn't say why", filepath.Base(f))
		}
	}
}

// A target on Pulsewatch's own /healthz is up from its first check; a reload works while
// serving; cancelling stops the server and saves the history.
func TestServeAnswersItsOwnFirstCheck(t *testing.T) {
	addr := freePort(t)
	history := filepath.Join(t.TempDir(), "history.json")
	self := func(title string) *config.Config {
		return parse(t, fmt.Sprintf("title: %s\nlisten: %q\ndata_file: %q\ntargets: [{name: Self, url: \"http://%s/healthz\", interval: 1h}]\n",
			title, addr, filepath.ToSlash(history), addr))
	}
	var log lockedBuffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	st := store.New()
	r, err := newRunner(self("Before"), st, nil, "test", clock.Real{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reloads := make(chan os.Signal)
	done := make(chan error, 1)
	go func() {
		done <- listenAndRun(ctx, r, reloads, func() (*config.Config, error) { return self("After"), nil })
	}()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if last, ok := st.Last("self"); ok {
			if last.Status != check.Up {
				t.Errorf("the first check is %s: %s", last.Status, last.Message)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no check of Self:\n%s", log.String())
		}
		time.Sleep(5 * time.Millisecond)
	}

	reloads <- syscall.SIGHUP
	waitFor(t, &log, "config reloaded")
	resp, err := http.Get("http://" + addr + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	var status struct{ Title string }
	err = json.NewDecoder(resp.Body).Decode(&status)
	resp.Body.Close()
	if err != nil || status.Title != "After" {
		t.Errorf("title after the reload: %q (%v)", status.Title, err)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("stopping: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("it didn't stop")
	}
	if _, err := os.Stat(history); err != nil {
		t.Errorf("the history wasn't saved: %v", err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("the port is still taken after the stop: %v", err)
	}
	ln.Close()
}
