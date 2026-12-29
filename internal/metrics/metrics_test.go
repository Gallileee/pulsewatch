package metrics

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
)

func TestWriteTo(t *testing.T) {
	m := New("v0.1.0", []Target{
		{ID: "web", Name: `Web "main"`, Type: "http", Interval: time.Minute},
		{ID: "cert", Name: "Cert", Type: "tls", Interval: 90 * time.Second},
		{ID: "idle", Name: "Never checked", Type: "dns"},
	})
	m.Observe(check.Result{TargetID: "web", Status: check.Up, Latency: 80 * time.Millisecond})
	m.Observe(check.Result{TargetID: "web", Status: check.Down, Latency: 3 * time.Second})
	// The latest check started at 1800000000.25 and took 20 s.
	m.Observe(check.Result{TargetID: "web", Status: check.Degraded, Latency: 20 * time.Second, At: time.Unix(1800000000, 250e6)})
	expiry := time.Unix(1800000000, 0)
	m.Observe(check.Result{TargetID: "cert", Status: check.Up, Latency: 10 * time.Millisecond, CertExpiry: &expiry})
	m.Observe(check.Result{TargetID: "unknown", Status: check.Up})
	m.SetIncident("web", true)
	m.SetIncident("unknown", true)

	var b strings.Builder
	if _, err := m.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		`pulsewatch_build_info{version="v0.1.0"} 1`,
		`# TYPE pulsewatch_up gauge`,
		`pulsewatch_up{target="web",name="Web \"main\"",type="http"} 1`,
		`pulsewatch_degraded{target="web",name="Web \"main\"",type="http"} 1`,
		`pulsewatch_checks_total{target="web",status="up"} 1`,
		`pulsewatch_checks_total{target="web",status="down"} 1`,
		`pulsewatch_checks_total{target="web",status="degraded"} 1`,
		`# TYPE pulsewatch_check_duration_seconds histogram`,
		`pulsewatch_check_duration_seconds_bucket{target="web",le="0.05"} 0`,
		`pulsewatch_check_duration_seconds_bucket{target="web",le="0.1"} 1`,
		`pulsewatch_check_duration_seconds_bucket{target="web",le="5"} 2`,
		`pulsewatch_check_duration_seconds_bucket{target="web",le="10"} 2`,
		`pulsewatch_check_duration_seconds_bucket{target="web",le="+Inf"} 3`,
		`pulsewatch_check_duration_seconds_sum{target="web"} 23.08`,
		`pulsewatch_check_duration_seconds_count{target="web"} 3`,
		`pulsewatch_incident_open{target="web"} 1`,
		`pulsewatch_incident_open{target="cert"} 0`,
		`pulsewatch_tls_cert_expiry_timestamp_seconds{target="cert"} 1.8e+09`,
		`# TYPE pulsewatch_last_check_timestamp_seconds gauge`,
		`pulsewatch_last_check_timestamp_seconds{target="web"} 1.80000002025e+09`,
		`# TYPE pulsewatch_check_interval_seconds gauge`,
		`pulsewatch_check_interval_seconds{target="web"} 60`,
		`pulsewatch_check_interval_seconds{target="cert"} 90`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing %s", want)
		}
	}
	for _, unwanted := range []string{`target="idle"`, `target="unknown"`, `tls_cert_expiry_timestamp_seconds{target="web"}`} {
		if strings.Contains(out, unwanted) {
			t.Errorf("unexpected %s", unwanted)
		}
	}
}

func TestQuote(t *testing.T) {
	if got := quote("a\\b\"c\nd"); got != `"a\\b\"c\nd"` {
		t.Errorf("%s", got)
	}
}

func TestSetTargetsKeepsTheCounters(t *testing.T) {
	m := New("v1", []Target{{ID: "web", Name: "Web", Type: "http", Interval: time.Minute}, {ID: "old", Name: "Old", Type: "http"}})
	m.Observe(check.Result{TargetID: "web", Status: check.Up, Latency: time.Millisecond})
	m.Observe(check.Result{TargetID: "old", Status: check.Up, Latency: time.Millisecond})
	m.SetTargets([]Target{{ID: "db", Name: "Database", Type: "tls"}, {ID: "web", Name: "Website", Type: "http", Interval: 5 * time.Minute}})
	m.Observe(check.Result{TargetID: "web", Status: check.Up, Latency: time.Millisecond})
	m.Observe(check.Result{TargetID: "db", Status: check.Up, Latency: time.Millisecond})
	m.Observe(check.Result{TargetID: "old", Status: check.Up, Latency: time.Millisecond}) // a late result

	var b strings.Builder
	if _, err := m.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		`pulsewatch_checks_total{target="web",status="up"} 2`,
		`pulsewatch_up{target="web",name="Website",type="http"} 1`,
		`pulsewatch_checks_total{target="db",status="up"} 1`,
		`pulsewatch_check_interval_seconds{target="web"} 300`, // the new interval
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %s in\n%s", want, out)
		}
	}
	if strings.Contains(out, `target="old"`) {
		t.Error("the removed target is still listed")
	}
	if strings.Index(out, `pulsewatch_up{target="db"`) > strings.Index(out, `pulsewatch_up{target="web"`) {
		t.Error("not in the new order")
	}

	// Back in the config later: it starts from zero, like any new target.
	m.SetTargets([]Target{{ID: "old", Name: "Old", Type: "http"}})
	m.Observe(check.Result{TargetID: "old", Status: check.Up, Latency: time.Millisecond})
	b.Reset()
	if _, err := m.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	if want := `pulsewatch_checks_total{target="old",status="up"} 1`; !strings.Contains(b.String(), want) {
		t.Errorf("no %s in\n%s", want, b.String())
	}
}

func metricsText(t *testing.T, m *Metrics) string {
	t.Helper()
	var b strings.Builder
	if _, err := m.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// pulsewatch_last_check_timestamp_seconds is what PulsewatchChecksStalled compares with the
// interval: every finished check moves it, whatever its status, and a reload must neither
// reset a kept target's (that would hide a stall) nor keep a removed target's (that would
// look stalled forever).
func TestLastCheckTimestamp(t *testing.T) {
	at := time.Unix(1800000000, 0)
	m := New("v1", []Target{
		{ID: "web", Name: "Web", Type: "http", Interval: time.Minute},
		{ID: "old", Name: "Old", Type: "http", Interval: 30 * time.Second},
		{ID: "idle", Name: "Idle", Type: "http", Interval: time.Minute},
	})
	m.Observe(check.Result{TargetID: "web", Status: check.Up, At: at, Latency: 500 * time.Millisecond})
	m.Observe(check.Result{TargetID: "old", Status: check.Up, At: at, Latency: time.Second})
	out := metricsText(t, m)
	for _, want := range []string{
		`pulsewatch_last_check_timestamp_seconds{target="web"} 1.8000000005e+09`,
		`pulsewatch_last_check_timestamp_seconds{target="old"} 1.800000001e+09`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("no %s in\n%s", want, out)
		}
	}
	if strings.Contains(out, `target="idle"`) {
		t.Error("a target never checked has a last check")
	}

	// Failed, maintenance and degraded checks are checks too.
	for i, status := range []check.Status{check.Down, check.Maintenance, check.Degraded} {
		m.Observe(check.Result{TargetID: "web", Status: status, At: at.Add(time.Duration(i+1) * time.Minute), Latency: 2 * time.Second})
		want := fmt.Sprintf(`pulsewatch_last_check_timestamp_seconds{target="web"} %s`, num(float64(1800000002+60*(i+1))))
		if out := metricsText(t, m); !strings.Contains(out, want+"\n") {
			t.Errorf("after a %s check: no %s in\n%s", status, want, out)
		}
	}

	// Reload: web stays with a new interval and keeps its last check until it is checked
	// again; old goes, with all its series; new has none until its first check.
	m.SetTargets([]Target{
		{ID: "web", Name: "Web", Type: "http", Interval: 10 * time.Second},
		{ID: "new", Name: "New", Type: "http", Interval: time.Minute},
	})
	m.Observe(check.Result{TargetID: "old", Status: check.Up, At: at.Add(time.Hour)}) // late, from before the reload
	out = metricsText(t, m)
	for _, want := range []string{
		`pulsewatch_last_check_timestamp_seconds{target="web"} 1.800000182e+09`,
		`pulsewatch_check_interval_seconds{target="web"} 10`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("after the reload: no %s in\n%s", want, out)
		}
	}
	for _, gone := range []string{`target="old"`, `target="new"`} {
		if strings.Contains(out, gone) {
			t.Errorf("after the reload: %s still listed in\n%s", gone, out)
		}
	}
}

func TestAHeartbeatInTheMetrics(t *testing.T) {
	m := New("v1", []Target{{ID: "job", Name: "Job", Type: "heartbeat", Interval: time.Minute}})
	written := func() string {
		var b strings.Builder
		if _, err := m.WriteTo(&b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	at := time.Unix(1700000000, 0)
	m.Observe(check.Result{TargetID: "job", At: at, Status: check.Pending, Heartbeat: true})
	text := written()
	for _, no := range []string{"pulsewatch_up{", "pulsewatch_degraded{", "pulsewatch_check_duration_seconds_count{", "pulsewatch_heartbeat_last_ping_timestamp_seconds{"} {
		if strings.Contains(text, no) {
			t.Errorf("before the first ping there is %s", no)
		}
	}
	if !strings.Contains(text, `pulsewatch_last_check_timestamp_seconds{target="job"} 1.7e+09`) || len(m.Overdue(at)) != 0 {
		t.Error("a job that is waited for looks as if nobody watched it")
	}
	m.Observe(check.Result{TargetID: "job", At: at, Status: check.Down, Heartbeat: true})
	m.SetHeartbeat("job", Heartbeat{LastPing: at, Deadline: at.Add(100 * time.Second), Run: 90 * time.Second})
	text = written()
	for _, want := range []string{
		`pulsewatch_up{target="job",name="Job",type="heartbeat"} 0`,
		`pulsewatch_heartbeat_last_ping_timestamp_seconds{target="job"} 1.7e+09`,
		`pulsewatch_heartbeat_deadline_timestamp_seconds{target="job"} 1.7000001e+09`,
		`pulsewatch_heartbeat_run_duration_seconds{target="job"} 90`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("no %s", want)
		}
	}
}
