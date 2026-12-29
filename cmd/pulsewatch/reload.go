package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"reflect"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/cluster"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/heartbeat"
	"github.com/Gallileee/pulsewatch/internal/incident"
	"github.com/Gallileee/pulsewatch/internal/metrics"
	"github.com/Gallileee/pulsewatch/internal/monitor"
	"github.com/Gallileee/pulsewatch/internal/notify"
	"github.com/Gallileee/pulsewatch/internal/store"
	"github.com/Gallileee/pulsewatch/internal/web"
)

// runner keeps one config running and swaps it for a reloaded one. What outlives a reload is
// shared: the history and incidents (store), the metric counters, the alert dispatcher, the
// web server and its live-update broker. Only the monitor, which is built from the config, is
// replaced.
type runner struct {
	cfg        *config.Config
	store      *store.Store
	metrics    *metrics.Metrics
	dispatcher *notify.Dispatcher
	site       *web.Server
	broker     *monitor.Broker
	clock      clock.Clock
	log        *slog.Logger
	cluster    *cluster.Cluster // nil when this Pulsewatch is alone

	// watching is mon for the web server's goroutines.
	watching atomic.Pointer[monitor.Monitor]
	dataFile string // to save pings to at once; "" for none

	mon    *monitor.Monitor
	cancel context.CancelFunc
	done   chan struct{}
}

// newRunner wires cfg up. It returns an error, and starts nothing, when a target can't be
// checked as configured.
//
// With a cluster, the history isn't this node's alone: what is forgotten is agreed on, too.
func newRunner(cfg *config.Config, st *store.Store, cl *cluster.Cluster, version string, clk clock.Clock, log *slog.Logger) (*runner, error) {
	checkers, err := checkersFor(cfg)
	if err != nil {
		return nil, err
	}
	var closed []incident.Incident
	if cl == nil {
		closed = st.Forget(targetIDs(cfg), clk.Now())
	}
	r := &runner{
		cluster: cl,
		cfg:     cfg, store: st, metrics: metrics.New(version, described(cfg)),
		dispatcher: &notify.Dispatcher{Log: log, Notifiers: notifiersFor(cfg)},
		broker:     monitor.NewBroker(), clock: clk, log: log,
	}
	if cl == nil {
		r.dataFile = cfg.DataFile
	}
	r.mon = r.monitorFor(cfg, checkers)
	if cl == nil {
		r.mon.Began()
	}
	r.site = &web.Server{
		Title: cfg.Title, PublicURL: cfg.PublicURL, Targets: cfg.Targets, Maintenance: cfg.Maintenance, Store: st,
		Metrics: r.metrics, Broker: r.broker, Clock: clk, Log: log, Ping: r.ping,
	}
	if cl != nil {
		r.site.Cluster = cl
	}
	r.logClosed(closed)
	return r, nil
}

func (r *runner) monitorFor(cfg *config.Config, checkers []check.Checker) *monitor.Monitor {
	mon := monitor.New(cfg, checkers, r.store, r.metrics, r.dispatcher, r.clock, r.log)
	mon.Broker = r.broker // open event streams carry on across reloads
	if r.cluster != nil {
		r.cluster.Use(mon, r.dispatcher.Notifiers, cfg.Alerts)
	}
	r.watching.Store(mon)
	return mon
}

// ping records what a job said. The job is only told so once it is on the disk: it won't say it again, and
// after a crash its silence would look like an outage.
func (r *runner) ping(ctx context.Context, target string, s heartbeat.Signal) error {
	if r.cluster != nil {
		return r.cluster.Ping(ctx, target, s)
	}
	s.At = r.clock.Now().Round(0)
	r.store.Signal(target, s)
	defer r.watching.Load().Poke(target)
	if r.dataFile != "" {
		if err := r.store.SaveChanges(r.dataFile); err != nil {
			return fmt.Errorf("saving the history: %w", err)
		}
	}
	return nil
}

// serve runs the monitor until ctx is done, and reloads the config from load each time
// something arrives on reloads (SIGHUP; nil never reloads). A config that doesn't load is
// logged and the running one stays. It returns when the monitor has stopped.
func (r *runner) serve(ctx context.Context, reloads <-chan os.Signal, load func() (*config.Config, error)) {
	r.start(ctx)
	defer r.stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-reloads:
			r.log.Info("SIGHUP: reloading the config")
			if err := r.reloadFrom(ctx, load); err != nil {
				r.log.Error("config not reloaded, the running one stays", "error", err)
			}
		}
	}
}

// start runs the monitor in the background until ctx is done or stop is called.
func (r *runner) start(ctx context.Context) {
	ctx, r.cancel = context.WithCancel(ctx)
	r.done = make(chan struct{})
	go func(mon *monitor.Monitor, done chan struct{}) {
		mon.Run(ctx)
		close(done)
	}(r.mon, r.done)
}

// stop stops the monitor and waits for it. A check that was running is dropped unrecorded, as
// on shutdown.
func (r *runner) stop() {
	r.cancel()
	<-r.done
}

// reload switches the running monitor to next, which must be a parsed, valid config. If a
// target can't be checked as configured, it returns the error and the old config keeps
// running. Changes to listen and data_file are reported and left for a restart. ctx is what
// the new monitor runs under. Only serve calls it, so one goroutine owns the monitor.
func (r *runner) reload(ctx context.Context, next *config.Config) error {
	if next.Listen != r.cfg.Listen {
		r.log.Warn("listen changed: restart Pulsewatch to use it", "listen", r.cfg.Listen, "in_config", next.Listen)
		next.Listen = r.cfg.Listen
	}
	if next.DataFile != r.cfg.DataFile && r.cluster == nil {
		r.log.Warn("data_file changed: restart Pulsewatch to use it", "data_file", r.cfg.DataFile, "in_config", next.DataFile)
		next.DataFile = r.cfg.DataFile
	}
	if !reflect.DeepEqual(next.Cluster, r.cfg.Cluster) {
		r.log.Warn("cluster changed: restart Pulsewatch to use it")
		next.Cluster = r.cfg.Cluster
	}
	checkers, err := checkersFor(next)
	if err != nil {
		return err
	}
	added, removed := targetChanges(r.cfg.Targets, next.Targets)

	// Stop first: the trackers' state in the store is final, and nothing sends alerts while
	// the notifiers change.
	r.stop()
	if r.cluster == nil {
		r.logClosed(r.store.Forget(targetIDs(next), r.clock.Now()))
	}
	r.metrics.SetTargets(described(next))
	r.dispatcher.Notifiers = notifiersFor(next)
	r.mon = r.monitorFor(next, checkers) // picks up the failure streaks and open incidents
	r.site.Update(next.Title, next.PublicURL, next.Targets, next.Maintenance)
	r.cfg = next
	r.start(ctx)
	r.log.Info("config reloaded", "targets", len(next.Targets), "added", added, "removed", removed,
		"alerts", len(next.Alerts), "maintenance", len(next.Maintenance))
	return nil
}

// reloadSignal returns a channel that gets SIGHUP, and a function that stops it. Windows has
// no SIGHUP: there, nothing arrives and the config only changes with a restart.
func reloadSignal() (<-chan os.Signal, func()) {
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	return hup, func() { signal.Stop(hup) }
}

func (r *runner) reloadFrom(ctx context.Context, load func() (*config.Config, error)) error {
	next, err := load()
	if err != nil {
		return err
	}
	return r.reload(ctx, next)
}

// logClosed says which open incidents were closed because their target left the config. No
// alert goes out: whoever removed the target knows, and "back up" would be untrue.
func (r *runner) logClosed(closed []incident.Incident) {
	for _, inc := range closed {
		r.log.Warn("target removed from the config: its open incident is closed",
			"target", inc.TargetID, "incident", inc.ID, "down_since", inc.Started)
	}
}

func checkersFor(cfg *config.Config) ([]check.Checker, error) {
	checkers := make([]check.Checker, len(cfg.Targets))
	for i, t := range cfg.Targets {
		if t.Type == config.TypeHeartbeat {
			continue // it calls by itself
		}
		var err error
		if checkers[i], err = check.New(t, check.Options{}); err != nil {
			return nil, fmt.Errorf("target %q: %w", t.Name, err)
		}
	}
	return checkers, nil
}

func notifiersFor(cfg *config.Config) []notify.Notifier {
	var notifiers []notify.Notifier
	for _, a := range cfg.Alerts {
		notifiers = append(notifiers, notify.FromConfig(a))
	}
	return notifiers
}

func targetIDs(cfg *config.Config) []string {
	ids := make([]string, len(cfg.Targets))
	for i, t := range cfg.Targets {
		ids[i] = t.ID
	}
	return ids
}

func described(cfg *config.Config) []metrics.Target {
	targets := make([]metrics.Target, len(cfg.Targets))
	for i, t := range cfg.Targets {
		targets[i] = metrics.Target{ID: t.ID, Name: t.Name, Type: t.Type, Interval: time.Duration(t.Interval)}
	}
	return targets
}

// targetChanges names the targets a reload adds and removes (by ID: a renamed target is
// removed and added, and starts a new history).
func targetChanges(old, next []config.Target) (added, removed []string) {
	has := func(targets []config.Target, id string) bool {
		return slices.ContainsFunc(targets, func(t config.Target) bool { return t.ID == id })
	}
	for _, t := range next {
		if !has(old, t.ID) {
			added = append(added, t.Name)
		}
	}
	for _, t := range old {
		if !has(next, t.ID) {
			removed = append(removed, t.Name)
		}
	}
	return added, removed
}
