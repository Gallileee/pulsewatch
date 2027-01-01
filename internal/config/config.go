// Package config reads and checks the YAML file that lists what Pulsewatch watches.
package config

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // time zones for repeating maintenance, also where the system has none

	"gopkg.in/yaml.v3"
)

// Check types.
const (
	TypeHTTP = "http"
	TypeTLS  = "tls"
	TypeDNS  = "dns"
	TypeTCP  = "tcp"
	// TypeHeartbeat isn't checked: a job calls Pulsewatch, and silence is an outage.
	TypeHeartbeat = "heartbeat"
)

// Alert formats.
const (
	FormatWebhook = "webhook"
	FormatDiscord = "discord"
	FormatSlack   = "slack"
	FormatEmail   = "email"
)

// How an email alert talks to its SMTP server.
const (
	// SecurityStartTLS connects in plain text and switches to TLS before anything else is sent
	// (port 587). If the server doesn't offer STARTTLS, nothing is sent.
	SecurityStartTLS = "starttls"
	// SecurityTLS uses TLS from the start (port 465).
	SecurityTLS = "tls"
	// SecurityNone sends in plain text, for a local test server like Mailpit. No password then.
	SecurityNone = "none"
)

// MinInterval is the shortest interval between two checks of one target.
const MinInterval = 5 * time.Second

// MaxMaintenance is the longest a maintenance window may last: a window that never ends would
// hide real outages for good.
const MaxMaintenance = 7 * 24 * time.Hour

// Time is a moment written in RFC 3339 with a time zone, such as 2026-11-24T22:00:00Z or
// 2026-11-24T23:00:00+01:00.
type Time struct{ time.Time }

// UnmarshalYAML reads an RFC 3339 time; one without a zone is an error, not a guess.
func (t *Time) UnmarshalYAML(node *yaml.Node) error {
	parsed, err := time.Parse(time.RFC3339, node.Value)
	if node.Kind != yaml.ScalarNode || err != nil {
		return fmt.Errorf("line %d: %q isn't a time like 2026-11-24T22:00:00Z (RFC 3339, with a zone)", node.Line, node.Value)
	}
	t.Time = parsed
	return nil
}

// Duration is a time.Duration written as "30s", "5m" or "1h30m" in YAML.
type Duration time.Duration

// UnmarshalYAML reads a Go duration string.
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	var text string
	if err := node.Decode(&text); err != nil {
		return fmt.Errorf("line %d: a duration like 30s or 5m: %w", node.Line, err)
	}
	parsed, err := time.ParseDuration(text)
	if err != nil {
		return fmt.Errorf("line %d: %q isn't a duration like 30s or 5m", node.Line, text)
	}
	*d = Duration(parsed)
	return nil
}

// Config is the whole file.
type Config struct {
	// Title of the status page.
	Title string `yaml:"title"`
	// Listen is the address of the web server, ":8080" by default.
	Listen string `yaml:"listen"`
	// DataFile keeps the history across restarts; empty keeps it in memory only. A cluster takes the
	// history in it over, once, and keeps its own in Cluster.DataDir.
	DataFile string `yaml:"data_file"`
	// MaxConcurrent limits how many checks run at the same time (10 by default).
	MaxConcurrent int `yaml:"max_concurrent"`
	// PublicURL is where the status page is reachable, linked from alerts and the incident feed.
	PublicURL string   `yaml:"public_url"`
	Incidents Incident `yaml:"incidents"`
	Alerts    []Alert  `yaml:"alerts"`
	Targets   []Target `yaml:"targets"`
	// Maintenance lists planned downtime.
	Maintenance []Maintenance `yaml:"maintenance"`
	// Cluster is set when several Pulsewatches in different places work as one.
	Cluster *Cluster `yaml:"cluster"`
}

// Maintenance is planned downtime. While it lasts, a failed check of a target it covers opens
// no incident, sends no alert and doesn't count against the uptime; the status page shows it
// from when it's announced (in the config) until it ends.
type Maintenance struct {
	Title string `yaml:"title"`
	Start Time   `yaml:"start"`
	End   Time   `yaml:"end"`
	// Targets are the names of the targets it covers; empty covers all of them.
	Targets []string `yaml:"targets"`
	// Note says more on the status page (what changes, whom to ask).
	Note string `yaml:"note"`
	// Repeat is "daily" or "weekly": Start and End are then the first time, and it comes back
	// at the same time of day (and weekday) for good. Empty is once.
	Repeat string `yaml:"repeat"`
	// TimeZone (an IANA name such as Europe/Prague) keeps a repeating window at the same local
	// time across daylight saving changes. Without it, the offset written in Start is kept.
	TimeZone string `yaml:"time_zone"`
	// Notify sends an alert (to every one in alerts) when each of its times starts and ends.
	Notify bool `yaml:"notify"`
	// TargetIDs are the covered targets' IDs, filled in from Targets.
	TargetIDs []string `yaml:"-"`
	// zone is TimeZone loaded, or nil.
	zone *time.Location
}

// Repeats.
const (
	RepeatDaily  = "daily"
	RepeatWeekly = "weekly"
)

// period is the days between two times of a repeating window; 0 for a one-off.
func (w Maintenance) period() int {
	switch w.Repeat {
	case RepeatDaily:
		return 1
	case RepeatWeekly:
		return 7
	}
	return 0
}

// nth is the window's n-th time (the first is 0), as a one-off window. Its start is the
// same wall-clock time, n periods of days after Start, in TimeZone (or Start's own offset);
// it lasts as long as the first.
func (w Maintenance) nth(n int) Maintenance {
	first := w.Start.Time
	if w.zone != nil {
		first = first.In(w.zone)
	} else {
		// When the written offset matches the machine's zone, time.Parse puts Start in that
		// zone, which would follow its daylight saving: keep just the offset written.
		_, offset := first.Zone()
		first = first.In(time.FixedZone("", offset))
	}
	start := first.AddDate(0, 0, n*w.period())
	one := w
	one.Repeat, one.Start, one.End = "", Time{start}, Time{start.Add(w.End.Sub(w.Start.Time))}
	return one
}

// Occurrences are the times of the window that overlap [from, to), oldest first; a one-off
// window is its only time. limit caps how many come back.
func (w Maintenance) Occurrences(from, to time.Time, limit int) []Maintenance {
	var out []Maintenance
	if w.period() == 0 {
		if w.End.After(from) && w.Start.Before(to) {
			out = append(out, w)
		}
		return out
	}
	// Start a little early: daylight saving moves a time by an hour, never by a day.
	day := 24 * time.Hour * time.Duration(w.period())
	n := max(0, int(from.Sub(w.End.Time)/day)-1)
	for ; len(out) < limit; n++ {
		one := w.nth(n)
		if !one.Start.Before(to) {
			break
		}
		if one.End.After(from) {
			out = append(out, one)
		}
	}
	return out
}

// At is the window's time going on at t, if any.
func (w Maintenance) At(t time.Time) (Maintenance, bool) {
	for _, one := range w.Occurrences(t, t.Add(time.Nanosecond), 1) {
		return one, true
	}
	return Maintenance{}, false
}

// Next is the window's time going on at t, or else the next one; false when it's all over.
func (w Maintenance) Next(t time.Time) (Maintenance, bool) {
	if w.period() == 0 {
		return w, t.Before(w.End.Time)
	}
	if t.Before(w.Start.Time) {
		return w.nth(0), true
	}
	// One starts within a period (and the hour daylight saving can add).
	return w.Occurrences(t, t.Add(24*time.Hour*time.Duration(w.period()+1)), 1)[0], true
}

// Active reports whether the window (or one of its times) is going on at t: from Start up to,
// not including, End.
func (w Maintenance) Active(t time.Time) bool {
	_, ok := w.At(t)
	return ok
}

// Covers reports whether the window includes the target.
func (w Maintenance) Covers(id string) bool {
	return len(w.TargetIDs) == 0 || slices.Contains(w.TargetIDs, id)
}

// InMaintenance is the first window that covers the target at t, if any: for a repeating
// window, its time going on at t.
func InMaintenance(windows []Maintenance, id string, t time.Time) (Maintenance, bool) {
	for _, w := range windows {
		if !w.Covers(id) {
			continue
		}
		if one, ok := w.At(t); ok {
			return one, true
		}
	}
	return Maintenance{}, false
}

// Incident sets when an outage starts and ends.
type Incident struct {
	// FailuresToOpen is how many failed checks in a row open an incident (2 by default).
	FailuresToOpen int `yaml:"failures_to_open"`
	// SuccessesToResolve is how many good checks in a row close it (2 by default).
	SuccessesToResolve int `yaml:"successes_to_resolve"`
}

// Alert is where notifications go.
type Alert struct {
	Name string `yaml:"name"`
	// Format is webhook (the incident as JSON), discord, slack or email.
	Format string `yaml:"format"`
	// URL may use ${VARIABLE}s, so a webhook's secret stays out of the file.
	URL string `yaml:"url"`

	// The rest is for email.

	// SMTP is the mail server as host:port.
	SMTP string `yaml:"smtp"`
	// Security is starttls (the default), tls or none.
	Security string `yaml:"security"`
	// Username and Password log in to the server (both or neither); use ${VARIABLE}s.
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	// From is the sender, for example "pulsewatch <alerts@example.com>".
	From string `yaml:"from"`
	// To lists the recipients.
	To []string `yaml:"to"`
}

// Target is one thing to watch.
type Target struct {
	// ID is made from the name: lower case, dashes.
	ID   string `yaml:"-"`
	Name string `yaml:"name"`
	// Type is http (the default), tls, dns, tcp or heartbeat.
	Type string `yaml:"type"`
	// URL to request (http).
	URL string `yaml:"url"`
	// Host to connect to (tls: host or host:port, 443 by default; tcp: host:port) or to resolve (dns).
	Host     string   `yaml:"host"`
	Interval Duration `yaml:"interval"`
	Timeout  Duration `yaml:"timeout"`
	// ExpectStatus lists the good HTTP status codes; empty means 200-399.
	ExpectStatus []int `yaml:"expect_status"`
	// ExpectBody must appear in the response body.
	ExpectBody string `yaml:"expect_body"`
	// ExpectJSON: the answer must be JSON with these values, or values that fulfil these
	// conditions. A key is the path to one, with dots between names and array indexes:
	// checks.database.ok, items.0.id.
	ExpectJSON map[string]JSONValue `yaml:"expect_json"`
	// DegradedAfter: a slower answer or connection counts as degraded (http and tcp).
	DegradedAfter Duration `yaml:"degraded_after"`
	// WarnDays: a certificate that expires sooner is degraded (tls, 14 by default).
	WarnDays int `yaml:"warn_days"`
	// ExpectAddresses: the name must resolve to at least one of them (dns).
	ExpectAddresses []string `yaml:"expect_addresses"`

	// The rest is for heartbeats, whose Interval is how often they are judged.

	// Period is how often the job runs.
	Period Duration `yaml:"period"`
	// Schedule is when it runs, as in a crontab, in TimeZone. Instead of Period.
	Schedule string `yaml:"schedule"`
	TimeZone string `yaml:"time_zone"`
	// Cron is Schedule and TimeZone, read; nil with a Period.
	Cron *Schedule `yaml:"-"`
	// Grace is how much later than that its ping may come.
	Grace Duration `yaml:"grace"`
	// MaxRun: a run that began (a ping to /start) must end within it. 0: no limit of its own.
	MaxRun Duration `yaml:"max_run"`
	// Secret is what the job shows to be heard; use a ${VARIABLE}, or SecretFile to read it from a file.
	// Parse keeps only SecretSum.
	Secret     string `yaml:"secret"`
	SecretFile string `yaml:"secret_file"`
	// SecretSum is the secret's SHA-256.
	SecretSum [sha256.Size]byte `yaml:"-"`
	// These were written as 0.
	zeroGrace, zeroMaxRun bool
	// noSchedule is what is wrong with Schedule or TimeZone.
	noSchedule error
}

var envVar = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Load reads the file at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse reads a config from YAML, fills in the defaults and checks it. ${VARIABLE}s in values
// (not in comments) are replaced from the environment; one that isn't set is an error.
func Parse(data []byte) (*Config, error) {
	var cfg Config
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, readable(err)
	}
	if err := cfg.expand(); err != nil {
		return nil, err
	}
	items := listItems(data)
	for i := range cfg.Targets { // a grace of 0 isn't one that was left out
		t := &cfg.Targets[i]
		t.zeroGrace = t.Grace == 0 && i < len(items["targets"]) && hasKey(items["targets"][i], "grace")
		if t.Schedule == "" && i < len(items["targets"]) && hasKey(items["targets"][i], "schedule") {
			t.Schedule = " " // empty isn't left out either
		}
		t.zeroMaxRun = t.MaxRun == 0 && i < len(items["targets"]) && hasKey(items["targets"][i], "max_run")
	}
	cfg.defaults()
	unread := cfg.readSecrets()
	if err := errors.Join(unread, cfg.validate(items)); err != nil {
		return nil, err
	}
	cfg.hideSecrets()
	return &cfg, nil
}

// expand replaces the ${VARIABLE}s in the text fields from the environment.
func (c *Config) expand() error {
	var missing []string
	replace := func(s *string) {
		*s = envVar.ReplaceAllStringFunc(*s, func(m string) string {
			name := envVar.FindStringSubmatch(m)[1]
			value, ok := os.LookupEnv(name)
			if !ok && !slices.Contains(missing, name) {
				missing = append(missing, name)
			}
			return value
		})
	}
	for _, s := range []*string{&c.Title, &c.Listen, &c.DataFile, &c.PublicURL} {
		replace(s)
	}
	if c.Cluster != nil {
		for _, s := range []*string{&c.Cluster.Node, &c.Cluster.Listen, &c.Cluster.Secret, &c.Cluster.DataDir} {
			replace(s)
		}
		for i := range c.Cluster.Nodes {
			replace(&c.Cluster.Nodes[i].Name)
			replace(&c.Cluster.Nodes[i].URL)
		}
	}
	for i := range c.Alerts {
		a := &c.Alerts[i]
		for _, s := range []*string{&a.Name, &a.URL, &a.SMTP, &a.Username, &a.Password, &a.From} {
			replace(s)
		}
		for j := range a.To {
			replace(&a.To[j])
		}
	}
	for i := range c.Targets {
		t := &c.Targets[i]
		for _, s := range []*string{&t.Name, &t.URL, &t.Host, &t.ExpectBody, &t.Secret, &t.SecretFile, &t.Schedule, &t.TimeZone} {
			replace(s)
		}
		for path, value := range t.ExpectJSON {
			if text, ok := value.Value.(string); ok {
				replace(&text)
				t.ExpectJSON[path] = JSONValue{Value: text}
			}
			if value.Condition == nil {
				continue
			}
			for j, one := range value.Condition.OneOf {
				if text, ok := one.(string); ok {
					replace(&text)
					value.Condition.OneOf[j] = text
				}
			}
		}
	}
	for i := range c.Maintenance {
		replace(&c.Maintenance[i].Title)
		replace(&c.Maintenance[i].Note)
	}
	if len(missing) > 0 {
		return fmt.Errorf("environment variables not set: %s", strings.Join(missing, ", "))
	}
	return nil
}

func (c *Config) defaults() {
	if c.Title == "" {
		c.Title = "Status"
	}
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if c.MaxConcurrent == 0 {
		c.MaxConcurrent = 10
	}
	if c.Incidents.FailuresToOpen == 0 {
		c.Incidents.FailuresToOpen = 2
	}
	if c.Incidents.SuccessesToResolve == 0 {
		c.Incidents.SuccessesToResolve = 2
	}
	for i := range c.Alerts {
		a := &c.Alerts[i]
		if a.Format == "" {
			a.Format = FormatWebhook
		}
		if a.Format == FormatEmail && a.Security == "" {
			a.Security = SecurityStartTLS
		}
	}
	for i := range c.Targets {
		t := &c.Targets[i]
		t.ID = Slug(t.Name)
		if t.Type == "" {
			t.Type = TypeHTTP
		}
		if t.Type == TypeHeartbeat {
			t.heartbeatDefaults()
		}
		if t.Interval == 0 {
			t.Interval = Duration(time.Minute)
		}
		if t.Timeout == 0 {
			t.Timeout = Duration(min(10*time.Second, time.Duration(t.Interval)/2))
		}
		if t.Type == TypeTLS && t.WarnDays == 0 {
			t.WarnDays = 14
		}
	}
	for i := range c.Maintenance {
		w := &c.Maintenance[i]
		w.TargetIDs = nil
		for _, name := range w.Targets {
			w.TargetIDs = append(w.TargetIDs, Slug(name))
		}
		w.zone = nil
		if w.TimeZone != "" && w.TimeZone != "Local" {
			w.zone, _ = time.LoadLocation(w.TimeZone) // nil: validate says so
		}
	}
}

// validate lists every problem. items are the lists' items as written (see listItems).
func (c *Config) validate(items map[string][]*yaml.Node) error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	// item names the i-th item of a list, with its line: line 12: target "Web".
	item := func(list string, i int, kind, name string) string {
		where := fmt.Sprintf("%s[%d]", list, i)
		if name != "" {
			where = fmt.Sprintf("%s %q", kind, name)
		}
		if i < len(items[list]) {
			where = fmt.Sprintf("line %d: %s", items[list][i].Line, where)
		}
		return where
	}
	if c.MaxConcurrent < 1 {
		add("max_concurrent must be at least 1")
	}
	if c.Incidents.FailuresToOpen < 1 || c.Incidents.SuccessesToResolve < 1 {
		add("incidents: failures_to_open and successes_to_resolve must be at least 1")
	}
	if c.PublicURL != "" {
		if problem := publicURLProblem(c.PublicURL); problem != "" {
			add("public_url %s", problem) // not shown: it may hold a password
		}
	}
	for i, a := range c.Alerts {
		where := item("alerts", i, "alert", a.Name)
		switch a.Format {
		case FormatWebhook, FormatDiscord, FormatSlack:
			if !isHTTPURL(a.URL) {
				add("%s: url isn't an http(s) URL", where) // not shown: it may hold a secret
			}
		case FormatEmail:
			for _, problem := range a.emailProblems() {
				add("%s: %s", where, problem)
			}
		default:
			add("%s: format %q isn't webhook, discord, slack or email", where, a.Format)
		}
	}
	if c.Cluster != nil {
		for _, problem := range c.Cluster.problems() {
			add("cluster: %s", problem)
		}
	}
	if len(c.Targets) == 0 {
		add("targets: nothing to watch")
	}
	seen := map[string]bool{}
	for i, t := range c.Targets {
		where := item("targets", i, "target", t.Name)
		if t.ID == "" {
			add("%s: needs a name with a letter or digit", where)
		} else if seen[t.ID] {
			add("%s: another target has the same name", where)
		}
		seen[t.ID] = true
		if time.Duration(t.Interval) < MinInterval {
			add("%s: interval must be at least %s", where, MinInterval)
		}
		if t.Timeout <= 0 || t.Timeout >= t.Interval {
			add("%s: timeout must be more than 0 and less than the interval", where)
		}
		if len(t.ExpectJSON) == 0 && i < len(items["targets"]) && hasKey(items["targets"][i], "expect_json") {
			add("%s: expect_json is empty: list the values to expect, or leave it out", where)
		}
		switch t.Type {
		case TypeHTTP:
			if !isHTTPURL(t.URL) {
				add("%s: url isn't an http(s) URL", where) // not shown: it may hold a secret
			}
			for _, code := range t.ExpectStatus {
				if code < 100 || code > 599 {
					add("%s: expect_status %d isn't an HTTP status", where, code)
				}
			}
			for _, path := range slices.Sorted(maps.Keys(t.ExpectJSON)) {
				if slices.Contains(strings.Split(path, "."), "") {
					add("%s: expect_json: %q isn't a path like status or checks.database.ok", where, path)
				}
			}
			if t.Host != "" || t.WarnDays != 0 || len(t.ExpectAddresses) > 0 {
				add("%s: host, warn_days and expect_addresses are for tls, dns and tcp targets", where)
			}
		case TypeTLS:
			if _, _, err := SplitHostPort(t.Host, "443"); err != nil {
				add("%s: host %q: %v", where, t.Host, err)
			}
			if t.WarnDays < 0 {
				add("%s: warn_days can't be negative", where)
			}
		case TypeDNS:
			if t.Host == "" || strings.ContainsAny(t.Host, ":/ ") {
				add("%s: host %q isn't a name to resolve", where, t.Host)
			}
			for _, a := range t.ExpectAddresses {
				if net.ParseIP(a) == nil {
					add("%s: expect_addresses: %q isn't an IP address", where, a)
				}
			}
		case TypeTCP:
			if _, port, err := SplitHostPort(t.Host, ""); err != nil || !isPort(port) {
				add("%s: host isn't host:port, like db.example.com:5432", where) // not shown: it may be a pasted URL
			}
			if t.WarnDays != 0 || len(t.ExpectAddresses) > 0 {
				add("%s: warn_days is for tls targets, expect_addresses for dns targets", where)
			}
		case TypeHeartbeat:
			for _, problem := range t.heartbeatProblems() {
				add("%s: %s", where, problem)
			}
			for _, key := range []string{"interval", "timeout", "host", "warn_days", "expect_addresses"} {
				if i < len(items["targets"]) && hasKey(items["targets"][i], key) {
					add("%s: %s is for targets that Pulsewatch checks; a heartbeat has period or schedule, grace and max_run", where, key)
				}
			}
		default:
			add("%s: type %q isn't http, tls, dns, tcp or heartbeat", where, t.Type)
		}
		if t.Type != TypeHeartbeat && (t.Period != 0 || t.Schedule != "" || t.TimeZone != "" || t.Grace != 0 || t.MaxRun != 0 || t.Secret != "" || t.SecretFile != "") {
			add("%s: period, schedule, time_zone, grace, max_run, secret and secret_file are for heartbeat targets", where)
		}
		if t.Type != TypeHTTP && (t.URL != "" || len(t.ExpectStatus) > 0 || t.ExpectBody != "" || len(t.ExpectJSON) > 0) {
			add("%s: url, expect_status, expect_body and expect_json are for http targets", where)
		}
		if t.DegradedAfter != 0 && t.Type != TypeHTTP && t.Type != TypeTCP {
			add("%s: degraded_after is for http and tcp targets", where)
		}
	}
	for i, w := range c.Maintenance {
		where := item("maintenance", i, "maintenance", w.Title)
		if w.Title == "" {
			add("%s: needs a title (it's shown on the status page)", where)
		}
		switch {
		case w.Start.IsZero() || w.End.IsZero():
			add("%s: needs a start and an end", where)
		case !w.End.After(w.Start.Time):
			add("%s: end must be after start", where)
		case w.End.Sub(w.Start.Time) > MaxMaintenance:
			add("%s: lasts longer than %s; split it, or fix what needs that long", where, "7 days")
		case w.period() > 0 && w.End.Sub(w.Start.Time) >= 24*time.Hour*time.Duration(w.period()):
			add("%s: a %s window must end before it starts again", where, w.Repeat)
		}
		switch w.Repeat {
		case "", RepeatDaily, RepeatWeekly:
		default:
			add("%s: repeat %q isn't daily or weekly", where, w.Repeat)
		}
		if w.TimeZone != "" {
			if w.Repeat == "" {
				add("%s: time_zone is for repeating windows (a one-off has its offset in start)", where)
			} else if w.zone == nil {
				add("%s: time_zone %q isn't a time zone like Europe/Prague", where, w.TimeZone)
			}
		}
		if w.Notify && len(c.Alerts) == 0 {
			add("%s: notify needs an alert to send to (add one under alerts)", where)
		}
		for j, id := range w.TargetIDs {
			if !seen[id] {
				add("%s: no target named %q", where, w.Targets[j])
			}
		}
	}
	return errors.Join(errs...)
}

// SplitHostPort splits "host" or "host:port", using port when there is none.
func SplitHostPort(hostport, port string) (string, string, error) {
	if hostport == "" {
		return "", "", errors.New("empty")
	}
	if strings.Contains(hostport, "/") {
		return "", "", errors.New("a host, not a URL")
	}
	if net.ParseIP(hostport) != nil {
		return hostport, port, nil // an IPv6 address without brackets has colons but no port
	}
	host, p, err := net.SplitHostPort(hostport)
	if err != nil {
		if strings.Contains(err.Error(), "missing port") {
			return strings.Trim(hostport, "[]"), port, nil
		}
		return "", "", err
	}
	if host == "" {
		return "", "", errors.New("no host")
	}
	return host, p, nil
}

func isPort(s string) bool {
	port, err := strconv.ParseUint(s, 10, 16)
	return err == nil && port > 0
}

// emailProblems lists what's wrong with an email alert. The password is never part of a message.
func (a Alert) emailProblems() []string {
	var problems []string
	if a.URL != "" {
		problems = append(problems, "url is for webhooks; an email alert needs smtp, from and to")
	}
	if host, port, err := net.SplitHostPort(a.SMTP); err != nil || host == "" || port == "" {
		problems = append(problems, fmt.Sprintf("smtp %q isn't host:port (for example smtp.example.com:587)", a.SMTP))
	}
	switch a.Security {
	case SecurityStartTLS, SecurityTLS:
	case SecurityNone:
		if a.Password != "" {
			problems = append(problems, "security none would send the password unencrypted; use starttls or tls")
		}
	default:
		problems = append(problems, fmt.Sprintf("security %q isn't starttls, tls or none", a.Security))
	}
	if (a.Username == "") != (a.Password == "") {
		problems = append(problems, "username and password go together")
	}
	if _, err := mail.ParseAddress(a.From); err != nil {
		problems = append(problems, fmt.Sprintf("from %q isn't an email address", a.From))
	}
	if len(a.To) == 0 {
		problems = append(problems, "to: nobody to send to")
	}
	for _, to := range a.To {
		if _, err := mail.ParseAddress(to); err != nil {
			problems = append(problems, fmt.Sprintf("to %q isn't an email address", to))
		}
	}
	return problems
}

func isHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// pageFile is a last path segment that names a page, not a directory (a directory may have a
// dot too: /my.site).
var pageFile = regexp.MustCompile(`(?i)[^/]+\.(?:x?html?|php|aspx?|jsp|cgi)$`)

// publicURLProblem says why public_url can't be the status page's address, or "". Links are
// made by adding to it (incidents.atom, #target-web), and it's published in them.
func publicURLProblem(s string) string {
	if !isHTTPURL(s) {
		return "isn't an http(s) URL"
	}
	u, _ := url.Parse(s)
	switch file := pageFile.FindString(u.Path); {
	case u.User != nil:
		return "is published: write it without a user name or password"
	case strings.ContainsAny(s, "?#"):
		return "must be the page's address without a ? or #, like https://status.example.com/"
	case file != "":
		return "must be the page's address without the file name " + file + ", like https://status.example.com/"
	}
	return ""
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// Slug turns a name into an ID: "API (EU)" becomes "api-eu".
func Slug(name string) string {
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
}
