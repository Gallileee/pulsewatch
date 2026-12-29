package metrics

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"gopkg.in/yaml.v3"
)

// The Grafana dashboard in examples/grafana is written against the metrics this package
// writes. These tests keep the two in step: renaming a metric or a label here without changing
// the dashboard (or the other way round) fails them, instead of leaving empty panels.

const grafanaDir = "../../examples/grafana"

type dashboardPanel struct {
	ID          int                      `json:"id"`
	Type        string                   `json:"type"`
	Title       string                   `json:"title"`
	GridPos     struct{ X, Y, W, H int } `json:"gridPos"`
	Datasource  *dashboardSource         `json:"datasource"`
	Targets     []dashboardTarget        `json:"targets"`
	Panels      []dashboardPanel         `json:"panels"` // a collapsed row's panels
	FieldConfig struct {
		Defaults struct {
			Color struct {
				Mode string `json:"mode"`
			} `json:"color"`
			Mappings []struct {
				Type    string `json:"type"`
				Options map[string]struct {
					Text  string `json:"text"`
					Color string `json:"color"`
				} `json:"options"`
			} `json:"mappings"`
		} `json:"defaults"`
	} `json:"fieldConfig"`
}

type dashboardTarget struct {
	Expr       string           `json:"expr"`
	Datasource *dashboardSource `json:"datasource"`
}

type dashboardSource struct {
	Type string `json:"type"`
	UID  string `json:"uid"`
}

type dashboard struct {
	UID        string           `json:"uid"`
	Title      string           `json:"title"`
	Panels     []dashboardPanel `json:"panels"`
	Templating struct {
		List []struct {
			Name       string           `json:"name"`
			Query      any              `json:"query"`
			Datasource *dashboardSource `json:"datasource"`
		} `json:"list"`
	} `json:"templating"`
}

func loadDashboard(t *testing.T) dashboard {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(grafanaDir, "dashboards", "pulsewatch.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d dashboard
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatalf("pulsewatch.json: %v", err)
	}
	return d
}

// allPanels flattens rows: a collapsed row keeps its panels inside it.
func allPanels(panels []dashboardPanel) []dashboardPanel {
	var out []dashboardPanel
	for _, p := range panels {
		out = append(out, p)
		out = append(out, allPanels(p.Panels)...)
	}
	return out
}

// exported returns the metric names and label names that /metrics writes, from a target of
// every kind with every series filled in.
func exported(t *testing.T) (names, labels map[string]bool) {
	t.Helper()
	m := New("v1", []Target{{ID: "web", Name: "Web", Type: "http"}, {ID: "cert", Name: "Cert", Type: "tls"}, {ID: "job", Name: "Job", Type: "heartbeat"}})
	expiry := time.Now().Add(30 * 24 * time.Hour)
	m.Observe(check.Result{TargetID: "web", Status: check.Degraded, Latency: time.Second})
	m.Observe(check.Result{TargetID: "cert", Status: check.Up, Latency: time.Millisecond, CertExpiry: &expiry})
	m.Observe(check.Result{TargetID: "job", Status: check.Up, Heartbeat: true})
	m.SetHeartbeat("job", Heartbeat{LastPing: time.Now(), Deadline: expiry, Run: time.Second})
	m.SetIncident("web", true)
	m.SetMaintenance("web", true)
	var b strings.Builder
	if _, err := m.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	names, labels = map[string]bool{}, map[string]bool{}
	sample := regexp.MustCompile(`^([a-z_]+)\{(.*)\} `)
	label := regexp.MustCompile(`([a-z_]+)="`)
	for _, line := range strings.Split(b.String(), "\n") {
		s := sample.FindStringSubmatch(line)
		if s == nil {
			continue
		}
		names[s[1]] = true
		for _, l := range label.FindAllStringSubmatch(s[2], -1) {
			labels[l[1]] = true
		}
	}
	return names, labels
}

var (
	metricName = regexp.MustCompile(`\bpulsewatch_[a-z_]+`)
	// Label names in matchers (target=~"$target") and in by/on/without/group_left(...).
	matcherLabel = regexp.MustCompile(`([a-z_]+)\s*(?:=~|!~|!=|=)\s*"`)
	groupLabels  = regexp.MustCompile(`\b(?:by|on|without|ignoring|group_left|group_right)\s*\(([^)]*)\)`)
	statusValue  = regexp.MustCompile(`status\s*(?:=~|!~|!=|=)\s*"([^"]*)"`)
	// Legends like {{target}}.
	legendLabel = regexp.MustCompile(`\{\{\s*([a-z_]+)\s*\}\}`)
)

// queries returns every PromQL expression of the dashboard with where it is, for messages.
func queries(d dashboard) map[string]string {
	out := map[string]string{}
	for _, p := range allPanels(d.Panels) {
		for i, q := range p.Targets {
			out[p.Title+" #"+string(rune('A'+i))] = q.Expr
		}
	}
	for _, v := range d.Templating.List {
		if q, ok := v.Query.(map[string]any); ok {
			if s, ok := q["query"].(string); ok {
				out["variable "+v.Name] = s
			}
		} else if s, ok := v.Query.(string); ok {
			out["variable "+v.Name] = s
		}
	}
	return out
}

func TestDashboardUsesExportedMetrics(t *testing.T) {
	d := loadDashboard(t)
	names, labels := exported(t)
	qs := queries(d)
	if len(qs) < 8 {
		t.Fatalf("only %d queries found; is the dashboard JSON shaped as expected?", len(qs))
	}
	for where, expr := range qs {
		if strings.TrimSpace(expr) == "" {
			t.Errorf("%s: empty query", where)
			continue
		}
		if !metricName.MatchString(expr) {
			t.Errorf("%s: no pulsewatch metric in %q", where, expr)
		}
		checkExpr(t, where, expr, names, labels)
	}
}

// checkExpr reports every pulsewatch metric, label (in matchers and in by/on/... lists) and
// status value in a PromQL expression that /metrics doesn't write.
func checkExpr(t *testing.T, where, expr string, names, labels map[string]bool) {
	t.Helper()
	statuses := []string{string(check.Up), string(check.Degraded), string(check.Down), string(check.Maintenance)}
	for _, n := range metricName.FindAllString(expr, -1) {
		if !names[n] {
			t.Errorf("%s: %s isn't written by /metrics", where, n)
		}
	}
	for _, m := range matcherLabel.FindAllStringSubmatch(expr, -1) {
		if !labels[m[1]] {
			t.Errorf("%s: label %q isn't written by /metrics", where, m[1])
		}
	}
	for _, g := range groupLabels.FindAllStringSubmatch(expr, -1) {
		for _, l := range strings.Split(g[1], ",") {
			if l = strings.TrimSpace(l); l != "" && !labels[l] {
				t.Errorf("%s: label %q isn't written by /metrics", where, l)
			}
		}
	}
	for _, s := range statusValue.FindAllStringSubmatch(expr, -1) {
		for _, v := range strings.Split(s[1], "|") {
			if !slices.Contains(statuses, v) {
				t.Errorf("%s: status %q isn't one of %v", where, v, statuses)
			}
		}
	}
}

func TestDashboardLegendsUseExportedLabels(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(grafanaDir, "dashboards", "pulsewatch.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, labels := exported(t)
	for _, m := range legendLabel.FindAllStringSubmatch(string(data), -1) {
		if !labels[m[1]] {
			t.Errorf("legend uses {{%s}}, which /metrics doesn't write", m[1])
		}
	}
}

func TestDashboardLayout(t *testing.T) {
	d := loadDashboard(t)
	if d.UID == "" || d.Title == "" {
		t.Errorf("dashboard needs a uid and a title (got %q, %q)", d.UID, d.Title)
	}
	ids := map[int]string{}
	type cell struct{ x, y int }
	taken := map[cell]string{}
	for _, p := range allPanels(d.Panels) {
		if p.ID == 0 {
			t.Errorf("%q has no id", p.Title)
		} else if other, dup := ids[p.ID]; dup {
			t.Errorf("%q and %q share id %d", p.Title, other, p.ID)
		}
		ids[p.ID] = p.Title
		g := p.GridPos
		if g.W <= 0 || g.H <= 0 || g.X < 0 || g.X+g.W > 24 {
			t.Errorf("%q: gridPos %+v is outside the 24-column grid", p.Title, g)
		}
		for x := g.X; x < g.X+g.W; x++ {
			for y := g.Y; y < g.Y+g.H; y++ {
				if other, ok := taken[cell{x, y}]; ok {
					t.Errorf("%q overlaps %q at (%d,%d)", p.Title, other, x, y)
					break
				}
				taken[cell{x, y}] = p.Title
			}
		}
	}
}

func TestDashboardUsesProvisionedDataSource(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(grafanaDir, "provisioning", "datasources", "prometheus.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var ds struct {
		Datasources []struct{ Name, Type, UID, URL string } `yaml:"datasources"`
	}
	if err := yaml.Unmarshal(data, &ds); err != nil {
		t.Fatal(err)
	}
	if len(ds.Datasources) != 1 || ds.Datasources[0].Type != "prometheus" || ds.Datasources[0].UID == "" {
		t.Fatalf("want one prometheus data source with a uid, got %+v", ds.Datasources)
	}
	uid := ds.Datasources[0].UID
	d := loadDashboard(t)
	check := func(where string, s *dashboardSource) {
		if s == nil || s.Type != "prometheus" || s.UID != uid {
			t.Errorf("%s: data source %+v, want prometheus/%s", where, s, uid)
		}
	}
	for _, p := range allPanels(d.Panels) {
		if p.Type == "row" {
			continue
		}
		check(p.Title, p.Datasource)
		for i, q := range p.Targets {
			check(p.Title+" query "+string(rune('A'+i)), q.Datasource)
		}
	}
	for _, v := range d.Templating.List {
		check("variable "+v.Name, v.Datasource)
	}
}

// The State timeline's query gives 0 down, 1 degraded, 2 up, 3 maintenance. Its legend names
// those states (from the value mappings, with their colours) only when the colour doesn't
// come from thresholds: with thresholds Grafana lists the ranges ("<1", "1+", ...) instead.
func TestStateTimelineNamesStates(t *testing.T) {
	want := map[string]string{"0": "Down", "1": "Degraded", "2": "Up", "3": "Maintenance"}
	found := 0
	for _, p := range allPanels(loadDashboard(t).Panels) {
		if p.Type != "state-timeline" {
			continue
		}
		found++
		d := p.FieldConfig.Defaults
		if d.Color.Mode == "thresholds" || strings.HasPrefix(d.Color.Mode, "continuous") {
			t.Errorf("%q: colour mode %q puts ranges in the legend, not the state names", p.Title, d.Color.Mode)
		}
		got := map[string]string{}
		for _, m := range d.Mappings {
			for value, o := range m.Options {
				if m.Type != "value" || o.Color == "" {
					t.Errorf("%q: mapping for %s needs type value and a colour", p.Title, value)
				}
				got[value] = o.Text
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%q: mappings %v, want %v", p.Title, got, want)
		}
	}
	if found != 1 {
		t.Errorf("%d state timelines, want 1", found)
	}
}
