// Package web serves the status page, its JSON, live updates (server-sent events) and the
// Prometheus metrics.
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/cluster"
	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/heartbeat"
	"github.com/Gallileee/pulsewatch/internal/metrics"
	"github.com/Gallileee/pulsewatch/internal/monitor"
	"github.com/Gallileee/pulsewatch/internal/notify"
	"github.com/Gallileee/pulsewatch/internal/store"
)

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static
var staticFiles embed.FS

// Heartbeat is how often an idle event stream gets a comment, so proxies keep it open.
var Heartbeat = 25 * time.Second

// bodyWait is how long a request's body may take to come.
var bodyWait = 5 * time.Second

// Server is the web side. Set Title, PublicURL, Targets and Maintenance before serving; after
// that, change them with Update.
type Server struct {
	Title string
	// PublicURL is where the page is reachable, for the links in the incident feed. Without it
	// they're relative.
	PublicURL string
	Targets   []config.Target
	// Maintenance is the planned downtime shown on the page.
	Maintenance []config.Maintenance
	Store       *store.Store
	Metrics     *metrics.Metrics
	Broker      *monitor.Broker
	// Cluster is set when this Pulsewatch is one of several.
	Cluster Cluster
	// Ping records what a job said. An error means that it isn't recorded, so the job should try again.
	Ping  func(ctx context.Context, target string, s heartbeat.Signal) error
	Clock clock.Clock
	Log   *slog.Logger
	tmpl  *template.Template
	mu    sync.RWMutex // guards Title, PublicURL, Targets, Maintenance and era
	era   string       // names this config, in this process
	kept  kept
	pings pings
}

// Cluster is what the page shows about the nodes (cluster.Cluster has it).
type Cluster interface {
	Status() cluster.Status
	// Seen is what each node saw in the target's last check; nil if there was none.
	Seen(target string) *[]cluster.Seen
}

// Update shows a reloaded config: the title, the page's address, the targets and the
// maintenance windows. Requests being served finish with what they started with.
func (s *Server) Update(title, publicURL string, targets []config.Target, windows []config.Maintenance) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Title, s.PublicURL, s.Targets, s.Maintenance = title, publicURL, targets, windows
	s.era = rand.Text()
}

// shown returns what the page shows now: the title, the targets and the maintenance windows.
func (s *Server) shown() (string, []config.Target, []config.Maintenance) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.Title, s.Targets, s.Maintenance
}

// Handler returns the routes.
func (s *Server) Handler() http.Handler {
	s.parse()
	s.mu.Lock()
	s.era = rand.Text()
	s.mu.Unlock()
	static, _ := fs.Sub(staticFiles, "static")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.page("index.html"))
	mux.HandleFunc("GET /partials/live", s.livePart)
	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("GET /api/events", s.events)
	mux.HandleFunc("GET /metrics", s.metrics)
	mux.HandleFunc("GET /badge/{file}", s.badge)
	mux.HandleFunc("GET /maintenance.ics", s.calendar)
	mux.HandleFunc("GET /incidents.atom", s.incidentFeed)
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("/ping/{target}", s.ping)
	mux.HandleFunc("/ping/{target}/{signal}", s.ping)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	return securityHeaders(mux)
}

// WriteSite writes the status page as static files into dir: index.html, status.json,
// maintenance.ics, incidents.atom, the badges and the static/ assets, for hosting without
// Pulsewatch running (GitHub Pages, any web server).
func (s *Server) WriteSite(dir string) error {
	s.parse()
	s.kept.mu.Lock()
	defer s.kept.mu.Unlock()
	c := s.current()
	page := s.build(c)
	if err := s.addCards(&page, c.era, ""); err != nil {
		return err
	}
	page.Static, page.Version = true, "" // nobody to ask for the changes
	page.Pace = pace(s.Store, c.targets)
	if err := os.MkdirAll(filepath.Join(dir, "static"), 0o755); err != nil {
		return err
	}
	var html bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&html, "index.html", page); err != nil {
		return err
	}
	data, err := json.MarshalIndent(page, "", "  ")
	if err != nil {
		return err
	}
	files := map[string][]byte{
		"index.html":      html.Bytes(),
		"status.json":     append(data, '\n'),
		"maintenance.ics": Calendar(c.title, c.windows, c.targets, page.Generated),
		"incidents.atom":  s.feed(),
	}
	if err := os.MkdirAll(filepath.Join(dir, "badge"), 0o755); err != nil {
		return err
	}
	for _, t := range page.Targets {
		badge, err := json.Marshal(BadgeFor(t))
		if err != nil {
			return err
		}
		files[filepath.Join("badge", t.ID+".json")] = append(badge, '\n')
	}
	assets, _ := fs.Sub(staticFiles, "static")
	if err := fs.WalkDir(assets, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := fs.ReadFile(assets, path)
		files[filepath.Join("static", path)] = content
		return err
	}); err != nil {
		return err
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) parse() {
	if s.tmpl != nil {
		return
	}
	s.tmpl = template.Must(template.New("").Funcs(template.FuncMap{
		"percent":  Percent,
		"duration": notify.Duration,
		"iso":      func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
		"clock":    func(t time.Time) string { return t.UTC().Format("2 Jan 2006, 15:04 UTC") },
		"ms":       Milliseconds,
		"count":    Count,
	}).ParseFS(templateFiles, "templates/*.html"))
}

func (s *Server) page(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		s.serve(w, r, name, "")
	}
}

// livePart is the page's part that changes, for the open pages. One that says which version it has
// (?since=) gets marks instead of the cards that are the same.
func (s *Server) livePart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	s.serve(w, r, "live", r.URL.Query().Get("since"))
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*") // public data: other pages may embed it
	s.serve(w, r, "status", "")
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, name, since string) {
	gzip := acceptsGzip(r)
	body, err := s.answer(name, since, gzip)
	if err != nil {
		if s.Log != nil {
			s.Log.Error("making an answer", "name", name, "error", err)
		}
		http.Error(w, "the status can't be shown", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "Accept-Encoding")
	if gzip {
		w.Header().Set("Content-Encoding", "gzip")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}

// calendar serves the maintenance windows for calendar apps to subscribe to.
func (s *Server) calendar(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	title, targets, windows := s.shown()
	_, _ = w.Write(Calendar(title, windows, targets, s.Clock.Now()))
}

// healthz answers 200 "ok" while every target is being checked, and 503 with a line per
// target whose checks have stopped (the PulsewatchChecksStalled condition, plus targets with
// no first check), so an outside uptime check can watch Pulsewatch itself.
func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	late := s.Metrics.Overdue(s.Clock.Now())
	alone := s.Cluster != nil && !s.Cluster.Status().Majority
	if len(late) == 0 && !alone {
		_, _ = w.Write([]byte("ok\n"))
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	if alone {
		_, _ = fmt.Fprintln(w, "cluster: this node can't reach a majority of the nodes")
	}
	for _, o := range late {
		what := "latest check " + notify.Duration(o.Age) + " ago"
		if !o.Checked {
			what = "no check in " + notify.Duration(o.Age) + " since Pulsewatch started watching it"
		}
		_, _ = fmt.Fprintf(w, "overdue: %s (%s): %s, limit %s\n", o.Name, o.ID, what, notify.Duration(o.Limit))
	}
}

func (s *Server) metrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = s.Metrics.WriteTo(w)
	if s.Cluster != nil {
		_ = writeClusterMetrics(w, s.Cluster.Status())
	}
}

// events streams an event for every check, as server-sent events.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no") // nginx: don't buffer the stream
	events, cancel := s.Broker.Subscribe()
	defer cancel()
	// Tell the browser to wait 5 s before reconnecting, and that the stream is open.
	if _, err := fmt.Fprint(w, "retry: 5000\n: connected\n\n"); err != nil || rc.Flush() != nil {
		return
	}
	heartbeat := time.NewTicker(Heartbeat)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case e := <-events:
			data, _ := json.Marshal(e)
			if _, err := fmt.Fprintf(w, "event: check\ndata: %s\n\n", data); err != nil {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
		}
		if rc.Flush() != nil {
			return
		}
	}
}

// Milliseconds writes a latency: "0.4 ms", "12 ms", "1.36 s".
func Milliseconds(ms float64) string {
	switch {
	case ms < 0.1:
		return "< 0.1 ms"
	case ms < 10:
		return fmt.Sprintf("%.1f ms", ms)
	case ms < 1000:
		return fmt.Sprintf("%.0f ms", ms)
	}
	return fmt.Sprintf("%.2f s", ms/1000)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if r.ContentLength != 0 {
			// Only a ping has a use for a body. One that never comes must not hold the connection.
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(bodyWait))
		}
		next.ServeHTTP(w, r)
	})
}
