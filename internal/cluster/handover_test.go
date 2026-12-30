package cluster

import (
	"context"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/notify"
)

// unhurried has elections that take a second at least, so a hand-over can't be taken for one.
func unhurried(w *world) {
	for _, m := range w.nodes {
		m.timing.tick, m.timing.silent, m.timing.lost = 50*time.Millisecond, 3*time.Second, time.Minute
	}
}

const shortestElection = 20 * 50 * time.Millisecond

// stopped stops m and says how long that took.
func (m *member) stopped() time.Duration {
	began := time.Now()
	m.stop()
	return time.Since(began)
}

// follow waits until the running nodes have the same leader, another one than old.
func (w *world) follow(limit time.Duration, old *member) {
	w.t.Helper()
	w.within(limit, "the others have a new leader", func() bool {
		leaders := map[string]bool{}
		for _, m := range w.nodes {
			if m.cancel != nil {
				leaders[m.c.Status().Leader] = true
			}
		}
		return len(leaders) == 1 && !leaders[""] && !leaders[old.cfg.Node]
	})
}

func TestALeaderThatIsStoppedHandsOver(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	unhurried(w)
	w.startAll()
	w.eventually("up", func() bool { return w.nodes[0].last("web") == check.Up })
	for range 2 {
		old := w.leader()
		began := time.Now()
		old.stop()
		w.follow(shortestElection/2, old)
		if took := time.Since(began); took >= shortestElection {
			t.Errorf("%s without a leader", took)
		}
		old.start()
		w.eventually("it is back", func() bool { return old.c.Status().Leader != "" && !old.c.Status().Joining })
	}
	w.same()
}

func TestNobodyWaitsForAHandOverThatCantBe(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3)
	unhurried(w)
	w.startAll()
	w.leader()
	if took := w.follower().stopped(); took >= shortestElection/2 {
		t.Errorf("a follower took %s to stop", took)
	}
	// With two of three left, nobody could follow the other one: it is given up.
	if took := w.leader().stopped(); took > 2*shortestElection {
		t.Errorf("the leader of the last two took %s to stop", took)
	}

	two := newWorld(t, 2)
	unhurried(two)
	two.startAll()
	if took := two.leader().stopped(); took >= shortestElection/2 {
		t.Errorf("the leader of two took %s to stop", took)
	}
}

// slow takes its time for an alert.
type slow struct {
	ear
	began chan struct{}
}

func (s slow) Notify(ctx context.Context, a notify.Alert) error {
	s.began <- struct{}{}
	time.Sleep(300 * time.Millisecond)
	return s.ear.Notify(ctx, a)
}

func TestAnAlertThatIsBeingSentIsNotHandedOver(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	unhurried(w)
	began := make(chan struct{}, 10)
	for _, m := range w.nodes {
		m.notifiers = []notify.Notifier{slow{ear{m}, began}}
	}
	w.startAll()
	w.eventually("up", func() bool { return w.nodes[0].last("web") == check.Up })
	w.set("web", check.Down)
	<-began
	old := w.leader()
	old.stop()
	w.follow(shortestElection/2, old)
	w.eventually("the next leader knows that it was sent", func() bool { return w.leader().c.Status().Waiting == 0 })
	time.Sleep(500 * time.Millisecond) // for one more, if there is
	if n := w.heard("down web"); n != 1 {
		t.Errorf("%d alerts", n)
	}
}

func TestAJobThatCallsWhileTheLeaderStopsHardlyWaits(t *testing.T) {
	t.Parallel()
	w := jobs(t, time.Minute, time.Minute)
	unhurried(w)
	w.startAll()
	old := w.leader()
	caller := w.follower()
	if err := caller.ping("success"); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { old.cancel(); <-old.done; close(stopped) }()
	calls, longest := 0, time.Duration(0)
	for end := false; !end; calls++ {
		select {
		case <-stopped:
			end = true // one more after it
		default:
		}
		began := time.Now()
		if err := caller.ping("success"); err != nil {
			t.Fatal(err)
		}
		longest = max(longest, time.Since(began))
	}
	old.stop()
	if longest >= shortestElection { // which is also when a call is tried again
		t.Errorf("of %d calls one took %s", calls, longest)
	}
	t.Logf("%d calls, the longest %s", calls, longest)
}
