package store

import (
	"cmp"
	"slices"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/incident"
	"github.com/Gallileee/pulsewatch/internal/notify"
)

// Merge puts an older history (what Encode gave) under this one, at the time at: a cluster takes over
// that of a single Pulsewatch. Where both know something, they add up, and what this store has is the
// newer. An outage that goes on in both is one, since the older one's start. It returns the incidents that
// were open there and are over as this store knows: nobody was told yet.
func (s *Store) Merge(older []byte, at time.Time) ([]incident.Incident, error) {
	old, _, err := decode(older)
	if err != nil {
		return nil, err
	}
	old.clean()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.journal = "" // it only adds
	s.revision++

	// First the incidents, while it can still be told what this store knew by itself.
	var ended []incident.Incident
	for i := range old.incidents {
		inc := &old.incidents[i]
		state, known := s.trackers[inc.TargetID]
		if !inc.Open() || !known {
			continue // over, or it goes on along with its tracker, below
		}
		sr := s.series[inc.TargetID]
		switch {
		case state.Current != nil && !sr.upBefore(state.Current.Started):
			inc.Checks += state.Current.Checks
			inc.LastMessage = state.Current.LastMessage
			s.incidents = slices.DeleteFunc(s.incidents, func(x incident.Incident) bool { return x.ID == state.Current.ID })
		case state.Current == nil && state.Failures > 0 && state.FirstFailure != nil && !sr.upBefore(state.FirstFailure.At):
			inc.Checks += state.Failures // too few yet for an incident of its own
			inc.LastMessage = state.FirstFailure.Message
		default:
			over := sr.firstUp(at)
			if over.Before(inc.Started) {
				over = inc.Started
			}
			inc.Resolved = &over
			ended = append(ended, *inc)
			continue
		}
		current := *inc
		state.Current = &current
		s.trackers[inc.TargetID] = state
	}
	for _, inc := range old.incidents {
		if !slices.ContainsFunc(s.incidents, func(x incident.Incident) bool { return x.ID == inc.ID }) {
			s.incidents = append(s.incidents, inc)
		}
	}
	slices.SortStableFunc(s.incidents, func(a, b incident.Incident) int {
		return cmp.Or(a.Started.Compare(b.Started), cmp.Compare(a.ID, b.ID))
	})
	if extra := len(s.incidents) - MaxIncidents; extra > 0 {
		s.incidents = slices.Clone(s.incidents[extra:])
	}

	for id, state := range old.trackers {
		if _, known := s.trackers[id]; !known {
			s.trackers[id] = state
		}
	}
	for id, state := range old.heartbeats {
		if s.heartbeats[id].First.IsZero() { // else the job has called this one since
			s.heartbeats[id] = state
		}
	}
	for _, w := range old.announced { // so its end is announced, and its start isn't again
		if !slices.ContainsFunc(s.announced, func(x notify.Window) bool { return x.Title == w.Title && x.Start.Equal(w.Start) }) {
			s.announced = append(s.announced, w)
		}
	}
	for id, was := range old.series {
		was.until(at)
		if sr := s.series[id]; sr != nil {
			was.add(sr)
		}
		if was.Last == nil || len(was.Hours) == 0 {
			continue // nothing but the future
		}
		was.prune()
		was.dropLatencies(was.Last.At.UTC().Truncate(time.Hour).Add(-LatencyRetention).Unix())
		was.revision = s.revision
		s.series[id] = was
	}
	return ended, nil
}

// upBefore is whether a check before t was good, as far as the hours tell.
func (sr *Series) upBefore(t time.Time) bool {
	return sr != nil && slices.ContainsFunc(sr.Hours, func(h Hour) bool { return h.Good() > 0 && h.Start <= t.Unix() })
}

// firstUp is when the first good check was: exactly while all checks are kept, later on to the hour.
func (sr *Series) firstUp(otherwise time.Time) time.Time {
	if sr == nil {
		return otherwise
	}
	if len(sr.Recent) < RecentChecks {
		for _, p := range sr.Recent {
			if p.Status == check.Up || p.Status == check.Degraded {
				return p.At
			}
		}
		return otherwise
	}
	for _, h := range sr.Hours {
		if h.Good() > 0 {
			return time.Unix(h.Start, 0).UTC()
		}
	}
	return otherwise
}

// until drops what is after at: with a check from the future, those of now would count as old ones. The
// last check stays, as of at: the clock that it had was ahead, but it is the last one.
func (sr *Series) until(at time.Time) {
	sr.Recent = slices.DeleteFunc(sr.Recent, func(p Point) bool { return p.At.After(at) })
	sr.Hours = slices.DeleteFunc(sr.Hours, func(h Hour) bool { return h.Start > at.Unix() })
	if sr.Last != nil && sr.Last.At.After(at) {
		last := *sr.Last
		last.At = at
		sr.Last = &last
	}
}

// add adds a newer series to this one.
func (sr *Series) add(newer *Series) {
	if newer.Last != nil && (sr.Last == nil || !newer.Last.At.Before(sr.Last.At)) {
		sr.Last = newer.Last
	}
	recent := append(sr.Recent, newer.Recent...)
	slices.SortStableFunc(recent, func(a, b Point) int { return a.At.Compare(b.At) })
	sr.Recent = nil
	sr.addRecent(recent...)

	hours := append(sr.Hours, newer.Hours...)
	slices.SortStableFunc(hours, func(a, b Hour) int { return cmp.Compare(a.Start, b.Start) })
	sr.Hours = nil
	for _, h := range hours {
		n := len(sr.Hours)
		if n == 0 || sr.Hours[n-1].Start != h.Start {
			sr.Hours = append(sr.Hours, h)
			continue
		}
		sum := &sr.Hours[n-1]
		sum.Checks += h.Checks
		sum.Up += h.Up
		sum.Degraded += h.Degraded
		sum.Maintenance += h.Maintenance
		sum.LatencyMs += h.LatencyMs
		if sum.Latencies == nil {
			sum.Latencies = Latencies{}
		}
		sum.Latencies.Merge(h.Latencies)
	}
}
