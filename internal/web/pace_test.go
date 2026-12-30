package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// checksApart is a history of one target with these gaps between its checks, the last one at now.
func checksApart(gaps ...time.Duration) *store.Store {
	at := now
	for _, g := range gaps {
		at = at.Add(-g)
	}
	st := store.New()
	st.Record(check.Result{TargetID: "web", At: at, Status: check.Up})
	for _, g := range gaps {
		at = at.Add(g)
		st.Record(check.Result{TargetID: "web", At: at, Status: check.Up})
	}
	return st
}

// The static page is written by a schedule Pulsewatch doesn't control, so it says how often the checks
// really ran, not how often they were meant to.
func TestPace(t *testing.T) {
	const m, h = time.Minute, time.Hour
	for _, c := range []struct {
		want string
		gaps []time.Duration
	}{
		{"Checked on a schedule", []time.Duration{}},
		{"Checked on a schedule", []time.Duration{5 * m, 5 * m}}, // too few to tell
		{"Checked about every minute", []time.Duration{20 * time.Second, 20 * time.Second, 20 * time.Second}},
		{"Checked about every 5 minutes", []time.Duration{5 * m, 5*m + 20*time.Second, 4*m + 50*time.Second}},
		{"Checked about every 89 minutes", []time.Duration{89 * m, 89 * m, 89 * m}},
		{"Checked about every 2 hours", []time.Duration{90 * m, 90 * m, 90 * m}},
		// GitHub's schedule: hours apart, a few runs close together after a push, one very late.
		{"Checked about every 5 hours", []time.Duration{284 * m, 3 * m, 310 * m, 19 * h, 290 * m}},
		{"Checked about every 47 hours", []time.Duration{47 * h, 47 * h, 47 * h}},
		{"Checked about every 2 days", []time.Duration{48 * h, 48 * h, 48 * h}},
	} {
		if got := pace(checksApart(c.gaps...), targets); got != c.want {
			t.Errorf("%v: %q, want %q", c.gaps, got, c.want)
		}
	}
	if got := pace(store.New(), targets); got != "Checked on a schedule" {
		t.Errorf("no checks: %q", got)
	}
}

// A target added lately doesn't hide what the older ones know, wherever it is in the config.
func TestPaceTakesTheLongestHistory(t *testing.T) {
	st := checksApart(5*time.Hour, 5*time.Hour, 5*time.Hour, 5*time.Hour)
	for i := range 4 {
		st.Record(check.Result{TargetID: "api", At: now.Add(time.Duration(i-3) * time.Minute), Status: check.Up})
	}
	if got := pace(st, targets); got != "Checked about every 5 hours" {
		t.Error(got)
	}
}

func TestWriteSiteSaysThePace(t *testing.T) {
	s, _ := newServer(checksApart(5*time.Hour, 5*time.Hour, 5*time.Hour))
	dir := t.TempDir()
	if err := s.WriteSite(dir); err != nil {
		t.Fatal(err)
	}
	html, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil || !strings.Contains(string(html), ">Checked about every 5 hours</p>") {
		t.Errorf("%v: the page doesn't say how often it is checked", err)
	}
}
