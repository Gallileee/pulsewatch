package store

import (
	"cmp"
	"slices"
	"time"

	"github.com/Gallileee/pulsewatch/internal/incident"
)

// Merge puts an older history (what Encode gave) under this one, at the time at: a cluster takes over
// that of a single Pulsewatch. Where both know something, they add up, and what this store has is the
// newer. An outage that goes on in both is one, since the older one's start.
func (s *Store) Merge(older []byte, at time.Time) error {
	old, _, err := decode(older)
	if err != nil {
		return err
	}
	old.clean()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.journal = "" // it only adds
	s.revision++

	// First the incidents, while it can still be told which targets this store knew already.
	for i := range old.incidents {
		inc := &old.incidents[i]
		if _, known := s.trackers[inc.TargetID]; !inc.Open() || !known {
			continue // over, or it goes on along with its tracker, below
		}
		over := at // when this store first saw the target, up unless the incident it has open began then
		if sr := s.series[inc.TargetID]; sr != nil && len(sr.Recent) > 0 {
			over = sr.Recent[0].At
		}
		if state := s.trackers[inc.TargetID]; state.Current != nil && !state.Current.Started.After(over) {
			inc.Checks += state.Current.Checks
			inc.LastMessage = state.Current.LastMessage
			s.incidents = slices.DeleteFunc(s.incidents, func(x incident.Incident) bool { return x.ID == state.Current.ID })
			current := *inc
			state.Current = &current
			s.trackers[inc.TargetID] = state
			continue
		}
		if over.Before(inc.Started) {
			over = inc.Started
		}
		inc.Resolved = &over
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
	if len(s.series) == 0 && len(s.announced) == 0 {
		s.announced = old.announced
	}
	for id, was := range old.series {
		was.until(at)
		if sr := s.series[id]; sr != nil {
			was.add(sr)
		}
		if was.Last == nil {
			continue // nothing but the future
		}
		was.prune()
		was.dropLatencies(was.Last.At.UTC().Truncate(time.Hour).Add(-LatencyRetention).Unix())
		was.revision = s.revision
		s.series[id] = was
	}
	return nil
}

// until drops what is after at: with a check from the future, those of now would count as old ones.
func (sr *Series) until(at time.Time) {
	sr.Recent = slices.DeleteFunc(sr.Recent, func(p Point) bool { return p.At.After(at) })
	sr.Hours = slices.DeleteFunc(sr.Hours, func(h Hour) bool { return h.Start > at.Unix() })
	if sr.Last != nil && sr.Last.At.After(at) {
		sr.Last = nil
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
