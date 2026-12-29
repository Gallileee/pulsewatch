// Package monitor runs the checks on schedule and passes each result on: to the store, the
// metrics, the incident trackers, the alerts and whoever is listening for live updates.
package monitor

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/heartbeat"
	"github.com/Gallileee/pulsewatch/internal/incident"
	"github.com/Gallileee/pulsewatch/internal/metrics"
	"github.com/Gallileee/pulsewatch/internal/notify"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// Target is a configured target with its checker (nil for a heartbeat: nothing is asked).
type Target struct {
	Config  config.Target
	Checker check.Checker
}

// Verdict is a check's result and all that decides what follows from it. In a cluster it goes through
// the replicated log, so every node does the same with it, whatever its own config and clock say.
type Verdict struct {
	Result check.Result `json:"result"`
	Name   string       `json:"name"`
	// Open and Resolve are how many checks in a row open an incident and resolve it.
	Open    int `json:"open"`
	Resolve int `json:"resolve"`
	// Maintenance is the title of the window the target is in; Planned says that it is in one.
	Planned     bool   `json:"planned,omitempty"`
	Maintenance string `json:"maintenance,omitempty"`
	// Windows are those going on now that are to be announced.
	Now     time.Time       `json:"now"`
	Windows []notify.Window `json:"windows,omitempty"`
	// Replayed: it happened a while ago and is only being caught up with. The history gets it; the log,
	// the counters and the open pages don't.
	Replayed bool `json:"-"`
}

// Alerter sends alerts (notify.Dispatcher is one).
type Alerter interface {
	Send(a notify.Alert)
}

// Monitor runs the checks.
type Monitor struct {
	Targets   []*Target
	Store     *store.Store
	Metrics   *metrics.Metrics
	Broker    *Broker
	Alerter   Alerter
	Clock     clock.Clock
	Log       *slog.Logger
	PublicURL string
	// Maintenance is the planned downtime: failures during it open no incident.
	Maintenance []config.Maintenance
	// Share, if set, gets the results instead of the store: a cluster decides what they mean, and
	// calls Accept with its verdict.
	Share func(t config.Target, r check.Result)
	// Align, if set, is the clock by whose whole intervals the checks start, so that nodes that
	// share it check a target at the same time.
	Align      func() time.Time
	incidents  config.Incident
	concurrent chan struct{}
	once       bool // RunOnce: no details in the log
	// announcing lets one check at a time compare the windows with what was announced.
	announcing sync.Mutex
	// pokes wake the loops of the heartbeats when a ping came.
	pokes map[string]chan struct{}
}

// New makes a monitor; checkers holds one checker per target, in the config's order.
func New(cfg *config.Config, checkers []check.Checker, st *store.Store, m *metrics.Metrics, alerter Alerter, clk clock.Clock, log *slog.Logger) *Monitor {
	mon := &Monitor{
		Store: st, Metrics: m, Broker: NewBroker(), Alerter: alerter, Clock: clk, Log: log,
		PublicURL: cfg.PublicURL, Maintenance: cfg.Maintenance, incidents: cfg.Incidents, concurrent: make(chan struct{}, cfg.MaxConcurrent),
		pokes: map[string]chan struct{}{},
	}
	for i, t := range cfg.Targets {
		if mon.tracker(t.ID, t.Name, cfg.Incidents.FailuresToOpen, cfg.Incidents.SuccessesToResolve).Current() != nil {
			m.SetIncident(t.ID, true)
		}
		if t.Type == config.TypeHeartbeat {
			mon.pokes[t.ID] = make(chan struct{}, 1)
		}
		mon.Targets = append(mon.Targets, &Target{Config: t, Checker: checkers[i]})
	}
	return mon
}

// Refresh sets what the metrics say about incidents from the store, after it was replaced.
func (m *Monitor) Refresh() {
	for _, t := range m.Targets {
		_, open := m.Store.OpenIncident(t.Config.ID)
		m.Metrics.SetIncident(t.Config.ID, open)
	}
}

// tracker carries on where the store says: the failure streak, the open incident.
func (m *Monitor) tracker(id, name string, open, resolve int) *incident.Tracker {
	tracker := incident.NewTracker(id, name, open, resolve)
	if state, ok := m.Store.Tracker(id); ok {
		tracker.Restore(state)
	} else if open, ok := m.Store.OpenIncident(id); ok {
		tracker.Resume(open) // it was down when we stopped: a recovery should close it
	}
	return tracker
}

// Run checks every target at its interval until ctx is done. The targets start spread over
// their interval instead of all at once.
func (m *Monitor) Run(ctx context.Context) {
	m.Metrics.Watching(m.Clock.Now()) // from now on, a target with no check is overdue in time
	var wg sync.WaitGroup
	for i, t := range m.Targets {
		offset := time.Duration(t.Config.Interval) * time.Duration(i) / time.Duration(len(m.Targets))
		if t.Config.Type == config.TypeHeartbeat {
			if m.Share != nil {
				continue // the cluster judges it: the nodes have nothing of their own to say
			}
			offset = 0 // it costs nobody anything
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.loop(ctx, t, offset)
		}()
	}
	wg.Wait()
}

// RunOnce checks every target once (as many at a time as the limit allows) and returns when
// all are done: for running from a scheduler such as cron or GitHub Actions, whose log may be
// public, so it doesn't name hosts and addresses.
func (m *Monitor) RunOnce(ctx context.Context) {
	m.once = true
	var wg sync.WaitGroup
	for _, t := range m.Targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.CheckOnce(ctx, t)
		}()
	}
	wg.Wait()
}

func (m *Monitor) loop(ctx context.Context, t *Target, offset time.Duration) {
	interval := time.Duration(t.Config.Interval)
	pause := func() time.Duration { return interval }
	if m.Align != nil {
		pause = func() time.Duration { return untilNext(m.Align(), interval, offset) }
		offset = pause()
	}
	if offset > 0 {
		select {
		case <-ctx.Done():
			return
		case <-m.Clock.After(offset):
		}
	}
	for {
		m.CheckOnce(ctx, t)
		select {
		case <-ctx.Done():
			return
		case <-m.Clock.After(pause()):
		case <-m.pokes[t.Config.ID]:
		}
	}
}

// Poke judges a heartbeat now: a ping came.
func (m *Monitor) Poke(id string) {
	select {
	case m.pokes[id] <- struct{}{}:
	default: // it is about to be, or it isn't a heartbeat of this config
	}
}

// Heartbeat judges a job by what it said, after Excuse. The excuse, if there is one, isn't in the store
// yet; the verdict counts on it.
func (m *Monitor) Heartbeat(t config.Target, now time.Time, began bool) (heartbeat.Signal, bool, Verdict) {
	now = now.Round(0) // by the clock on the wall: the running one stands still while a machine sleeps
	state := m.Store.Heartbeat(t.ID)
	checked, _ := m.Store.Last(t.ID)
	excuse, excused := heartbeat.Excuse(t, state, m.Maintenance, checked.At, now, began)
	if excused {
		state = state.Apply(excuse)
	}
	return excuse, excused, m.Judge(t, heartbeat.Judge(t, state, now), now)
}

// Began excuses the heartbeats for the time while Pulsewatch wasn't there. Call it once, before any ping
// can come.
func (m *Monitor) Began() {
	for _, t := range m.Targets {
		if t.Config.Type != config.TypeHeartbeat {
			continue
		}
		if excuse, excused, _ := m.Heartbeat(t.Config, m.Clock.Now(), true); excused {
			m.Store.Signal(t.Config.ID, excuse)
		}
	}
}

func (m *Monitor) judgeHeartbeat(t config.Target) {
	excuse, excused, verdict := m.Heartbeat(t, m.Clock.Now(), false)
	if excused {
		m.Store.Signal(t.ID, excuse)
	}
	m.Accept(verdict)
}

// untilNext is how long it is from now to the next whole interval plus offset. One that is just about
// to come is skipped: a timer that went off a little early would check twice.
func untilNext(now time.Time, interval, offset time.Duration) time.Duration {
	since := time.Duration(now.Add(-offset).UnixNano() % int64(interval))
	if left := interval - since; left > interval/10 {
		return left
	}
	return 2*interval - since
}

// CheckOnce checks one target now (waiting for a free slot) and passes the result on.
func (m *Monitor) CheckOnce(ctx context.Context, t *Target) {
	if t.Config.Type == config.TypeHeartbeat {
		m.judgeHeartbeat(t.Config)
		return
	}
	select {
	case m.concurrent <- struct{}{}:
	case <-ctx.Done():
		return
	}
	r := t.Checker.Check(ctx)
	<-m.concurrent
	if ctx.Err() != nil {
		return // stopped while checking: the result says nothing about the target
	}
	r.TargetID = t.Config.ID
	if m.Share != nil {
		m.Share(t.Config, r)
		return
	}
	m.Accept(m.Judge(t.Config, r, m.Clock.Now()))
}

// Judge adds to a result what this node's config says about it. now is after the check.
func (m *Monitor) Judge(t config.Target, r check.Result, now time.Time) Verdict {
	window, planned := config.InMaintenance(m.Maintenance, t.ID, r.At)
	if planned && r.Status == check.Down {
		r.Status = check.Maintenance
	}
	v := Verdict{Result: r, Name: t.Name, Open: m.incidents.FailuresToOpen, Resolve: m.incidents.SuccessesToResolve,
		Planned: planned, Maintenance: window.Title, Now: now}
	if t.Type == config.TypeHeartbeat {
		// Counting in a row is for hiccups of a network. A job that is late had its grace already, and one
		// that failed says so once.
		v.Open, v.Resolve = 1, 1
	}
	for _, w := range m.Maintenance {
		if one, ok := w.At(v.Now); ok && w.Notify {
			v.Windows = append(v.Windows, notify.Window{Title: one.Title, Start: one.Start.Time, End: one.End.Time, Targets: one.Targets, Note: one.Note})
		}
	}
	return v
}

// Accept records a verdict and does what follows from it: incidents, alerts, metrics, live updates.
// It depends only on the verdict and the store.
func (m *Monitor) Accept(v Verdict) {
	m.announce(v.Now, v.Windows)
	r, id := v.Result, v.Result.TargetID
	m.Store.Record(r)
	if !v.Replayed {
		m.Metrics.Observe(r)
		m.Metrics.SetMaintenance(id, v.Planned)
		if r.Heartbeat {
			state := m.Store.Heartbeat(id)
			m.Metrics.SetHeartbeat(id, metrics.Heartbeat{LastPing: state.Last, Deadline: state.Deadline(state.Allowed), Run: state.Run})
		}
		defer m.Broker.Publish(Event{TargetID: id, Status: r.Status, At: r.At})
	}
	if r.Status != check.Up && r.Status != check.Pending && m.Log != nil && !v.Replayed {
		line := []any{"target", id, "status", r.Status, "message", r.Message}
		if r.Detail != "" && !m.once {
			line = append(line, "detail", r.Detail)
		}
		m.Log.Info("check", line...)
	}
	if r.Status == check.Pending {
		return // nothing is known: an incident from when it was a target of another type stays open
	}
	if r.Status == check.Maintenance {
		// Planned: the incident tracker doesn't see it, so a failure streak neither grows nor
		// ends, and an incident open from before the window stays open.
		if m.Log != nil && !v.Replayed {
			m.Log.Info("failure during maintenance, no incident", "target", id, "maintenance", v.Maintenance)
		}
		return
	}
	tracker := m.tracker(id, v.Name, v.Open, v.Resolve)
	change := tracker.Observe(r)
	m.Store.SetTracker(id, tracker.State())
	switch {
	case change.Opened != nil:
		m.Store.SaveIncident(*change.Opened)
		m.Metrics.SetIncident(id, true)
		m.alert(notify.KindDown, *change.Opened)
	case change.Resolved != nil:
		m.Store.SaveIncident(*change.Resolved)
		m.Metrics.SetIncident(id, false)
		m.alert(notify.KindRecovered, *change.Resolved)
	case change.Updated != nil:
		m.Store.SaveIncident(*change.Updated)
	}
}

// announce sends an alert when a time of a window with notify has started or ended since the
// last check, so each is announced once: what was announced is kept in the store (and its
// file, for -once runs). now is the time after the check, not its start, so checks finishing out
// of order can't see a window end and start again.
func (m *Monitor) announce(now time.Time, active []notify.Window) {
	m.announcing.Lock()
	defer m.announcing.Unlock()
	announced := m.Store.Announced()
	same := func(a notify.Window) func(notify.Window) bool {
		return func(b notify.Window) bool { return a.Title == b.Title && a.Start.Equal(b.Start) }
	}
	changed := false
	// Over, or taken out of the config (or its notify) while going on: failures count again.
	for _, w := range announced {
		if !slices.ContainsFunc(active, same(w)) {
			if now.Before(w.End) {
				w.End = now // cut short: say when it really ended
			}
			m.announceOne(notify.KindMaintenanceEnded, w)
			changed = true
		}
	}
	for _, w := range active {
		if !slices.ContainsFunc(announced, same(w)) {
			m.announceOne(notify.KindMaintenanceStarted, w)
			changed = true
		}
	}
	if changed {
		m.Store.SetAnnounced(active)
	}
}

func (m *Monitor) announceOne(kind string, w notify.Window) {
	if m.Log != nil {
		m.Log.Info(kind, "maintenance", w.Title, "start", w.Start, "end", w.End)
	}
	if m.Alerter != nil {
		m.Alerter.Send(notify.Alert{Kind: kind, Maintenance: &w, StatusPage: m.PublicURL})
	}
}

func (m *Monitor) alert(kind string, inc incident.Incident) {
	if m.Log != nil {
		m.Log.Warn("incident "+kind, "target", inc.TargetID, "incident", inc.ID, "cause", inc.Cause)
	}
	if m.Alerter != nil {
		m.Alerter.Send(notify.Alert{Kind: kind, Incident: inc, StatusPage: m.PublicURL})
	}
}

// Event says a target was just checked.
type Event struct {
	TargetID string       `json:"target"`
	Status   check.Status `json:"status"`
	At       time.Time    `json:"at"`
}

// Broker passes events to subscribers. A subscriber that doesn't keep up misses events rather
// than holding up the checks.
type Broker struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

// NewBroker makes a broker.
func NewBroker() *Broker { return &Broker{subs: map[chan Event]struct{}{}} }

// Subscribe returns a channel of events and a function that ends the subscription.
func (b *Broker) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 16)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, ch)
			b.mu.Unlock()
		})
	}
}

// Publish sends an event to every subscriber with room for it.
func (b *Broker) Publish(e Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- e:
		default:
		}
	}
}

// Subscribers is how many are listening.
func (b *Broker) Subscribers() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}
