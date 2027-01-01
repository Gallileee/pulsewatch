package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/store"
)

const jobSecret = "a-secret-that-nobody-may-see"

// job is a single Pulsewatch with one heartbeat, on a clock that the test moves.
type job struct {
	t    *testing.T
	r    *runner
	clk  *clock.Fake
	log  *lockedBuffer
	hook *webhook
	stop func()
	yaml string
}

func watchJob(t *testing.T, clk *clock.Fake, dataFile, lines string) *job {
	t.Helper()
	hook := &webhook{}
	server := httptest.NewServer(hook)
	t.Cleanup(server.Close)
	yaml := fmt.Sprintf("data_file: %q\nalerts: [{url: %q}]\ntargets:\n  - {name: Backup, type: heartbeat, secret: %s, %s}\n", filepath.ToSlash(dataFile), server.URL, jobSecret, lines)
	j := &job{t: t, clk: clk, log: &lockedBuffer{}, hook: hook, yaml: yaml}
	st, err := store.Load(dataFile)
	if err != nil {
		st = store.New()
	}
	j.r, err = newRunner(parse(t, yaml), st, nil, "test", clk, slog.New(slog.NewTextHandler(j.log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	j.r.start(ctx)
	stopped := false
	j.stop = func() {
		if !stopped {
			stopped = true
			j.r.stop()
			cancel()
			j.r.dispatcher.Wait()
		}
	}
	t.Cleanup(j.stop)
	return j
}

func (j *job) ping(signal string) {
	j.t.Helper()
	r := httptest.NewRequest("POST", "/ping/backup"+signal, strings.NewReader("output of the job"))
	r.Header.Set("Authorization", "Bearer "+jobSecret)
	w := httptest.NewRecorder()
	j.r.site.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		j.t.Fatalf("ping %s: %d %s", signal, w.Code, w.Body)
	}
}

func (j *job) is(want check.Status) {
	j.t.Helper()
	var last check.Result
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if last, _ = j.r.store.Last("backup"); last.Status == want {
			return
		}
	}
	j.t.Fatalf("it is %s (%s) at %s, want %s\n%s", last.Status, last.Message, j.clk.Now(), want, j.log)
}

// pass lets time go by, with every check on the way.
func (j *job) pass(d time.Duration) {
	j.t.Helper()
	for end := j.clk.Now().Add(d); j.clk.Now().Before(end); {
		if !j.clk.BlockUntil(1, 5*time.Second) {
			j.t.Fatal("nobody waits for the next check")
		}
		j.clk.Advance(time.Minute)
	}
	j.clk.BlockUntil(1, 5*time.Second)
}

func (j *job) alerted(want ...string) {
	j.t.Helper()
	for end := time.Now().Add(5 * time.Second); len(j.hook.received()) < len(want) && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	var got []string
	for _, a := range j.hook.received() {
		got = append(got, a.Kind+": "+a.Incident.Cause)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		j.t.Errorf("alerts %q, want %q", got, want)
	}
}

func TestTheLifeOfAHeartbeat(t *testing.T) {
	clk := clock.NewFake(t0)
	j := watchJob(t, clk, filepath.Join(t.TempDir(), "history.json"), "period: 2h, grace: 30m")
	j.is(check.Pending)
	j.pass(24 * time.Hour)
	j.is(check.Pending)
	j.alerted()

	j.ping("/start")
	j.is(check.Up)
	j.ping("")
	j.pass(150 * time.Minute)
	j.is(check.Up)
	j.pass(2 * time.Minute)
	j.is(check.Down)
	silent := "down: no ping since 2 Dec 2026, 12:00 UTC"
	recovered := "recovered: no ping since 2 Dec 2026, 12:00 UTC"
	j.alerted(silent) // at once: the grace was enough patience
	j.ping("")
	j.is(check.Up)
	j.alerted(silent, recovered)

	j.ping("/2")
	j.is(check.Down)
	j.ping("/start")
	j.ping("/0")
	j.is(check.Up)
	failed := "the job reported a failure (exit code 2)"
	j.alerted(silent, recovered, "down: "+failed, "recovered: "+failed)

	if !strings.Contains(j.log.String(), "output of the job") {
		t.Error("what the job said isn't in the log")
	}
	h := j.r.site.Handler()
	for _, path := range []string{"/", "/api/status", "/metrics", "/incidents.atom", "/badge/backup.json", "/healthz", "/maintenance.ics", "/partials/live"} {
		if text := get(t, h, path); strings.Contains(text, jobSecret) || strings.Contains(text, "output of the job") {
			t.Errorf("%s has the secret, or what the job said", path)
		}
	}
	if err := j.r.store.Save(j.r.dataFile); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(j.r.dataFile)
	if strings.Contains(string(data)+j.log.String(), jobSecret) {
		t.Error("the history or the log has the secret")
	}
	if text := get(t, h, "/healthz"); text != "ok\n" {
		t.Errorf("healthz: %s", text)
	}
}

func TestAPingSurvivesACrash(t *testing.T) {
	clk, path := clock.NewFake(t0), filepath.Join(t.TempDir(), "history.json")
	first := watchJob(t, clk, path, "period: 24h, grace: 1h")
	first.is(check.Pending)
	first.ping("")
	first.is(check.Up)
	first.stop() // without saving, as in a crash
	clk.Advance(20 * time.Second)

	second := watchJob(t, clk, path, "period: 24h, grace: 1h")
	if s := second.r.store.Heartbeat("backup"); !s.Last.Equal(t0) {
		t.Fatalf("the ping was answered with ok, and is gone: %+v", s)
	}
	second.is(check.Up)
}

func TestARestartWhenAPingWasDue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.json")
	clk := clock.NewFake(t0)
	first := watchJob(t, clk, path, "period: 1h, grace: 10m")
	first.is(check.Pending)
	first.ping("")
	first.pass(55 * time.Minute)
	first.stop()
	if err := first.r.store.Save(path); err != nil {
		t.Fatal(err)
	}
	clk = clock.NewFake(clk.Now().Add(30 * time.Minute)) // the ping was due while it was off
	second := watchJob(t, clk, path, "period: 1h, grace: 10m")
	second.is(check.Up)
	second.pass(69 * time.Minute)
	second.is(check.Up)
	second.alerted()
	second.pass(3 * time.Minute)
	second.is(check.Down) // the next one didn't come either
	second.pass(time.Minute)
	second.alerted("down: no ping since 1 Dec 2026, 12:00 UTC")
}

// A backup on weekdays, from a Friday to the Tuesday after, through a reload, a restart and the file.
func TestAHeartbeatOnASchedule(t *testing.T) {
	friday := time.Date(2027, 1, 8, 1, 40, 0, 0, time.UTC) // 02:40 in Prague
	clk, file := clock.NewFake(friday), filepath.Join(t.TempDir(), "history.json")
	j := watchJob(t, clk, file, `schedule: "30 2 * * 1-5", time_zone: Europe/Prague, grace: 1h`)
	j.is(check.Pending)
	j.ping("")
	j.is(check.Up)
	j.pass(40 * time.Hour) // Saturday evening
	j.is(check.Up)
	j.stop()
	clk.Advance(5 * time.Minute)
	j = watchJob(t, clk, file, `schedule: "30 2 * * 1-5", time_zone: Europe/Prague, grace: 1h`)
	if err := j.r.reload(context.Background(), parse(t, j.yaml)); err != nil {
		t.Fatal(err)
	}
	monday := time.Date(2027, 1, 11, 2, 30, 0, 0, time.UTC) // 03:30: the grace ends
	j.pass(monday.Sub(clk.Now()))
	j.is(check.Up)
	j.pass(2 * time.Minute)
	j.is(check.Down)
	j.ping("")
	j.is(check.Up)
	j.alerted("down: no ping since 8 Jan 2027, 01:40 UTC", "recovered: no ping since 8 Jan 2027, 01:40 UTC")
	j.pass(22*time.Hour + 30*time.Minute)
	j.is(check.Up)
	j.pass(90 * time.Minute)
	j.is(check.Down)
}

func TestAReloadKeepsTheHeartbeat(t *testing.T) {
	clk := clock.NewFake(t0)
	j := watchJob(t, clk, "", "period: 24h, grace: 1h")
	j.is(check.Pending)
	j.ping("")
	j.is(check.Up)
	j.pass(5 * time.Hour)
	next := strings.Replace(j.yaml, "period: 24h, grace: 1h", "period: 1h, grace: 10m", 1)
	if err := j.r.reload(context.Background(), parse(t, next)); err != nil {
		t.Fatal(err)
	}
	j.pass(time.Hour)
	j.is(check.Up) // it was asked for a ping an hour only an hour ago
	j.pass(12 * time.Minute)
	j.is(check.Down)
	j.ping("")
	j.is(check.Up)

	next = strings.Replace(next, jobSecret, "another-secret-for-the-job", 1)
	if err := j.r.reload(context.Background(), parse(t, next)); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/ping/backup", nil)
	r.Header.Set("Authorization", "Bearer "+jobSecret)
	w := httptest.NewRecorder()
	j.r.site.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Errorf("the old secret still works: %d", w.Code)
	}
}

func TestMaintenanceOfAHeartbeat(t *testing.T) {
	clk := clock.NewFake(t0)
	j := watchJob(t, clk, "", "period: 1h, grace: 10m}\nmaintenance:\n  - {title: Move, start: 2026-12-01T12:50:00Z, end: 2026-12-01T14:00:00Z")
	j.is(check.Pending)
	j.ping("")
	j.is(check.Up)
	j.pass(75 * time.Minute)
	j.is(check.Maintenance)
	j.pass(50 * time.Minute)
	j.is(check.Up) // it is over, and the job gets its hour
	j.pass(66 * time.Minute)
	j.is(check.Down)
	j.alerted("down: no ping since 1 Dec 2026, 12:00 UTC")
}

// Every way to end a window early: the job that was left out in it gets its hour all the same.
func TestMaintenanceThatIsCutShort(t *testing.T) {
	const window = "}\nmaintenance:\n  - {title: Move, start: 2026-12-01T12:50:00Z, end: 2026-12-01T18:00:00Z"
	for name, next := range map[string]string{
		"taken out": "", "its end moved to the past": strings.Replace(window, "T18:00", "T13:30", 1),
	} {
		clk := clock.NewFake(t0)
		j := watchJob(t, clk, "", "period: 1h, grace: 10m"+window)
		j.is(check.Pending)
		j.ping("")
		j.is(check.Up)
		j.pass(100 * time.Minute)
		j.is(check.Maintenance)
		if err := j.r.reload(context.Background(), parse(t, strings.Replace(j.yaml, window, next, 1))); err != nil {
			t.Fatal(err)
		}
		j.is(check.Up)
		j.pass(66 * time.Minute)
		if last, _ := j.r.store.Last("backup"); last.Status != check.Up || len(j.hook.received()) > 0 {
			t.Errorf("%s: %s (%s), alerts %v", name, last.Status, last.Message, j.hook.received())
		}
		j.pass(6 * time.Minute)
		j.is(check.Down)
		j.stop()
	}
}

// A dead job behind a window that comes every night, on the way through the whole program.
func TestADeadJobBehindDailyMaintenance(t *testing.T) {
	clk := clock.NewFake(t0)
	j := watchJob(t, clk, "", "period: 24h, grace: 1h}\nmaintenance:\n  - {title: Nightly, start: 2026-12-01T12:30:00Z, end: 2026-12-01T13:30:00Z, repeat: daily")
	j.is(check.Pending)
	j.ping("")
	j.is(check.Up)
	j.pass(50 * time.Hour)
	j.is(check.Up)
	j.pass(6 * time.Hour)
	j.is(check.Down)
	j.alerted("down: no ping since 1 Dec 2026, 12:00 UTC")
}

func TestOnceRefusesHeartbeats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pulsewatch.yaml")
	if err := os.WriteFile(path, []byte("targets:\n  - {name: Backup, type: heartbeat, period: 1h, secret: "+jobSecret+"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := describeConfig(&out, path); err != nil || !strings.Contains(out.String(), "expected every 1h, up to 6m late, at /ping/backup") {
		t.Errorf("-check-config: %v\n%s", err, &out)
	}
	bin := filepath.Join(t.TempDir(), "pulsewatch.exe")
	if text, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	text, err := exec.Command(bin, "-once", "-config", path).CombinedOutput()
	if err == nil || !strings.Contains(string(text), `target "Backup" is a heartbeat, and -once can't hear pings`) {
		t.Errorf("%v: %s", err, text)
	}
}

func TestLocalAddr(t *testing.T) {
	for listen, want := range map[string]string{
		":8080": "127.0.0.1:8080", "0.0.0.0:8080": "127.0.0.1:8080", "[::]:8080": "127.0.0.1:8080", "10.0.0.1:80": "10.0.0.1:80", "localhost:80": "localhost:80",
	} {
		if got := localAddr(listen); got != want {
			t.Errorf("%s: %s, want %s", listen, got, want)
		}
	}
}

// The demo's config is right, with its heartbeats.
func TestTheDemoConfig(t *testing.T) {
	for _, name := range []string{"URL", "HOST"} {
		t.Setenv("PULSEWATCH_DEMO_"+name, "http://127.0.0.1:1")
	}
	t.Setenv("PULSEWATCH_DEMO_HOST", "127.0.0.1:1")
	t.Setenv("PULSEWATCH_DEMO_SECRET", jobSecret)
	if _, err := config.Parse([]byte(demoConfig)); err != nil {
		t.Error(err)
	}
}
