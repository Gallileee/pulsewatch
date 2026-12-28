package store

import (
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/incident"
	"github.com/Gallileee/pulsewatch/internal/notify"
)

// feed records checks a minute apart, with an incident after two failures in a row.
func feed(st *Store, id string, from time.Time, statuses string) {
	for i, c := range statuses {
		status := check.Up
		if c == 'x' {
			status = check.Down
		}
		r := check.Result{TargetID: id, At: from.Add(time.Duration(i) * time.Minute), Status: status, Latency: 20 * time.Millisecond, Message: "HTTP 500"}
		st.Record(r)
		tracker := incident.NewTracker(id, id, 2, 2)
		if state, ok := st.Tracker(id); ok {
			tracker.Restore(state)
		}
		change := tracker.Observe(r)
		st.SetTracker(id, tracker.State())
		for _, inc := range []*incident.Incident{change.Opened, change.Resolved, change.Updated} {
			if inc != nil {
				st.SaveIncident(*inc)
			}
		}
	}
}

func merged(t *testing.T, st, older *Store, at time.Time) {
	t.Helper()
	data, err := older.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Merge(data, at); err != nil {
		t.Fatal(err)
	}
}

func TestMergeIsTheSameAsOneHistory(t *testing.T) {
	start := time.Date(2026, 12, 28, 9, 30, 0, 0, time.UTC)
	const all = "..xxx....xx.....x...................xxxx..........................................xxxxx.."
	for _, cut := range []int{0, 1, 20, len(all) - 1, len(all)} {
		one, older, st := New(), New(), New()
		feed(one, "web", start, all)
		feed(older, "web", start, all[:cut])
		feed(st, "web", start.Add(time.Duration(cut)*time.Minute), all[cut:])
		now := start.Add(3 * time.Hour)
		before := st.Revision()
		merged(t, st, older, now)
		if st.Revision() <= before {
			t.Error("the page wouldn't notice")
		}
		wantUp, wantN := one.Uptime("web", 24*time.Hour, now)
		if up, n := st.Uptime("web", 24*time.Hour, now); up != wantUp || n != wantN {
			t.Errorf("cut at %d: uptime %v of %d, want %v of %d", cut, up, n, wantUp, wantN)
		}
		if got, want := st.Recent("web"), one.Recent("web"); len(got) != len(want) || got[0] != want[0] || got[len(got)-1] != want[len(want)-1] {
			t.Errorf("cut at %d: %d recent checks, want %d", cut, len(got), len(want))
		}
		day := now.Truncate(24 * time.Hour)
		if got, want := st.Latencies("web", day, 24*time.Hour, 1)[0], one.Latencies("web", day, 24*time.Hour, 1)[0]; got.Count() != want.Count() {
			t.Errorf("cut at %d: %d response times, want %d", cut, got.Count(), want.Count())
		}
		if got, want := st.Incidents(), one.Incidents(); len(got) != len(want) {
			t.Errorf("cut at %d: %d incidents, want %d", cut, len(got), len(want))
		}
	}
}

func TestMergeAnOutageThatGoesOn(t *testing.T) {
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	later := start.Add(10 * time.Minute)
	for name, c := range map[string]struct {
		here              string
		incidents, checks int
		open              bool
		resolved          time.Time
	}{
		"nothing is known yet":         {"", 1, 3, true, time.Time{}},
		"it was noticed again":         {"xxx", 1, 6, true, time.Time{}},
		"it is over":                   {"...", 1, 3, false, later},
		"one failure so far":           {"x", 1, 4, true, time.Time{}},
		"over, and there is a new one": {"..xx", 2, 3, false, later},
	} {
		older, st := New(), New()
		feed(older, "web", start, ".xxx")
		feed(st, "web", later, c.here)
		merged(t, st, older, later.Add(time.Hour))
		all := st.Incidents()
		if len(all) != c.incidents {
			t.Errorf("%s: %d incidents", name, len(all))
			continue
		}
		inc := all[len(all)-1]
		if !inc.Started.Equal(start.Add(time.Minute)) || inc.Open() != c.open || inc.Checks != c.checks {
			t.Errorf("%s: %+v", name, inc)
		}
		if !c.open {
			if !inc.Resolved.Equal(c.resolved) {
				t.Errorf("%s: resolved %s", name, inc.Resolved)
			}
			continue
		}
		// The next good checks close it, and nothing else stays open.
		feed(st, "web", later.Add(2*time.Hour), "..")
		if _, open := st.OpenIncident("web"); open {
			t.Errorf("%s: still open after the recovery", name)
		}
	}
}

func TestMergeDropsTheFuture(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	older, st := New(), New()
	feed(older, "web", now.Add(-2*time.Minute), "..")
	feed(older, "web", now.Add(24*time.Hour), ".")
	feed(older, "api", now.Add(24*time.Hour), ".")
	merged(t, st, older, now)
	feed(st, "web", now.Add(time.Minute), "x")
	if last, _ := st.Last("web"); last.Status != check.Down {
		t.Errorf("the check of now doesn't count: %+v", last)
	}
	if _, ok := st.Last("api"); ok {
		t.Error("a check from tomorrow")
	}
}

// The cluster has run for days, longer than it keeps single checks.
func TestMergeLate(t *testing.T) {
	start := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	later := start.Add(24 * time.Hour)
	older, st := New(), New()
	feed(older, "web", start, ".xxx")
	feed(st, "web", later, strings.Repeat(".", 200)+strings.Repeat("x", 100))
	data, err := older.Encode()
	if err != nil {
		t.Fatal(err)
	}
	ended, err := st.Merge(data, later.Add(10*time.Hour))
	if err != nil || len(ended) != 1 || !ended[0].Resolved.Equal(later) {
		t.Fatalf("ended: %+v %v", ended, err)
	}
	all := st.Incidents()
	if len(all) != 2 || !all[0].Open() || !all[0].Started.Equal(later.Add(200*time.Minute)) || all[1].Open() {
		t.Errorf("incidents: %+v", all)
	}
}

// The old machine's clock was a little ahead: that must not cost the history.
func TestMergeFromAClockThatIsAhead(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	older, st := New(), New()
	feed(older, "web", now.Add(-500*time.Minute+30*time.Second), strings.Repeat(".", 500)+"x")
	merged(t, st, older, now)
	if _, n := st.Uptime("web", 24*time.Hour, now); n != 501 {
		t.Errorf("%d checks are left of 501", n)
	}
	last, ok := st.Last("web")
	if !ok || last.Status != check.Down || last.At.After(now) {
		t.Errorf("the last check: %+v", last)
	}
	feed(st, "web", now.Add(time.Second), ".")
	if last, _ := st.Last("web"); last.Status != check.Up {
		t.Errorf("the next check doesn't count: %+v", last)
	}
}

func TestMergeAnnouncedMaintenance(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	a, b := notify.Window{Title: "a", Start: now, End: now.Add(time.Hour)}, notify.Window{Title: "b", Start: now, End: now.Add(time.Hour)}
	older, st := New(), New()
	older.SetAnnounced([]notify.Window{a, b})
	st.SetAnnounced([]notify.Window{b})
	merged(t, st, older, now)
	if got := st.Announced(); len(got) != 2 {
		t.Errorf("announced: %+v", got)
	}
}
