// Command pulsewatch watches websites and services, keeps their uptime history and serves a
// live status page.
//
//	pulsewatch -config pulsewatch.yaml
//	pulsewatch -demo            # a local demo service and a config that watches it
//	pulsewatch -check-config    # list the config's targets, or everything wrong with it
//
// SIGHUP reloads the config file without losing the history or the open incidents.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/cluster"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/demo"
	"github.com/Gallileee/pulsewatch/internal/monitor"
	"github.com/Gallileee/pulsewatch/internal/notify"
	"github.com/Gallileee/pulsewatch/internal/store"
	"github.com/Gallileee/pulsewatch/internal/web"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

// saveEvery is how often the history is written to the data file.
const saveEvery = time.Minute

// demoConfig watches the demo service. ${PULSEWATCH_DEMO_URL} is set to where it runs,
// ${PULSEWATCH_DEMO_HOST} to its host:port.
const demoConfig = `
title: Pulsewatch demo
listen: "127.0.0.1:8090"
incidents:
  failures_to_open: 2
  successes_to_resolve: 2
targets:
  - name: Website
    url: ${PULSEWATCH_DEMO_URL}/ok
    interval: 10s
  - name: Search API
    url: ${PULSEWATCH_DEMO_URL}/slow
    interval: 10s
    degraded_after: 1s
  - name: Payments
    url: ${PULSEWATCH_DEMO_URL}/flaky
    interval: 10s
  - name: Reports
    url: ${PULSEWATCH_DEMO_URL}/outage
    interval: 15s
    expect_body: ok
  - name: Accounts API
    url: ${PULSEWATCH_DEMO_URL}/health
    interval: 10s
    expect_json:
      status: ok
      checks.database.ok: true
      last_backup: {newer_than: 26h}
  - name: Database port
    type: tcp
    host: ${PULSEWATCH_DEMO_HOST}
    interval: 10s
  - name: Nightly backup
    type: heartbeat
    period: 1m
    grace: 30s
    max_run: 1m
    secret: ${PULSEWATCH_DEMO_SECRET}
  - name: Invoice export
    type: heartbeat
    period: 30s
    grace: 15s
    secret: ${PULSEWATCH_DEMO_SECRET}
`

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "pulsewatch:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "pulsewatch.yaml", "the config file")
	demoMode := flag.Bool("demo", false, "run a local demo service and watch it (ignores -config)")
	listen := flag.String("listen", "", "the web server's address (overrides the config)")
	showVersion := flag.Bool("version", false, "print the version")
	once := flag.Bool("once", false, "check every target once, save the history and exit (for cron or GitHub Actions)")
	siteDir := flag.String("site", "", "with -once: write the status page as static files into this directory")
	checkConfig := flag.Bool("check-config", false, "read the config, list its targets or what's wrong with it, and exit")
	flag.Parse()
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q: options start with a dash (see -help)", flag.Arg(0))
	}
	if *showVersion {
		fmt.Println("pulsewatch", version)
		return nil
	}
	if *siteDir != "" && !*once {
		return errors.New("-site works with -once (a running Pulsewatch serves the page itself)")
	}
	if *checkConfig {
		if *demoMode || *once {
			return errors.New("-check-config only reads the config file: leave out -demo and -once")
		}
		return describeConfig(os.Stdout, *configPath)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	check.UserAgent = fmt.Sprintf("pulsewatch/%s (+https://github.com/Gallileee/pulsewatch)", version)

	var cfg *config.Config
	var err error
	if *demoMode {
		baseURL, stop, err := demo.Start()
		if err != nil {
			return fmt.Errorf("starting the demo service: %w", err)
		}
		defer stop()
		if err := os.Setenv("PULSEWATCH_DEMO_URL", baseURL); err != nil {
			return err
		}
		if err := os.Setenv("PULSEWATCH_DEMO_HOST", strings.TrimPrefix(baseURL, "http://")); err != nil {
			return err
		}
		if err := os.Setenv("PULSEWATCH_DEMO_SECRET", rand.Text()); err != nil {
			return err
		}
		cfg, err = config.Parse([]byte(demoConfig))
		if err != nil {
			return err
		}
		cfg.Maintenance = demoMaintenance(time.Now())
		log.Info("demo service running", "url", baseURL)
	} else if cfg, err = config.Load(*configPath); err != nil {
		return err
	}
	if *listen != "" {
		cfg.Listen = *listen
	}

	if *once {
		for _, t := range cfg.Targets {
			if t.Type == config.TypeHeartbeat {
				return fmt.Errorf("target %q is a heartbeat, and -once can't hear pings: watch it with a Pulsewatch that keeps running", t.Name)
			}
		}
	}

	st := store.New()
	var cl *cluster.Cluster
	if cfg.Cluster != nil {
		if *once {
			return errors.New("-once is for a single Pulsewatch: the nodes of a cluster keep running")
		}
		if cl, err = cluster.Open(*cfg.Cluster, st, version, log); err != nil {
			return err
		}
	}
	if cl != nil {
		cl.TakeOver(cfg.DataFile)
	} else if cfg.DataFile != "" {
		loaded, err := store.Load(cfg.DataFile)
		switch {
		case err == nil:
			st = loaded
			log.Info("history loaded", "file", cfg.DataFile)
		case errors.Is(err, store.ErrNoFile):
			log.Info("no history yet, starting fresh", "file", cfg.DataFile)
		default:
			// Keep the unreadable file for a look later, and start fresh.
			aside := fmt.Sprintf("%s.unreadable-%d", cfg.DataFile, time.Now().Unix())
			log.Error("history unreadable, starting fresh", "error", err, "kept_as", aside)
			if err := os.Rename(cfg.DataFile, aside); err != nil {
				return fmt.Errorf("moving the unreadable history aside: %w", err)
			}
			_ = os.Rename(store.JournalPath(cfg.DataFile), store.JournalPath(aside)) // if there is one
		}
	}
	if *demoMode {
		var ids []string
		heartbeats := map[string]bool{}
		for _, t := range cfg.Targets {
			ids = append(ids, t.ID)
			heartbeats[t.ID] = t.Type == config.TypeHeartbeat
		}
		for _, r := range demo.History(ids, "search-api", time.Now()) {
			if heartbeats[r.TargetID] {
				r = check.Result{TargetID: r.TargetID, At: r.At, Status: check.Up, Message: "the last run went well", Heartbeat: true}
			}
			st.Record(r)
		}
	}
	r, err := newRunner(cfg, st, cl, version, clock.Real{}, log)
	if err != nil {
		return err
	}
	if *once {
		return runOnce(r.mon, r.dispatcher, st, r.site, cfg.DataFile, *siteDir, log)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	// SIGHUP reloads the config file (the demo's config isn't a file).
	var reloads <-chan os.Signal
	if !*demoMode {
		var stopReloads func()
		reloads, stopReloads = reloadSignal()
		defer stopReloads()
	}
	load := func() (*config.Config, error) {
		next, err := config.Load(*configPath)
		if err == nil && *listen != "" {
			next.Listen = *listen
		}
		return next, err
	}
	if *demoMode {
		// The demo's jobs, which call this Pulsewatch as a cron job would.
		go demo.Jobs(ctx, "http://"+localAddr(cfg.Listen)+"/ping/", os.Getenv("PULSEWATCH_DEMO_SECRET"))
	}
	return listenAndRun(ctx, r, reloads, load)
}

// describeConfig reads the config file and writes what it would watch. No check runs and no
// file is written, so it can test a change before a reload, or in CI. ${VARIABLE}s must be set.
func describeConfig(w io.Writer, path string) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%s is valid: %s, %s, %s\n", path, web.Count(len(cfg.Targets), "target"),
		web.Count(len(cfg.Alerts), "alert"), web.Count(len(cfg.Maintenance), "maintenance window"))
	if c := cfg.Cluster; c != nil {
		n := len(c.Nodes)
		fmt.Fprintf(w, "node %s of a cluster of %d, which works while %d are there and can agree\n", c.Node, n, n/2+1)
		if cfg.DataFile != "" {
			fmt.Fprintf(w, "the cluster takes over the history in %s, once, if this node has it\n", cfg.DataFile)
		}
	}
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, t := range cfg.Targets {
		if t.Type == config.TypeHeartbeat {
			fmt.Fprintf(table, "  %s\t%s\texpected every %s, up to %s late, at /ping/%s\n", t.Name, t.Type,
				web.Length(time.Duration(t.Period)), web.Length(time.Duration(t.Grace)), t.ID)
			continue
		}
		fmt.Fprintf(table, "  %s\t%s\tevery %s\n", t.Name, t.Type, notify.Duration(time.Duration(t.Interval)))
	}
	return table.Flush()
}

// listenAndRun serves the status page and runs the monitor until ctx is done, then saves the
// history. The address is bound before the first check: a target may be Pulsewatch's own
// /healthz, and when the port is taken (by another Pulsewatch, say) it returns the error
// without having checked, alerted or saved anything.
func listenAndRun(ctx context.Context, r *runner, reloads <-chan os.Signal, load func() (*config.Config, error)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A reload keeps the address and the data file, but replaces r.cfg: read them once, here.
	address, dataFile, log := r.cfg.Listen, r.cfg.DataFile, r.log
	if r.cluster != nil {
		dataFile = "" // the cluster keeps the history; this one is only read
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("web server: %w", err)
	}
	if r.cluster != nil {
		log.Info("node of a cluster", "node", r.cfg.Cluster.Node, "address", r.cfg.Cluster.Listen, "nodes", len(r.cfg.Cluster.Nodes))
	}
	log.Info("status page", "address", "http://"+displayAddr(address), "targets", len(r.cfg.Targets))
	server := &http.Server{
		Handler:           r.site.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	// Connections are already queued by the listener, so one that comes before Serve runs waits.
	serverErr := make(chan error, 1)
	go func() { serverErr <- server.Serve(listener) }()
	monitorDone := make(chan struct{})
	go func() {
		r.serve(ctx, reloads, load)
		close(monitorDone)
	}()
	clusterErr := make(chan error, 1)
	clusterCtx, leave := context.WithCancel(context.WithoutCancel(ctx))
	defer leave()
	if r.cluster != nil {
		go func() { clusterErr <- r.cluster.Run(clusterCtx) }()
	}
	if dataFile != "" {
		if r.store.HasHeartbeats() {
			// What the jobs were excused for at the start: one that crashes within a minute, again and again,
			// would otherwise begin with the same excuse each time.
			if err := r.store.SaveChanges(dataFile); err != nil {
				log.Error("saving the history", "error", err)
			}
		}
		go saveLoop(ctx, r.store, dataFile, log)
	}

	select {
	case <-ctx.Done():
		log.Info("stopping")
	case err := <-serverErr: // only Shutdown, below, ends Serve without an error
		cancel()
		<-monitorDone
		return fmt.Errorf("web server: %w", err)
	case err := <-clusterErr: // it can't take part any more; the others go on without it
		cancel()
		<-monitorDone
		return err
	}
	shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	_ = server.Shutdown(shutdown) // the event streams end when their requests' contexts do
	<-monitorDone
	if r.cluster != nil {
		leave()
		if err := <-clusterErr; err != nil {
			return err
		}
	}
	r.dispatcher.Wait()
	if dataFile != "" {
		if err := r.store.Save(dataFile); err != nil {
			return fmt.Errorf("saving the history: %w", err)
		}
	}
	return nil
}

// runOnce checks every target once, waits for the alerts, saves the history and writes the
// static site. Targets being down isn't an error: the exit code says whether Pulsewatch ran.
func runOnce(mon *monitor.Monitor, dispatcher *notify.Dispatcher, st *store.Store, site *web.Server, dataFile, siteDir string, log *slog.Logger) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	mon.RunOnce(ctx)
	dispatcher.Wait()
	if ctx.Err() != nil {
		return errors.New("stopped before the checks finished; the history is left as it was")
	}
	if dataFile != "" {
		if err := st.Save(dataFile); err != nil {
			return fmt.Errorf("saving the history: %w", err)
		}
	}
	if siteDir != "" {
		if err := site.WriteSite(siteDir); err != nil {
			return fmt.Errorf("writing the site: %w", err)
		}
	}
	down := 0
	for _, t := range mon.Targets {
		if last, ok := st.Last(t.Config.ID); ok && last.Status == check.Down {
			down++
		}
	}
	log.Info("checked every target once", "targets", len(mon.Targets), "down", down, "site", siteDir)
	return nil
}

func saveLoop(ctx context.Context, st *store.Store, path string, log *slog.Logger) {
	ticker := time.NewTicker(saveEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := st.SaveChanges(path); err != nil {
				log.Error("saving the history", "error", err)
			}
		}
	}
}

// demoMaintenance plans windows around the demo's start (the config file can't, its times
// are fixed): Payments is under maintenance for its first 20 minutes, so its failures open no
// incident, a window for everything is announced for the next evening, and one for Reports
// ended the evening before (it shows in the history).
func demoMaintenance(now time.Time) []config.Maintenance {
	now = now.UTC().Truncate(time.Minute)
	evening := time.Date(now.Year(), now.Month(), now.Day()+1, 22, 0, 0, 0, time.UTC)
	return []config.Maintenance{
		{
			Title: "Payment provider switch", Start: config.Time{Time: now.Add(-2 * time.Minute)},
			End: config.Time{Time: now.Add(20 * time.Minute)}, Targets: []string{"Payments"}, TargetIDs: []string{"payments"},
			Note: "Card payments may fail now and then while traffic moves to the new provider.",
		},
		{
			Title: "Database upgrade", Start: config.Time{Time: evening}, End: config.Time{Time: evening.Add(90 * time.Minute)},
			Note: "Everything may be unavailable for a few minutes during the switchover.",
		},
		{
			Title: "Report server patches", Start: config.Time{Time: evening.Add(-48 * time.Hour)},
			End: config.Time{Time: evening.Add(-47 * time.Hour)}, Targets: []string{"Reports"}, TargetIDs: []string{"reports"},
		},
	}
}

// localAddr is where this machine reaches a server that listens on listen.
func localAddr(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if ip := net.ParseIP(host); err != nil || (host != "" && (ip == nil || !ip.IsUnspecified())) {
		return listen
	}
	return net.JoinHostPort("127.0.0.1", port)
}

func displayAddr(listen string) string {
	if len(listen) > 0 && listen[0] == ':' {
		return "localhost" + listen
	}
	return listen
}
