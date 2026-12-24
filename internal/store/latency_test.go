package store

import (
	"math"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
)

func TestQuantilesAreWithinFivePercent(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, n := range []int{1, 2, 19, 20, 21, 1000} {
		l := Latencies{}
		var exact []float64
		for range n {
			ms := math.Exp(random.Float64()*11 - 2) // 0.14 ms to 8 s
			l.add(ms)
			exact = append(exact, ms)
		}
		slices.Sort(exact)
		if l.Count() != n {
			t.Errorf("%d: count %d", n, l.Count())
		}
		for _, q := range []float64{0, 0.5, 0.95, 1} {
			want := exact[max(1, int(math.Ceil(q*float64(n))))-1]
			if got := l.Quantile(q); math.Abs(got/want-1) > 0.05 {
				t.Errorf("%d values, %v: %v, want %v", n, q, got, want)
			}
		}
	}
	if got := (Latencies{}).Quantile(0.5); got != 0 {
		t.Errorf("no values: %v", got)
	}
}

func TestLatenciesPerStep(t *testing.T) {
	at := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	st := New()
	record := func(after time.Duration, status check.Status, ms int) {
		st.Record(check.Result{TargetID: "web", At: at.Add(after), Status: status, Latency: time.Duration(ms) * time.Millisecond})
	}
	record(-time.Minute, check.Up, 9000) // before the first step
	record(0, check.Up, 100)
	record(2*time.Hour+59*time.Minute, check.Degraded, 100)
	record(3*time.Hour, check.Up, 0) // faster than the clock ticks
	record(4*time.Hour, check.Down, 9000)
	record(5*time.Hour, check.Maintenance, 9000)
	record(9*time.Hour, check.Up, 9000) // after the last

	verify := func(st *Store) {
		t.Helper()
		steps := st.Latencies("web", at, 3*time.Hour, 3)
		if len(steps) != 3 || steps[0].Count() != 2 || steps[1].Count() != 1 || steps[2].Count() != 0 {
			t.Fatalf("steps %v", steps)
		}
		if ms := steps[0].Quantile(1); ms < 95 || ms > 105 {
			t.Errorf("first step: %v ms", ms)
		}
		if ms := steps[1].Quantile(1); ms < 0.095 || ms > 0.105 {
			t.Errorf("instant answer: %v ms", ms)
		}
	}
	verify(st)
	path := filepath.Join(t.TempDir(), "history.json")
	if err := st.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	verify(loaded)
	if got := st.Latencies("other", at, time.Hour, 2); len(got) != 2 || got[0].Count() != 0 {
		t.Errorf("unknown target: %v", got)
	}

	// Changing what comes back doesn't change the store.
	st.Latencies("web", at, 3*time.Hour, 3)[0].add(1)
	verify(st)

	// The distribution goes after LatencyRetention; the totals stay.
	record(LatencyRetention+3*time.Hour, check.Up, 100)
	if steps := st.Latencies("web", at, time.Hour, 4); steps[0].Count() != 0 || steps[2].Count() != 0 || steps[3].Count() != 1 {
		t.Errorf("after the retention: %v", steps)
	}
	if h := st.series["web"].Hours[1]; h.Checks != 1 || h.LatencyMs != 100 {
		t.Errorf("totals %+v", h)
	}
}
