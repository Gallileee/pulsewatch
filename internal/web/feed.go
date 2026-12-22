package web

import (
	"bytes"
	"cmp"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/xml"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Gallileee/pulsewatch/internal/config"
	"github.com/Gallileee/pulsewatch/internal/notify"
	"github.com/Gallileee/pulsewatch/internal/store"
)

// Limits of the incident feed: its newest entries, and characters per title and text.
const (
	FeedEntries  = 50
	feedTitleMax = 200
	feedTextMax  = 1000
)

type atomFeed struct {
	XMLName   xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	ID        string      `xml:"id"`
	Title     string      `xml:"title"`
	Updated   string      `xml:"updated"`
	Author    string      `xml:"author>name"`
	Generator string      `xml:"generator"`
	Links     []atomLink  `xml:"link"`
	Entries   []atomEntry `xml:"entry"`
}

type atomLink struct {
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
	Href string `xml:"href,attr"`
}

type atomEntry struct {
	ID        string   `xml:"id"`
	Title     string   `xml:"title"`
	Published string   `xml:"published"`
	Updated   string   `xml:"updated"`
	Link      atomLink `xml:"link"`
	Content   atomText `xml:"content"`
	at        time.Time
}

type atomText struct {
	Type string `xml:"type,attr"`
	Text string `xml:",chardata"`
}

// Feed writes the incidents and the one-off maintenance windows as an Atom feed (RFC 4287), so
// visitors hear of an outage without opening the page. Each event is an entry of its own: a
// target went down, it's back, maintenance started, maintenance is over. Feed readers announce
// new entries and often ignore changed ones, so an incident's end is a new entry rather than an
// update, and an entry's id depends only on what it is about. Repeating maintenance is routine and left out, as in
// the page's history; the calendar has it.
func Feed(title, publicURL string, targets []config.Target, windows []config.Maintenance, st *store.Store, now time.Time) []byte {
	base := publicURL
	if base != "" && !strings.HasSuffix(base, "/") {
		base += "/"
	}
	home := cmp.Or(base, "./") // relative to the feed
	names := map[string]string{}
	for _, t := range targets {
		names[t.ID] = t.Name
	}
	var entries []atomEntry
	add := func(id, link, title, text string, at time.Time) {
		stamp := at.UTC().Format(time.RFC3339)
		entries = append(entries, atomEntry{ID: feedID(base, id), Title: clip(title, feedTitleMax), Published: stamp, Updated: stamp,
			Link: atomLink{"alternate", "text/html", link}, Content: atomText{"text", clip(text, feedTextMax)}, at: at})
	}
	clock := func(t time.Time) string { return t.UTC().Format("2 Jan 2006, 15:04 UTC") }

	for _, inc := range st.Incidents() {
		link := home
		if _, ok := names[inc.TargetID]; ok {
			link += "#target-" + inc.TargetID
		}
		switch {
		case inc.Open():
		case inc.Removed:
			add("incident/"+inc.ID+"/end", link, "No longer monitored: "+inc.TargetName,
				fmt.Sprintf("It was down from %s and hadn't recovered when its monitoring ended, %s.", clock(inc.Started), clock(*inc.Resolved)), *inc.Resolved)
		default:
			add("incident/"+inc.ID+"/end", link, "Resolved: "+inc.TargetName,
				fmt.Sprintf("Up again after %s. It was down from %s to %s: %s", notify.Duration(inc.Duration(now)),
					clock(inc.Started), clock(*inc.Resolved), inc.Cause), *inc.Resolved)
		}
		add("incident/"+inc.ID+"/start", link, "Down: "+inc.TargetName,
			fmt.Sprintf("%s\nDown since %s.", inc.Cause, clock(inc.Started)), inc.Started)
	}
	starts := map[int64]int{}
	for _, w := range windows {
		start, end := w.Start.Time, w.End.Time
		if w.Repeat != "" {
			continue
		}
		// A window is known by its start, and by its place in the config among those with the same
		// one: its title, targets and end may be corrected later, and that isn't news.
		id := fmt.Sprintf("maintenance/%d/%d", start.Unix(), starts[start.Unix()])
		starts[start.Unix()]++
		if now.Before(start) || now.Sub(end) > DaysShown*24*time.Hour {
			continue
		}
		covered := "all services"
		if len(w.TargetIDs) > 0 {
			list := make([]string, len(w.TargetIDs))
			for i, id := range w.TargetIDs {
				list[i] = cmp.Or(names[id], id)
			}
			covered = strings.Join(list, ", ")
		}
		text := fmt.Sprintf("Planned: %s. Affects: %s.", span(start, end), covered)
		if w.Note != "" {
			text += "\n" + w.Note
		}
		if !now.Before(end) {
			add(id+"/end", home, "Maintenance completed: "+w.Title, text, end)
		}
		add(id+"/start", home, "Maintenance started: "+w.Title, text, start)
	}
	// Stable: at the same time, an end stays above its start.
	slices.SortStableFunc(entries, func(a, b atomEntry) int { return b.at.Compare(a.at) })
	entries = entries[:min(len(entries), FeedEntries)]

	// Nothing has happened: as of today, so the feed doesn't change with every request.
	updated := now.UTC().Truncate(24 * time.Hour)
	if len(entries) > 0 {
		updated = entries[0].at.UTC()
	}
	title = clip(title, feedTitleMax)
	out, err := xml.MarshalIndent(atomFeed{
		ID: feedID(base, "feed"), Title: title + ": incidents", Updated: updated.Format(time.RFC3339), Author: title, Generator: "Pulsewatch",
		Links:   []atomLink{{"alternate", "text/html", home}, {"self", "application/atom+xml", base + "incidents.atom"}},
		Entries: entries,
	}, "", "  ")
	if err != nil {
		panic(err) // only strings in it, and the encoder replaces what XML can't hold
	}
	return append([]byte(xml.Header), append(out, '\n')...)
}

// feedID is a name-based UUID (RFC 9562, version 5) for something on the status page at base:
// the same in every run, and different from another status page's.
func feedID(base, name string) string {
	sum := sha1.Sum([]byte("https://github.com/Gallileee/pulsewatch\n" + base + "\n" + name))
	u := sum[:16]
	u[6] = u[6]&0x0f | 0x50
	u[8] = u[8]&0x3f | 0x80
	return fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", u[:4], u[4:6], u[6:8], u[8:10], u[10:])
}

// clip shortens a text to at most limit characters.
func clip(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return s
}

// feed is the incident feed as of now.
func (s *Server) feed() []byte {
	s.mu.RLock()
	title, publicURL, targets, windows := s.Title, s.PublicURL, s.Targets, s.Maintenance
	s.mu.RUnlock()
	return Feed(title, publicURL, targets, windows, s.Store, s.Clock.Now())
}

// incidentFeed serves it. Readers poll, so an unchanged feed is a 304, by its ETag only: an
// incident is dated to its first failed check but known after the second, so a Last-Modified
// of the newest entry could hide it.
func (s *Server) incidentFeed(w http.ResponseWriter, r *http.Request) {
	data := s.feed()
	w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(data)))
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}
