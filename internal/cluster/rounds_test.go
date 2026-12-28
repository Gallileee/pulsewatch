package cluster

import (
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
)

func saw(status check.Status, message string, latency time.Duration) check.Result {
	return check.Result{TargetID: "web", Status: status, Message: message, Latency: latency}
}

func TestOnlyAMajorityOfTheWholeClusterMakesATargetDown(t *testing.T) {
	up, down := saw(check.Up, "HTTP 200", 20*time.Millisecond), saw(check.Down, "HTTP 500", 5*time.Millisecond)
	timeout, slow := saw(check.Down, "timed out after 10s", 10*time.Second), saw(check.Degraded, "HTTP 200, slow: 2s (over 1s)", 2*time.Second)
	type votes map[string]check.Result
	for name, c := range map[string]struct {
		votes   votes
		nodes   int
		status  check.Status
		message string
		latency time.Duration
	}{
		"all up":                         {votes{"a": up, "b": up, "c": up}, 3, check.Up, "HTTP 200", 20 * time.Millisecond},
		"two of three":                   {votes{"a": down, "b": down, "c": up}, 3, check.Down, "HTTP 500", 5 * time.Millisecond},
		"one of three":                   {votes{"a": timeout, "b": up, "c": up}, 3, check.Degraded, "down from 1 of 3 locations: timed out after 10s", 20 * time.Millisecond},
		"one, the others didn't say":     {votes{"a": down}, 3, check.Degraded, "down from 1 of 1 locations: HTTP 500", 5 * time.Millisecond},
		"two, the third didn't say":      {votes{"a": down, "b": down}, 3, check.Down, "HTTP 500", 5 * time.Millisecond},
		"two of four isn't a majority":   {votes{"a": down, "b": down, "c": up, "d": up}, 4, check.Degraded, "down from 2 of 4 locations: HTTP 500", 20 * time.Millisecond},
		"the most common reason":         {votes{"a": timeout, "b": down, "c": down}, 3, check.Down, "HTTP 500", 5 * time.Millisecond},
		"slow from one":                  {votes{"a": slow, "b": up, "c": up}, 3, check.Up, "HTTP 200", 20 * time.Millisecond},
		"slow from two":                  {votes{"a": slow, "b": slow, "c": up}, 3, check.Degraded, "HTTP 200, slow: 2s (over 1s)", 2 * time.Second},
		"slow from one of two is up yet": {votes{"a": slow, "b": up}, 3, check.Up, "HTTP 200", 20 * time.Millisecond},
	} {
		r := decide("web", c.votes, c.nodes)
		if r.Status != c.status || r.Message != c.message || r.Latency != c.latency || r.TargetID != "web" {
			t.Errorf("%s: %+v", name, r)
		}
		if check.Public(r.Message) != r.Message {
			t.Errorf("%s: %q can't be published", name, r.Message)
		}
	}
}

func TestTheCertificateThatExpiresFirstCounts(t *testing.T) {
	soon, late := time.Unix(1000, 0), time.Unix(2000, 0)
	a, b := saw(check.Up, "", 0), saw(check.Up, "", 0)
	a.CertExpiry, b.CertExpiry = &late, &soon
	if r := decide("web", map[string]check.Result{"a": a, "b": b, "c": saw(check.Down, "", 0)}, 3); r.CertExpiry == nil || !r.CertExpiry.Equal(soon) {
		t.Errorf("%v", r.CertExpiry)
	}
}

// A round's clock: the interval is a minute, the timeout 10 s.
type roundTest struct {
	r     rounds
	start time.Time
	seq   uint64
}

func (rt *roundTest) at(s float64) time.Time {
	return rt.start.Add(time.Duration(s * float64(time.Second)))
}

func (rt *roundTest) add(s float64, node string, status check.Status) observation {
	rt.seq++
	o := observation{Result: saw(status, "", 0), Boot: "x", Seq: rt.seq}
	rt.r.add(rt.at(s), node, o, time.Minute, time.Hour)
	return o
}

func (rt *roundTest) close(s float64, voters ...string) int {
	return len(rt.r.close(rt.at(s), "web", time.Minute, 10*time.Second, voters))
}

func TestARoundWaitsForTheNodesThatAreThere(t *testing.T) {
	rt := &roundTest{start: time.Unix(1e9, 0)}
	all := []string{"a", "b", "c"}
	rt.add(0, "a", check.Up)
	rt.add(0.1, "b", check.Up)
	if n := rt.close(0.2, all...); n != 0 {
		t.Fatalf("closed with %d, c is still checking", n)
	}
	rt.add(10, "c", check.Down) // it timed out
	if n := rt.close(10, all...); n != 3 {
		t.Fatalf("closed with %d, want all 3", n)
	}
	// c dies: it is waited for a while, and once it is known to be gone, not at all.
	rt.add(60, "a", check.Up)
	rt.add(60, "b", check.Up)
	if n := rt.close(71.9, all...); n != 0 {
		t.Fatalf("closed too early with %d", n)
	}
	if n := rt.close(72, all...); n != 2 {
		t.Fatalf("closed with %d, want 2", n)
	}
	rt.add(120, "a", check.Up)
	rt.add(120, "b", check.Up)
	if n := rt.close(120, "a", "b"); n != 2 {
		t.Fatalf("closed with %d, want 2 at once", n)
	}
}

func TestNodesThatCheckAtDifferentTimesMakeOneVerdictAnInterval(t *testing.T) {
	rt := &roundTest{start: time.Unix(1e9, 0)}
	verdicts, votes := 0, 0
	for s := range 600 {
		for i, node := range []string{"a", "b", "c"} {
			if s%60 == i*25 {
				rt.add(float64(s), node, check.Up)
			}
		}
		if n := rt.close(float64(s), "a", "b", "c"); n > 0 {
			verdicts++
			votes += n
		}
	}
	if verdicts < 9 || verdicts > 11 {
		t.Errorf("%d verdicts in ten minutes", verdicts)
	}
	if votes < 25 {
		t.Errorf("only %d of 30 observations counted", votes)
	}
}

func TestAnObservationCountsOnce(t *testing.T) {
	rt := &roundTest{start: time.Unix(1e9, 0)}
	o := rt.add(0, "a", check.Down)
	if n := rt.close(0, "a"); n != 1 {
		t.Fatal(n)
	}
	rt.r.add(rt.at(50), "a", o, time.Minute, time.Hour) // the network repeats it
	if n := rt.close(65, "a"); n != 0 {
		t.Errorf("a repeated one counted again (%d)", n)
	}
	// A new leader knows only the history: the last verdict was at 0, and this one was before it.
	next := &roundTest{start: rt.start}
	o.Age = 51 * time.Second
	next.r.add(next.at(50), "a", o, time.Minute, 50*time.Second)
	if n := next.close(65, "a"); n != 0 {
		t.Errorf("one that the last leader had counted again (%d)", n)
	}
	// One that the old leader took with it counts.
	o.Age = 20 * time.Second
	o.Seq++
	next.r.add(next.at(50), "a", o, time.Minute, 50*time.Second)
	if n := next.close(50, "a"); n != 1 {
		t.Errorf("a new one doesn't count (%d)", n)
	}
	// A process that was started again counts from one.
	next.r.add(next.at(110), "a", observation{Result: saw(check.Up, "", 0), Boot: "y", Seq: 1}, time.Minute, 60*time.Second)
	if n := next.close(110, "a"); n != 1 {
		t.Errorf("one after a restart doesn't count (%d)", n)
	}
}
