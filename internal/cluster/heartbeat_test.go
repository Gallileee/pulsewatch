package cluster

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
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

// With a schedule, every node knows which one the job is judged by, whoever leads, and an older node stops at it.
// Its silence is the simulation's, in internal/heartbeat: the nodes only pass on what was decided.
func TestAScheduleInACluster(t *testing.T) {
	t.Parallel()
	w := jobs(t, 0, time.Hour)
	cron, err := config.ParseSchedule("30 2 * * 1-5", "Europe/Prague")
	if err != nil {
		t.Fatal(err)
	}
	w.targets[0].Cron = cron
	w.compact = 20
	w.startAll()
	w.allAre(check.Pending)
	if w.leader().store.HasSchedules() {
		t.Error("a schedule is in the log before any ping")
	}
	if err := w.follower().ping(heartbeat.Success); err != nil {
		t.Fatal(err)
	}
	w.allAre(check.Up)
	const rule = "30 2 * * 1-5 Europe/Prague 1h0m0s"
	w.eventually("the schedule is in the log", func() bool { return w.agree().Rule == rule })
	want := w.agree()

	lead := w.leader()
	lead.die()
	w.leader()
	if got := w.agree(); !got.Last.Equal(want.Last) || got.Rule != rule || got.Before != "" {
		t.Errorf("after the leader's death %+v, before %+v", got, want)
	}
	lead.start()
	time.Sleep(3 * time.Second) // 30 verdicts, so a snapshot
	for _, m := range w.nodes {
		m.stop()
	}
	data, err := w.nodes[0].c.state()
	if err != nil {
		t.Fatal(err)
	}
	if v := versionOf(t, data); v != 4 {
		t.Errorf("a snapshot with a schedule has version %d", v)
	}
	w.startAll()
	w.allAre(check.Up)
	if got := w.agree(); got.Rule != rule {
		t.Errorf("after the restart %+v", got)
	}
	if n := w.heard("down backup"); n != 0 {
		t.Errorf("%d false alarms", n)
	}
}

// Nothing in the log or a snapshot of a cluster that has only periods is new to v0.15.0.
func TestAPeriodNeedsNoNewerNodes(t *testing.T) {
	t.Parallel()
	w := jobs(t, time.Hour, time.Hour)
	m := w.nodes[0]
	w.startAll()
	if err := m.ping(heartbeat.Success); err != nil {
		t.Fatal(err)
	}
	w.allAre(check.Up)
	w.eventually("the period is noted", func() bool { return w.agree().Allowed == 2*time.Hour })
	for _, m := range w.nodes {
		m.stop()
	}
	data, err := m.c.state()
	if err != nil {
		t.Fatal(err)
	}
	if v := versionOf(t, data); v != 3 {
		t.Errorf("a snapshot with a period has version %d", v)
	}
	if newest := newestEntry(t, m.cfg.DataDir); newest != 3 {
		t.Errorf("the log has entries of version %d", newest)
	}
}

// newestEntry is the highest version in the log of a node that is stopped.
func newestEntry(t *testing.T, dir string) (newest int) {
	t.Helper()
	d, s, err := openDisk(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.file.Close()
	for _, e := range s.entries {
		var r struct{ V int }
		if len(e.Data) > 0 && json.Unmarshal(e.Data, &r) != nil {
			t.Fatalf("entry %s", e.Data)
		}
		newest = max(newest, r.V)
	}
	return newest
}

func versionOf(t *testing.T, snapshot []byte) int {
	t.Helper()
	z, err := gzip.NewReader(bytes.NewReader(snapshot))
	if err != nil {
		t.Fatal(err)
	}
	var s struct{ V int }
	if err := json.NewDecoder(z).Decode(&s); err != nil {
		t.Fatal(err)
	}
	return s.V
}

// The entry that names the schedule is the one that stops an older node.
func TestTheEntryWithAScheduleIsNewer(t *testing.T) {
	t.Parallel()
	w := jobs(t, 0, time.Hour)
	cron, err := config.ParseSchedule("30 2 * * *", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	w.targets[0].Cron = cron
	w.startAll()
	if err := w.follower().ping(heartbeat.Success); err != nil {
		t.Fatal(err)
	}
	w.eventually("the schedule is in the log", func() bool { return w.agree().Rule != "" })
	for _, m := range w.nodes {
		m.stop()
	}
	if newest := newestEntry(t, w.nodes[0].cfg.DataDir); newest != 4 {
		t.Errorf("the log has entries up to version %d", newest)
	}
}

// The pages say so when two configs expect a job at different times.
func TestSchedulesThatDiffer(t *testing.T) {
	cron := func(text, zone string) config.Target {
		s, err := config.ParseSchedule(text, zone)
		if err != nil {
			t.Fatal(err)
		}
		return config.Target{Type: config.TypeHeartbeat, Cron: s, Grace: config.Duration(time.Hour)}
	}
	longer := cron("0 2 * * *", "UTC")
	longer.Grace++
	same := heartbeat.Same(cron("0 2 * * *", "UTC"))
	if same != heartbeat.Same(cron("0  2 * * *", "UTC")) || same <= 0 {
		t.Error("the same schedule looks different")
	}
	for _, other := range []config.Target{cron("0 3 * * *", "UTC"), cron("0 2 * * *", "Europe/Prague"), longer} {
		if heartbeat.Same(other) == same {
			t.Errorf("%v looks the same", other.Cron)
		}
	}
}
