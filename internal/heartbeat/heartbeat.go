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

	// The rest is for an excuse.

	// NotBefore: silence doesn't count until then.
	NotBefore time.Time `json:"not_before,omitzero"`
	// Allowed is the config's period and grace, which the state was judged by from now on.
	Allowed time.Duration `json:"allowed_ns,omitempty"`
	// ForgetRun and ForgetFailure drop the run that is going on, and the failure reported last.
	ForgetRun     bool `json:"forget_run,omitempty"`
	ForgetFailure bool `json:"forget_failure,omitempty"`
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
	Started   time.Time     `json:"started,omitzero"`
	NotBefore time.Time     `json:"not_before,omitzero"`
	Allowed   time.Duration `json:"allowed_ns,omitempty"`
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
		s.Allowed = sig.Allowed
		s.NotBefore = sig.NotBefore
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
	s.Last, s.Started, s.NotBefore = sig.At, time.Time{}, time.Time{}
	s.Failed, s.Code = sig.Kind == Fail, sig.Code
	return s
}

// Allowed is how long after the end of a run the next one may end.
func Allowed(t config.Target) time.Duration { return time.Duration(t.Period + t.Grace) }

// Deadline is when silence becomes an outage; zero while no ping was ever heard.
func (s State) Deadline(allowed time.Duration) time.Time {
	if s.First.IsZero() {
		return time.Time{}
	}
	from := s.Last
	if from.IsZero() {
		from = s.First // not Started: a job that hangs every day starts every day
	}
	return latest(from.Add(allowed), s.NotBefore)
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
	// off, or the machine asleep. Through a shorter one, the ping's retries should last.
	Deaf = 3 * time.Minute
	// settle is the time for those retries.
	settle = 2 * time.Minute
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
	sig := Signal{Kind: Excused, At: now, Allowed: allowed, NotBefore: s.NotBefore}
	excused := s.Allowed != allowed
	if limit := now.Add(max(allowed, settle)); s.NotBefore.After(limit) {
		sig.NotBefore, excused = limit, true
	}
	for _, at := range []time.Time{s.First, s.Last, s.Started} {
		excused = excused || at.After(now.Add(skew))
	}
	extend := func(until time.Time) {
		sig.NotBefore, excused = latest(sig.NotBefore, until), true
	}

	due, run := s.Deadline(was), s.runDeadline(time.Duration(t.MaxRun))
	if allowed < was && due.After(now) {
		extend(now.Add(allowed))
	}
	// missed excuses the time from..to, in which a ping may have got lost for good.
	missed := func(from, to time.Time) {
		if !s.Started.IsZero() && (run.IsZero() || run.After(from)) {
			sig.ForgetRun, excused = true, true
		}
		// A run may end a little earlier than the last one: as much as it may be late. After an excuse, nobody
		// knows when the next one is due.
		unknown := due.Equal(s.NotBefore)
		if due.After(from) && (unknown || due.Add(-2*time.Duration(t.Grace)).Before(to)) {
			extend(to.Add(allowed))
		}
	}
	if checked.IsZero() {
		return sig, excused
	}
	window, ended := config.InMaintenance(windows, t.ID, checked)
	ended = ended && !now.Before(window.End.Time)
	switch gap := now.Sub(checked); {
	case gap > Deaf && ended:
		missed(window.Start.Time, now) // one after the other, without a check in between
	case gap > Deaf:
		missed(checked, now)
	case ended:
		missed(window.Start.Time, window.End.Time)
	}
	if ended && s.Failed && !s.Last.Before(window.Start.Time) && s.Last.Before(window.End.Time) {
		sig.ForgetFailure, excused = true, true
	}
	if began {
		until := now.Add(min(settle, allowed))
		if (due.After(checked) && due.Before(until)) || (run.After(checked) && run.Before(until)) {
			extend(until)
		}
	}
	return sig, excused
}
