// Package heartbeat judges the targets that aren't asked but speak up themselves: a cron job calls
// Pulsewatch after each run, and silence is an outage.
//
// What a job said is a State, changed only by Signals. Both are plain data, and applying a signal depends
// on nothing else, so a cluster can put the signals into its log and all nodes come to the same state.
// Judge and Excuse take the time as an argument; there is no clock in here.
package heartbeat

import (
	"fmt"
	"slices"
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
	// Planned is since when the job is in maintenance.
	Planned time.Time `json:"planned,omitzero"`
	// Forgiven: a failure was forgotten, and no run went well since. The next one counts.
	Forgiven bool `json:"forgiven,omitempty"`
}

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
	s.Excuses = Excuses{Allowed: s.Allowed, Least: s.Allowed, Planned: s.Planned, Forgiven: s.Forgiven && s.Failed}
	return s
}

// Allowed is how long after the end of a run the next one may end.
func Allowed(t config.Target) time.Duration { return time.Duration(t.Period + t.Grace) }

// since is what the silence is counted from.
func (s State) since() time.Time {
	if s.Last.IsZero() {
		return s.First // not Started: a job that hangs every day starts every day
	}
	return s.Last
}

// limit is when silence is an outage whatever excuses there are: when the job could be heard for two
// periods and graces since its last call. That is one run that got lost, and the next one.
func (s State) limit(allowed time.Duration) time.Time {
	return s.since().Add(2*allowed + unsure + s.Lost)
}

// Deadline is when silence becomes an outage; zero while no ping was ever heard.
func (s State) Deadline(allowed time.Duration) time.Time {
	if s.First.IsZero() {
		return time.Time{}
	}
	due, limit := latest(s.since().Add(allowed), s.NotBefore), s.limit(allowed)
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
	due := s.Deadline(Allowed(t))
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
	// skew is how far in the future a ping may be before the clock is taken for set back.
	skew = time.Minute
)

// Excuse is what doesn't count against the job, noticed at now, if there is anything:
//
//   - Pulsewatch wasn't there to hear it, or the job was in planned maintenance. If a ping could have been
//     due then, the job has until its next run. A job that was late already stays late.
//   - The config gives it less time than before: the new time begins now.
//   - The clock was set back.
//
// All that is bounded by State.limit, whatever comes how often. A job of which no two runs in a row fall into
// gaps, each into another one, is never blamed; one that is dead is down once it was listened to for
// 2 x (period + grace) + 2 minutes.
//
// checked is the target's last check, zero if there was none. began is whether Pulsewatch (or the node
// that leads) begins now, so that a short time without a check matters too.
func Excuse(t config.Target, s State, windows []config.Maintenance, checked, now time.Time, began bool) (Signal, bool) {
	if s.First.IsZero() {
		return Signal{}, false
	}
	allowed, was := Allowed(t), s.Allowed
	if was == 0 {
		was = allowed
	}
	e := s.Excuses
	sig := Signal{Kind: Excused, At: now, Excuses: &e, Last: s.Last, Started: s.Started}
	due, run := s.Deadline(was), s.runDeadline(time.Duration(t.MaxRun))

	// The clock.
	back := false
	for _, at := range []time.Time{s.First, s.Last, s.Started, s.LostUntil, s.Planned} {
		back = back || at.After(now.Add(skew))
	}
	if back {
		e.LostUntil, e.Planned = earliest(e.LostUntil, now), earliest(e.Planned, now)
	}
	if limit := now.Add(max(allowed, settle)); e.NotBefore.After(limit) {
		e.NotBefore = limit
	}

	// The config. Only what is shorter than anything since the last call gets new time: the nodes of a
	// cluster may differ, and lead in turns.
	e.Allowed = allowed
	least := s.Least
	if least == 0 {
		least = was
	}
	e.Least = min(least, allowed)
	if allowed < least && due.After(now) {
		until := now.Add(allowed)
		e.NotBefore = latest(e.NotBefore, until)
		e.Lost = max(e.Lost, until.Sub(s.since())-2*allowed-unsure)
	}

	// missed excuses the time from..to, in which a ping may have got lost for good. count is how much of it,
	// after what was counted before, is surely lost.
	missed := func(from, to time.Time, count func(from time.Time) time.Duration) {
		if !s.Started.IsZero() && (run.IsZero() || run.After(from)) {
			sig.ForgetRun = true
		}
		// A run may end a little earlier than the last one: as much as it may be late. After an excuse, or
		// while the first one is going on, nobody knows when that is.
		unknown := !s.NotBefore.IsZero() || s.Last.IsZero()
		if due.After(from) && (unknown || due.Add(-2*time.Duration(t.Grace)).Before(to)) {
			e.NotBefore = latest(e.NotBefore, to.Add(allowed))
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
		until := now.Add(min(settle, allowed))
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
