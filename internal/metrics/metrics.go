// Package metrics counts the checks for Prometheus, written in its text format by hand (no
// client library needed for a handful of series).
package metrics

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/config"
)

// Buckets are the latency histogram's upper bounds, in seconds.
var Buckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// Target describes a target for the labels, with its configured check interval.
type Target struct {
	ID, Name, Type string
	Interval       time.Duration
}

type series struct {
	target      Target
	up          float64
	degraded    float64
	checks      map[check.Status]uint64
	buckets     []uint64 // per bound, not cumulative
	sum         float64
	count       uint64
	open        float64
	maintenance float64
	certExpiry  float64
	heartbeat   Heartbeat
	pending     bool      // a heartbeat with no ping yet: neither up nor down
	lastCheck   float64   // when the latest check finished, Unix seconds
	finished    time.Time // the same, for Overdue
	watched     time.Time // when the running monitor started watching the target
}

// Metrics holds the counters of every target.
type Metrics struct {
	mu      sync.Mutex
	version string
	targets map[string]*series
	order   []string
}

// New registers the targets (in the order the output lists them).
func New(version string, targets []Target) *Metrics {
	m := &Metrics{version: version, targets: map[string]*series{}}
	m.SetTargets(targets)
	return m
}

// SetTargets replaces the targets after a config reload. A target that stays keeps its
// counters (Prometheus counters only go back to zero when the process restarts) and takes its
// new name, type and interval; a removed one disappears from the output.
func (m *Metrics) SetTargets(targets []Target) {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := make(map[string]*series, len(targets))
	m.order = m.order[:0]
	for _, t := range targets {
		s := m.targets[t.ID]
		if s == nil {
			s = &series{checks: map[check.Status]uint64{}, buckets: make([]uint64, len(Buckets))}
		}
		s.target = t
		kept[t.ID] = s
		m.order = append(m.order, t.ID)
	}
	m.targets = kept
}

// Observe counts a check.
func (m *Metrics) Observe(r check.Result) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.targets[r.TargetID]
	if s == nil {
		return
	}
	s.pending = r.Status == check.Pending
	s.up = boolValue(r.Status == check.Up || r.Status == check.Degraded)
	s.degraded = boolValue(r.Status == check.Degraded)
	if !s.pending {
		s.checks[r.Status]++
	}
	seconds := r.Latency.Seconds()
	if i := slices.IndexFunc(Buckets, func(b float64) bool { return seconds <= b }); i >= 0 {
		s.buckets[i]++
	}
	s.sum += seconds
	s.count++
	s.finished = r.At.Add(r.Latency)
	s.lastCheck = float64(s.finished.UnixMilli()) / 1000
	if r.CertExpiry != nil {
		s.certExpiry = float64(r.CertExpiry.Unix())
	}
}

// StallIntervals and StallFloor make a target's stall limit, as in the PulsewatchChecksStalled
// alert rule: a check is overdue when the latest one finished more than
// max(StallIntervals × interval, StallFloor) ago.
const (
	StallIntervals = 3
	StallFloor     = 2 * time.Minute
)

// StallLimit is how long a target with this check interval may go without a finished check.
func StallLimit(interval time.Duration) time.Duration {
	return max(StallIntervals*interval, StallFloor)
}

// Overdue is a target whose checks have stopped.
type Overdue struct {
	ID, Name string
	// Checked says whether Since is its latest check's end; if not, it has had no check since
	// the monitor started watching it at Since.
	Checked bool
	Since   time.Time
	Age     time.Duration // now - Since
	Limit   time.Duration
}

// Watching records that the monitor starts checking every target now (at a start or after a
// reload), so a target that never gets a first check is overdue too.
func (m *Metrics) Watching(at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.targets {
		s.watched = at
	}
}

// Overdue lists, in config order, the targets whose latest check finished more than their
// stall limit before now, and those with no check that have been watched longer than it.
// Before Watching is called (no monitor running), an unchecked target isn't judged.
func (m *Metrics) Overdue(now time.Time) []Overdue {
	m.mu.Lock()
	defer m.mu.Unlock()
	var late []Overdue
	for _, id := range m.order {
		s := m.targets[id]
		since, checked := s.watched, s.count > 0
		if checked {
			since = s.finished
		} else if since.IsZero() {
			continue
		}
		limit := StallLimit(s.target.Interval)
		if age := now.Sub(since); age > limit {
			late = append(late, Overdue{ID: id, Name: s.target.Name, Checked: checked, Since: since, Age: age, Limit: limit})
		}
	}
	return late
}

// Heartbeat is what a job said last. A time that isn't there is zero.
type Heartbeat struct {
	LastPing, Deadline time.Time
	Run                time.Duration // of the last run, if its start was told
}

// SetHeartbeat records it.
func (m *Metrics) SetHeartbeat(id string, h Heartbeat) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.targets[id]; s != nil {
		s.heartbeat = h
	}
}

// SetMaintenance records whether the target is in a maintenance window.
func (m *Metrics) SetMaintenance(id string, on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.targets[id]; s != nil {
		s.maintenance = boolValue(on)
	}
}

// SetIncident records whether the target has an open incident.
func (m *Metrics) SetIncident(id string, open bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.targets[id]; s != nil {
		s.open = boolValue(open)
	}
}

// WriteTo writes every metric in the Prometheus text format (version 0.0.4).
func (m *Metrics) WriteTo(w io.Writer) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	header := func(name, kind, help string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	header("pulsewatch_build_info", "gauge", "The running version.")
	fmt.Fprintf(&b, "pulsewatch_build_info{version=%s} 1\n", quote(m.version))

	header("pulsewatch_up", "gauge", "1 if the latest check was up or degraded, 0 if it failed (also during maintenance). A heartbeat has none before its first ping.")
	m.each(func(s *series, l string) {
		if !s.pending {
			fmt.Fprintf(&b, "pulsewatch_up{%s} %s\n", l, num(s.up))
		}
	}, true)

	header("pulsewatch_degraded", "gauge", "1 if the latest check was degraded (slow, or a certificate about to expire).")
	m.each(func(s *series, l string) {
		if !s.pending {
			fmt.Fprintf(&b, "pulsewatch_degraded{%s} %s\n", l, num(s.degraded))
		}
	}, true)

	header("pulsewatch_checks_total", "counter", "Checks since the start, by status.")
	m.each(func(s *series, l string) {
		for _, status := range []check.Status{check.Up, check.Degraded, check.Down, check.Maintenance} {
			fmt.Fprintf(&b, "pulsewatch_checks_total{%s,status=%q} %d\n", l, status, s.checks[status])
		}
	}, false)

	header("pulsewatch_check_duration_seconds", "histogram", "How long the checks took.")
	m.each(func(s *series, l string) {
		if s.target.Type == config.TypeHeartbeat {
			return // nothing was asked, so nothing took time
		}
		var cumulative uint64
		for i, bound := range Buckets {
			cumulative += s.buckets[i]
			fmt.Fprintf(&b, "pulsewatch_check_duration_seconds_bucket{%s,le=%q} %d\n", l, num(bound), cumulative)
		}
		fmt.Fprintf(&b, "pulsewatch_check_duration_seconds_bucket{%s,le=\"+Inf\"} %d\n", l, s.count)
		fmt.Fprintf(&b, "pulsewatch_check_duration_seconds_sum{%s} %s\n", l, num(s.sum))
		fmt.Fprintf(&b, "pulsewatch_check_duration_seconds_count{%s} %d\n", l, s.count)
	}, false)

	header("pulsewatch_maintenance", "gauge", "1 while the target is in a planned maintenance window (as of its latest check).")
	m.each(func(s *series, l string) { fmt.Fprintf(&b, "pulsewatch_maintenance{%s} %s\n", l, num(s.maintenance)) }, false)

	header("pulsewatch_incident_open", "gauge", "1 while the target has an open incident.")
	m.each(func(s *series, l string) { fmt.Fprintf(&b, "pulsewatch_incident_open{%s} %s\n", l, num(s.open)) }, false)

	header("pulsewatch_last_check_timestamp_seconds", "gauge", "When the latest check finished (Unix time).")
	m.each(func(s *series, l string) {
		fmt.Fprintf(&b, "pulsewatch_last_check_timestamp_seconds{%s} %s\n", l, num(s.lastCheck))
	}, false)

	header("pulsewatch_check_interval_seconds", "gauge", "The configured time between two checks of the target.")
	m.each(func(s *series, l string) {
		fmt.Fprintf(&b, "pulsewatch_check_interval_seconds{%s} %s\n", l, num(s.target.Interval.Seconds()))
	}, false)

	header("pulsewatch_tls_cert_expiry_timestamp_seconds", "gauge", "When the certificate expires (tls targets).")
	m.each(func(s *series, l string) {
		if s.certExpiry != 0 {
			fmt.Fprintf(&b, "pulsewatch_tls_cert_expiry_timestamp_seconds{%s} %s\n", l, num(s.certExpiry))
		}
	}, false)

	beat := func(name, help string, value func(h Heartbeat) float64) {
		header(name, "gauge", help)
		m.each(func(s *series, l string) {
			if v := value(s.heartbeat); v != 0 {
				fmt.Fprintf(&b, "%s{%s} %s\n", name, l, num(v))
			}
		}, false)
	}
	unix := func(t time.Time) float64 {
		if t.IsZero() {
			return 0
		}
		return float64(t.UnixMilli()) / 1000
	}
	beat("pulsewatch_heartbeat_last_ping_timestamp_seconds", "When a run of the job last ended, well or badly (heartbeat targets).",
		func(h Heartbeat) float64 { return unix(h.LastPing) })
	beat("pulsewatch_heartbeat_deadline_timestamp_seconds", "When the job counts as down if it stays silent (heartbeat targets).",
		func(h Heartbeat) float64 { return unix(h.Deadline) })
	beat("pulsewatch_heartbeat_run_duration_seconds", "How long the job's last run took, if it told when it began (heartbeat targets).",
		func(h Heartbeat) float64 { return h.Run.Seconds() })
	n, err := io.WriteString(w, b.String())
	return int64(n), err
}

// each calls f for every target that has been checked, with its labels (all of them when
// full, else only the ID).
func (m *Metrics) each(f func(s *series, labels string), full bool) {
	for _, id := range m.order {
		s := m.targets[id]
		if s.count == 0 {
			continue
		}
		labels := "target=" + quote(id)
		if full {
			labels += ",name=" + quote(s.target.Name) + ",type=" + quote(s.target.Type)
		}
		f(s, labels)
	}
}

// quote writes a label value: in double quotes, with \, " and newlines escaped.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}

func num(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }

func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
