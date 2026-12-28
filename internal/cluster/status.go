package cluster

import (
	"maps"
	"time"
)

// Status is the cluster as this node sees it.
type Status struct {
	Node   string `json:"node"`
	Leader string `json:"leader,omitempty"`
	// Majority: the node is in touch with one, so what it shows goes on (choosing a new leader takes a
	// few seconds, and doesn't count). Since is since when it has a leader, or has none.
	Majority bool         `json:"majority"`
	Since    time.Time    `json:"since"`
	Nodes    []NodeStatus `json:"nodes"`
	// Joining: the node waits for the history, or, at the first start, for the other nodes.
	Joining bool `json:"joining,omitempty"`
	// Waiting is how many alerts haven't gone to everyone.
	Waiting int `json:"alerts_waiting"`
}

// NodeStatus is one node.
type NodeStatus struct {
	Name string `json:"name"`
	// Up: there was a word from it lately, at Heard.
	Up      bool      `json:"up"`
	Heard   time.Time `json:"heard,omitzero"`
	Version string    `json:"-"`
	// ClockOffset is how far its clock is from this node's, in seconds.
	ClockOffset float64 `json:"clock_offset_s"`
	// OtherTargets: its config has other targets than this node's, or other intervals.
	OtherTargets bool `json:"other_targets,omitempty"`
}

// Status is the cluster now.
func (c *Cluster) Status() Status {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	s := Status{Node: c.cfg.Node, Leader: c.lead, Majority: !c.cutOff, Since: c.leadSince.UTC(), Waiting: len(c.outbox), Joining: c.joining}
	own := c.intervals()
	for _, n := range c.cfg.Nodes {
		v := NodeStatus{Name: n.Name}
		if n.Name == c.cfg.Node {
			v.Up, v.Heard, v.Version = true, now.UTC(), c.version
		} else if h, ok := c.present[n.Name]; ok {
			v.Up, v.Heard, v.Version = now.Sub(h.at) < c.timing.silent, h.at.UTC(), h.Version
			v.ClockOffset = float64(h.offset.Milliseconds()) / 1000
			v.OtherTargets = !maps.Equal(own, h.Targets)
		}
		s.Nodes = append(s.Nodes, v)
	}
	return s
}

// Seen is what the nodes saw in the target's last check, or nil. It must not be changed; the next
// check has a new one.
func (c *Cluster) Seen(id string) *[]Seen {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen[id]
}
