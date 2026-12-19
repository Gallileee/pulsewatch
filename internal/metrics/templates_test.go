package metrics

import (
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// examples/alertmanager/templates holds the messages for chat and email receivers, built from
// the alerts' labels and annotations; the rules link each alert to the status page through
// the status_page annotation, filled from Prometheus's external label of the same name.
// These tests keep the templates, the rules and prometheus.yml in step. CI renders the
// templates with amtool and compares the exact text (.github/scripts/alertmanager-test.sh).

const (
	templatesDir    = "alertmanager/templates"
	statusPageLabel = "status_page" // external label in prometheus.yml and annotation of every rule
	// The status_page annotation, without and with a target (the status page has an
	// id="target-<id>" element per target). Empty without the external label.
	statusPagePlain  = `{{ with $externalLabels.status_page }}{{ . }}{{ end }}`
	statusPageTarget = `{{ with $externalLabels.status_page }}{{ . }}#target-{{ $labels.target }}{{ end }}`
)

var (
	templateAnnotation = regexp.MustCompile(`\.(?:Common)?Annotations\.([A-Za-z_][A-Za-z0-9_]*)`)
	templateAlertLabel = regexp.MustCompile(`\.(?:Common)?Labels\.([A-Za-z_][A-Za-z0-9_]*)`)
	templateDefine     = regexp.MustCompile(`\{\{-?\s*define\s+"([^"]+)"`)
	templateCall       = regexp.MustCompile(`\{\{-?\s*template\s+"([^"]+)"`)
)

// templateFiles returns the text of every template alertmanager.yml loads.
func templateFiles(t *testing.T) map[string]string {
	t.Helper()
	c := loadAlertmanager(t)
	out := map[string]string{}
	for _, glob := range c.Templates {
		files, err := filepath.Glob(filepath.Join(examplesDir, path.Dir(alertmanagerFile), glob))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			out[filepath.ToSlash(f)] = string(data)
		}
	}
	if len(out) == 0 {
		t.Fatalf("%s loads no template files (templates: %v)", alertmanagerFile, c.Templates)
	}
	return out
}

// Every annotation a template shows is on every rule (an alert without it would get a blank
// line or a missing link), every label it shows is carried by some alert, and the templates
// show the summary, the description and the status page link.
func TestTemplatesUseRuleAnnotations(t *testing.T) {
	rules := loadRules(t)
	alerts := alertLabels(t)
	used := map[string]bool{}
	for file, text := range templateFiles(t) {
		for _, m := range templateAnnotation.FindAllStringSubmatch(text, -1) {
			used[m[1]] = true
			for _, r := range rules {
				if r.Annotations[m[1]] == "" {
					t.Errorf("%s shows annotation %s, which %s doesn't have", file, m[1], r.Alert)
				}
			}
		}
		for _, m := range templateAlertLabel.FindAllStringSubmatch(text, -1) {
			carried := false
			for _, labels := range alerts {
				_, ok := labels[m[1]]
				carried = carried || ok
			}
			if !carried {
				t.Errorf("%s shows label %s, which no alert has", file, m[1])
			}
		}
	}
	for _, want := range []string{"summary", "description", statusPageLabel, "runbook_url"} {
		if !used[want] {
			t.Errorf("the templates don't show the %s annotation", want)
		}
	}
}

// The templates define the title and the body, and every template that alertmanager.yml
// (including its commented-out receiver example) or a template calls is defined.
func TestTemplatesAreDefined(t *testing.T) {
	defined := map[string]bool{}
	var texts []string
	for file, text := range templateFiles(t) {
		for _, m := range templateDefine.FindAllStringSubmatch(text, -1) {
			if defined[m[1]] {
				t.Errorf("%s: template %s defined twice", file, m[1])
			}
			defined[m[1]] = true
		}
		texts = append(texts, text)
	}
	config, err := os.ReadFile(filepath.Join(examplesDir, alertmanagerFile))
	if err != nil {
		t.Fatal(err)
	}
	texts = append(texts, string(config))
	for _, want := range []string{"pulsewatch.title", "pulsewatch.body"} {
		if !defined[want] {
			t.Errorf("no template %s", want)
		}
	}
	calls := 0
	for _, text := range texts {
		for _, m := range templateCall.FindAllStringSubmatch(text, -1) {
			calls++
			if !defined[m[1]] {
				t.Errorf("template %q is used but not defined", m[1])
			}
		}
	}
	if !strings.Contains(string(config), `template "pulsewatch.body"`) {
		t.Errorf("%s doesn't show how a receiver uses pulsewatch.body", alertmanagerFile)
	}
	if calls == 0 {
		t.Error("no template calls found; is the regexp right?")
	}
}

// Every rule links to the status page: a target's alert to its entry, the others to the page.
// The address is one external label in prometheus.yml (no secret, one place to change), which
// is dropped from the alerts' labels, so changing it doesn't turn every alert into a new one.
func TestRulesLinkToTheStatusPage(t *testing.T) {
	for _, r := range loadRules(t) {
		want := statusPagePlain
		if strings.Contains(r.Annotations["description"], "$labels.target") {
			want = statusPageTarget
		}
		if got := r.Annotations[statusPageLabel]; got != want {
			t.Errorf("%s: annotation %s = %q, want %q", r.Alert, statusPageLabel, got, want)
		}
	}

	type relabel struct {
		Action string `yaml:"action"`
		Regex  string `yaml:"regex"`
	}
	var prom struct {
		Global struct {
			ExternalLabels map[string]string `yaml:"external_labels"`
		} `yaml:"global"`
		Alerting struct {
			AlertRelabelConfigs []relabel `yaml:"alert_relabel_configs"`
		} `yaml:"alerting"`
	}
	loadYAML(t, "prometheus.yml", &prom)
	page := prom.Global.ExternalLabels[statusPageLabel]
	if u, err := url.Parse(page); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		t.Errorf("prometheus.yml external label %s = %q, want the status page's http(s) URL", statusPageLabel, page)
	}
	dropped := slices.ContainsFunc(prom.Alerting.AlertRelabelConfigs, func(c relabel) bool {
		return c.Action == "labeldrop" && regexp.MustCompile("^(?:"+c.Regex+")$").MatchString(statusPageLabel)
	})
	if !dropped {
		t.Errorf("prometheus.yml: alert_relabel_configs doesn't drop the %s label from the alerts", statusPageLabel)
	}

	// The promtool tests use the same address (where they set it), so they test real links.
	var tests struct {
		Tests []struct {
			ExternalLabels map[string]string `yaml:"external_labels"`
		} `yaml:"tests"`
	}
	loadYAML(t, ruleTestsFile, &tests)
	with, without := 0, 0
	for i, g := range tests.Tests {
		v, ok := g.ExternalLabels[statusPageLabel]
		switch {
		case !ok:
			without++
		case v != page:
			t.Errorf("%s test %d: external label %s = %q, want %q as in prometheus.yml", ruleTestsFile, i+1, statusPageLabel, v, page)
		default:
			with++
		}
	}
	if with == 0 || without == 0 {
		t.Errorf("%s: %d tests with the %s external label, %d without; want both", ruleTestsFile, with, statusPageLabel, without)
	}
}

// Which alert silences which for the same target, exactly. The owner decided that stalled
// checks silence the target's down and degraded alerts: those are frozen at the last check,
// and the stalled alert (critical, naming the target) is the one to act on.
func TestAlertmanagerInhibitions(t *testing.T) {
	c := loadAlertmanager(t)
	alerts := alertLabels(t)
	var got []string
	for source, sl := range alerts {
		for target, tl := range alerts {
			if source == target {
				continue
			}
			for i, r := range c.InhibitRules {
				where := "inhibit rule " + string(rune('1'+i))
				if !matchAll(parseMatchers(t, where, r.SourceMatchers), sl) || !matchAll(parseMatchers(t, where, r.TargetMatchers), tl) {
					continue
				}
				shared := true
				for _, l := range r.Equal {
					_, a := sl[l]
					_, b := tl[l]
					shared = shared && a && b
				}
				if shared {
					got = append(got, source+" silences "+target)
					break
				}
			}
		}
	}
	sort.Strings(got)
	want := []string{
		"PulsewatchCertificateExpiresSoon silences PulsewatchTargetDegraded",
		"PulsewatchCertificateExpiresVerySoon silences PulsewatchCertificateExpiresSoon",
		"PulsewatchCertificateExpiresVerySoon silences PulsewatchTargetDegraded",
		"PulsewatchChecksStalled silences PulsewatchTargetDegraded",
		"PulsewatchChecksStalled silences PulsewatchTargetDown",
		"PulsewatchTargetDown silences PulsewatchTargetDegraded",
	}
	if !slices.Equal(got, want) {
		t.Errorf("inhibitions for the same target:\n got %q\nwant %q", got, want)
	}
}
