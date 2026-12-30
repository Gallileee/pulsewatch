package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/metrics"
	"github.com/Gallileee/pulsewatch/internal/monitor"
	"github.com/Gallileee/pulsewatch/internal/notify"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// A real cluster in one process: files, HTTP and time are real, only the checks, the alerts and the
// cuts in the network are made here.

type world struct {
	t       *testing.T
	targets []config.Target
	compact int

	mu     sync.Mutex
	status map[string]check.Status // by "node target", or "target" for all nodes
	cut    map[string]bool         // nodes that the others can't reach, and that reach nobody
	refuse bool                    // alerts can't be sent
	far    time.Duration           // how long a request and its answer take
	alerts []string
	nodes  []*member
}

type member struct {
	w      *world
	cfg    config.Cluster
	store  *store.Store
	c      *Cluster
	cancel context.CancelFunc
	done   chan struct{}
	err    error

	// What this node has of its own, if anything.
	timing    timing
	targets   []config.Target
	notifiers []notify.Notifier
	alerts    []config.Alert
	metrics   *metrics.Metrics
	oldFile   string // the history to take over
}

var quick = timing{
	tick: 5 * time.Millisecond, presence: 40 * time.Millisecond, silent: 300 * time.Millisecond, nodes: 300 * time.Millisecond,
	settle: 300 * time.Millisecond, lost: 700 * time.Millisecond, retry: 50 * time.Millisecond, giveUp: 30 * time.Second, stop: 2 * time.Second, history: 2 * time.Second,
}

var lastPort atomic.Int32

// freeAddress is one that nobody else gets while a node is stopped: the system gives out higher ports.
func freeAddress(t *testing.T) string {
	t.Helper()
	for range 1000 {
		address := fmt.Sprintf("127.0.0.1:%d", 22000+lastPort.Add(1))
		if l, err := net.Listen("tcp", address); err == nil {
			l.Close()
			return address
		}
	}
	t.Fatal("no free port")
	return ""
}

// room is for a few clusters at a time: with a tick of 5 ms, a busy machine changes their leaders all
// the time, and most tests are about one that stays.
var room = make(chan struct{}, 3)

func newWorld(t *testing.T, size int, targets ...string) *world {
	t.Helper()
	room <- struct{}{}
	t.Cleanup(func() { <-room })
	w := &world{t: t, status: map[string]check.Status{}, cut: map[string]bool{}, compact: compactAfter}
	for _, name := range targets {
		w.targets = append(w.targets, config.Target{ID: name, Name: name, Type: "http", Interval: config.Duration(200 * time.Millisecond), Timeout: config.Duration(100 * time.Millisecond)})
	}
	var nodes []config.Node
	for i := range size {
		nodes = append(nodes, config.Node{Name: string(rune('a' + i)), URL: "http://" + freeAddress(t)})
	}
	for _, n := range nodes {
		w.nodes = append(w.nodes, &member{w: w, cfg: config.Cluster{
			Node: n.Name, Listen: strings.TrimPrefix(n.URL, "http://"), Secret: "0123456789abcdef", DataDir: t.TempDir(), Nodes: nodes,
		}, timing: quick, metrics: metrics.New("test", nil)})
		m := w.nodes[len(w.nodes)-1]
		m.notifiers, m.alerts = []notify.Notifier{ear{m}}, []config.Alert{{URL: "http://ear"}}
	}
	t.Cleanup(func() {
		for _, m := range w.nodes {
			m.stop()
		}
	})
	return w
}

type checker struct {
	m  *member
	id string
}

func (c checker) Check(context.Context) check.Result {
	w := c.m.w
	w.mu.Lock()
	defer w.mu.Unlock()
	status := check.Up
	for _, key := range []string{c.id, c.m.cfg.Node + " " + c.id} {
		if s, ok := w.status[key]; ok {
			status = s
		}
	}
	return check.Result{At: time.Now(), Status: status, Message: "HTTP 200", Latency: time.Millisecond}
}

type ear struct{ m *member }

func (ear) Name() string { return "ear" }

func (e ear) Notify(_ context.Context, a notify.Alert) error {
	w := e.m.w
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.refuse {
		return errors.New("refused")
	}
	w.alerts = append(w.alerts, a.Kind+" "+a.Incident.TargetName)
	return nil
}

// RoundTrip cuts the network.
func (m *member) RoundTrip(r *http.Request) (*http.Response, error) {
	m.w.mu.Lock()
	cut := m.w.cut[m.cfg.Node] != m.w.cut[r.Header.Get(headerTo)]
	far := m.w.far
	m.w.mu.Unlock()
	time.Sleep(far)
	if cut {
		return nil, errors.New("cut off")
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (m *member) start() {
	m.w.t.Helper()
	out := io.Discard
	if testing.Verbose() {
		out = os.Stderr
	}
	log := slog.New(slog.NewTextHandler(out, nil)).With("at", m.cfg.Node)
	m.store = store.New()
	var c *Cluster
	m.w.eventually("it opens", func() (ok bool) {
		var err error
		c, err = Open(m.cfg, m.store, "test", log)
		if err != nil && !strings.Contains(err.Error(), "address") {
			m.w.t.Fatal(err)
		}
		return err == nil
	})
	c.timing, c.compact, c.piece = m.timing, m.w.compact, 100
	c.TakeOver(m.oldFile)
	for _, p := range c.peers {
		p.client.Transport = m
	}
	targets := m.targets
	if targets == nil {
		targets = m.w.targets
	}
	cfg := &config.Config{Targets: targets, MaxConcurrent: 10, PublicURL: "http://" + m.cfg.Node, Incidents: config.Incident{FailuresToOpen: 2, SuccessesToResolve: 2}}
	var checkers []check.Checker
	for _, t := range targets {
		checkers = append(checkers, checker{m, t.ID})
	}
	mon := monitor.New(cfg, checkers, m.store, m.metrics, nil, clock.Real{}, nil)
	c.Use(mon, m.notifiers, m.alerts)
	var ctx context.Context
	ctx, m.cancel = context.WithCancel(context.Background())
	m.c, m.done = c, make(chan struct{})
	go mon.Run(ctx)
	go func() { m.err = c.Run(ctx); close(m.done) }()
}

func (m *member) stop() {
	if m.cancel != nil {
		m.cancel()
		<-m.done
		if m.err != nil {
			m.w.t.Errorf("node %s stopped: %v", m.cfg.Node, m.err)
		}
		m.cancel = nil
	}
}

// die ends the node without a word to the others.
func (m *member) die() {
	m.w.do(func() { m.w.cut[m.cfg.Node] = true })
	m.stop()
	m.w.do(func() { delete(m.w.cut, m.cfg.Node) })
}

func (w *world) startAll() {
	for _, m := range w.nodes {
		m.start()
	}
}

func (w *world) set(key string, s check.Status) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status[key] = s
}

func (w *world) do(f func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f()
}

func (w *world) heard(alert string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, a := range w.alerts {
		if a == alert {
			n++
		}
	}
	return n
}

func (w *world) eventually(what string, ok func() bool) {
	w.t.Helper()
	w.within(20*time.Second, what, ok)
}

func (w *world) within(limit time.Duration, what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.t.Fatalf("never: %s (alerts %q)", what, w.alerts)
}

// leader is the one that a majority agrees on.
func (w *world) leader() *member {
	var lead *member
	w.eventually("a leader", func() bool {
		count := map[string]int{}
		for _, m := range w.nodes {
			if m.cancel != nil {
				count[m.c.Status().Leader]++
			}
		}
		for _, m := range w.nodes {
			if m.cancel != nil && count[m.cfg.Node] > len(w.nodes)/2 {
				lead = m
				return true
			}
		}
		return false
	})
	return lead
}

func (m *member) last(id string) check.Status {
	r, _ := m.store.Last(id)
	return r.Status
}

// same waits until all running nodes have the same history. The checks go on meanwhile, so it compares
// what they had up to the same moment.
func (w *world) same() {
	w.t.Helper()
	w.eventually("all nodes have the same incidents and checks", func() bool {
		var want string
		for _, m := range w.nodes {
			if m.cancel == nil {
				continue
			}
			var got strings.Builder
			for _, inc := range m.store.Incidents() {
				fmt.Fprintln(&got, inc.ID, inc.Started, inc.Checks, inc.Resolved)
			}
			for _, id := range m.store.IDs() {
				last, _ := m.store.Last(id)
				_, checks := m.store.Uptime(id, time.Hour, time.Now())
				fmt.Fprintln(&got, id, last.At, checks)
			}
			if want == "" {
				want = got.String()
			}
			if got.String() != want {
				return false
			}
		}
		return true
	})
}

func TestAnOutageThatAMajoritySeesIsOneIncidentAndOneAlert(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web", "api")
	w.startAll()
	w.eventually("everything is up", func() bool { return w.nodes[0].last("web") == check.Up && w.nodes[2].last("api") == check.Up })
	w.set("a web", check.Down)
	w.eventually("down from one is degraded", func() bool { return w.nodes[1].last("web") == check.Degraded })
	time.Sleep(time.Second) // five checks
	if n := w.heard("down web"); n != 0 {
		t.Fatalf("one node alone raised %d alarms", n)
	}
	w.set("b web", check.Down)
	w.eventually("an alert", func() bool { return w.heard("down web") > 0 })
	w.set("a web", check.Up)
	w.set("b web", check.Up)
	w.eventually("a recovery", func() bool { return w.heard("recovered web") > 0 })
	w.same()
	if w.heard("down web") != 1 || w.heard("recovered web") != 1 {
		t.Errorf("alerts: %q", w.alerts)
	}
	w.eventually("the outbox is empty", func() bool { return w.nodes[1].c.Status().Waiting == 0 })
	seen := w.nodes[2].c.Seen("web")
	if seen == nil || len(*seen) != 3 || (*seen)[0].Node != "a" {
		t.Errorf("seen: %+v", seen)
	}
}

func TestTheLeaderDiesInAnOutage(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	w.startAll()
	w.eventually("up", func() bool { return w.nodes[0].last("web") == check.Up })
	w.set("web", check.Down)
	w.eventually("an alert", func() bool { return w.heard("down web") == 1 })
	w.eventually("every node knows that it was sent", func() bool { // or the next leader rightly sends it again
		return !slices.ContainsFunc(w.nodes, func(m *member) bool { return m.c.Status().Waiting > 0 })
	})
	dead := w.leader()
	dead.die()
	w.eventually("the dead node is noticed", func() bool { return w.heard("down Pulsewatch in "+dead.cfg.Node) == 1 })
	w.set("web", check.Up)
	w.eventually("the others see the recovery", func() bool { return w.heard("recovered web") == 1 })
	dead.start()
	w.eventually("it is back", func() bool { return w.heard("recovered Pulsewatch in "+dead.cfg.Node) == 1 })
	w.same()
	if w.heard("down web") != 1 {
		t.Errorf("alerts: %q", w.alerts)
	}
}

func TestANodeThatIsCutOffRaisesNoFalseAlarm(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	w.startAll()
	w.eventually("up", func() bool { return w.nodes[0].last("web") == check.Up })
	lost := w.leader() // the worst one to lose
	events, cancel := lost.c.monitor.Broker.Subscribe()
	defer cancel()
	w.do(func() { w.cut[lost.cfg.Node] = true; w.status[lost.cfg.Node+" web"] = check.Down })
	w.eventually("the others say that it is gone", func() bool { return w.heard("down Pulsewatch in "+lost.cfg.Node) == 1 })
	w.eventually("it says that it is alone", func() bool { return w.heard("down The Pulsewatch cluster") == 1 })
	told := false
	for len(events) > 0 {
		e := <-events
		told = told || e.TargetID == ""
	}
	if !told {
		t.Error("the open pages don't hear about it")
	}
	if s := lost.c.Status(); s.Majority || s.Leader != "" {
		t.Errorf("it thinks it has a majority: %+v", s)
	}
	w.do(func() { w.cut = map[string]bool{}; w.status = map[string]check.Status{} })
	w.eventually("all is well again", func() bool {
		return w.heard("recovered The Pulsewatch cluster") == 1 && w.heard("recovered Pulsewatch in "+lost.cfg.Node) == 1
	})
	w.same()
	if w.heard("down web") != 0 {
		t.Errorf("a false alarm: %q", w.alerts)
	}
}

func TestAnAlertNobodyTakesIsTriedAgainAlsoByTheNextLeader(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	w.startAll()
	w.eventually("up", func() bool { return w.nodes[0].last("web") == check.Up })
	w.do(func() { w.refuse = true; w.status["web"] = check.Down })
	w.eventually("it waits", func() bool { return w.nodes[0].c.Status().Waiting > 0 })
	time.Sleep(200 * time.Millisecond)
	w.leader().die()
	w.leader()
	w.do(func() { w.refuse = false })
	w.eventually("the next leader sends it", func() bool { return w.heard("down web") == 1 })
}

func TestANodeWithAnEmptyDiskCatchesUpFromASnapshot(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web", "api")
	w.compact = 40
	w.startAll()
	w.set("web", check.Down)
	w.eventually("an alert", func() bool { return w.heard("down web") == 1 })
	m := w.nodes[1]
	m.stop()
	must(t, os.RemoveAll(m.cfg.DataDir))
	time.Sleep(2 * time.Second) // the others go on, and compact
	m.start()
	w.eventually("it has the incident", func() bool { return len(m.store.Incidents()) > 0 })
	w.same()
	for _, m := range w.nodes { // all at once, and all of them back from their disks
		m.stop()
	}
	w.startAll()
	w.eventually("the incident is still open", func() bool { _, open := w.nodes[0].store.OpenIncident("web"); return open })
	w.set("web", check.Up)
	w.eventually("a recovery", func() bool { return w.heard("recovered web") == 1 })
	w.same()
	if w.heard("down web") != 1 {
		t.Errorf("alerts: %q", w.alerts)
	}
}

func TestASecondProcessOfTheSameNodeStaysAwayFromItsFiles(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web")
	w.startAll()
	m := w.nodes[0]
	if _, err := Open(m.cfg, store.New(), "test", slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "address") {
		t.Errorf("a second one opened: %v", err)
	}
}

func TestATargetThatNobodyHasAnyMoreIsForgotten(t *testing.T) {
	t.Parallel()
	w := newWorld(t, 3, "web", "old")
	w.startAll()
	w.set("old", check.Down)
	w.eventually("an incident", func() bool { return w.heard("down old") == 1 })
	w.targets = w.targets[:1]
	for i, m := range w.nodes {
		m.stop()
		m.start()
		if i == 0 {
			time.Sleep(time.Second)
			if !slices.Contains(m.store.IDs(), "old") {
				t.Error("forgotten while two nodes still have it")
			}
		}
	}
	w.eventually("it is forgotten", func() bool { return !slices.Contains(w.nodes[2].store.IDs(), "old") })
	w.same()
}

func TestAWrongClockOnTheLeaderDoesNotGetIntoTheHistory(t *testing.T) {
	c := &Cluster{timing: usual, present: map[string]heard{}}
	now := time.Now()
	c.present["b"] = heard{at: now, offset: -time.Hour}
	c.present["c"] = heard{at: now.Add(-time.Hour), offset: -time.Hour + time.Second} // silent, but it had a clock
	if off := c.offset(); off != -time.Hour+time.Second {
		t.Errorf("an hour ahead, it uses %s", off)
	}
}
