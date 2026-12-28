package cluster

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Gallileee/pulsewatch/internal/incident"
	"github.com/Gallileee/pulsewatch/internal/notify"
	"github.com/Gallileee/pulsewatch/internal/raft"
)

// sendingTakes bounds one alert to one notifier, its own retries included.
const sendingTakes = 2 * time.Minute

func (c *Cluster) deliverOne(n notify.Notifier, a notify.Alert, id, key string) {
	ctx, cancel := context.WithTimeout(context.Background(), sendingTakes)
	defer cancel()
	err := n.Notify(ctx, a)
	c.logAttempt(n.Name(), a, err)
	c.tried <- attempt{sent{ID: id, To: key}, err}
}

func (c *Cluster) logAttempt(notifier string, a notify.Alert, err error) {
	about := a.Incident.TargetName
	if a.Maintenance != nil {
		about = a.Maintenance.Title
	}
	if err != nil {
		c.log.Warn("alert not sent", "notifier", notifier, "about", about, "kind", a.Kind, "error", err)
		return
	}
	c.log.Info("alert sent", "notifier", notifier, "about", about, "kind", a.Kind)
}

// busy is true while an alert is on its way, or was sent and the others don't know it yet.
func (c *Cluster) busy() bool {
	for _, d := range c.sending {
		if d.busy {
			return true
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.node.Role() == raft.Leader && slices.ContainsFunc(c.outbox, func(w waiting) bool {
		return slices.ContainsFunc(c.keys, func(key string) bool {
			d := c.sending[w.ID+" "+key]
			return d != nil && d.sent && !slices.Contains(w.Done, key)
		})
	})
}

func (c *Cluster) noteAttempt(a attempt) {
	d := c.sending[a.ID+" "+a.To]
	if d == nil { // sent as the leader of an earlier term
		d = &delivery{first: time.Now()}
		c.sending[a.ID+" "+a.To] = d
	}
	d.busy, d.sent = false, a.err == nil
	d.tries++
	var slow interface{ Timeout() bool }
	if errors.As(a.err, &slow) && slow.Timeout() {
		d.maybe++
	}
	d.next = time.Now().Add(c.timing.retry * time.Duration(d.tries))
	if a.err == nil {
		c.handle(incoming{c.cfg.Node, envelope{Sent: []sent{a.sent}}})
	}
}

// raiseAlarm tells, without the others, that this node can't reach them. Without a majority no verdict
// is made and no alert goes out, and that is the one thing nobody would notice.
func (c *Cluster) raiseAlarm(now time.Time) {
	c.mu.Lock()
	var silent []string
	for _, n := range c.cfg.Nodes {
		if h, ok := c.present[n.Name]; n.Name != c.cfg.Node && (!ok || now.Sub(h.at) >= c.timing.silent) {
			silent = append(silent, n.Name)
		}
	}
	since := c.leadSince
	what := "can't reach a majority of the nodes, so outages go unnoticed"
	if len(c.cfg.Nodes)-len(silent) > len(c.cfg.Nodes)/2 {
		what = "has no leader, though it hears a majority of the nodes: if they have one, only this node's page stands still, or else outages go unnoticed"
	}
	why := "every node answers"
	if len(silent) > 0 {
		why = "no word from " + strings.Join(silent, ", ")
	}
	a := &notify.Alert{Kind: notify.KindDown, Incident: incident.Incident{
		ID: fmt.Sprintf("cluster-%s-%d", c.cfg.Node, since.Unix()), TargetID: nodeID(c.cfg.Node), TargetName: "The Pulsewatch cluster",
		Started: since.UTC(), Cause: fmt.Sprintf("%s %s (%s)", c.cfg.Node, what, why),
		LastMessage: why, Checks: 1,
	}, StatusPage: c.monitor.PublicURL}
	c.alarm = a
	notifiers := slices.Clone(c.notifiers)
	c.mu.Unlock()
	c.log.Error("no majority: outages go unnoticed", "since", since, "why", why)
	c.tellAll(notifiers, *a)
}

func (c *Cluster) endAlarm() {
	c.mu.Lock()
	a := *c.alarm
	c.alarm = nil
	notifiers := slices.Clone(c.notifiers)
	c.mu.Unlock()
	now := time.Now().UTC()
	a.Kind, a.Incident.Resolved = notify.KindRecovered, &now
	c.tellAll(notifiers, a)
}

func (c *Cluster) tellAll(notifiers []notify.Notifier, a notify.Alert) {
	for _, n := range notifiers {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), sendingTakes)
			defer cancel()
			c.logAttempt(n.Name(), a, n.Notify(ctx, a))
		}()
	}
}
