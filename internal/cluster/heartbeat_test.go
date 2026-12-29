package cluster

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/heartbeat"
	"github.com/Gallileee/pulsewatch/internal/raft"
)

// jobs is a cluster of three with one heartbeat.
func jobs(t *testing.T, period, grace time.Duration) *world {
	w := newWorld(t, 3)
	w.targets = []config.Target{{ID: "backup", Name: "backup", Type: config.TypeHeartbeat, Interval: config.Duration(100 * time.Millisecond),
		Period: config.Duration(period), Grace: config.Duration(grace)}}
	return w
}

func (m *member) ping(kind string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return m.c.Ping(ctx, "backup", heartbeat.Signal{Kind: kind})
}

func (w *world) follower() *member {
	lead := w.leader()
	for _, m := range w.nodes {
		if m != lead && m.cancel != nil {
			return m
		}
	}
	return nil
}

// agree waits until all running nodes know the same about the job.
func (w *world) agree() heartbeat.State {
	w.t.Helper()
	var state heartbeat.State
	w.eventually("all nodes know the same about the job", func() bool {
		first := true
		for _, m := range w.nodes {
			if m.cancel == nil {
				continue
			}
			if s := m.store.Heartbeat("backup"); first {
				state, first = s, false
			} else if !reflect.DeepEqual(s, state) {
				return false
			}
		}
		return true
	})
	return state
}

func (w *world) allAre(status check.Status) {
	w.t.Helper()
	w.eventually("the job is "+string(status)+" on every node", func() bool {
		for _, m := range w.nodes {
			if m.cancel != nil && m.last("backup") != status {
				return false
			}
		}
		return true
	})
}

func TestAPingToAnyNodeCountsForAll(t *testing.T) {
	t.Parallel()
	w := jobs(t, time.Hour, time.Hour)
	w.startAll()
	w.allAre(check.Pending)
	for i, m := range w.nodes {
		if err := m.ping(heartbeat.Success); err != nil {
			t.Fatalf("node %d: %v", i, err)
		}
		// Whoever got an answer can rely on it: the node that gave it has the ping already.
		if s := m.store.Heartbeat("backup"); len(s.Seen) != i+1 {
			t.Fatalf("after %d pings the node knows %d", i+1, len(s.Seen))
		}
	}
	w.allAre(check.Up)
	if s := w.agree(); len(s.Seen) != 3 {
		t.Errorf("%d pings counted, 3 were sent", len(s.Seen))
	}
	if err := w.follower().ping(heartbeat.Fail); err != nil {
		t.Fatal(err)
	}
	w.allAre(check.Down)
	if err := w.leader().ping(heartbeat.Success); err != nil {
		t.Fatal(err)
	}
	w.allAre(check.Up)
	w.eventually("one alert for each", func() bool { return w.heard("down backup") == 1 && w.heard("recovered backup") == 1 })
	w.same()
}

func TestSilenceIsOneOutageAlsoWhenTheLeaderDies(t *testing.T) {
	t.Parallel()
	w := jobs(t, 2*time.Second, time.Second)
	w.startAll()
	if err := w.follower().ping(heartbeat.Success); err != nil {
		t.Fatal(err)
	}
	w.allAre(check.Up)
	lead := w.leader()
	lead.stop()
	w.eventually("an alert", func() bool { return w.heard("down backup") > 0 })
	w.allAre(check.Down)
	lead.start()
	w.leader().stop()
	if err := w.follower().ping(heartbeat.Success); err != nil {
		t.Fatal(err)
	}
	w.eventually("a recovery", func() bool { return w.heard("recovered backup") > 0 })
	w.agree()
	if down, up := w.heard("down backup"), w.heard("recovered backup"); down != 1 || up != 1 {
		t.Errorf("%d alerts, %d recoveries", down, up)
	}
}

func TestAPingWhileThereIsNoLeaderWaitsForTheNext(t *testing.T) {
	t.Parallel()
	w := jobs(t, time.Hour, time.Hour)
	w.startAll()
	follower := w.follower()
	w.leader().stop()
	if err := follower.ping(heartbeat.Success); err != nil {
		t.Fatal(err)
	}
	if s := w.agree(); len(s.Seen) != 1 {
		t.Errorf("one ping counted %d times", len(s.Seen))
	}
}

func TestANodeWithoutAMajorityRefusesPings(t *testing.T) {
	t.Parallel()
	w := jobs(t, time.Hour, time.Hour)
	w.startAll()
	for _, alone := range []*member{w.leader(), w.follower()} {
		w.do(func() { w.cut[alone.cfg.Node] = true })
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		if err := alone.c.Ping(ctx, "backup", heartbeat.Signal{Kind: heartbeat.Fail}); !errors.Is(err, ErrNotTaken) {
			t.Errorf("node %s, cut off, says it has the ping: %v", alone.cfg.Node, err)
		}
		cancel()
		w.eventually("the others go on", func() bool {
			for _, m := range w.nodes {
				if m != alone && m.ping(heartbeat.Success) == nil {
					return true
				}
			}
			return false
		})
		w.eventually("it knows that it is alone", func() bool { return !alone.c.Status().Majority })
		if start := time.Now(); alone.ping(heartbeat.Success) == nil || time.Since(start) > time.Second {
			t.Error("the job had to wait for a refusal")
		}
		w.do(func() { w.cut[alone.cfg.Node] = false })
		w.eventually("it is back", func() bool { return alone.c.Status().Majority })
		w.agree()
	}
	w.allAre(check.Up)
	if n := w.heard("down backup"); n != 0 {
		t.Errorf("a refused ping raised %d alarms", n)
	}
}

func TestPingsSurviveARestartOfAllNodesAndASnapshot(t *testing.T) {
	t.Parallel()
	w := jobs(t, time.Hour, time.Hour)
	w.compact = 20
	w.startAll()
	if err := w.leader().ping(heartbeat.Start); err != nil {
		t.Fatal(err)
	}
	if err := w.follower().ping(heartbeat.Success); err != nil {
		t.Fatal(err)
	}
	want := w.agree()
	time.Sleep(3 * time.Second) // 30 verdicts, so a snapshot
	for _, m := range w.nodes {
		m.stop()
	}
	w.startAll()
	w.allAre(check.Up)
	if got := w.agree(); !got.Last.Equal(want.Last) || got.Run != want.Run || len(got.Seen) != 2 {
		t.Errorf("after the restart %+v, before %+v", got, want)
	}
}

// Sent again after a change of the leader, a ping may be in the log twice, with others in between.
func TestAPingTwiceInTheLogCountsOnce(t *testing.T) {
	t.Parallel()
	w := jobs(t, time.Hour, time.Hour)
	m := w.nodes[0]
	m.start()
	m.stop()
	at := time.Now().UTC()
	old, newer := heartbeat.Signal{ID: "a", Kind: heartbeat.Success, At: at}, heartbeat.Signal{ID: "b", Kind: heartbeat.Fail, At: at.Add(time.Second)}
	for i, s := range []heartbeat.Signal{old, newer, old} {
		data := fmt.Sprintf(`{"v":3,"ping":{"target":"backup","signal":{"id":%q,"kind":%q,"at":%q}}}`, s.ID, s.Kind, s.At.Format(time.RFC3339Nano))
		if err := m.c.apply(raft.Entry{Index: uint64(1000 + i), Data: []byte(data)}); err != nil {
			t.Fatal(err)
		}
	}
	if s := m.store.Heartbeat("backup"); !s.Failed || len(s.Seen) != 2 {
		t.Errorf("%+v", s)
	}
}
