// Package store keeps the check history: the latest checks of each target, hourly totals for
// 90 days (uptime and latency), and the incidents. It lives in memory and is saved to a JSON
// file, so a restart keeps the history.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/heartbeat"
	"github.com/Gallileee/pulsewatch/internal/incident"
	"github.com/Gallileee/pulsewatch/internal/notify"
)

// Limits.
const (
	RecentChecks = 60                  // checks kept one by one per target
	Retention    = 90 * 24 * time.Hour // how long the hourly totals are kept
	MaxIncidents = 200
	fileVersion  = 1
)

// Point is one recent check, for the latency chart.
type Point struct {
	At        time.Time    `json:"at"`
	Status    check.Status `json:"status"`
	LatencyMs float64      `json:"latency_ms"`
}

// Hour is the totals of one target's checks in one hour (UTC).
type Hour struct {
	Start     int64   `json:"start"` // Unix seconds, a whole hour
	Checks    int     `json:"checks"`
	Up        int     `json:"up"`
	Degraded  int     `json:"degraded"`
	LatencyMs float64 `json:"latency_ms"` // the sum
	// Maintenance counts the failed checks during planned maintenance; they aren't in Checks,
	// so they don't count against the uptime.
	Maintenance int `json:"maintenance,omitempty"`
	// Latencies are the good checks' response times, kept for LatencyRetention.
	Latencies Latencies `json:"latencies,omitempty"`
}

// Good is the number of checks that weren't down.
func (h Hour) Good() int { return h.Up + h.Degraded }

// Series is one target's history.
type Series struct {
	Last   *check.Result `json:"last,omitempty"`
	Recent []Point       `json:"recent"`
	Hours  []Hour        `json:"hours"` // oldest first
	// revision is the store's when this series last changed.
	revision uint64
	// unsaved is the number of checks since the last save, unsavedFrom the hour of the first.
	unsaved     int
	unsavedFrom int64
}

// Store holds every target's history.
type Store struct {
	mu        sync.RWMutex
	series    map[string]*Series
	incidents []incident.Incident // oldest first
	trackers  map[string]incident.State
	announced []notify.Window
	// heartbeats is what the jobs that call Pulsewatch said, by target.
	heartbeats map[string]heartbeat.State
	revision   uint64

	saving           sync.Mutex // one save at a time; taken before mu
	journal          string     // the ID of the journal that SaveChanges adds to; "" for none
	lines            int        // in it
	unsavedIncidents map[string]bool
}

// Revision grows with every change of the checks or the incidents, so what was made from them can
// be kept until then. Read it before the data.
func (s *Store) Revision() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.revision
}

// TargetRevision is the store's revision when the target was last checked, 0 if never. No two
// checks share one, also when a target is forgotten and comes back.
func (s *Store) TargetRevision(id string) uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if sr := s.series[id]; sr != nil {
		return sr.revision
	}
	return 0
}

// New returns an empty store.
func New() *Store {
	return &Store{series: map[string]*Series{}, trackers: map[string]incident.State{}, heartbeats: map[string]heartbeat.State{}, unsavedIncidents: map[string]bool{}}
}

// Signal applies what a job said, or an excuse for it.
func (s *Store) Signal(id string, sig heartbeat.Signal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision++
	s.heartbeats[id] = s.heartbeats[id].Apply(sig)
}

// HasHeartbeats is whether any job ever called.
func (s *Store) HasHeartbeats() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.heartbeats) > 0
}

// HasSchedules is whether any job was judged by a schedule since its last call.
func (s *Store) HasSchedules() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, h := range s.heartbeats {
		if h.Excuses.Scheduled() {
			return true
		}
	}
	return false
}

// Heartbeat is what is known of a job; the zero State if it never called.
func (s *Store) Heartbeat(id string) heartbeat.State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.heartbeats[id]
}

// SetTracker keeps a target's incident tracker state.
func (s *Store) SetTracker(id string, state incident.State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trackers[id] = state
}

// Tracker is a target's saved incident tracker state.
func (s *Store) Tracker(id string) (incident.State, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state, ok := s.trackers[id]
	return state, ok
}

// Announced are the maintenance times whose start was announced and whose end wasn't yet.
func (s *Store) Announced() []notify.Window {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.announced)
}

// SetAnnounced replaces them.
func (s *Store) SetAnnounced(windows []notify.Window) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.announced = slices.Clone(windows)
}

// Record adds a check.
func (s *Store) Record(r check.Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sr := s.series[r.TargetID]
	if sr == nil {
		sr = &Series{}
		s.series[r.TargetID] = sr
	}
	if sr.Last != nil && r.At.Before(sr.Last.At) {
		return // older than what we have: a clock jump; ignore it
	}
	s.revision++
	sr.revision = s.revision
	last := r
	sr.Last = &last
	ms := float64(r.Latency) / float64(time.Millisecond)
	sr.addRecent(Point{At: r.At, Status: r.Status, LatencyMs: ms})
	start := r.At.UTC().Truncate(time.Hour).Unix()
	h := sr.hour(start)
	if sr.unsaved == 0 {
		sr.unsavedFrom = start
	}
	sr.unsaved++
	switch r.Status {
	case check.Maintenance:
		h.Maintenance++
	case check.Up:
		h.Up++
	case check.Degraded:
		h.Degraded++
	}
	if r.Status != check.Maintenance && r.Status != check.Pending {
		h.Checks++
		h.LatencyMs += ms
	}
	if (r.Status == check.Up || r.Status == check.Degraded) && !r.Heartbeat {
		if h.Latencies == nil {
			h.Latencies = Latencies{}
		}
		h.Latencies.add(ms)
	}
	sr.prune()
}

func (sr *Series) addRecent(points ...Point) {
	sr.Recent = append(sr.Recent, points...)
	if len(sr.Recent) > RecentChecks {
		sr.Recent = slices.Clone(sr.Recent[len(sr.Recent)-RecentChecks:])
	}
}

// hour is the totals of the hour that starts at start, the latest one or a new one after it.
func (sr *Series) hour(start int64) *Hour {
	if n := len(sr.Hours); n == 0 || sr.Hours[n-1].Start != start {
		sr.Hours = append(sr.Hours, Hour{Start: start})
		sr.dropLatencies(time.Unix(start, 0).Add(-LatencyRetention).Unix())
	}
	return &sr.Hours[len(sr.Hours)-1]
}

// prune forgets the hours that ended before the retention.
func (sr *Series) prune() {
	cutoff := sr.Last.At.Add(-Retention).Unix()
	drop := 0
	for drop < len(sr.Hours) && sr.Hours[drop].Start+3600 <= cutoff {
		drop++
	}
	if drop > 0 {
		sr.Hours = slices.Clone(sr.Hours[drop:])
	}
}

// Last is the target's latest check.
func (s *Store) Last(id string) (check.Result, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if sr := s.series[id]; sr != nil && sr.Last != nil {
		return *sr.Last, true
	}
	return check.Result{}, false
}

// Recent is the target's latest checks, oldest first.
func (s *Store) Recent(id string) []Point {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if sr := s.series[id]; sr != nil {
		return slices.Clone(sr.Recent)
	}
	return nil
}

// Uptime is the share of good checks in the hours that overlap the window ending at now, and
// the number of checks; with no checks the share is -1. It counts whole hours, so a window of
// 24h may include up to one more hour.
func (s *Store) Uptime(id string, window time.Duration, now time.Time) (float64, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sr := s.series[id]
	if sr == nil {
		return -1, 0
	}
	from := now.Add(-window).UTC().Truncate(time.Hour).Unix()
	checks, good := 0, 0
	for _, h := range sr.Hours {
		if h.Start >= from && h.Start <= now.Unix() {
			checks += h.Checks
			good += h.Good()
		}
	}
	if checks == 0 {
		return -1, 0
	}
	return float64(good) / float64(checks), checks
}

// Day is one day's totals (UTC).
type Day struct {
	Date   time.Time // midnight UTC
	Checks int
	Good   int
	// Maintenance is the failed checks during planned maintenance (not in Checks).
	Maintenance int
}

// Uptime is the share of good checks, or -1 with none.
func (d Day) Uptime() float64 {
	if d.Checks == 0 {
		return -1
	}
	return float64(d.Good) / float64(d.Checks)
}

// Days is the totals of the last n days (UTC), oldest first, the last one being today.
func (s *Store) Days(id string, n int, now time.Time) []Day {
	s.mu.RLock()
	defer s.mu.RUnlock()
	today := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	days := make([]Day, n)
	for i := range days {
		days[i].Date = today.AddDate(0, 0, i-n+1)
	}
	sr := s.series[id]
	if sr == nil {
		return days
	}
	first := days[0].Date.Unix()
	for _, h := range sr.Hours {
		if h.Start < first {
			continue
		}
		i := int((h.Start - first) / 86400)
		if i >= n {
			continue
		}
		days[i].Checks += h.Checks
		days[i].Good += h.Good()
		days[i].Maintenance += h.Maintenance
	}
	return days
}

// SaveIncident adds an incident, or replaces the one with its ID.
func (s *Store) SaveIncident(inc incident.Incident) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision++
	s.unsavedIncidents[inc.ID] = true
	s.saveIncident(inc)
}

func (s *Store) saveIncident(inc incident.Incident) {
	if i := slices.IndexFunc(s.incidents, func(x incident.Incident) bool { return x.ID == inc.ID }); i >= 0 {
		s.incidents[i] = inc
		return
	}
	s.incidents = append(s.incidents, inc)
	if len(s.incidents) > MaxIncidents {
		s.incidents = slices.Clone(s.incidents[len(s.incidents)-MaxIncidents:])
	}
}

// Incidents is every incident, newest first.
func (s *Store) Incidents() []incident.Incident {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := slices.Clone(s.incidents)
	slices.Reverse(out)
	return out
}

// OpenIncident is the target's incident that is still going on, if any.
func (s *Store) OpenIncident(id string) (incident.Incident, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := len(s.incidents) - 1; i >= 0; i-- {
		if inc := s.incidents[i]; inc.TargetID == id && inc.Open() {
			return inc, true
		}
	}
	return incident.Incident{}, false
}

// Forget drops the history of targets that aren't in keep (removed from the config). Their
// incidents stay in the history, and one still open is closed at now as removed, since no
// check will ever resolve it. It returns the incidents it closed.
func (s *Store) Forget(keep []string, now time.Time) []incident.Incident {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision++
	s.journal = "" // it only adds
	for id := range s.series {
		if !slices.Contains(keep, id) {
			delete(s.series, id)
		}
	}
	for id := range s.trackers {
		if !slices.Contains(keep, id) {
			delete(s.trackers, id)
		}
	}
	for id := range s.heartbeats {
		if !slices.Contains(keep, id) {
			delete(s.heartbeats, id)
		}
	}
	var closed []incident.Incident
	for i := range s.incidents {
		inc := &s.incidents[i]
		if inc.Open() && !slices.Contains(keep, inc.TargetID) {
			at := now
			if at.Before(inc.Started) {
				at = inc.Started // a clock that went back: never a negative duration
			}
			inc.Resolved, inc.Removed = &at, true
			closed = append(closed, *inc)
		}
	}
	return closed
}

type file struct {
	Version   int                       `json:"version"`
	Series    map[string]*Series        `json:"series"`
	Incidents []incident.Incident       `json:"incidents"`
	Trackers  map[string]incident.State `json:"trackers,omitempty"`
	Announced []notify.Window           `json:"announced,omitempty"`
	// Heartbeats aren't known to versions up to v0.13.0, which drop them.
	Heartbeats map[string]heartbeat.State `json:"heartbeats,omitempty"`
	// Journal is the ID of the journal that belongs to this file (see SaveChanges).
	Journal string `json:"journal,omitempty"`
}

// Save writes the store to path: to a temporary file first, then renamed, so a crash while
// writing leaves the old file. Then path alone has everything: no journal is left.
func (s *Store) Save(path string) error {
	s.saving.Lock()
	defer s.saving.Unlock()
	return s.save(path, "")
}

// save writes the whole store as the start of a journal. Hold saving.
func (s *Store) save(path, journal string) error {
	s.mu.Lock()
	data, err := json.Marshal(file{Version: fileVersion, Series: s.series, Incidents: s.incidents, Trackers: s.trackers, Announced: s.announced, Heartbeats: s.heartbeats, Journal: journal})
	s.saved(journal, 0)
	s.mu.Unlock()
	if err == nil {
		err = replaceFile(path, data)
	}
	if err != nil {
		s.mu.Lock()
		s.journal = ""
		s.mu.Unlock()
		return err
	}
	_ = os.Remove(JournalPath(path)) // of the file before; if it stays, it isn't used
	return nil
}

func replaceFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // after the rename there is nothing to remove
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ErrNoFile means there was nothing to load: a first start.
var ErrNoFile = errors.New("no saved history")

// Load reads a store saved by Save.
func Load(path string) (*Store, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return New(), ErrNoFile
	}
	if err != nil {
		return nil, err
	}
	s, f, err := decode(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if f.Journal != "" {
		if err := s.replay(JournalPath(path), f.Journal); err != nil {
			return nil, err
		}
	}
	s.finish()
	return s, nil
}

// Encode is the whole store as a file has it.
func (s *Store) Encode() ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return json.Marshal(file{Version: fileVersion, Series: s.series, Incidents: s.incidents, Trackers: s.trackers, Announced: s.announced, Heartbeats: s.heartbeats})
}

// Replace puts what Encode gave in place of everything in the store.
func (s *Store) Replace(data []byte) error {
	next, _, err := decode(data)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next.revision = s.revision + 1 // it only grows
	next.finish()
	s.series, s.incidents, s.trackers, s.announced, s.revision = next.series, next.incidents, next.trackers, next.announced, next.revision
	s.heartbeats = next.heartbeats
	s.journal = ""
	return nil
}

// IDs are the targets it knows something about.
func (s *Store) IDs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := slices.Collect(maps.Keys(s.series))
	for id := range s.trackers {
		ids = append(ids, id)
	}
	for id := range s.heartbeats {
		ids = append(ids, id)
	}
	for _, inc := range s.incidents {
		if inc.Open() {
			ids = append(ids, inc.TargetID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func decode(data []byte) (*Store, file, error) {
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, f, err
	}
	if f.Version != fileVersion {
		return nil, f, fmt.Errorf("version %d, this build reads version %d", f.Version, fileVersion)
	}
	s := New()
	for id, sr := range f.Series {
		if sr != nil {
			s.series[id] = sr
		}
	}
	for id, state := range f.Trackers {
		s.trackers[id] = state
	}
	for id, state := range f.Heartbeats {
		s.heartbeats[id] = state
	}
	s.incidents = f.Incidents
	s.announced = f.Announced
	return s, f, nil
}

// finish makes a store that was read ready for use.
func (s *Store) finish() {
	for _, sr := range s.series {
		s.revision++
		sr.revision = s.revision
	}
	s.clean()
}

// clean makes the loaded messages publishable (versions up to v0.9.0 saved errors with the whole
// URL in them) and drops response times that can't be.
func (s *Store) clean() {
	incident := func(i *incident.Incident) {
		i.Cause, i.LastMessage = check.Public(i.Cause), check.Public(i.LastMessage)
	}
	for _, sr := range s.series {
		if sr.Last != nil {
			sr.Last.Message = check.Public(sr.Last.Message)
		}
		for _, h := range sr.Hours {
			h.Latencies.clean()
		}
	}
	for i := range s.incidents {
		incident(&s.incidents[i])
	}
	for _, state := range s.trackers {
		if state.FirstFailure != nil {
			state.FirstFailure.Message = check.Public(state.FirstFailure.Message)
		}
		if state.Current != nil {
			incident(state.Current)
		}
	}
}
