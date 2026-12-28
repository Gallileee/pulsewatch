// Package cluster makes one Pulsewatch of several in different places. Every node checks every target
// and tells the leader; the leader makes one verdict of what they saw and puts it into a log that all of
// them have (package raft). Each node applies the log to its own store, so they all have the same
// history and incidents, and any of them can go on when another dies.
package cluster

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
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
	"github.com/Gallileee/pulsewatch/internal/monitor"
	"github.com/Gallileee/pulsewatch/internal/notify"
	"github.com/Gallileee/pulsewatch/internal/raft"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// recordVersion is that of what is in the log. A node that finds a higher one stops: it would do
// something else with it than the newer nodes.
const recordVersion = 1

// record is an entry of the log: one of its parts is set.
type record struct {
	V       int              `json:"v"`
	Verdict *monitor.Verdict `json:"verdict,omitempty"`
	// Seen is what each node saw, along with Verdict.
	Seen []Seen `json:"seen,omitempty"`
	Sent *sent  `json:"sent,omitempty"`
	Keep *keep  `json:"keep,omitempty"`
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
}

// envelope is what goes over the network.
type envelope struct {
	Raft     *raft.Message `json:"raft,omitempty"`
	Seen     []observation `json:"seen,omitempty"`
	Presence *presence     `json:"presence,omitempty"`
	// Sent is from a node that sent an alert as the leader and isn't it any more.
	Sent *sent `json:"sent,omitempty"`
}

// presence is what a node says about itself.
type presence struct {
	Now     time.Time `json:"now"`
	Version string    `json:"version"`
	Targets []string  `json:"targets"`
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
	stop     time.Duration // for an alert that is being sent when the node stops
}

var usual = timing{
	tick: 100 * time.Millisecond, presence: 2 * time.Second, silent: 15 * time.Second, nodes: 30 * time.Second,
	settle: 20 * time.Second, lost: 3 * time.Minute, retry: time.Minute, giveUp: time.Hour, stop: 10 * time.Second,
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
	applying  *raft.Entry
	alerts    int // made by the entry being applied
	rounds    rounds
	leading   time.Time // since when; zero on the others
	judged    time.Time
	knownLead string
	sending   map[string]*delivery // by alert and notifier

	mu        sync.Mutex // guards the rest
	monitor   *monitor.Monitor
	targets   map[string]config.Target
	notifiers []notify.Notifier
	seq       uint64
	latest    map[string]taken
	present   map[string]heard
	seen      map[string]*[]Seen // by target; a new one with each verdict, never changed
	outbox    []waiting
	lead      string
	leadSince time.Time // or since when there is none
	cutOff    bool      // no leader for so long that the pages should say it
	alarm     *notify.Alert
}

type incoming struct {
	from string
	envelope
}

type taken struct {
	observation
	at time.Time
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
		cfg: cfg, version: version, log: log, store: st, disk: d, timing: usual, boot: rand.Text(), compact: compactAfter,
		in: make(chan incoming, 256), tried: make(chan attempt, 16), peers: map[string]*peer{}, sending: map[string]*delivery{},
		latest: map[string]taken{}, present: map[string]heard{}, seen: map[string]*[]Seen{}, leadSince: time.Now(),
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
			c.peers[n.Name] = newPeer(cfg.Node, n.Name, n.URL, cfg.Secret)
		}
	}
	c.node, err = raft.New(raft.Config{ID: cfg.Node, Nodes: names, ElectionTicks: 20, HeartbeatTicks: 3, Random: mathrand.IntN}, s.hard, s.snap, s.entries)
	if err != nil {
		d.close()
		return nil, fmt.Errorf("the cluster's log: %w", err)
	}
	return c, nil
}

// Use sets the monitor and the notifiers, at the start and after a reload. From then on the monitor's
// results go to the cluster.
func (c *Cluster) Use(m *monitor.Monitor, notifiers []notify.Notifier) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.monitor, c.notifiers = m, notifiers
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
	o := observation{Result: r, Boot: c.boot, Seq: c.seq}
	c.latest[t.ID] = taken{o, time.Now()}
	c.mu.Unlock()
	select {
	case c.in <- incoming{c.cfg.Node, envelope{Seen: []observation{o}}}:
	default: // the disk hangs; the next check says more than this one
	}
}

// now is the time as the nodes together have it: the median of their clocks. One that is wrong would
// otherwise, as the leader's, put checks into another year.
func (c *Cluster) now() time.Time {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Add(c.offset(now))
}

func (c *Cluster) offset(now time.Time) time.Duration {
	offsets := []time.Duration{0}
	for _, h := range c.present {
		if now.Sub(h.at) < c.timing.silent {
			offsets = append(offsets, h.offset)
		}
	}
	slices.Sort(offsets)
	return offsets[(len(offsets)-1)/2]
}

// Run takes part until stop is done. An error means that the node can't go on: its disk fails, or
// something in the log can't be read.
//
// An alert that is on its way when stop ends is waited for, a little: the others should know that it
// was sent.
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
		Handler: receive(c.cfg.Node, c.cfg.Secret, nodes, func(from string, body []byte) error { return c.take(ctx, from, body) }),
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

	tick := time.NewTicker(c.timing.tick)
	defer tick.Stop()
	var spoke time.Time
	stopped, deadline := stop.Done(), time.Time{}
	for {
		if !deadline.IsZero() && (!c.busy() || time.Now().After(deadline)) {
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
		if err := c.work(); err != nil {
			return err
		}
	}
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
	if m.Raft != nil && (m.Raft.From != from || m.Raft.To != c.cfg.Node) {
		return errors.New("it says that another node sent it")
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
	switch {
	case m.Raft != nil:
		c.node.Step(*m.Raft)
	case m.Presence != nil:
		c.mu.Lock()
		if _, known := c.present[m.from]; !known {
			c.log.Info("node heard for the first time", "node", m.from, "version", m.Presence.Version)
		}
		c.present[m.from] = heard{*m.Presence, now, m.Presence.Now.Sub(now)}
		c.mu.Unlock()
	case c.node.Role() == raft.Leader:
		if m.Sent != nil {
			c.propose(record{Sent: m.Sent})
		}
		for _, o := range m.Seen {
			c.vote(m.from, o)
		}
	case m.from == c.cfg.Node && c.node.Leader() != "":
		c.send(c.node.Leader(), envelope{Seen: m.Seen, Sent: m.Sent})
	}
}

func (c *Cluster) vote(node string, o observation) {
	c.mu.Lock()
	t, ok := c.targets[o.Result.TargetID]
	c.mu.Unlock()
	if !ok {
		return // it isn't in this node's config; Status says that they differ
	}
	last, _ := c.store.Last(t.ID)
	c.rounds.add(c.now(), node, o, time.Duration(t.Interval), last.At)
}

func (c *Cluster) send(to string, e envelope) {
	body, err := json.Marshal(e)
	if err != nil {
		c.log.Error("message not sent", "error", err)
		return
	}
	c.peers[to].send(body)
}

func (c *Cluster) sayPresent() {
	c.mu.Lock()
	p := presence{Now: time.Now(), Version: c.version, Targets: c.targetIDs()}
	c.mu.Unlock()
	for name := range c.peers {
		c.send(name, envelope{Presence: &p})
	}
}

func (c *Cluster) targetIDs() []string {
	ids := make([]string, 0, len(c.targets))
	for id := range c.targets {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// work does what the algorithm asks for: save, send, apply.
func (c *Cluster) work() error {
	for r := c.node.Ready(); !r.Empty(); r = c.node.Ready() {
		if r.Snapshot != nil {
			if r.HardState != nil {
				c.disk.hard = *r.HardState
			}
			if err := c.disk.compact(*r.Snapshot, r.Entries); err != nil {
				return fmt.Errorf("saving the cluster's snapshot: %w", err)
			}
		} else if err := c.disk.save(r.HardState, r.Entries); err != nil {
			return fmt.Errorf("saving the cluster's log: %w", err)
		}
		for _, m := range r.Messages {
			if m.Type == raft.Install {
				c.peers[m.To].sendBig(func() []byte {
					body, _ := json.Marshal(envelope{Raft: &m})
					return body
				})
				continue
			}
			c.send(m.To, envelope{Raft: &m})
		}
		if r.Snapshot != nil {
			if err := c.restore(r.Snapshot.Data); err != nil {
				return fmt.Errorf("the snapshot from %s: %w", c.node.Leader(), err)
			}
			c.applied = r.Snapshot.Index
			c.log.Info("caught up from a snapshot", "from", c.node.Leader(), "entry", c.applied)
		}
		for _, e := range r.Committed {
			if err := c.apply(e); err != nil {
				return fmt.Errorf("entry %d of the cluster's log: %w", e.Index, err)
			}
		}
	}
	if c.node.LogSize() > c.compact {
		state, err := c.state()
		if err != nil {
			return err
		}
		snap, err := c.node.Compact(c.applied, state)
		if err != nil {
			return err
		}
		if err := c.disk.compact(snap, c.node.Log()); err != nil {
			return fmt.Errorf("saving the cluster's snapshot: %w", err)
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
		c.seen[r.Verdict.Result.TargetID] = &r.Seen
		c.mu.Unlock()
		r.Verdict.Replayed = e.Index <= c.replayed || c.now().Sub(r.Verdict.Now) > 5*time.Minute
		c.applying, c.alerts = &e, 0
		m.Accept(*r.Verdict) // calls Send for each alert
		c.applying = nil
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
	s := snapshot{V: recordVersion, Store: history, Seen: maps.Clone(c.seen), Outbox: slices.Clone(c.outbox)}
	c.mu.Unlock()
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
	c.seen, c.outbox = s.Seen, s.Outbox
	if c.seen == nil {
		c.seen = map[string]*[]Seen{}
	}
	return nil
}

func (c *Cluster) propose(r record) {
	r.V = recordVersion
	data, err := json.Marshal(r)
	if err == nil {
		_, err = c.node.Propose(data)
	}
	if err != nil {
		c.log.Error("not put into the cluster's log", "error", err)
	}
}

// nodeID is what the history has a node under. No target can have it: their IDs have no colon.
func nodeID(name string) string { return "node:" + name }

// fromTimeToTime is what there is to do at every tick, most of it on the leader. Nothing new begins
// when the node is about to stop.
func (c *Cluster) fromTimeToTime(now time.Time, on bool) {
	if !on {
		return
	}
	c.noteLeader(now)
	if !c.node.Leads() {
		c.leading = time.Time{}
		if c.node.Role() != raft.Leader {
			c.rounds = rounds{} // while it waits to lead, the others tell it what they saw already
		}
		return
	}
	if c.leading.IsZero() {
		c.leading, c.judged = now, now
		c.log.Info("this node leads", "term", c.node.Term())
		c.shareLatest(now)
	}
	c.closeRounds(now)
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
	c.lead = lead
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

// shareLatest gives a new leader what this node saw last: the old one may have died with it.
func (c *Cluster) shareLatest(now time.Time) {
	var seen []observation
	c.mu.Lock()
	for id, t := range c.latest {
		if target, ok := c.targets[id]; ok && now.Sub(t.at) < time.Duration(target.Interval) {
			t.Age = now.Sub(t.at)
			seen = append(seen, t.observation)
		}
	}
	c.mu.Unlock()
	if len(seen) > 0 {
		c.handle(incoming{c.cfg.Node, envelope{Seen: seen}})
	}
}

// closeRounds makes the verdicts that are due.
func (c *Cluster) closeRounds(real time.Time) {
	now := c.now()
	c.mu.Lock()
	m, targets := c.monitor, c.targets
	voters := map[string][]string{}
	for id := range targets {
		voters[id] = []string{c.cfg.Node}
	}
	for name, h := range c.present {
		if real.Sub(h.at) < c.timing.silent {
			for _, id := range h.Targets {
				voters[id] = append(voters[id], name)
			}
		}
	}
	c.mu.Unlock()
	for id, t := range targets {
		votes := c.rounds.close(now, id, time.Duration(t.Interval), time.Duration(t.Timeout), voters[id])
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

func (c *Cluster) verdict(m *monitor.Monitor, t config.Target, r check.Result, now time.Time, seen []Seen) {
	// The history only takes what is newer than its last check, also after a change to a leader whose
	// clock is a little behind.
	if last, ok := c.store.Last(t.ID); ok && !now.After(last.At) {
		now = last.At.Add(time.Millisecond)
	}
	r.At = now.UTC()
	v := m.Judge(t, r, r.At)
	c.propose(record{Verdict: &v, Seen: seen})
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
	ids := c.targetIDs()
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
		ids = append(ids, h.Targets...)
	}
	c.mu.Unlock()
	if slices.ContainsFunc(c.store.IDs(), func(id string) bool { return !slices.Contains(ids, id) }) {
		slices.Sort(ids)
		c.propose(record{Keep: &keep{IDs: slices.Compact(ids), At: c.now().UTC()}})
	}
}

// notifierKeys names the notifiers for the log: several may have the same name.
func notifierKeys(notifiers []notify.Notifier) []string {
	keys, count := make([]string, len(notifiers)), map[string]int{}
	for i, n := range notifiers {
		count[n.Name()]++
		keys[i] = n.Name()
		if count[n.Name()] > 1 {
			keys[i] = fmt.Sprintf("%s#%d", n.Name(), count[n.Name()])
		}
	}
	return keys
}

// deliver sends the alerts in the outbox, to each notifier in their order, and notes in the log what
// was sent. If this node dies in between, the next leader sends it once more: better twice than never.
func (c *Cluster) deliver(now time.Time) {
	c.mu.Lock()
	outbox, notifiers := slices.Clone(c.outbox), c.notifiers
	page := c.monitor.PublicURL
	c.mu.Unlock()
	keys := notifierKeys(notifiers)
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
			if d.tries > 0 && !d.busy && now.Sub(d.first) >= c.timing.giveUp {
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
