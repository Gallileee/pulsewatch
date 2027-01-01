package cluster

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/incident"
	"github.com/Gallileee/pulsewatch/internal/store"
)

const oldChecks = 500

// oldHistory is the file of a single Pulsewatch that watched web and api for a while. web may be down.
func oldHistory(t *testing.T, down bool) string {
	t.Helper()
	st, now := store.New(), time.Now()
	for i := range oldChecks {
		for _, id := range []string{"web", "api"} {
			st.Record(check.Result{TargetID: id, At: now.Add(-time.Duration(oldChecks-i) * time.Minute), Status: check.Up, Latency: time.Duration(i) * time.Millisecond, Message: "HTTP 200"})
		}
	}
	if down {
		inc := incident.Incident{ID: "web-1", TargetID: "web", TargetName: "web", Started: now.Add(-time.Minute), Cause: "HTTP 500", LastMessage: "HTTP 500", Checks: 2}
		st.SaveIncident(inc)
		st.SetTracker("web", incident.State{Failures: 2, FirstFailure: &check.Result{TargetID: "web", At: inc.Started, Status: check.Down, Message: "HTTP 500"}, Current: &inc})
	}
	path := filepath.Join(t.TempDir(), "history.json")
	must(t, st.Save(path))
	return path
}

func (m *member) checks(id string) int {
	_, n := m.store.Uptime(id, 48*time.Hour, time.Now())
	return n
}

// An outage goes on while the single Pulsewatch becomes a cluster: no second alert about it, and one
// incident from its start to its end.
func TestAClusterTakesOverAHistoryWithAnOutage(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web", "api")
	w.set("web", check.Down)
	w.nodes[1].oldFile = oldHistory(t, true)
	w.startAll()
	w.eventually("all have the history, and go on", func() bool {
		for _, m := range w.nodes {
			if m.checks("web") < oldChecks+3 || m.checks("api") < oldChecks+3 {
				return false
			}
		}
		return true
	})
	w.set("web", check.Up)
	w.eventually("a recovery", func() bool { return w.heard("recovered web") == 1 })
	w.same()
	if all := w.nodes[0].store.Incidents(); len(all) != 1 || all[0].ID != "web-1" || all[0].Open() {
		t.Errorf("incidents: %+v", all)
	}
	if n := w.heard("down web"); n != 0 {
		t.Errorf("%d more alerts about an outage that was known", n)
	}
	// It happens once, also when the file is still there after a restart.
	for _, m := range w.nodes {
		m.stop()
	}
	w.startAll()
	w.eventually("they go on", func() bool { return w.nodes[0].checks("web") > oldChecks+20 })
	if n := w.nodes[0].checks("web"); n > 2*oldChecks {
		t.Errorf("%d checks: it was taken over twice", n)
	}
	w.same()
}

// The leader and then the node with the file die half way.
func TestNodesDieWhileAHistoryIsTakenOver(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web", "api")
	w.compact = 10 // with snapshots in between
	w.do(func() { w.far = 15 * time.Millisecond })
	from := w.nodes[1]
	from.oldFile = oldHistory(t, false)
	w.startAll()
	have := func(m *member) int {
		n := make(chan int, 1)
		m.c.mu.Lock()
		n <- m.c.pieces
		m.c.mu.Unlock()
		return <-n
	}
	w.eventually("some pieces", func() bool { return have(from) >= 3 })
	if lead := w.leader(); lead != from {
		lead.stop()
		w.eventually("some more, by the next leader", func() bool { return have(from) >= 8 })
		lead.start()
	}
	from.die() // stop would hand over first, and the rest could still arrive meanwhile
	if n := from.checks("web"); n >= oldChecks {
		t.Fatal("it was over already: this test is about the middle of it")
	}
	other := w.nodes[0]
	w.eventually("the others begin without it", func() bool { return other.checks("web") > 0 })
	from.start()
	w.eventually("the file is back, and so is the history", func() bool { return other.checks("web") > oldChecks })
	w.same()
}

func TestOnlyOneHistoryIsTakenOver(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web", "api")
	w.nodes[0].oldFile, w.nodes[2].oldFile = oldHistory(t, false), oldHistory(t, true)
	w.nodes[1].oldFile = filepath.Join(t.TempDir(), "none.json")
	w.startAll()
	w.eventually("one is there", func() bool { return w.nodes[1].checks("web") > oldChecks })
	time.Sleep(2 * time.Second)
	if n := w.nodes[1].checks("web"); n > 2*oldChecks {
		t.Errorf("%d checks: both were", n)
	}
	w.same()
}

func TestAHistoryThatCannotBeReadStopsTheNode(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	m := w.nodes[0]
	m.oldFile = filepath.Join(t.TempDir(), "history.json")
	must(t, os.WriteFile(m.oldFile, []byte("{broken"), 0o600))
	w.nodes[1].start()
	w.nodes[2].start()
	m.start()
	select {
	case <-m.done:
	case <-time.After(5 * time.Second):
		t.Fatal("it goes on, and the history would silently be missing")
	}
	if m.err == nil {
		t.Error("no error")
	}
	m.cancel()
	m.cancel = nil
}

// The file comes when the cluster has run for a while, and knows that the old outage is over: whoever was told
// about it is told about its end.
func TestTheEndOfAnOutageFromALateFileIsTold(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web", "api")
	w.startAll()
	w.eventually("up", func() bool { return w.nodes[1].checks("web") > 3 })
	m := w.nodes[1]
	m.stop()
	m.oldFile = oldHistory(t, true)
	m.start()
	w.eventually("it is told", func() bool { return w.heard("recovered web") == 1 })
	w.same()
	if n := w.heard("down web"); n != 0 {
		t.Errorf("%d alerts about an outage that is over", n)
	}
}

// A node that lost its disk learns first that a history was taken over, before it looks at its file.
func TestADamagedFileThatIsntNeededAnyMoreDoesNoHarm(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web", "api")
	m := w.nodes[1]
	m.oldFile = oldHistory(t, false)
	w.startAll()
	w.eventually("it was taken over", func() bool { return w.nodes[0].checks("web") > oldChecks })
	m.stop()
	must(t, os.RemoveAll(m.cfg.DataDir), os.WriteFile(m.oldFile, []byte("{broken"), 0o600))
	m.start()
	w.eventually("it is back", func() bool { return m.checks("web") > oldChecks })
	w.same()
}
