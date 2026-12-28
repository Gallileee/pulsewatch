package cluster

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
)

// observation is one node's check of a target.
type observation struct {
	Result check.Result `json:"result"`
	// Boot and Seq tell observations apart: a process, and a number that grows in it. The clock can't.
	Boot string `json:"boot"`
	Seq  uint64 `json:"seq"`
	// Age is how long ago the check ended, for one that is sent again to a new leader.
	Age time.Duration `json:"age,omitempty"`
	at  time.Time     // when the check ended, on this node's clock
}

func (o observation) age() time.Duration { return time.Since(o.at) }

// rounds is where the leader gathers the observations. A round of a target ends with one verdict,
// once an interval, and every observation counts in one round only: sent twice, or again after a change
// of the leader, a single failure must not become two in a row.
//
// A round ends when all the nodes that are there have checked the target, or, some time after the first
// did, without the late ones.
type rounds struct {
	targets map[string]*round
}

type round struct {
	votes  map[string]check.Result // since the last verdict, by node
	last   map[string]observation  // the latest of each node, to know a repeated one
	opened time.Time               // when the first vote came, but not before the next verdict is due
	closed time.Time               // the last verdict
}

// add takes an observation at now. since is how long ago the history has the target's last verdict: it
// counts for one that another leader made. All times here are from the leader's own running clock, so a
// clock that is wrong, or is set, can't stop the rounds.
func (r *rounds) add(now time.Time, node string, o observation, interval, since time.Duration) {
	if r.targets == nil {
		r.targets = map[string]*round{}
	}
	t := r.targets[o.Result.TargetID]
	if t == nil {
		t = &round{votes: map[string]check.Result{}, last: map[string]observation{}, closed: now.Add(-max(since, 0))}
		r.targets[o.Result.TargetID] = t
	}
	if last, ok := t.last[node]; ok && last.Boot == o.Boot && o.Seq <= last.Seq {
		return
	}
	t.last[node] = o
	if !now.Add(-max(o.Age, 0)).After(t.closed) {
		return // the last verdict had it, or was made without it
	}
	if len(t.votes) == 0 {
		// Nodes that don't check at the same time still make one verdict an interval.
		t.opened = later(now, t.closed.Add(interval*3/4))
	}
	t.votes[node] = o.Result
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// close ends the target's round if it is time to, and returns its votes. voters are the nodes that are
// there and check the target.
func (r *rounds) close(now time.Time, id string, interval, timeout time.Duration, voters []string) map[string]check.Result {
	t := r.targets[id]
	if t == nil || len(t.votes) == 0 || now.Before(t.opened) {
		return nil
	}
	waiting := slices.ContainsFunc(voters, func(node string) bool { _, ok := t.votes[node]; return !ok })
	if waiting && now.Before(later(t.opened.Add(min(timeout+2*time.Second, interval)), t.closed.Add(interval))) {
		return nil
	}
	votes := t.votes
	t.votes, t.closed = map[string]check.Result{}, now
	return votes
}

// decide makes one result of the votes. nodes is the size of the cluster: a target is down only when
// a majority of all the nodes saw it down, also when some of them are silent. The time isn't set.
func decide(id string, votes map[string]check.Result, nodes int) check.Result {
	by := map[check.Status][]check.Result{}
	r := check.Result{TargetID: id}
	for _, v := range votes {
		by[v.Status] = append(by[v.Status], v)
		if v.CertExpiry != nil && (r.CertExpiry == nil || v.CertExpiry.Before(*r.CertExpiry)) {
			r.CertExpiry = v.CertExpiry
		}
	}
	down, majority := by[check.Down], nodes/2+1
	from := by[check.Up]
	switch {
	case len(down) >= majority:
		r.Status, from = check.Down, down
	case len(down) > 0:
		r.Status = check.Degraded
		from = append(by[check.Up], by[check.Degraded]...)
		if len(from) == 0 {
			from = down
		}
		r.Message = fmt.Sprintf("down from %d of %d locations: %s", len(down), len(votes), typical(down).Message)
	case len(by[check.Degraded])*2 > len(votes) || len(from) == 0:
		r.Status, from = check.Degraded, by[check.Degraded]
	default:
		r.Status = check.Up
	}
	common := typical(from)
	r.Code = common.Code
	if r.Message == "" {
		r.Message = common.Message
	}
	slices.SortFunc(from, func(a, b check.Result) int { return cmp.Compare(a.Latency, b.Latency) })
	r.Latency = from[len(from)/2].Latency
	return r
}

// typical is the result with the most common message, the first in the alphabet of equally common ones.
func typical(results []check.Result) check.Result {
	count := map[string]int{}
	for _, r := range results {
		count[r.Message]++
	}
	return slices.MinFunc(results, func(a, b check.Result) int {
		return cmp.Or(count[b.Message]-count[a.Message], cmp.Compare(a.Message, b.Message), a.Code-b.Code)
	})
}
