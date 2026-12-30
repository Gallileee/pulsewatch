package cluster

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/heartbeat"
)

// A job calls any one node. That node hands the ping to the leader, who puts it into the log, and the job
// gets its answer once this node has the entry back: then a majority has it, and it can't get lost any more.
// A ping may be handed over again, to a new leader, and get into the log twice; by its ID it counts once.
//
// The leader judges the heartbeats, from what the log says and its clock. The other nodes have nothing to
// add: they didn't ask the job anything.

// ping is a signal of a job, or an excuse for one.
type ping struct {
	Target string           `json:"target"`
	Signal heartbeat.Signal `json:"signal"`
}

// call is a ping whose job waits for the answer.
type call struct {
	ping
	done chan struct{}
}

// beat is what the leader knows about a heartbeat beside the log.
type beat struct {
	judged time.Time // on the running clock
	stale  bool      // a ping came since
	// flying is how many entries about it are proposed and not applied yet. Until they are, a verdict
	// would be about an old state: down, right after the ping that says otherwise.
	flying int
}

// ErrNotTaken means that the ping may be lost: the job should try again, here or at another node.
var ErrNotTaken = errors.New("no majority of the nodes to remember it")

// Ping takes a job's signal. It returns when the signal is in the log, or an error when ctx ends before.
func (c *Cluster) Ping(ctx context.Context, target string, s heartbeat.Signal) error {
	s.ID, s.At = rand.Text(), c.now().Round(0).UTC()
	waiting := call{ping{target, s}, make(chan struct{})}
	c.mu.Lock()
	cutOff := c.cutOff
	c.calls[s.ID] = waiting
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.calls, s.ID)
		c.mu.Unlock()
	}()
	if cutOff {
		return ErrNotTaken // no need to let the job wait: it can go to another node
	}
	again := time.NewTicker(20 * c.timing.tick)
	defer again.Stop()
	for {
		select {
		case c.in <- incoming{c.cfg.Node, envelope{Pings: []ping{waiting.ping}}}:
		case <-ctx.Done():
			return ErrNotTaken
		}
		select {
		case <-waiting.done:
			return nil
		case <-ctx.Done():
			return ErrNotTaken
		case <-again.C: // it got lost on its way; a new leader gets it from shareLatest
		}
	}
}

// proposePing is the leader's part.
func (c *Cluster) proposePing(p ping) {
	c.mu.Lock()
	t, ok := c.targets[p.Target]
	c.mu.Unlock()
	if !ok || t.Type != config.TypeHeartbeat || p.Signal.Kind == heartbeat.Excused {
		return // not in this node's config; Status says that they differ
	}
	// The other node's clock may be the wrong one. A ping doesn't wait longer than a request.
	now := c.now().Round(0).UTC()
	if p.Signal.At.After(now) || now.Sub(p.Signal.At) > time.Minute {
		p.Signal.At = now
	}
	if c.propose(record{Ping: &p}) {
		c.beat(p.Target).flying++
	}
}

func (c *Cluster) beat(id string) *beat {
	b := c.beats[id]
	if b == nil {
		b = &beat{stale: true}
		c.beats[id] = b
	}
	return b
}

// beatApplied notes that an entry about a heartbeat came out of the log.
func (c *Cluster) beatApplied(id string, stale bool) {
	if b := c.beats[id]; b != nil {
		b.flying, b.stale = max(0, b.flying-1), b.stale || stale
	}
}

func (c *Cluster) applyPing(p ping) {
	c.store.Signal(p.Target, p.Signal)
	c.beatApplied(p.Target, p.Signal.Kind != heartbeat.Excused)
	c.mu.Lock()
	defer c.mu.Unlock()
	if call, ok := c.calls[p.Signal.ID]; ok {
		close(call.done)
		delete(c.calls, p.Signal.ID)
	}
}

// judgeHeartbeats makes the verdicts that are due: once an interval, and after each ping.
func (c *Cluster) judgeHeartbeats(real time.Time) {
	c.mu.Lock()
	m, targets := c.monitor, c.targets
	c.mu.Unlock()
	for id, t := range targets {
		if t.Type != config.TypeHeartbeat {
			continue
		}
		b := c.beat(id)
		if b.flying > 0 || (!b.stale && real.Sub(b.judged) < time.Duration(t.Interval)) {
			continue
		}
		now := c.now().Round(0).UTC()
		// The first verdict of a new leader: for a while, nobody may have taken pings.
		excuse, excused, v := m.Heartbeat(t, now, b.judged.IsZero())
		b.judged, b.stale = real, false
		if excused && c.propose(record{Ping: &ping{id, excuse}}) {
			b.flying++
		}
		if c.verdict(m, t, v.Result, now, nil) {
			b.flying++
		}
	}
}
