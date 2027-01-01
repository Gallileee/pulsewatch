// Package cluster makes one Pulsewatch of several in different places. Every node checks every target
// and tells the leader; the leader makes one verdict of what they saw and puts it into a log that all of
// them have (package raft). Each node applies the log to its own store, so they all have the same
// history and incidents, and any of them can go on when another dies.
package cluster

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/heartbeat"
	"github.com/Gallileee/pulsewatch/internal/monitor"
	"github.com/Gallileee/pulsewatch/internal/notify"
	"github.com/Gallileee/pulsewatch/internal/raft"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// recordVersion is that of what is in the log. A node that finds a higher one stops: it would do
// something else with it than the newer nodes.
const recordVersion = 4

// record is an entry of the log: one of its parts is set.
type record struct {
	V       int              `json:"v"`
	Verdict *monitor.Verdict `json:"verdict,omitempty"`
	// Seen is what each node saw, along with Verdict.
	Seen    []Seen `json:"seen,omitempty"`
	Sent    *sent  `json:"sent,omitempty"`
	History *part  `json:"history,omitempty"`
	Keep    *keep  `json:"keep,omitempty"`
	Ping    *ping  `json:"ping,omitempty"`
}

// Seen is a target from one node.
type Seen struct {
	Node      string       `json:"node"`
	Status    check.Status `json:"status"`
	LatencyMs float64      `json:"latency_ms"`
	Message   string       `json:"message,omitempty"`
}

// sent says that an alert went out to To, or, without To, that nothing is left to do about it.
type sent struct {
	ID string `json:"id"`
	To string `json:"to,omitempty"`
}

// keep names the targets that still are in the config; the others are forgotten.
type keep struct {
	IDs []string  `json:"ids"`
	At  time.Time `json:"at"`
}

// waiting is an alert that hasn't gone to everyone.
type waiting struct {
	ID    string       `json:"id"`
	Alert notify.Alert `json:"alert"`
	Done  []string     `json:"done,omitempty"` // the notifiers that sent it
}

// snapshot is the state that the log has led to.
type snapshot struct {
	V      int                `json:"v"`
	Store  json.RawMessage    `json:"store"`
	Seen   map[string]*[]Seen `json:"seen"`
	Outbox []waiting          `json:"outbox"`
	Taken  takenOver          `json:"taken"`
}

// envelope is what goes over the network.
type envelope struct {
	Raft     []*raft.Message `json:"raft,omitempty"`
	Seen     []observation   `json:"seen,omitempty"`
	Presence *presence       `json:"presence,omitempty"`
	// Sent is from a node that sent an alert as the leader and isn't it any more.
	Sent []sent `json:"sent,omitempty"`
	// History is a piece of a history to take over, for the leader to put into the log.
	History *part `json:"history,omitempty"`
	// Pings came to the node that sends this, for the leader to put into the log.
	Pings []ping `json:"pings,omitempty"`
}

// presence is what a node says about itself.
type presence struct {
	Now     time.Time `json:"now"`
	Version string    `json:"version"`
	// Targets are the intervals of its targets, by ID.
	Targets map[string]time.Duration `json:"targets"`
	// History: it has one from before the cluster to hand over.
	History bool `json:"history,omitempty"`
}

// timing is how long things take; tests are in more of a hurry.
type timing struct {
	tick     time.Duration // the algorithm's step; an election starts after 20 to 40 without a leader
	presence time.Duration // how often a node says that it is there
	silent   time.Duration // without a word from it, a node isn't there
	nodes    time.Duration // how often the leader makes a verdict about each node
	settle   time.Duration // a new leader waits so long before it judges the nodes or forgets targets
	lost     time.Duration // without a majority for so long, a node raises the alarm by itself
	retry    time.Duration // before an alert that wasn't sent is tried again, longer each time
	giveUp   time.Duration // on an alert that nobody takes
	history  time.Duration // without a piece of a history that is on its way, the cluster begins without it
	stop     time.Duration // for an alert that is being sent when the node stops
}

var usual = timing{
	tick: 100 * time.Millisecond, presence: 2 * time.Second, silent: 15 * time.Second, nodes: 30 * time.Second,
	settle: 20 * time.Second, lost: 3 * time.Minute, retry: time.Minute, giveUp: time.Hour, stop: 10 * time.Second, history: 30 * time.Second,
}

// compactAfter is how many entries the log may have before it is made a snapshot.
const compactAfter = 4000

// Cluster is this node's part in it.
type Cluster struct {
	cfg     config.Cluster
	version string
	log     *slog.Logger
	store   *store.Store
	disk    *disk
	listen  net.Listener
	timing  timing
	boot    string
	compact int

	in    chan incoming
	tried chan attempt
	peers map[string]*peer

	// Only Run's goroutine uses these.
	node      *raft.Node
	replayed  uint64 // what is in the log up to here was applied before the start
	applied   uint64
	compacted uint64 // up to here at the last try
	applying  *raft.Entry
	alerts    int // made by the entry being applied
	rounds    rounds
	leading   time.Time // since when; zero on the others
	judged    time.Time
	ticked    time.Time
	knownLead string
	sending   map[string]*delivery // by alert and notifier
	taken     takenOver
	progress  time.Time        // the last piece of a history, or since when this node waits for one
	begun     bool             // the history isn't empty any more, or not waited for
	handing   *handing         // what this node has to hand over
	beats     map[string]*beat // the heartbeats, for the leader to judge

	oldFile string
	read    bool // whether there was one is known, and it was read
	piece   int

	mu        sync.Mutex // guards the rest
	monitor   *monitor.Monitor
	targets   map[string]config.Target
	notifiers []notify.Notifier
	keys      []string // of the notifiers, in the log
	seq       uint64
	latest    map[string]observation
	present   map[string]heard
	seen      map[string]*[]Seen // by target; a new one with each verdict, never changed
	outbox    []waiting
	lead      string
	leadSince time.Time // or since when there is none
	joining   bool      // it has no history yet, or lost it
	pieces    int       // of a history on its way that are there
	cutOff    bool      // no leader for so long that the pages should say it
	alarm     *notify.Alert
	calls     map[string]call // pings that came here and aren't in the log yet, by signal ID
}

type incoming struct {
	from string
	envelope
}

type heard struct {
	presence
	at     time.Time
	offset time.Duration // its clock against this one
}

// attempt is how sending an alert ended.
type attempt struct {
	sent
	err error
}

// delivery is an alert on its way to one notifier.
type delivery struct {
	busy, sent bool
	tries      int
	maybe      bool // there was no answer in time: it may have taken the alert, a few times
	first      time.Time
	next       time.Time
}

// Open reads what the node saved into st, and gets ready to Run. It takes the address first: when this
// node runs already, the second one must not touch its files.
func Open(cfg config.Cluster, st *store.Store, version string, log *slog.Logger) (*Cluster, error) {
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return nil, fmt.Errorf("the cluster's address: %w", err)
	}
	c, err := open(cfg, st, version, log)
	if err != nil {
		listener.Close()
		return nil, err
	}
	c.listen = listener
	return c, nil
}

func open(cfg config.Cluster, st *store.Store, version string, log *slog.Logger) (*Cluster, error) {
	d, s, err := openDisk(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("the cluster's log: %w", err)
	}
	c := &Cluster{
		cfg: cfg, version: version, log: log, store: st, disk: d, timing: usual, boot: rand.Text(), compact: compactAfter, piece: partSize,
		in: make(chan incoming, 256), tried: make(chan attempt, 16), peers: map[string]*peer{}, sending: map[string]*delivery{},
		latest: map[string]observation{}, present: map[string]heard{}, seen: map[string]*[]Seen{}, beats: map[string]*beat{}, calls: map[string]call{}, leadSince: time.Now(),
		replayed: s.snap.Index + uint64(len(s.entries)), applied: s.snap.Index,
	}
	if s.snap.Index > 0 {
		if err := c.restore(s.snap.Data); err != nil {
			d.close()
			return nil, fmt.Errorf("the cluster's snapshot: %w", err)
		}
	}
	var names []string
	for _, n := range cfg.Nodes {
		names = append(names, n.Name)
		if n.Name != cfg.Node {
			c.peers[n.Name] = newPeer(cfg.Node, n.Name, n.URL, cfg.Secret, c.boot)
		}
	}
	c.node, err = raft.New(raft.Config{ID: cfg.Node, Nodes: names, ElectionTicks: 20, HeartbeatTicks: 3, Commit: s.commit, Random: mathrand.IntN}, s.hard, s.snap, s.entries)
	if err != nil {
		d.close()
		return nil, fmt.Errorf("the cluster's log: %w", err)
	}
	return c, nil
}

// Use sets the monitor and the notifiers, at the start and after a reload. From then on the monitor's
// results go to the cluster.
//
// alerts are the notifiers' configs, in the same order.
func (c *Cluster) Use(m *monitor.Monitor, notifiers []notify.Notifier, alerts []config.Alert) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.monitor, c.notifiers, c.keys = m, notifiers, c.notifierKeys(alerts)
	c.targets = map[string]config.Target{}
	for _, t := range m.Targets {
		c.targets[t.Config.ID] = t.Config
	}
	m.Alerter, m.Share, m.Align = c, c.observe, c.now
}

// observe takes a result of this node's own check.
func (c *Cluster) observe(t config.Target, r check.Result) {
	if r.Status == check.Down && r.Detail != "" {
		c.log.Info("check from here", "target", t.ID, "status", r.Status, "message", r.Message, "detail", r.Detail)
	}
	c.mu.Lock()
	c.seq++
	o := observation{Result: r, Boot: c.boot, Seq: c.seq, at: time.Now()}
	c.latest[t.ID] = o
	c.mu.Unlock()
	select {
	case c.in <- incoming{c.cfg.Node, envelope{Seen: []observation{o}}}:
	default: // the disk hangs; the next check says more than this one
	}
}

// now is the time as the nodes together have it: the median of their clocks. One that is wrong would
// otherwise, as the leader's, put checks into another year. A silent node's still counts, as it was: with
// two left, there is no telling which one is right.
func (c *Cluster) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset())
}

func (c *Cluster) offset() time.Duration {
	offsets := []time.Duration{0}
	for _, h := range c.present {
		offsets = append(offsets, h.offset)
	}
	slices.Sort(offsets)
	return offsets[(len(offsets)-1)/2]
}

// Run takes part until stop is done. An error means that the node can't go on: its disk fails, or
// something in the log can't be read.
//
// An alert that is on its way when stop ends is waited for, a little: the others should know that it
// was sent. Then the leader hands over, so that they needn't notice first that it is gone.
func (c *Cluster) Run(stop context.Context) error {
	ctx, cancel := context.WithCancel(context.WithoutCancel(stop))
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	nodes := map[string]bool{}
	for _, n := range c.cfg.Nodes {
		nodes[n.Name] = true
	}
	server := &http.Server{
		Handler: &receiver{self: c.cfg.Node, secret: c.cfg.Secret, session: rand.Text(), nodes: nodes, last: map[string]uint64{},
			take: func(from string, body []byte) error { return c.take(ctx, from, body) }},
		// Whoever has no secret gets no further than the headers.
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 8 << 10,
		ErrorLog: slog.NewLogLogger(c.log.Handler(), slog.LevelDebug),
	}
	serverErr := make(chan error, 1)
	wg.Go(func() { serverErr <- server.Serve(c.listen) })
	defer server.Close()
	for _, p := range c.peers {
		wg.Go(func() { p.run(ctx, c.reachable) })
		wg.Go(func() {
			p.runBig(ctx, func(name string, err error) { c.log.Warn("snapshot not sent", "node", name, "error", err) })
		})
	}
	defer c.disk.close()

	// What was committed before the stop, first: it may say that a history was taken over.
	if err := c.work(); err != nil {
		return err
	}
	tick := time.NewTicker(c.timing.tick)
	defer tick.Stop()
	var spoke time.Time
	stopped, deadline := stop.Done(), time.Time{}
	var handed time.Time // when it began to hand over
	for {
		if !deadline.IsZero() && handed.IsZero() && (!c.busy() || time.Now().After(deadline)) {
			c.node.HandOver()
			if !c.node.HandingOver() {
				return nil
			}
			handed = time.Now()
			c.log.Info("handing over to another leader")
			if err := c.work(); err != nil {
				return err
			}
		}
		if !handed.IsZero() && c.handedOver(time.Since(handed)) {
			return nil
		}
		select {
		case <-stopped:
			stopped, deadline = nil, time.Now().Add(c.timing.stop)
		case a := <-c.tried:
			c.noteAttempt(a)
		case err := <-serverErr:
			return fmt.Errorf("the cluster's server: %w", err)
		case now := <-tick.C:
			c.node.Tick()
			if now.Sub(spoke) >= c.timing.presence {
				spoke = now
				c.sayPresent()
			}
			c.fromTimeToTime(now, deadline.IsZero())
		case m := <-c.in:
			c.handle(m)
			for range len(c.in) { // what came meanwhile can share one write to the disk
				c.handle(<-c.in)
			}
		}
		had := c.taken.Have
		if err := c.work(); err != nil {
			return err
		}
		if err := c.readOld(); err != nil {
			return err
		}
		if c.taken.Have != had && deadline.IsZero() { // no need to wait for the next tick
			c.handOver(time.Now())
			if err := c.work(); err != nil {
				return err
			}
		}
	}
}

// handedOver is true when another node leads, or none will take over: a node of a version before v0.15.0
// doesn't know how to.
func (c *Cluster) handedOver(took time.Duration) bool {
	switch lead := c.node.Leader(); {
	case c.node.HandingOver():
		return false
	case lead == c.cfg.Node:
		c.log.Warn("nobody took over in time: the others will elect a leader by themselves", "after", took)
	case lead != "":
		c.log.Info("handed over", "leader", lead, "after", took)
	default: // this node gave its vote, and hasn't heard yet how the election went
		return took > 30*c.timing.tick
	}
	return true
}

func (c *Cluster) reachable(name string, err error) {
	if err != nil {
		c.log.Warn("node not reachable", "node", name, "error", err)
		return
	}
	c.log.Info("node reachable", "node", name)
}

// take is a message from the network, whose signature is right.
func (c *Cluster) take(ctx context.Context, from string, body []byte) error {
	m := incoming{from: from}
	if err := json.Unmarshal(body, &m.envelope); err != nil {
		return err
	}
	for _, r := range m.Raft {
		if r == nil || r.From != from || r.To != c.cfg.Node {
			return errors.New("it says that another node sent it")
		}
	}
	for i := range m.Seen {
		m.Seen[i].at = time.Now().Add(-max(m.Seen[i].Age, 0))
	}
	select {
	case c.in <- m:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Cluster) handle(m incoming) {
	now := time.Now()
	for _, r := range m.Raft {
		c.node.Step(*r)
	}
	if m.Presence != nil {
		c.mu.Lock()
		if _, known := c.present[m.from]; !known {
			c.log.Info("node heard for the first time", "node", m.from, "version", m.Presence.Version)
		}
		c.present[m.from] = heard{*m.Presence, now, m.Presence.Now.Sub(now)}
		c.mu.Unlock()
	}
	switch {
	case len(m.Seen)+len(m.Sent)+len(m.Pings) == 0 && m.History == nil:
	case c.node.Role() == raft.Leader:
		for _, s := range m.Sent {
			c.propose(record{Sent: &s})
		}
		if m.History != nil && c.taken.wants(*m.History) {
			c.propose(record{History: m.History})
		}
		for _, o := range m.Seen {
			c.vote(m.from, o)
		}
		for _, p := range m.Pings {
			c.proposePing(p)
		}
	case m.from == c.cfg.Node && c.node.Leader() != "":
		c.send(c.node.Leader(), envelope{Seen: m.Seen, Sent: m.Sent, History: m.History, Pings: m.Pings})
	}
}

func (c *Cluster) vote(node string, o observation) {
	c.mu.Lock()
	t, ok := c.targets[o.Result.TargetID]
	c.mu.Unlock()
	if !ok {
		return // it isn't in this node's config; Status says that they differ
	}
	o.Age = o.age()
	last, _ := c.store.Last(t.ID)
	interval, _ := c.voters(t, time.Now())
	c.rounds.add(time.Now(), node, o, interval, c.now().Sub(last.At))
}

func (c *Cluster) send(to string, e envelope) { c.peers[to].send(e) }

// voters are the nodes that are there and check the target, and the longest interval at which one of them
// does: with a verdict more often than that, some would come too late for every other round.
func (c *Cluster) voters(t config.Target, now time.Time) (interval time.Duration, names []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	interval, names = time.Duration(t.Interval), []string{c.cfg.Node}
	for name, h := range c.present {
		if every, ok := h.Targets[t.ID]; ok && now.Sub(h.at) < c.timing.silent {
			interval, names = max(interval, every), append(names, name)
		}
	}
	return interval, names
}

func (c *Cluster) sayPresent() {
	c.mu.Lock()
	p := presence{Now: time.Now(), Version: c.version, Targets: c.intervals(), History: c.handing != nil || (!c.read && c.offers())}
	c.mu.Unlock()
	for name := range c.peers {
		c.send(name, envelope{Presence: &p})
	}
}

func (c *Cluster) intervals() map[string]time.Duration {
	intervals := map[string]time.Duration{}
	for id, t := range c.targets {
		intervals[id] = time.Duration(t.Interval)
		if t.Type == config.TypeHeartbeat { // no node checks it; what has to be the same is this
			intervals[id] = heartbeat.Same(t)
		}
	}
	return intervals
}

// work does what the algorithm asks for: save, send, apply.
func (c *Cluster) work() error {
	for r := c.node.Ready(); !r.Empty(); r = c.node.Ready() {
		if r.Snapshot != nil {
			if r.HardState != nil {
				c.disk.hard = *r.HardState
			}
			err := c.disk.compact(*r.Snapshot, r.Entries, c.node.Commit())
			for try := 0; err != nil && try < 20; try++ { // a backup may have the file open; without this the node can't go on
				time.Sleep(250 * time.Millisecond)
				err = c.disk.compact(*r.Snapshot, r.Entries, c.node.Commit())
			}
			if err != nil {
				return fmt.Errorf("saving the cluster's snapshot: %w", err)
			}
		} else if err := c.disk.save(r.HardState, r.Entries, c.node.Commit()); err != nil {
			return fmt.Errorf("saving the cluster's log: %w", err)
		}
		for _, m := range r.Messages {
			if m.Type == raft.Install {
				c.peers[m.To].sendBig(func() []byte {
					body, _ := json.Marshal(envelope{Raft: []*raft.Message{&m}})
					return body
				})
				continue
			}
			c.send(m.To, envelope{Raft: []*raft.Message{&m}})
		}
		if r.Snapshot != nil {
			if err := c.restore(r.Snapshot.Data); err != nil {
				return fmt.Errorf("the snapshot from %s: %w", c.node.Leader(), err)
			}
			c.applied = r.Snapshot.Index
			c.mu.Lock()
			m := c.monitor
			c.mu.Unlock()
			m.Refresh()
			c.log.Info("caught up from a snapshot", "from", c.node.Leader(), "entry", c.applied)
		}
		for _, e := range r.Committed {
			if err := c.apply(e); err != nil {
				return fmt.Errorf("entry %d of the cluster's log: %w", e.Index, err)
			}
		}
	}
	if c.node.LogSize() > c.compact && c.applied > c.compacted {
		c.compacted = c.applied
		state, err := c.state()
		if err != nil {
			return err
		}
		snap, err := c.node.Compact(c.applied, state)
		if err != nil {
			return err
		}
		if err := c.disk.compact(snap, c.node.Log(), c.node.Commit()); err != nil {
			if c.disk.file == nil {
				return fmt.Errorf("saving the cluster's snapshot: %w", err)
			}
			// What was there before goes on being valid, only longer (a backup has the file open, say).
			c.log.Warn("the cluster's log not shortened, later again", "error", err)
		}
	}
	return nil
}

// apply does what an entry says. It has to come out the same on every node, so it depends on nothing
// but the entry and what the entries before it did.
func (c *Cluster) apply(e raft.Entry) error {
	c.applied = e.Index
	if len(e.Data) == 0 {
		return nil
	}
	var r record
	if err := json.Unmarshal(e.Data, &r); err != nil {
		return err
	}
	if r.V > recordVersion {
		return errors.New("a newer Pulsewatch wrote it: update this node")
	}
	switch {
	case r.Verdict != nil:
		c.mu.Lock()
		m := c.monitor
		if r.Verdict.Result.Heartbeat {
			delete(c.seen, r.Verdict.Result.TargetID)
		} else {
			c.seen[r.Verdict.Result.TargetID] = &r.Seen
		}
		c.mu.Unlock()
		r.Verdict.Replayed = e.Index <= c.replayed || c.now().Sub(r.Verdict.Now) > 5*time.Minute
		c.applying, c.alerts = &e, 0
		m.Accept(*r.Verdict) // calls Send for each alert
		c.applying = nil
		if r.Verdict.Result.Heartbeat {
			c.beatApplied(r.Verdict.Result.TargetID, false)
		}
	case r.Ping != nil:
		c.applyPing(*r.Ping)
	case r.Sent != nil:
		c.mu.Lock()
		for i := range c.outbox {
			if w := &c.outbox[i]; w.ID == r.Sent.ID {
				if r.Sent.To == "" {
					c.outbox = slices.Delete(c.outbox, i, i+1)
				} else if !slices.Contains(w.Done, r.Sent.To) {
					w.Done = append(slices.Clone(w.Done), r.Sent.To)
				}
				break
			}
		}
		c.mu.Unlock()
	case r.History != nil:
		c.takePart(*r.History, &e)
	case r.Keep != nil:
		for _, inc := range c.store.Forget(r.Keep.IDs, r.Keep.At) {
			c.log.Warn("target removed from the config: its open incident is closed",
				"target", inc.TargetID, "incident", inc.ID, "down_since", inc.Started)
		}
		c.mu.Lock()
		for id := range c.seen {
			if !slices.Contains(r.Keep.IDs, id) {
				delete(c.seen, id)
			}
		}
		c.mu.Unlock()
	}
	return nil
}

// Send puts an alert into the outbox. The monitor calls it while a verdict is applied, on every node.
func (c *Cluster) Send(a notify.Alert) {
	a.StatusPage = "" // that is in the config: whoever sends it adds its own
	c.alerts++
	c.mu.Lock()
	defer c.mu.Unlock()
	c.outbox = append(c.outbox, waiting{ID: fmt.Sprintf("%d-%d", c.applying.Index, c.alerts), Alert: a})
}

func (c *Cluster) state() ([]byte, error) {
	history, err := c.store.Encode()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	s := snapshot{V: 1, Store: history, Seen: maps.Clone(c.seen), Outbox: slices.Clone(c.outbox), Taken: c.taken}
	c.mu.Unlock()
	if c.taken.ID != "" {
		s.V = 2
	}
	if c.store.HasHeartbeats() {
		s.V = 3 // an older node would lose them
	}
	if c.store.HasSchedules() {
		s.V = 4
	}
	var out bytes.Buffer
	z, _ := gzip.NewWriterLevel(&out, gzip.BestSpeed)
	if err := errors.Join(json.NewEncoder(z).Encode(s), z.Close()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func (c *Cluster) restore(data []byte) error {
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	text, err := io.ReadAll(z)
	if err != nil {
		return err
	}
	var s snapshot
	if err := json.Unmarshal(text, &s); err != nil {
		return err
	}
	if s.V > recordVersion {
		return errors.New("a newer Pulsewatch wrote it: update this node")
	}
	if err := c.store.Replace(s.Store); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen, c.outbox, c.taken = s.Seen, s.Outbox, s.Taken
	if c.seen == nil {
		c.seen = map[string]*[]Seen{}
	}
	return nil
}

func (c *Cluster) propose(r record) bool {
	r.V = 1
	if r.History != nil {
		r.V = 2
	}
	if r.Ping != nil || (r.Verdict != nil && r.Verdict.Result.Heartbeat) {
		r.V = 3
	}
	if r.Ping != nil && r.Ping.Signal.Excuses.Scheduled() {
		r.V = 4
	}
	data, err := json.Marshal(r)
	if err == nil {
		_, err = c.node.Propose(data)
	}
	if errors.Is(err, raft.ErrHandingOver) {
		return false // whoever sent it gives it to the next leader
	}
	if err != nil {
		c.log.Error("not put into the cluster's log", "error", err)
	}
	return err == nil
}

// nodeID is what the history has a node under. No target can have it: their IDs have no colon.
func nodeID(name string) string { return "node:" + name }

// fromTimeToTime is what there is to do at every tick, most of it on the leader. Nothing new begins
// when the node is about to stop.
func (c *Cluster) fromTimeToTime(now time.Time, on bool) {
	// By the running clock or the one on the wall: the first may stand still while a machine sleeps.
	if slept := max(now.Sub(c.ticked), now.Round(0).Sub(c.ticked.Round(0))); slept > 40*c.timing.tick && !c.ticked.IsZero() {
		c.node.StepDown() // this process slept: the others may have another leader, who sent the alerts
	}
	c.ticked = now
	if !on {
		return
	}
	c.noteLeader(now)
	c.handOver(now)
	if !c.node.Leads() {
		c.leading = time.Time{}
		if c.node.Role() != raft.Leader {
			c.rounds = rounds{} // while it waits to lead, the others tell it what they saw already
			clear(c.beats)
		}
		return
	}
	if c.leading.IsZero() {
		c.leading, c.judged = now, now
		c.log.Info("this node leads", "term", c.node.Term())
		c.shareLatest(now)
	}
	if c.waitsForHistory(now) {
		return
	}
	c.closeRounds(now)
	c.judgeHeartbeats(now)
	c.deliver(now)
	if now.Sub(c.leading) >= c.timing.settle && now.Sub(c.judged) >= c.timing.nodes {
		c.judged = now
		c.judgeNodes(now)
		c.forget(now)
	}
}

// noteLeader notices a change of the leader, or that there is none.
func (c *Cluster) noteLeader(now time.Time) {
	lead := c.node.Leader()
	c.mu.Lock()
	changed := lead != c.lead
	if changed && (lead == "" || c.lead == "") {
		c.leadSince = now
	}
	c.lead, c.joining = lead, c.node.Joining()
	cutOff := lead == "" && now.Sub(c.leadSince) >= c.timing.silent
	if cutOff != c.cutOff {
		c.cutOff = cutOff
		c.monitor.Broker.Publish(monitor.Event{At: now}) // no check will tell the open pages
	}
	alone, alarm := lead == "" && now.Sub(c.leadSince) >= c.timing.lost, c.alarm
	c.mu.Unlock()
	if lead != "" && lead != c.knownLead {
		c.knownLead = lead
		if lead != c.cfg.Node {
			c.log.Info("following", "leader", lead, "term", c.node.Term())
			c.shareLatest(now)
		}
	}
	switch {
	case alone && alarm == nil:
		c.raiseAlarm(now)
	case lead != "" && alarm != nil:
		c.endAlarm()
	}
	if lead == "" {
		c.knownLead = ""
	}
}

// shareLatest gives a new leader what this node saw last, the pings that wait for an answer, and which alerts
// it sent while it led itself: the old one may have died with them.
func (c *Cluster) shareLatest(now time.Time) {
	var seen []observation
	c.mu.Lock()
	for id, o := range c.latest {
		if target, ok := c.targets[id]; ok && now.Sub(o.at) < time.Duration(target.Interval) {
			seen = append(seen, o)
		}
	}
	var pings []ping
	for _, call := range c.calls {
		pings = append(pings, call.ping)
	}
	var told []sent
	for _, w := range c.outbox {
		for key, d := range c.sending {
			if id, to, ok := strings.Cut(key, " "); ok && id == w.ID && d.sent && !slices.Contains(w.Done, to) {
				told = append(told, sent{ID: id, To: to})
			}
		}
	}
	c.mu.Unlock()
	if len(seen)+len(pings)+len(told) > 0 {
		c.handle(incoming{c.cfg.Node, envelope{Seen: seen, Pings: pings, Sent: told}})
	}
}

// closeRounds makes the verdicts that are due.
func (c *Cluster) closeRounds(real time.Time) {
	now := c.now()
	c.mu.Lock()
	m, targets := c.monitor, c.targets
	c.mu.Unlock()
	for id, t := range targets {
		interval, voters := c.voters(t, real)
		votes := c.rounds.close(real, id, interval, time.Duration(t.Timeout), voters)
		if votes == nil {
			continue
		}
		var seen []Seen
		for _, node := range slices.Sorted(maps.Keys(votes)) {
			v := votes[node]
			seen = append(seen, Seen{Node: node, Status: v.Status, LatencyMs: float64(v.Latency.Microseconds()) / 1000, Message: v.Message})
		}
		c.verdict(m, t, decide(id, votes, len(c.cfg.Nodes)), now, seen)
	}
}

func (c *Cluster) verdict(m *monitor.Monitor, t config.Target, r check.Result, now time.Time, seen []Seen) bool {
	// The history only takes what is newer than its last check, also after a change to a leader whose
	// clock is a little behind.
	if last, ok := c.store.Last(t.ID); ok && !now.After(last.At) {
		now = last.At.Add(time.Millisecond)
	}
	r.At = now.UTC()
	v := m.Judge(t, r, r.At)
	return c.propose(record{Verdict: &v, Seen: seen})
}

// judgeNodes says which nodes are there. A silent one is an outage like any other: with an incident,
// and an alert.
func (c *Cluster) judgeNodes(real time.Time) {
	now := c.now()
	c.mu.Lock()
	m := c.monitor
	there := map[string]bool{c.cfg.Node: true}
	for name, h := range c.present {
		there[name] = real.Sub(h.at) < c.timing.silent
	}
	c.mu.Unlock()
	for _, n := range c.cfg.Nodes {
		r := check.Result{TargetID: nodeID(n.Name), Status: check.Up}
		if !there[n.Name] {
			r.Status, r.Message = check.Down, check.SilentNode
		}
		c.verdict(m, config.Target{ID: r.TargetID, Name: "Pulsewatch in " + n.Name}, r, now, nil)
	}
}

// forget drops the history of targets that no node has in its config. While one is silent nothing is
// dropped: it may be the first with a new config.
func (c *Cluster) forget(real time.Time) {
	c.mu.Lock()
	ids := slices.Collect(maps.Keys(c.targets))
	for _, n := range c.cfg.Nodes {
		ids = append(ids, nodeID(n.Name))
		if n.Name == c.cfg.Node {
			continue
		}
		h, ok := c.present[n.Name]
		if !ok || real.Sub(h.at) >= c.timing.silent {
			c.mu.Unlock()
			return
		}
		ids = slices.AppendSeq(ids, maps.Keys(h.Targets))
	}
	c.mu.Unlock()
	if slices.ContainsFunc(c.store.IDs(), func(id string) bool { return !slices.Contains(ids, id) }) {
		slices.Sort(ids)
		c.propose(record{Keep: &keep{IDs: slices.Compact(ids), At: c.now().UTC()}})
	}
}

// notifierKeys names the notifiers for the log by all that is in their config: when one is taken out, or
// they change places, what it has sent must not count for another. A key gives nothing away: only
// whoever knows the cluster's secret could try out what is in it.
func (c *Cluster) notifierKeys(alerts []config.Alert) []string {
	keys := make([]string, len(alerts))
	for i, a := range alerts {
		mac := hmac.New(sha256.New, []byte(c.cfg.Secret))
		fmt.Fprintf(mac, "alert %+v", a)
		keys[i] = hex.EncodeToString(mac.Sum(nil))[:12]
		for slices.Contains(keys[:i], keys[i]) {
			keys[i] += "+" // the same one twice sends twice, as in a single Pulsewatch
		}
	}
	return keys
}

// deliver sends the alerts in the outbox, to each notifier in their order, and notes in the log what
// was sent. If this node dies in between, the next leader sends it once more: better twice than never.
func (c *Cluster) deliver(now time.Time) {
	c.mu.Lock()
	outbox, notifiers, keys := slices.Clone(c.outbox), c.notifiers, c.keys
	page := c.monitor.PublicURL
	c.mu.Unlock()
	for key, d := range c.sending { // what is done with
		id, _, _ := strings.Cut(key, " ")
		if !d.busy && !slices.ContainsFunc(outbox, func(w waiting) bool { return w.ID == id }) {
			delete(c.sending, key)
		}
	}
	held := map[string]bool{} // notifiers with an earlier alert on its first try
	for _, w := range outbox {
		open := false
		for i, n := range notifiers {
			key := w.ID + " " + keys[i]
			d := c.sending[key]
			if slices.Contains(w.Done, keys[i]) || (d != nil && d.sent) {
				continue
			}
			if d == nil {
				if held[keys[i]] {
					open = true
					continue
				}
				d = &delivery{first: now}
				c.sending[key] = d
			}
			if d.tries > 0 && !d.busy && (now.Sub(d.first) >= c.timing.giveUp || d.maybe) {
				continue // logged each time; nothing more to do
			}
			open = true
			held[keys[i]] = held[keys[i]] || d.tries == 0
			if d.busy || now.Before(d.next) {
				continue
			}
			d.busy = true
			a := w.Alert
			a.StatusPage = page
			go c.deliverOne(n, a, w.ID, keys[i])
		}
		if d := c.sending[w.ID]; !open && (d == nil || now.After(d.next)) {
			c.sending[w.ID] = &delivery{next: now.Add(10 * time.Second)} // if the entry gets lost
			c.propose(record{Sent: &sent{ID: w.ID}})
		}
	}
}
