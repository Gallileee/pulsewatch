package web

import (
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/incident"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// parsedFeed is an Atom feed as a reader sees it. The namespace is part of the names, so a feed
// without it doesn't parse.
type parsedFeed struct {
	XMLName xml.Name      `xml:"http://www.w3.org/2005/Atom feed"`
	ID      string        `xml:"http://www.w3.org/2005/Atom id"`
	Title   string        `xml:"http://www.w3.org/2005/Atom title"`
	Updated string        `xml:"http://www.w3.org/2005/Atom updated"`
	Author  string        `xml:"http://www.w3.org/2005/Atom author>name"`
	Links   []parsedLink  `xml:"http://www.w3.org/2005/Atom link"`
	Entries []parsedEntry `xml:"http://www.w3.org/2005/Atom entry"`
}

type parsedLink struct {
	Rel  string `xml:"rel,attr"`
	Href string `xml:"href,attr"`
}

type parsedEntry struct {
	ID        string     `xml:"http://www.w3.org/2005/Atom id"`
	Title     string     `xml:"http://www.w3.org/2005/Atom title"`
	Published string     `xml:"http://www.w3.org/2005/Atom published"`
	Updated   string     `xml:"http://www.w3.org/2005/Atom updated"`
	Link      parsedLink `xml:"http://www.w3.org/2005/Atom link"`
	Content   string     `xml:"http://www.w3.org/2005/Atom content"`
}

var uuidURN = regexp.MustCompile(`^urn:uuid:[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// parseFeed reads a feed and checks what RFC 4287 asks of every one.
func parseFeed(t *testing.T, data []byte) parsedFeed {
	t.Helper()
	var f parsedFeed
	if err := xml.Unmarshal(data, &f); err != nil {
		t.Fatalf("%v in:\n%s", err, data)
	}
	if !uuidURN.MatchString(f.ID) || f.Title == "" || f.Author == "" {
		t.Errorf("feed id %q, title %q, author %q", f.ID, f.Title, f.Author)
	}
	ids, last := map[string]bool{f.ID: true}, ""
	for i, e := range f.Entries {
		if !uuidURN.MatchString(e.ID) || ids[e.ID] {
			t.Errorf("entry %q: id %q is no urn:uuid or not unique", e.Title, e.ID)
		}
		ids[e.ID] = true
		if e.Title == "" || e.Content == "" || e.Link.Href == "" || e.Published != e.Updated {
			t.Errorf("incomplete entry %+v", e)
		}
		at, err := time.Parse(time.RFC3339, e.Updated)
		if err != nil || at.Format("2006-01-02T15:04:05Z") != e.Updated {
			t.Errorf("entry %q: time %q isn't RFC 3339 in UTC", e.Title, e.Updated)
		}
		if i > 0 && e.Updated > last {
			t.Errorf("entry %q (%s) after an older one (%s)", e.Title, e.Updated, last)
		}
		last = e.Updated
	}
	if len(f.Entries) > 0 && f.Updated != f.Entries[0].Updated {
		t.Errorf("feed updated %q, newest entry %q", f.Updated, f.Entries[0].Updated)
	}
	return f
}

func titles(f parsedFeed) string {
	var out []string
	for _, e := range f.Entries {
		out = append(out, e.Updated[len("2026-"):]+" "+e.Title)
	}
	return strings.Join(out, "\n")
}

func TestFeed(t *testing.T) {
	st := fixture() // API is down since 11:58, Website <b> was down for an hour two days ago
	st.SaveIncident(incident.Incident{ID: "old-1", TargetID: "old", TargetName: "Old", Started: now.Add(-20 * time.Hour),
		Resolved: ptr(now.Add(-19 * time.Hour)), Cause: "timed out", Removed: true})
	ws := append(slices.Clone(windows), mw("Long ago", -100*24*time.Hour, -100*24*time.Hour+time.Hour))
	repeating := mw("Backups", -30*time.Minute, 30*time.Minute)
	repeating.Repeat = config.RepeatDaily
	f := parseFeed(t, Feed("Acme status", "https://status.test/acme", targets, append(ws, repeating), st, now))
	want := strings.Join([]string{
		"11-21T11:58:00Z Down: API",
		"11-21T11:30:00Z Maintenance started: Database <upgrade>",
		"11-21T10:00:00Z Maintenance completed: Over",
		"11-21T09:00:00Z Maintenance started: Over",
		"11-20T17:00:00Z No longer monitored: Old",
		"11-20T16:00:00Z Down: Old",
		"11-19T13:00:00Z Resolved: Website <b>",
		"11-19T12:00:00Z Down: Website <b>",
	}, "\n")
	if got := titles(f); got != want {
		t.Errorf("entries:\n%s\nwant:\n%s", got, want)
	}
	if f.Title != "Acme status: incidents" || !slices.Equal(f.Links, []parsedLink{
		{"alternate", "https://status.test/acme/"}, {"self", "https://status.test/acme/incidents.atom"}}) {
		t.Errorf("title %q, links %+v", f.Title, f.Links)
	}
	for title, want := range map[string][2]string{
		"Down: API":                   {"https://status.test/acme/#target-api", "HTTP 503 <oops>\nDown since 21 Nov 2026, 11:58 UTC."},
		"Resolved: Website <b>":       {"https://status.test/acme/#target-web", "Up again after 1h 0m. It was down from 19 Nov 2026, 12:00 UTC to 19 Nov 2026, 13:00 UTC: timed out"},
		"No longer monitored: Old":    {"https://status.test/acme/", "It was down from 20 Nov 2026, 16:00 UTC and hadn't recovered when its monitoring ended, 20 Nov 2026, 17:00 UTC."},
		"Maintenance completed: Over": {"https://status.test/acme/", "Planned: 21 Nov 2026, 09:00–10:00 UTC. Affects: "},
	} {
		i := slices.IndexFunc(f.Entries, func(e parsedEntry) bool { return e.Title == title })
		if i < 0 {
			continue // reported above
		}
		if e := f.Entries[i]; e.Link.Href != want[0] || !strings.HasPrefix(e.Content, want[1]) {
			t.Errorf("%s: link %q, content %q, want %q", title, e.Link.Href, e.Content, want)
		}
	}
}

// What a reader has seen stays as it was: the ids and texts of old entries don't change when
// time passes, more checks fail or the incident is resolved, and neither do the bytes when
// nothing happened (so an unchanged feed is a 304).
func TestFeedIsStable(t *testing.T) {
	st := fixture()
	open, _ := st.OpenIncident("api")
	open.Cause = "HTTP 503 Service Unavailable" // a message as checks write it: kept by Load
	st.SaveIncident(open)
	before := Feed("Acme", "https://status.test", targets, windows, st, now)
	open.Checks, open.LastMessage = 30, "dial: connect: connection refused"
	st.SaveIncident(open)
	if later := Feed("Acme", "https://status.test/", targets, windows, st, now.Add(20*time.Minute)); string(later) != string(before) {
		t.Errorf("changed without news:\n%s\n%s", before, later)
	}
	path := filepath.Join(t.TempDir(), "history.json")
	if err := st.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if again := Feed("Acme", "https://status.test", targets, windows, loaded, now); string(again) != string(before) {
		t.Error("changed by saving and loading the history")
	}

	open.Resolved = ptr(now.Add(5 * time.Minute))
	st.SaveIncident(open)
	old := parseFeed(t, before)
	after := parseFeed(t, Feed("New title", "https://status.test", targets, windows, st, now.Add(10*time.Minute)))
	if after.ID != old.ID || after.Entries[0].Title != "Resolved: API" || !slices.Equal(after.Entries[1:], old.Entries) {
		t.Errorf("before:\n%s\nafter:\n%s", titles(old), titles(after))
	}
	if other := parseFeed(t, Feed("Acme", "https://other.test", targets, windows, st, now)); other.ID == old.ID || other.Entries[1].ID == old.Entries[0].ID {
		t.Error("two status pages share ids")
	}
}

// Correcting a window's title, note, targets or end, or renaming a target, isn't news: a reader
// doesn't see its entries again. Two windows that start together stay two.
func TestFeedKeepsIdsWhenTheConfigIsEdited(t *testing.T) {
	ids := func(targets []config.Target, windows ...config.Maintenance) (out []string) {
		for _, e := range parseFeed(t, Feed("Acme", "https://status.test", targets, windows, fixture(), now)).Entries {
			out = append(out, e.ID)
		}
		return out
	}
	other := mw("Network", -3*time.Hour, -time.Hour, "web")
	before := ids(targets, mw("Databse upgrade", -3*time.Hour, -2*time.Hour, "api"), other)
	if len(before) != 7 {
		t.Fatalf("%d entries", len(before))
	}
	edited := mw("Database upgrade", -3*time.Hour, -90*time.Minute, "public-api")
	edited.Note = "Done."
	after := ids([]config.Target{{ID: "public-api", Name: "Public API"}, targets[0]}, edited, other)
	slices.Sort(before)
	slices.Sort(after)
	if !slices.Equal(before, after) {
		t.Errorf("ids before\n%q\nafter\n%q", before, after)
	}
}

func TestFeedEscapesAndLimits(t *testing.T) {
	st := store.New()
	nasty := "<script>alert(1)</script> & \"quotes\" ]]> \x00\x0b\xff ž 🔧"
	for i := range 60 {
		start := now.Add(time.Duration(i-100) * time.Hour)
		st.SaveIncident(incident.Incident{ID: fmt.Sprintf("web-%d", start.Unix()), TargetID: "web", TargetName: nasty,
			Started: start.In(time.FixedZone("CET", 3600)), Resolved: ptr(start.Add(time.Minute)), Cause: strings.Repeat("ž<&", 5000)})
	}
	w := mw(nasty, -2*time.Hour, -time.Hour)
	w.Note = strings.Repeat("long ", 5000)
	data := Feed(nasty, "", targets, []config.Maintenance{w}, st, now)
	f := parseFeed(t, data)
	if len(f.Entries) != FeedEntries || f.Entries[0].Title[:21] != "Maintenance completed" {
		t.Errorf("%d entries, first %q", len(f.Entries), f.Entries[0].Title)
	}
	clean := "<script>alert(1)</script> & \"quotes\" ]]> \uFFFD\uFFFD\uFFFD ž 🔧"
	if got := f.Entries[2].Title; got != "Resolved: "+clean {
		t.Errorf("title %q", got)
	}
	if strings.Contains(string(data), "<script") {
		t.Error("unescaped name")
	}
	if len(data) > 256<<10 {
		t.Errorf("%d bytes", len(data))
	}
	for _, e := range f.Entries {
		if n := len([]rune(e.Content)); n > 1000 {
			t.Errorf("%s: %d characters", e.Title, n)
		}
	}
	// Without a public_url the links are relative to the feed.
	if f.Links[0].Href != "./" || f.Links[1].Href != "incidents.atom" || f.Entries[2].Link.Href != "./#target-web" {
		t.Errorf("links %+v, %+v", f.Links, f.Entries[2].Link)
	}
}

// An empty feed is valid too, and doesn't change with every request.
func TestFeedWithoutIncidents(t *testing.T) {
	a := Feed("Acme", "", targets, nil, store.New(), now)
	if f := parseFeed(t, a); len(f.Entries) != 0 || f.Updated != "2026-11-21T00:00:00Z" {
		t.Errorf("%+v", f)
	}
	if string(a) != string(Feed("Acme", "", targets, nil, store.New(), now.Add(time.Hour))) {
		t.Error("changed within the day")
	}
}

func TestFeedRouteAndSite(t *testing.T) {
	s, _ := newServer(fixture())
	s.PublicURL = "https://status.test/"
	h := s.Handler()
	rec := get(t, h, "/incidents.atom")
	etag := rec.Header().Get("ETag")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/atom+xml; charset=utf-8" ||
		rec.Header().Get("Cache-Control") != "public, max-age=60" || etag == "" || rec.Header().Get("Last-Modified") != "" {
		t.Errorf("%d %v", rec.Code, rec.Header())
	}
	parseFeed(t, rec.Body.Bytes())
	again := func(etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/incidents.atom", nil)
		req.Header.Set("If-None-Match", etag)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := again(etag); rec.Code != 304 || rec.Body.Len() != 0 {
		t.Errorf("unchanged: %d, %d bytes", rec.Code, rec.Body.Len())
	}

	dir := t.TempDir()
	if err := s.WriteSite(dir); err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(filepath.Join(dir, "incidents.atom"))
	if err != nil || string(file) != rec.Body.String() {
		t.Errorf("%v: the static feed isn't the served one", err)
	}
	index, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	for name, page := range map[string]string{"served": get(t, h, "/").Body.String(), "static": string(index)} {
		for _, want := range []string{`<link rel="alternate" type="application/atom+xml" title="Acme status: incidents" href="incidents.atom">`,
			`<a href="incidents.atom" class="muted">`} {
			if !strings.Contains(page, want) {
				t.Errorf("%s page: missing %s", name, want)
			}
		}
	}

	st := s.Store
	open, _ := st.OpenIncident("api")
	open.Resolved = ptr(now)
	st.SaveIncident(open)
	if rec := again(etag); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Resolved: API") {
		t.Errorf("after a recovery: %d", rec.Code)
	}
}
