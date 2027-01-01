// Package heartbeat judges the targets that aren't asked but speak up themselves: a cron job calls
// Pulsewatch after each run, and silence is an outage.
//
// What a job said is a State, changed only by Signals. Both are plain data, and applying a signal depends
// on nothing else, so a cluster can put the signals into its log and all nodes come to the same state.
// Judge and Excuse take the time as an argument; there is no clock in here.
package heartbeat

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/config"
)

// Kinds of signal.
const (
	Start   = "start"   // a run began
	Success = "success" // it ended well
	Fail    = "fail"    // it ended badly
	// Excused isn't from the job: some time doesn't count against it (see Excuse).
	Excused = "excused"
)

// Signal is a ping, or an excuse.
type Signal struct {
	// ID tells signals apart, so one that reaches a cluster's log twice counts once. Empty: always new.
	ID   string    `json:"id,omitempty"`
	Kind string    `json:"kind"`
	At   time.Time `json:"at"`
	// Code is the exit code that came with a failure, 0 if none did.
	Code int `json:"code,omitempty"`

	// The rest is for an excuse: what replaces the state's, and which run it was made for. When the job
	// calls in between, the excuse is void.
	Excuses *Excuses  `json:"excuses,omitempty"`
	Last    time.Time `json:"last,omitzero"`
	Started time.Time `json:"started,omitzero"`
	// ForgetRun and ForgetFailure drop the run that is going on, and the failure reported last.
	ForgetRun     bool `json:"forget_run,omitempty"`
	ForgetFailure bool `json:"forget_failure,omitempty"`
}

// Excuses is what doesn't count against a job, most of it since its last call.
type Excuses struct {
	// NotBefore: silence isn't an outage until then, unless the job used up what it has in all (see limit).
	NotBefore time.Time `json:"not_before,omitzero"`
	// Lost is how long the job couldn't be heard, as far as that mattered, up to LostUntil.
	Lost      time.Duration `json:"lost_ns,omitempty"`
	LostUntil time.Time     `json:"lost_until,omitzero"`
	// Allowed is the period and grace of the config at the last check, Least the shortest since the call.
	Allowed time.Duration `json:"allowed_ns,omitempty"`
	Least   time.Duration `json:"least_ns,omitempty"`
	// Rule is the schedule of the config at the last check, instead of Allowed. Before are the other ones
	// since the call, a line each.
	Rule   string `json:"rule,omitempty"`
	Before string `json:"before,omitempty"`
	// Planned is since when the job is in maintenance.
	Planned time.Time `json:"planned,omitzero"`
	// Forgiven: a failure was forgotten, and no run went well since. The next one counts.
	Forgiven bool `json:"forgiven,omitempty"`
}

// Scheduled is whether a schedule is in there, which versions before v0.16.0 don't know.
func (e *Excuses) Scheduled() bool { return e != nil && (e.Rule != "" || e.Before != "") }

// State is what is known about a job.
type State struct {
	// First is the first ping ever; zero while there was none.
	First time.Time `json:"first,omitzero"`
	// Last is when a run ended last, well or (Failed) badly, with this exit Code.
	Last   time.Time `json:"last,omitzero"`
	Failed bool      `json:"failed,omitempty"`
	Code   int       `json:"code,omitempty"`
	// Run is how long that run took, 0 if its start wasn't told.
	Run time.Duration `json:"run_ns,omitempty"`
	// Started is when the run that is going on began.
	Started time.Time `json:"started,omitzero"`
	Excuses
	// Seen are the IDs of the latest signals.
	Seen []string `json:"seen,omitempty"`
}

// remembered is how many IDs a state keeps. A signal that is sent again to a new leader comes within
// seconds of the first time, and a job may only send so many in that time.
const remembered = 32

// Apply is the state after a signal. s isn't changed.
func (s State) Apply(sig Signal) State {
	if sig.ID != "" {
		if slices.Contains(s.Seen, sig.ID) {
			return s
		}
		s.Seen = append(slices.Clone(s.Seen[max(0, len(s.Seen)-remembered+1):]), sig.ID)
	}
	if sig.Kind == Excused {
		if sig.Excuses == nil || !sig.Last.Equal(s.Last) || !sig.Started.Equal(s.Started) {
			return s
		}
		s.Excuses = *sig.Excuses
		// A clock that was ahead and is right again: nothing was heard in the future.
		for _, t := range []*time.Time{&s.First, &s.Last, &s.Started} {
			if t.After(sig.At) {
				*t = sig.At
			}
		}
		if sig.ForgetRun {
			s.Started = time.Time{}
		}
		if sig.ForgetFailure {
			s.Failed, s.Code = false, 0
		}
		return s
	}
	if s.First.IsZero() {
		s.First = sig.At
	}
	if sig.Kind == Start {
		if !sig.At.Before(s.Last) { // else it was held up on its way, and the run is over
			s.Started = sig.At
		}
		return s
	}
	s.Run = 0
	if !s.Started.IsZero() {
		s.Run = max(0, sig.At.Sub(s.Started))
	}
	s.Last, s.Started = sig.At, time.Time{}
	s.Failed, s.Code = sig.Kind == Fail, sig.Code
	s.Excuses = Excuses{Allowed: s.Allowed, Least: s.Allowed, Rule: s.Rule, Planned: s.Planned, Forgiven: s.Forgiven && s.Failed}
	return s
}

// early is how much before its time a run may end: the clock of the job's machine may be ahead, and a
// cluster's leader believes a time that is up to a minute old.
const early = time.Minute

// rule is when a job has to call. For Excuse to be right, by must never go down, and the next run
// must have ended by by(x), if the last one ended at x, or if nobody listened until x. The proof is in
// docs/plans/2027-01-01-heartbeat-schedules.md.
type rule struct {
	allowed time.Duration // the period and grace, without a schedule
	cron    *config.Schedule
	grace   time.Duration // after a time of the schedule
}

func ruleOf(t config.Target) rule {
	if t.Cron != nil {
		return rule{cron: t.Cron, grace: time.Duration(t.Grace)}
	}
	return rule{allowed: time.Duration(t.Period + t.Grace)}
}

// by is when the next run has ended, after one that ended at from.
func (r rule) by(from time.Time) time.Time {
	if r.cron != nil {
		return r.cron.Next(from.Add(early)).Add(r.grace).In(from.Location())
	}
	return from.Add(r.allowed)
}

// String is what State.Rule has; empty for a period.
func (r rule) String() string {
	if r.cron == nil {
		return ""
	}
	return r.cron.String() + " " + r.grace.String()
}

// was is the rule of the last check; ok is false if there was none, or it can't be read. now is the
// one of the config, mostly the same.
func (s State) was(now rule) (r rule, ok bool) {
	if s.Rule != "" && s.Rule == now.String() {
		return now, true
	}
	if s.Rule == "" {
		return rule{allowed: s.Allowed}, s.Allowed != 0
	}
	i := strings.LastIndexByte(s.Rule, ' ')
	if i < 0 {
		return rule{}, false
	}
	cron, err := config.ReadSchedule(s.Rule[:i])
	grace, bad := time.ParseDuration(s.Rule[i+1:])
	return rule{cron: cron, grace: grace}, err == nil && bad == nil
}

// Same is a number that is the same for two targets whose jobs have to call at the same times: the
// period and grace, or one made from the schedule.
func Same(t config.Target) time.Duration {
	r := ruleOf(t)
	if r.cron == nil {
		return r.allowed
	}
	sum := sha256.Sum256([]byte(r.String()))
	return time.Duration(binary.BigEndian.Uint64(sum[:]) >> 1)
}

// since is what the silence is counted from.
func (s State) since() time.Time {
	if s.Last.IsZero() {
		return s.First // not Started: a job that hangs every day starts every day
	}
	return s.Last
}

// limit is when silence is an outage whatever excuses there are: one run got lost in all the time that
// nobody listened, and the next one didn't come either. With a period, that is when the job could be heard
// for two periods and graces since its last call.
func (s State) limit(r rule) time.Time {
	return r.by(r.by(s.since()).Add(unsure + s.Lost))
}

// Deadline is when silence becomes an outage; zero while no ping was ever heard.
func (s State) Deadline(t config.Target) time.Time { return s.deadline(ruleOf(t)) }

// Judged is the Deadline by the config of the last check, wherever that was.
func (s State) Judged() time.Time {
	r, _ := s.was(rule{})
	return s.deadline(r)
}

func (s State) deadline(r rule) time.Time {
	if s.First.IsZero() {
		return time.Time{}
	}
	due, limit := latest(r.by(s.since()), s.NotBefore), s.limit(r)
	if due.After(limit) {
		return limit
	}
	return due
}

// runDeadline is when the run that is going on should be over; zero without one, or without max_run.
func (s State) runDeadline(maxRun time.Duration) time.Time {
	if s.Started.IsZero() || maxRun == 0 {
		return time.Time{}
	}
	return latest(s.Started.Add(maxRun), s.NotBefore)
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// Judge is how the job is doing at now.
func Judge(t config.Target, s State, now time.Time) check.Result {
	r := check.Result{TargetID: t.ID, At: now, Status: check.Up, Heartbeat: true}
	clock := func(t time.Time) string { return t.UTC().Format("2 Jan 2006, 15:04 UTC") }
	run := s.runDeadline(time.Duration(t.MaxRun))
	due := s.Deadline(t)
	switch {
	case s.First.IsZero():
		r.Status, r.Message = check.Pending, "no ping yet"
	case s.Failed && s.Code != 0:
		r.Status, r.Message = check.Down, fmt.Sprintf("the job reported a failure (exit code %d)", s.Code)
	case s.Failed:
		r.Status, r.Message = check.Down, "the job reported a failure"
	case !run.IsZero() && now.After(run):
		r.Status, r.Message = check.Down, fmt.Sprintf("a run started %s and didn't finish in time", clock(s.Started))
	case now.After(due) && s.Last.IsZero():
		r.Status, r.Message = check.Down, "no run has finished since "+clock(s.First)
	case now.After(due) && !s.Started.IsZero():
		r.Status, r.Message = check.Down, "no run has finished since "+clock(s.Last)
	case now.After(due):
		r.Status, r.Message = check.Down, "no ping since "+clock(s.Last)
	case !s.Started.IsZero():
		r.Message = "a run is going on"
	case s.Last.IsZero():
		r.Message = "waiting for the next ping"
	case now.After(due.Add(-time.Duration(t.Grace))):
		r.Message = "late, but within its grace"
	default:
		r.Message = "the last run went well"
	}
	return r
}

const (
	// Deaf is a time without a check so long that a job may have given up on its ping: Pulsewatch was
	// off, or the machine asleep. Through a shorter one, the ping's retries last: curl --retry 7 goes on for 127 s.
	Deaf = 90 * time.Second
	// settle is the time for those retries.
	settle = 2 * time.Minute
	// unsure is how much of the time without a check Pulsewatch may have been there: up to a minute since
	// the last check, and another since the last save, when it crashed. So much isn't counted as lost, or one
	// that crashes all the time would never notice anything; and the limit is as much later.
	unsure = 2 * time.Minute
	// maxRules is how many schedules a silence has room for.
	maxRules = 16
	// skew is how far in the future a ping may be before the clock is taken for set back.
	skew = time.Minute
)

// Excuse is what doesn't count against the job, noticed at now, if there is anything:
//
//   - Pulsewatch wasn't there to hear it, or the job was in planned maintenance. If a ping could have been
//     due then, the job has until its next run. A job that was late already stays late.
//   - The config gives it less time than before, or another schedule: the new time begins now.
//   - The clock was set back.
//
// All that is bounded by State.limit, whatever comes how often. A job of which no two runs in a row fall into
// gaps, each into another one, is never blamed; one that is dead is down once it was listened to for
// 2 x (period + grace) + 2 minutes; with a schedule, the longest time between two runs is the period.
//
// checked is the target's last check, zero if there was none. began is whether Pulsewatch (or the node
// that leads) begins now, so that a short time without a check matters too.
func Excuse(t config.Target, s State, windows []config.Maintenance, checked, now time.Time, began bool) (Signal, bool) {
	if s.First.IsZero() {
		return Signal{}, false
	}
	r := ruleOf(t)
	was, judged := s.was(r)
	if !judged {
		was = r
	}
	e := s.Excuses
	sig := Signal{Kind: Excused, At: now, Excuses: &e, Last: s.Last, Started: s.Started}
	due, run := s.deadline(was), s.runDeadline(time.Duration(t.MaxRun))

	// The clock.
	back := false
	for _, at := range []time.Time{s.First, s.Last, s.Started, s.LostUntil, s.Planned} {
		back = back || at.After(now.Add(skew))
	}
	if back {
		e.LostUntil, e.Planned = earliest(e.LostUntil, now), earliest(e.Planned, now)
	}
	if limit := latest(r.by(now), now.Add(settle)); e.NotBefore.After(limit) {
		e.NotBefore = limit
	}

	// The config. Only what is shorter than anything since the last call gets new time: the nodes of a
	// cluster may differ, and lead in turns.
	e.Allowed, e.Rule = r.allowed, r.String()
	stricter := false
	if r.cron == nil {
		least := s.Least
		switch {
		case least != 0:
		case was.cron != nil:
			least = r.allowed + 1 // the first period since the call
		default:
			least = was.allowed
		}
		e.Least = min(least, r.allowed)
		stricter = r.allowed < least
	} else if judged && e.Rule != s.Rule {
		before := strings.Split(s.Before, "\n")
		// The same schedule with a longer grace is no news for the job.
		longer := was.cron != nil && was.cron.String() == r.cron.String() && was.grace <= r.grace
		stricter = !longer && !slices.Contains(before, e.Rule) && len(before) < maxRules
	}
	if s.Rule != "" && e.Rule != s.Rule && !slices.Contains(strings.Split(s.Before, "\n"), s.Rule) && strings.Count(s.Before, "\n") < maxRules {
		e.Before = strings.TrimPrefix(s.Before+"\n"+s.Rule, "\n")
	}
	if stricter && due.After(now) {
		e.NotBefore = latest(e.NotBefore, r.by(now))
		e.Lost = max(e.Lost, now.Sub(r.by(s.since()))-unsure) // so the limit isn't before that
	}

	// missed excuses the time from..to, in which a ping may have got lost for good. count is how much of it,
	// after what was counted before, is surely lost.
	missed := func(from, to time.Time, count func(from time.Time) time.Duration) {
		if !s.Started.IsZero() && (run.IsZero() || run.After(from)) {
			sig.ForgetRun = true
		}
		// A run may end a little earlier than the last one: as much as it may be late. After an excuse, or
		// while the first one is going on, nobody knows when that is.
		possible := !s.NotBefore.IsZero() || s.Last.IsZero() || due.Add(-2*time.Duration(t.Grace)).Before(to)
		if r.cron != nil { // it says when: a run that comes after to is expected by then
			possible = r.by(to).After(due)
		}
		if due.After(from) && possible {
			e.NotBefore = latest(e.NotBefore, r.by(to))
			e.Lost += count(latest(latest(from, s.since()), e.LostUntil))
			e.LostUntil = to
		}
	}
	gap := time.Duration(0)
	if !checked.IsZero() {
		gap = now.Sub(checked)
	}
	window, planned := config.InMaintenance(windows, t.ID, now)
	switch {
	case !e.Planned.IsZero() && planned: // its end will excuse all of it
	case !e.Planned.IsZero(): // over, as planned or because the config says so now
		from := e.Planned
		missed(from, now, func(from time.Time) time.Duration {
			return max(0, checked.Sub(from)) + max(0, now.Sub(latest(checked, from))-unsure)
		})
		// Once: a job that fails in the maintenance of every night has to be noticed.
		if s.Failed && !s.Last.Before(from) && !s.Forgiven {
			sig.ForgetFailure, e.Forgiven = true, true
		}
		e.Planned = time.Time{}
	case gap > Deaf:
		missed(checked, now, func(from time.Time) time.Duration { return max(0, now.Sub(from)-unsure) })
	}
	if planned && e.Planned.IsZero() {
		e.Planned = latest(window.Start.Time, earliest(checked, now)) // what was before is judged already
	}
	if began || gap > time.Duration(t.Interval)+10*time.Second {
		until := earliest(now.Add(settle), r.by(now))
		if (due.After(checked) && due.Before(until)) || (run.After(checked) && run.Before(until)) {
			e.NotBefore = latest(e.NotBefore, until)
		}
	}
	return sig, back || sig.ForgetRun || sig.ForgetFailure || e != s.Excuses
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
