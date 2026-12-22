package metrics

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The Prometheus alerting rules in examples/prometheus are written against the metrics this
// package writes, like the Grafana dashboard. These tests keep them in step, and check that
// Prometheus loads the rules and that every alert has a promtool unit test (CI runs those).

const (
	examplesDir   = "../../examples"
	rulesFile     = "prometheus/rules.yml"      // as rule_files in prometheus.yml names it
	ruleTestsFile = "prometheus/rules.test.yml" // promtool test rules
)

type alertRule struct {
	Alert       string            `yaml:"alert"`
	Record      string            `yaml:"record"`
	Expr        string            `yaml:"expr"`
	For         string            `yaml:"for"`
	Labels      map[string]string `yaml:"labels"`
	Annotations map[string]string `yaml:"annotations"`
}

func loadYAML(t *testing.T, name string, v any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(examplesDir, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func loadRules(t *testing.T) []alertRule {
	t.Helper()
	var f struct {
		Groups []struct {
			Name  string      `yaml:"name"`
			Rules []alertRule `yaml:"rules"`
		} `yaml:"groups"`
	}
	loadYAML(t, rulesFile, &f)
	var rules []alertRule
	for _, g := range f.Groups {
		rules = append(rules, g.Rules...)
	}
	if len(rules) < 6 {
		t.Fatalf("only %d rules in %s; is it shaped as expected?", len(rules), rulesFile)
	}
	return rules
}

// prometheusConfig returns the job names of examples/prometheus.yml, and its rule_files.
func prometheusConfig(t *testing.T) (jobs, ruleFiles []string) {
	t.Helper()
	var c struct {
		RuleFiles     []string `yaml:"rule_files"`
		ScrapeConfigs []struct {
			JobName string `yaml:"job_name"`
		} `yaml:"scrape_configs"`
	}
	loadYAML(t, "prometheus.yml", &c)
	for _, s := range c.ScrapeConfigs {
		jobs = append(jobs, s.JobName)
	}
	return jobs, c.RuleFiles
}

var (
	// Prometheus's own series for a scrape: up{job="..."}.
	upSeries = regexp.MustCompile(`\bup\s*\{([^}]*)\}`)
	jobValue = regexp.MustCompile(`\bjob\s*=\s*"([^"]*)"`)
	// Alertmanager's own metrics, with their matchers.
	alertmanagerSeries = regexp.MustCompile(`\b(alertmanager_[a-z_]+)\s*(?:\{([^}]*)\})?`)
	// {{ $labels.name }} in annotations.
	templateLabel = regexp.MustCompile(`\$labels\.([A-Za-z_]+)`)
)

// alertmanagerMetrics are the metrics of the Alertmanager in docker-compose.yml that the rules
// may use, with their labels. The compose CI job makes the alerts on them fire for real.
var alertmanagerMetrics = map[string][]string{
	"alertmanager_notifications_failed_total": {"integration", "reason"},
}

func TestRulesUseExportedMetrics(t *testing.T) {
	names, exportedLabels := exported(t)
	// up{job, instance} comes from Prometheus, not from /metrics.
	exportedLabels["job"], exportedLabels["instance"] = true, true
	jobs, _ := prometheusConfig(t)
	for _, r := range loadRules(t) {
		up := upSeries.FindAllStringSubmatch(r.Expr, -1)
		am := alertmanagerSeries.FindAllStringSubmatch(r.Expr, -1)
		if !metricName.MatchString(r.Expr) && len(up) == 0 && len(am) == 0 {
			t.Errorf("%s: no pulsewatch or alertmanager metric and no up{job=...} in %q", r.Alert, r.Expr)
		}
		scrape := maps.Clone(exportedLabels)
		for _, m := range am {
			labels, ok := alertmanagerMetrics[m[1]]
			if !ok {
				t.Errorf("%s: %s isn't one of the known Alertmanager metrics", r.Alert, m[1])
			}
			for _, l := range labels {
				scrape[l] = true
			}
			if j := jobValue.FindStringSubmatch(m[2]); j == nil || j[1] != "alertmanager" || !slices.Contains(jobs, j[1]) {
				t.Errorf("%s: %s doesn't name the alertmanager scrape job of prometheus.yml %v", r.Alert, m[0], jobs)
			}
		}
		checkExpr(t, r.Alert, r.Expr, names, scrape)
		for _, u := range up {
			j := jobValue.FindStringSubmatch(u[1])
			if j == nil || !slices.Contains(jobs, j[1]) {
				t.Errorf("%s: %s doesn't name a scrape job of prometheus.yml %v", r.Alert, u[0], jobs)
			}
		}
		for key, text := range r.Annotations {
			for _, l := range templateLabel.FindAllStringSubmatch(text, -1) {
				if !scrape[l[1]] {
					t.Errorf("%s: annotation %s uses $labels.%s, which the metrics don't have", r.Alert, key, l[1])
				}
			}
		}
	}
}

func TestRulesAreComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range loadRules(t) {
		if r.Alert == "" {
			t.Errorf("rule %q is no alert (recording rules belong elsewhere)", r.Record)
			continue
		}
		if seen[r.Alert] {
			t.Errorf("alert %s defined twice", r.Alert)
		}
		seen[r.Alert] = true
		if s := r.Labels["severity"]; s != "critical" && s != "warning" {
			t.Errorf("%s: severity %q, want critical or warning", r.Alert, s)
		}
		if r.Annotations["summary"] == "" || r.Annotations["description"] == "" {
			t.Errorf("%s: needs a summary and a description", r.Alert)
		}
		if r.For == "" {
			t.Errorf("%s: no for, so a single bad scrape would fire it", r.Alert)
		}
	}
}

// Every alert has a promtool test in which it fires (exp_alerts not empty), so CI's
// promtool test rules covers it.
func TestRulesAreUnitTested(t *testing.T) {
	var f struct {
		RuleFiles []string `yaml:"rule_files"`
		Tests     []struct {
			AlertRuleTest []struct {
				Alertname string `yaml:"alertname"`
				ExpAlerts []any  `yaml:"exp_alerts"`
			} `yaml:"alert_rule_test"`
		} `yaml:"tests"`
	}
	loadYAML(t, ruleTestsFile, &f)
	if !slices.Contains(f.RuleFiles, path.Base(rulesFile)) {
		t.Errorf("%s tests %v, not %s", ruleTestsFile, f.RuleFiles, path.Base(rulesFile))
	}
	fires := map[string]bool{}
	for _, test := range f.Tests {
		for _, a := range test.AlertRuleTest {
			if len(a.ExpAlerts) > 0 {
				fires[a.Alertname] = true
			}
		}
	}
	for _, r := range loadRules(t) {
		if r.Alert != "" && !fires[r.Alert] {
			t.Errorf("%s: no test in %s where it fires", r.Alert, ruleTestsFile)
		}
	}
}

// prometheus.yml loads the rules, and Compose mounts them where that path points.
func TestPrometheusLoadsRules(t *testing.T) {
	_, ruleFiles := prometheusConfig(t)
	if !slices.Contains(ruleFiles, rulesFile) {
		t.Errorf("prometheus.yml rule_files %v doesn't load %s", ruleFiles, rulesFile)
	}
	var compose struct {
		Services map[string]struct {
			Volumes []string `yaml:"volumes"`
		} `yaml:"services"`
	}
	data, err := os.ReadFile("../../docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, &compose); err != nil {
		t.Fatal(err)
	}
	volumes := compose.Services["prometheus"].Volumes
	// The config is mounted as /etc/prometheus/prometheus.yml, so rule_files paths are
	// relative to /etc/prometheus.
	want := "./examples/" + path.Dir(rulesFile) + ":/etc/prometheus/" + path.Dir(rulesFile) + ":ro"
	if !slices.Contains(volumes, "./examples/prometheus.yml:/etc/prometheus/prometheus.yml:ro") || !slices.Contains(volumes, want) {
		t.Errorf("prometheus volumes %v, want the config and %s", volumes, want)
	}
}

var intervalLimit = regexp.MustCompile(`(?s)time\(\)\s*-\s*pulsewatch_last_check_timestamp_seconds\s*>\s*on\(target\)\s*clamp_min\((\d+)\s*\*\s*pulsewatch_check_interval_seconds,\s*(\d+)\)`)

// PulsewatchChecksStalled measures the last check against each target's own interval (a
// fixed limit would fire for targets checked every 5 minutes, or wait far too long for those
// checked every 10 seconds), and its description says the same multiple.
func TestStalledChecksUseTheTargetsInterval(t *testing.T) {
	i := slices.IndexFunc(loadRules(t), func(r alertRule) bool { return r.Alert == "PulsewatchChecksStalled" })
	if i < 0 {
		t.Fatal("no PulsewatchChecksStalled alert")
	}
	r := loadRules(t)[i]
	m := intervalLimit.FindStringSubmatch(r.Expr)
	if m == nil {
		t.Fatalf("expr %q doesn't compare the age of the last check with a multiple of the interval", r.Expr)
	}
	if want := "more than " + m[1] + " check intervals"; !strings.Contains(r.Annotations["description"], want) {
		t.Errorf("description %q doesn't say %s check intervals", r.Annotations["description"], m[1])
	}
	if n, _ := strconv.Atoi(m[1]); n < 2 {
		t.Errorf("limit of %s intervals: a check waiting for a free slot after a slow one would fire it", m[1])
	}
	// Prometheus sees a check up to a scrape interval late (examples/prometheus.yml): the lower
	// bound must leave room for two scrapes.
	var c struct {
		Global struct {
			ScrapeInterval string `yaml:"scrape_interval"`
		} `yaml:"global"`
	}
	loadYAML(t, "prometheus.yml", &c)
	scrape, err := time.ParseDuration(c.Global.ScrapeInterval)
	if err != nil {
		t.Fatalf("scrape_interval: %v", err)
	}
	if s, _ := strconv.Atoi(m[2]); time.Duration(s)*time.Second < 2*scrape {
		t.Errorf("lower bound %ss is less than two scrapes of %s", m[2], scrape)
	}
}
