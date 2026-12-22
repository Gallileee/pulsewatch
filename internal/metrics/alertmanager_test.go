package metrics

import (
	"net/url"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// examples/alertmanager/alertmanager.yml routes the alerts of examples/prometheus/rules.yml,
// and Compose starts it with the "alerts" profile. These tests keep its matchers, labels and
// receivers in step with the rules and with Compose. CI checks the config itself with
// amtool and tests routing and inhibition against a running Alertmanager.

const alertmanagerFile = "alertmanager/alertmanager.yml"

type amRoute struct {
	Receiver string     `yaml:"receiver"`
	GroupBy  []string   `yaml:"group_by"`
	Matchers []string   `yaml:"matchers"`
	Continue bool       `yaml:"continue"`
	Routes   []*amRoute `yaml:"routes"`
}

type amEmail struct {
	To           string            `yaml:"to"`
	Smarthost    string            `yaml:"smarthost"`
	SendResolved bool              `yaml:"send_resolved"`
	Headers      map[string]string `yaml:"headers"`
	Text         string            `yaml:"text"`
	HTML         *string           `yaml:"html"`
}

type amConfig struct {
	Global    map[string]any `yaml:"global"`
	Templates []string       `yaml:"templates"`
	Route     *amRoute       `yaml:"route"`
	Receivers []struct {
		Name           string    `yaml:"name"`
		EmailConfigs   []amEmail `yaml:"email_configs"`
		WebhookConfigs []struct {
			URL string `yaml:"url"`
		} `yaml:"webhook_configs"`
	} `yaml:"receivers"`
	InhibitRules []struct {
		SourceMatchers []string `yaml:"source_matchers"`
		TargetMatchers []string `yaml:"target_matchers"`
		Equal          []string `yaml:"equal"`
	} `yaml:"inhibit_rules"`
}

func loadAlertmanager(t *testing.T) amConfig {
	t.Helper()
	var c amConfig
	loadYAML(t, alertmanagerFile, &c)
	if c.Route == nil || len(c.Receivers) == 0 {
		t.Fatalf("%s has no route or no receivers; is it shaped as expected?", alertmanagerFile)
	}
	return c
}

// An Alertmanager matcher: name, operator and value (quoted or not).
var amMatcher = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)\s*(=~|!~|!=|=)\s*(?:"(.*)"|(\S*))\s*$`)

type matcher struct {
	name, op, value string
	re              *regexp.Regexp
}

func parseMatchers(t *testing.T, where string, list []string) []matcher {
	t.Helper()
	var out []matcher
	for _, s := range list {
		m := amMatcher.FindStringSubmatch(s)
		if m == nil {
			t.Errorf("%s: can't read matcher %q", where, s)
			continue
		}
		value := m[3] + m[4]
		re, err := regexp.Compile("^(?:" + value + ")$")
		if err != nil {
			t.Errorf("%s: matcher %q: %v", where, s, err)
			continue
		}
		out = append(out, matcher{m[1], m[2], value, re})
	}
	return out
}

func (m matcher) matches(labels map[string]string) bool {
	v := labels[m.name]
	switch m.op {
	case "=":
		return v == m.value
	case "!=":
		return v != m.value
	case "=~":
		return m.re.MatchString(v)
	default: // !~
		return !m.re.MatchString(v)
	}
}

func matchAll(ms []matcher, labels map[string]string) bool {
	for _, m := range ms {
		if !m.matches(labels) {
			return false
		}
	}
	return true
}

// alertLabels returns, for each alert of the rules, the labels Alertmanager sees that the test
// can know: alertname, the rule's labels, and the labels its annotations name ($labels.x), which
// the expression has to keep for the annotation to be filled in.
func alertLabels(t *testing.T) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, r := range loadRules(t) {
		labels := map[string]string{"alertname": r.Alert}
		for k, v := range r.Labels {
			labels[k] = v
		}
		for _, text := range r.Annotations {
			for _, l := range templateLabel.FindAllStringSubmatch(text, -1) {
				if _, ok := labels[l[1]]; !ok {
					labels[l[1]] = "x" // some value
				}
			}
		}
		out[r.Alert] = labels
	}
	return out
}

// receiverFor follows the route tree as Alertmanager does for an alert without continue:
// the first child that matches, down to the last one; a route without a receiver inherits it.
func receiverFor(t *testing.T, r *amRoute, inherited string, labels map[string]string) string {
	t.Helper()
	receiver := r.Receiver
	if receiver == "" {
		receiver = inherited
	}
	for _, child := range r.Routes {
		if matchAll(parseMatchers(t, "route", child.Matchers), labels) {
			return receiverFor(t, child, receiver, labels)
		}
	}
	return receiver
}

func allRoutes(r *amRoute) []*amRoute {
	out := []*amRoute{r}
	for _, c := range r.Routes {
		out = append(out, allRoutes(c)...)
	}
	return out
}

// Every matcher of a route or an inhibit rule selects an alert that exists (a renamed alert or
// a severity typo would silently match nothing), and only names labels the alerts carry.
func TestAlertmanagerMatchersSelectAlerts(t *testing.T) {
	c := loadAlertmanager(t)
	alerts := alertLabels(t)
	check := func(where string, list []string) {
		ms := parseMatchers(t, where, list)
		selected := false
		for _, labels := range alerts {
			if matchAll(ms, labels) {
				selected = true
			}
		}
		if !selected {
			t.Errorf("%s: matchers %v select none of the alerts in %s", where, list, rulesFile)
		}
		for _, m := range ms {
			carried := false
			for _, labels := range alerts {
				_, ok := labels[m.name]
				carried = carried || ok
			}
			if !carried {
				t.Errorf("%s: no alert has the label %q", where, m.name)
			}
		}
	}
	for i, r := range allRoutes(c.Route)[1:] {
		check("route "+string(rune('1'+i)), r.Matchers)
	}
	for i, r := range c.InhibitRules {
		where := "inhibit rule " + string(rune('1'+i))
		check(where+" source", r.SourceMatchers)
		check(where+" target", r.TargetMatchers)
	}
}

// Critical and warning alerts end up at different receivers, and every alert of one severity
// at the same one.
func TestAlertmanagerRoutesBySeverity(t *testing.T) {
	c := loadAlertmanager(t)
	if c.Route.Receiver == "" {
		t.Fatal("the top route needs a receiver")
	}
	bySeverity := map[string]map[string]bool{}
	for name, labels := range alertLabels(t) {
		r := receiverFor(t, c.Route, "", labels)
		s := labels["severity"]
		if bySeverity[s] == nil {
			bySeverity[s] = map[string]bool{}
		}
		bySeverity[s][r] = true
		t.Logf("%s (%s) -> %s", name, s, r)
	}
	if len(bySeverity) < 2 {
		t.Fatalf("severities %v; the rules should have critical and warning alerts", bySeverity)
	}
	seen := map[string]string{}
	for s, receivers := range bySeverity {
		if len(receivers) != 1 {
			t.Errorf("%s alerts go to several receivers %v", s, receivers)
		}
		for r := range receivers {
			if other, ok := seen[r]; ok {
				t.Errorf("%s and %s alerts both go to %s", s, other, r)
			}
			seen[r] = s
		}
	}
}

func TestAlertmanagerReceivers(t *testing.T) {
	c := loadAlertmanager(t)
	defined := map[string]bool{}
	for _, r := range c.Receivers {
		if defined[r.Name] {
			t.Errorf("receiver %s defined twice", r.Name)
		}
		defined[r.Name] = true
		if len(r.WebhookConfigs) == 0 {
			t.Errorf("receiver %s has no webhook (the example needs no secrets)", r.Name)
		}
		if len(r.EmailConfigs) != 1 {
			t.Errorf("receiver %s has %d email_configs, want 1", r.Name, len(r.EmailConfigs))
			continue
		}
		// Plain text from the repo's templates, through the one mail server under global.
		e := r.EmailConfigs[0]
		if e.Headers["Subject"] != `{{ template "pulsewatch.title" . }}` || e.Text != `{{ template "pulsewatch.body" . }}` {
			t.Errorf("receiver %s: subject %q, text %q, want the pulsewatch templates", r.Name, e.Headers["Subject"], e.Text)
		}
		if e.HTML == nil || *e.HTML != "" {
			t.Errorf("receiver %s: html must be empty, or Alertmanager adds its own message", r.Name)
		}
		if !e.SendResolved || e.Smarthost != "" || !strings.HasSuffix(e.To, "@example.com") {
			t.Errorf("receiver %s: email %+v, want send_resolved, the global smarthost and an example.com address", r.Name, e)
		}
	}
	used := map[string]bool{}
	for _, r := range allRoutes(c.Route) {
		if r.Receiver != "" && !defined[r.Receiver] {
			t.Errorf("a route sends to receiver %s, which isn't defined", r.Receiver)
		}
		used[r.Receiver] = true
	}
	for name := range defined {
		if !used[name] {
			t.Errorf("receiver %s isn't used by any route", name)
		}
	}
}

// group_by and an inhibit rule's equal name labels the alerts concerned carry: equal on a label
// one side lacks only matches alerts that both lack it, which is not what was meant.
func TestAlertmanagerLabelsExist(t *testing.T) {
	c := loadAlertmanager(t)
	alerts := alertLabels(t)
	for _, r := range allRoutes(c.Route) {
		for _, l := range r.GroupBy {
			found := l == "..."
			for _, labels := range alerts {
				_, ok := labels[l]
				found = found || ok
			}
			if !found {
				t.Errorf("group_by %s: no alert has that label", l)
			}
		}
	}
	severity := map[string]int{"warning": 1, "critical": 2}
	for i, r := range c.InhibitRules {
		where := "inhibit rule " + string(rune('1'+i))
		if len(r.Equal) == 0 {
			t.Errorf("%s: no equal, so one target's alert would silence every target's", where)
		}
		source := parseMatchers(t, where, r.SourceMatchers)
		target := parseMatchers(t, where, r.TargetMatchers)
		for name, labels := range alerts {
			isSource, isTarget := matchAll(source, labels), matchAll(target, labels)
			if isSource && isTarget {
				t.Errorf("%s: %s would inhibit itself", where, name)
			}
			if !isSource && !isTarget {
				continue
			}
			for _, l := range r.Equal {
				if _, ok := labels[l]; !ok {
					t.Errorf("%s: equal %s, but %s has no such label", where, l, name)
				}
			}
			if !isSource {
				continue
			}
			for other, ol := range alerts {
				if matchAll(target, ol) && severity[labels["severity"]] < severity[ol["severity"]] {
					t.Errorf("%s: %s (%s) would silence the more severe %s (%s)", where,
						name, labels["severity"], other, ol["severity"])
				}
			}
		}
	}
}

// Compose runs Alertmanager, Mailpit and the webhook receiver only with the "alerts" profile, on
// 127.0.0.1, with this config; the webhooks point at the receiver's service; Prometheus finds
// Alertmanager under its service name and port.
func TestComposeAlertmanager(t *testing.T) {
	var compose struct {
		Services map[string]struct {
			Image    string   `yaml:"image"`
			Profiles []string `yaml:"profiles"`
			Ports    []string `yaml:"ports"`
			Volumes  []string `yaml:"volumes"`

			Environment map[string]string `yaml:"environment"`
		} `yaml:"services"`
	}
	data, err := os.ReadFile("../../docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, &compose); err != nil {
		t.Fatal(err)
	}
	am, ok := compose.Services["alertmanager"]
	if !ok {
		t.Fatal("docker-compose.yml has no alertmanager service")
	}
	if !regexp.MustCompile(`^prom/alertmanager:v\d+\.\d+\.\d+$`).MatchString(am.Image) {
		t.Errorf("alertmanager image %q isn't pinned to a version", am.Image)
	}
	if !slices.Contains(am.Volumes, "./examples/"+alertmanagerFile+":/etc/alertmanager/alertmanager.yml:ro") {
		t.Errorf("alertmanager volumes %v don't mount %s", am.Volumes, alertmanagerFile)
	}
	// templates: paths are relative to the config, mounted as /etc/alertmanager/alertmanager.yml.
	if !slices.Contains(am.Volumes, "./examples/"+templatesDir+":/etc/alertmanager/"+path.Base(templatesDir)+":ro") {
		t.Errorf("alertmanager volumes %v don't mount %s next to the config", am.Volumes, templatesDir)
	}
	for _, name := range []string{"pulsewatch", "prometheus", "grafana"} {
		if s, ok := compose.Services[name]; !ok || len(s.Profiles) > 0 {
			t.Errorf("service %s: missing or in profiles %v; plain docker compose up should start it", name, s.Profiles)
		}
	}
	// As committed, email goes to Mailpit, a service of the alerts profile that delivers nothing
	// (no relay or forwarding configured), so no login either.
	global := loadAlertmanager(t).Global
	mail, ok := compose.Services["mailpit"]
	if !ok || !slices.Equal(mail.Profiles, []string{"alerts"}) {
		t.Errorf("mailpit: missing or in profiles %v, want alerts", mail.Profiles)
	}
	if !regexp.MustCompile(`^axllent/mailpit:v\d+\.\d+\.\d+$`).MatchString(mail.Image) {
		t.Errorf("mailpit image %q isn't pinned to a version", mail.Image)
	}
	for name := range mail.Environment {
		if name != "MP_DISABLE_VERSION_CHECK" {
			t.Errorf("mailpit sets %s; it must not relay or forward mail", name)
		}
	}
	if global["smtp_smarthost"] != "mailpit:1025" {
		t.Errorf("smtp_smarthost %v, want mailpit:1025", global["smtp_smarthost"])
	}
	for name := range global {
		if strings.Contains(name, "auth") {
			t.Errorf("alertmanager.yml sets %s; the example needs no credentials", name)
		}
	}
	if !slices.Contains(am.Volumes, "./examples/alertmanager/secrets:/etc/alertmanager/secrets:ro") {
		t.Errorf("alertmanager volumes %v don't mount the secrets directory", am.Volumes)
	}
	// Only the status page is meant to be reached from other machines; Prometheus,
	// Grafana and Alertmanager have no login (or a default one) and stay on 127.0.0.1.
	for name, s := range compose.Services {
		if name == "pulsewatch" {
			continue
		}
		for _, p := range s.Ports {
			if !strings.HasPrefix(p, "127.0.0.1:") {
				t.Errorf("service %s publishes %s on every interface, want 127.0.0.1", name, p)
			}
		}
	}
	if !slices.Contains(am.Profiles, "alerts") {
		t.Errorf("alertmanager profiles %v, want alerts (off by default)", am.Profiles)
	}

	for _, r := range loadAlertmanager(t).Receivers {
		for _, w := range r.WebhookConfigs {
			u, err := url.Parse(w.URL)
			if err != nil {
				t.Errorf("receiver %s: %v", r.Name, err)
				continue
			}
			s, ok := compose.Services[u.Hostname()]
			if !ok || !slices.Contains(s.Profiles, "alerts") {
				t.Errorf("receiver %s posts to %s, not to a service of the alerts profile", r.Name, u.Host)
			}
		}
	}

	type discovery struct {
		JobName      string `yaml:"job_name"`
		DNSSDConfigs []struct {
			Names []string `yaml:"names"`
			Type  string   `yaml:"type"`
			Port  int      `yaml:"port"`
		} `yaml:"dns_sd_configs"`
		StaticConfigs []any `yaml:"static_configs"`
	}
	var prom struct {
		Alerting struct {
			Alertmanagers []discovery `yaml:"alertmanagers"`
		} `yaml:"alerting"`
		ScrapeConfigs []discovery `yaml:"scrape_configs"`
	}
	loadYAML(t, "prometheus.yml", &prom)
	found := false
	for _, a := range prom.Alerting.Alertmanagers {
		// A static target that isn't running would be an error at every evaluation with
		// alerts; a DNS name that doesn't resolve is just no Alertmanager.
		if len(a.StaticConfigs) > 0 {
			t.Error("prometheus.yml: static Alertmanager targets fail while the alerts profile is off; use dns_sd_configs")
		}
		for _, d := range a.DNSSDConfigs {
			if slices.Contains(d.Names, "alertmanager") && d.Type == "A" && d.Port == 9093 {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("prometheus.yml alerting %+v doesn't find the alertmanager service (A record, port 9093)", prom.Alerting)
	}
	if !slices.Contains(am.Ports, "127.0.0.1:9093:9093") {
		t.Errorf("alertmanager ports %v, want 127.0.0.1:9093:9093", am.Ports)
	}
	// It is scraped where the alerts are sent. A static target would be down, and so an alert,
	// whenever the profile is off.
	i := slices.IndexFunc(prom.ScrapeConfigs, func(c discovery) bool { return c.JobName == "alertmanager" })
	if i < 0 {
		t.Fatal("prometheus.yml has no scrape job alertmanager")
	}
	job := prom.ScrapeConfigs[i]
	job.JobName = ""
	if len(prom.Alerting.Alertmanagers) != 1 || !reflect.DeepEqual(job, prom.Alerting.Alertmanagers[0]) {
		t.Errorf("prometheus.yml scrapes Alertmanager at %+v but sends alerts to %+v", job, prom.Alerting.Alertmanagers)
	}
}
