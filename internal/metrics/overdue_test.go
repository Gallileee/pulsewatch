package metrics

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
)

var t0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// checkedAt records a check of id that finished at the given time.
func checkedAt(m *Metrics, id string, at time.Time) {
	m.Observe(check.Result{TargetID: id, Status: check.Up, At: at.Add(-time.Second), Latency: time.Second})
}

func overdueIDs(list []Overdue) []string {
	ids := make([]string, len(list))
	for i, o := range list {
		ids[i] = o.ID
	}
	return ids
}

func TestOverdueAfterThreeIntervals(t *testing.T) {
	m := New("v1", []Target{
		{ID: "web", Name: "Web", Interval: time.Minute},
		{ID: "cert", Name: "Cert", Interval: time.Hour},
	})
	m.Watching(t0)
	checkedAt(m, "web", t0)
	checkedAt(m, "cert", t0)

	if got := m.Overdue(t0.Add(3 * time.Minute)); len(got) != 0 {
		t.Errorf("exactly at the limit: %v, want none (the rule uses >)", overdueIDs(got))
	}
	got := m.Overdue(t0.Add(3*time.Minute + time.Second))
	if !slices.Equal(overdueIDs(got), []string{"web"}) {
		t.Fatalf("overdue %v, want [web]", overdueIDs(got))
	}
	o := got[0]
	if o.Name != "Web" || !o.Checked || !o.Since.Equal(t0) || o.Limit != 3*time.Minute || o.Age != 3*time.Minute+time.Second {
		t.Errorf("%+v", o)
	}
	if got := m.Overdue(t0.Add(3*time.Hour + time.Second)); !slices.Equal(overdueIDs(got), []string{"web", "cert"}) {
		t.Errorf("after 3 hours: %v, want [web cert] in config order", overdueIDs(got))
	}
}

func TestOverdueFloorIsTwoMinutes(t *testing.T) {
	m := New("v1", []Target{{ID: "fast", Interval: 10 * time.Second}, {ID: "none"}})
	m.Watching(t0)
	checkedAt(m, "fast", t0)
	checkedAt(m, "none", t0)
	if got := m.Overdue(t0.Add(2 * time.Minute)); len(got) != 0 {
		t.Errorf("at 2 minutes: %v, want none", overdueIDs(got))
	}
	got := m.Overdue(t0.Add(2*time.Minute + time.Second))
	if !slices.Equal(overdueIDs(got), []string{"fast", "none"}) || got[0].Limit != 2*time.Minute {
		t.Errorf("%+v", got)
	}
}

func TestOverdueWithoutAFirstCheck(t *testing.T) {
	m := New("v1", []Target{{ID: "web", Interval: time.Minute}})
	if got := m.Overdue(t0.Add(time.Hour)); len(got) != 0 {
		t.Errorf("not watched yet (no monitor running): %v, want none", overdueIDs(got))
	}
	m.Watching(t0)
	if got := m.Overdue(t0.Add(3 * time.Minute)); len(got) != 0 {
		t.Errorf("at the limit: %v", overdueIDs(got))
	}
	got := m.Overdue(t0.Add(5 * time.Minute))
	if len(got) != 1 || got[0].Checked || !got[0].Since.Equal(t0) || got[0].Age != 5*time.Minute {
		t.Fatalf("%+v", got)
	}

	// A restart of the monitor (a reload) starts the wait again for targets still unchecked;
	// a checked target goes by its latest check.
	m.SetTargets([]Target{{ID: "web", Interval: time.Minute}, {ID: "new", Interval: time.Minute}})
	checkedAt(m, "web", t0.Add(4*time.Minute))
	m.Watching(t0.Add(5 * time.Minute))
	if got := m.Overdue(t0.Add(7 * time.Minute)); len(got) != 0 {
		t.Errorf("after the reload: %v, want none", overdueIDs(got))
	}
	if got := m.Overdue(t0.Add(8*time.Minute + time.Second)); !slices.Equal(overdueIDs(got), []string{"web", "new"}) {
		t.Errorf("%v, want [web new]", overdueIDs(got))
	}
}

// /healthz and the PulsewatchChecksStalled rule must agree on when a target is overdue.
func TestStallLimitMatchesTheRule(t *testing.T) {
	i := slices.IndexFunc(loadRules(t), func(r alertRule) bool { return r.Alert == "PulsewatchChecksStalled" })
	if i < 0 {
		t.Fatal("no PulsewatchChecksStalled alert")
	}
	rule := intervalLimit.FindStringSubmatch(loadRules(t)[i].Expr)
	if rule == nil {
		t.Fatal("PulsewatchChecksStalled has no interval limit")
	}
	if want := strconv.Itoa(StallIntervals); rule[1] != want {
		t.Errorf("rule multiplies the interval by %s, StallIntervals is %s", rule[1], want)
	}
	if want := strconv.Itoa(int(StallFloor.Seconds())); rule[2] != want {
		t.Errorf("rule floor %s s, StallFloor is %s s", rule[2], want)
	}
	for _, c := range []struct{ interval, want time.Duration }{
		{0, 2 * time.Minute}, {30 * time.Second, 2 * time.Minute}, {40 * time.Second, 2 * time.Minute},
		{time.Minute, 3 * time.Minute}, {time.Hour, 3 * time.Hour},
	} {
		if got := StallLimit(c.interval); got != c.want {
			t.Errorf("StallLimit(%v) = %v, want %v", c.interval, got, c.want)
		}
	}
}
