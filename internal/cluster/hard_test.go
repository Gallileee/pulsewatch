package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/metrics"
	"github.com/Gallileee/pulsewatch/internal/notify"
)

// Cases that an independent tester found.

// With the nodes far apart and many targets, every observation has to get through and every alert out.
func TestDistantNodesKeepUpWithManyTargets(t *testing.T) {
	if os.Getenv("PULSEWATCH_CHAOS") == "" {
		t.Skip("set PULSEWATCH_CHAOS=1 to run it")
	}
	t.Parallel()
	const targets = 150
	var names []string
	for i := range targets {
		names = append(names, fmt.Sprintf("t%03d", i))
	}
	w := newWorld(t, 3, names...)
	w.far = 120 * time.Millisecond
	for i := range w.targets {
		w.targets[i].Interval, w.targets[i].Timeout = config.Duration(10*time.Second), config.Duration(3*time.Second)
	}
	for _, m := range w.nodes {
		m.timing = usual
		m.start()
	}
	time.Sleep(25 * time.Second)
	for _, id := range names {
		if seen := w.nodes[0].c.Seen(id); seen == nil || len(*seen) != 3 {
			t.Errorf("%s isn't seen from all three: %v", id, seen)
		}
	}
	w.do(func() {
		for _, id := range names {
			w.status[id] = check.Down
		}
	})
	w.within(35*time.Second, "an alert for each of them", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return len(w.alerts) >= targets
	})
	for _, id := range names {
		if n := w.heard("down " + id); n != 1 {
			t.Errorf("%d alerts about %s", n, id)
		}
	}
}

// The rounds go by the leader's running clock: whatever the time is said to be, an outage is noticed.
func TestAClockThatJumpsDoesNotStopTheAlerts(t *testing.T) {
	for _, jump := range []time.Duration{-time.Hour, time.Hour} {
		t.Run(jump.String(), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, 3, "web")
			w.startAll()
			w.eventually("up", func() bool { return w.nodes[1].last("web") == check.Up })
			lead := w.leader()
			for _, m := range w.nodes {
				m.c.mu.Lock()
				for name, h := range m.c.present { // as if all the other clocks had been set
					h.offset += jump
					m.c.present[name] = h
				}
				m.c.mu.Unlock()
				if m != lead {
					m.w.do(func() { w.cut[m.cfg.Node] = false })
				}
			}
			w.set("web", check.Down)
			w.within(5*time.Second, "an alert", func() bool { return w.heard("down web") == 1 })
		})
	}
}

func TestNodesWithDifferentIntervalsStillAgree(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	slow := slices.Clone(w.targets)
	slow[0].Interval = config.Duration(time.Second)
	w.nodes[1].targets, w.nodes[2].targets = slow, slow
	w.startAll()
	w.eventually("up", func() bool { return w.nodes[1].last("web") == check.Up })
	if s := w.nodes[0].c.Status(); !s.Nodes[1].OtherTargets {
		t.Error("nobody says that the configs differ")
	}
	w.set("web", check.Down)
	w.within(8*time.Second, "an alert", func() bool { return w.heard("down web") == 1 })
}

type hook struct {
	name string
	err  func() error
	w    *world
}

func (hook) Name() string { return "webhook" }
func (h hook) Notify(_ context.Context, a notify.Alert) error {
	if err := h.err(); err != nil {
		return err
	}
	h.w.do(func() { h.w.alerts = append(h.w.alerts, h.name+": "+a.Kind+" "+a.Incident.TargetName) })
	return nil
}

func TestAnotherNotifiersAlertDoesNotCount(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	var broken error = errors.New("down")
	first, second := config.Alert{URL: "http://first"}, config.Alert{URL: "http://second"}
	a := hook{"first", func() error { return nil }, w}
	b := hook{"second", func() error { w.mu.Lock(); defer w.mu.Unlock(); return broken }, w}
	for _, m := range w.nodes {
		m.notifiers, m.alerts = []notify.Notifier{a, b}, []config.Alert{first, second}
	}
	w.startAll()
	w.set("web", check.Down)
	w.eventually("the first has it", func() bool { return w.heard("first: down web") == 1 })
	time.Sleep(100 * time.Millisecond)
	for _, m := range w.nodes { // a reload without the first one
		m.c.Use(m.c.monitor, []notify.Notifier{b}, []config.Alert{second})
	}
	w.do(func() { broken = nil })
	w.eventually("the second gets it, too", func() bool { return w.heard("second: down web") == 1 })
}

func TestAReceiverThatNeverAnswersInTimeIsntFloodedForAnHour(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	tries := 0
	for _, m := range w.nodes {
		m.notifiers = []notify.Notifier{hook{"slow", func() error { w.mu.Lock(); defer w.mu.Unlock(); tries++; return notify.Unconfirmed{} }, w}}
	}
	w.startAll()
	w.set("web", check.Down)
	w.eventually("it was tried", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return tries > 0 })
	w.eventually("and given up", func() bool { return w.leader().c.Status().Waiting == 0 })
	time.Sleep(300 * time.Millisecond)
	w.do(func() {
		if tries > 3 { // one for each leader there was
			t.Errorf("tried %d times", tries)
		}
	})
}

func TestTheMetricsAreRightAfterASnapshot(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	w.compact = 20
	for _, m := range w.nodes {
		m.metrics = metrics.New("test", []metrics.Target{{ID: "web", Name: "web", Type: "http", Interval: time.Second}})
	}
	w.startAll()
	w.set("web", check.Down)
	w.eventually("an alert", func() bool { return w.heard("down web") == 1 })
	w.same()
	lead := w.leader()
	i := slices.IndexFunc(w.nodes, func(m *member) bool { return m != lead })
	away := w.nodes[i]
	open := func() bool {
		var b strings.Builder
		_, _ = away.metrics.WriteTo(&b)
		for line := range strings.Lines(b.String()) {
			if strings.HasPrefix(line, "pulsewatch_incident_open{") {
				return strings.HasSuffix(line, " 1\n")
			}
		}
		return false
	}
	w.eventually("the metric says that the incident is open", open)
	w.do(func() { w.cut[away.cfg.Node] = true })
	w.set("web", check.Up)
	w.eventually("a recovery", func() bool { return w.heard("recovered web") == 1 })
	time.Sleep(2 * time.Second) // the others compact
	w.do(func() { w.cut = map[string]bool{} })
	w.eventually("it caught up", func() bool { _, open := away.store.OpenIncident("web"); return !open })
	w.eventually("so did its metrics", func() bool { return !open() })
}

// Started without the others, a node shows what it knows.
func TestANodeThatStartsAloneShowsTheHistory(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	w.startAll()
	w.set("web", check.Down)
	w.eventually("an alert", func() bool { return w.heard("down web") == 1 })
	time.Sleep(500 * time.Millisecond)
	for _, m := range w.nodes {
		m.stop()
	}
	m := w.nodes[0]
	m.start()
	w.within(2*time.Second, "the incident is there", func() bool { return len(m.store.Incidents()) == 1 })
	if s := m.c.Status(); s.Leader != "" || s.Joining {
		t.Errorf("%+v", s)
	}
}

// The nodes were quick to come back, so the leader never noticed: it must not think that all is well.
func TestTheLeaderNoticesThatTheOthersLostTheirDisks(t *testing.T) {
	for _, size := range []int{2, 3} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, size, "web")
			w.compact = 20
			for _, m := range w.nodes {
				m.timing.tick, m.timing.lost = 40*time.Millisecond, 3*time.Second
			}
			w.startAll()
			w.eventually("up", func() bool { return w.nodes[1].last("web") == check.Up })
			time.Sleep(500 * time.Millisecond)
			lead := w.leader()
			for _, m := range w.nodes {
				if m != lead {
					m.stop()
					must(t, os.RemoveAll(m.cfg.DataDir))
					m.start()
				}
			}
			w.set("web", check.Down)
			if size == 2 { // the one that is left has everything, so they go on
				w.eventually("an alert about the outage", func() bool { return w.heard("down web") == 1 })
				w.same()
				return
			}
			w.eventually("an alert about the cluster", func() bool { return w.heard("down The Pulsewatch cluster") > 0 })
			if lead.c.Status().Majority {
				t.Error("the leader says that it has a majority")
			}
		})
	}
}

// Whoever has no secret can't keep connections open.
func TestStrangersAreSentAway(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	w.startAll()
	w.leader()
	var strangers []net.Conn
	for _, session := range []string{"", "x"} {
		for range 50 {
			c, err := net.Dial("tcp", w.nodes[0].cfg.Listen)
			must(t, err)
			defer c.Close()
			_, err = fmt.Fprintf(c, "POST /cluster/message HTTP/1.1\r\nHost: x\r\nPulsewatch-From: b\r\nPulsewatch-To: a\r\nPulsewatch-Session: %s\r\nContent-Length: 1000\r\n\r\nx", session)
			must(t, err)
			strangers = append(strangers, c)
		}
	}
	for _, c := range strangers {
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, err := io.Copy(io.Discard, c)
		var slow net.Error
		if errors.As(err, &slow) && slow.Timeout() {
			t.Fatal("a stranger still has a connection after 3 s")
		}
	}
}
