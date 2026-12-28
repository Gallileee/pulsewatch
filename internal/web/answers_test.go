package web

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/clock"
	"github.com/Gallileee/pulsewatch/internal/config"
)

var versionPattern = regexp.MustCompile(`data-version="([^"]+)"`)

func version(t *testing.T, html string) string {
	t.Helper()
	m := versionPattern.FindStringSubmatch(html)
	if m == nil {
		t.Fatal("no version")
	}
	return m[1]
}

func checked(id string, at time.Time) check.Result {
	return check.Result{TargetID: id, At: at, Status: check.Up, Latency: 7 * time.Millisecond, Message: "HTTP 200"}
}

// A check makes one card again, however many ask, and the next hour all of them.
func TestCardsAreMadeOnlyWhenTheyChange(t *testing.T) {
	st := fixture()
	s, _ := newServer(st)
	clk := clock.NewFake(now)
	s.Clock = clk
	h := s.Handler()
	made := func(want uint64, what string) {
		t.Helper()
		before := s.kept.version
		for _, path := range []string{"/", "/partials/live", "/partials/live", "/api/status", "/badge/web.json"} {
			get(t, h, path)
		}
		if got := s.kept.version - before; got != want {
			t.Errorf("%s: %d cards made, want %d", what, got, want)
		}
	}
	made(3, "the first time")
	made(0, "nothing changed")
	clk.Advance(5 * time.Second)
	made(0, "a few seconds later")
	st.Record(checked("web", clk.Now()))
	made(1, "one check")
	clk.Advance(time.Hour)
	made(3, "the next hour")
	s.Update("New", "", targets[:2], nil)
	made(2, "a new config")
}

func TestAnswersAreKeptForTheirSecond(t *testing.T) {
	st := fixture()
	s, _ := newServer(st)
	clk := clock.NewFake(now)
	s.Clock = clk
	h := s.Handler()
	first := get(t, h, "/partials/live").Body.String()
	if n := len(s.kept.answers); n != 1 {
		t.Fatalf("%d answers kept", n)
	}
	clk.Advance(time.Second)
	if later := get(t, h, "/partials/live").Body.String(); later == first || !strings.Contains(later, now.Add(time.Second).Format(time.RFC3339)) {
		t.Error("a second later the page still has the old time")
	}
	st.Record(checked("new", clk.Now()))
	if after := get(t, h, "/partials/live").Body.String(); strings.Contains(after, "Not checked yet") {
		t.Error("a check in the same second isn't shown")
	}
	for i := range 100 { // each for a version of its own
		get(t, h, "/partials/live?since="+strings.Repeat("x", i))
	}
	if n := len(s.kept.answers); n > answersKept {
		t.Errorf("%d answers kept", n)
	}
}

func TestLivePartSinceAVersion(t *testing.T) {
	st := fixture()
	s, _ := newServer(st)
	h := s.Handler()
	since := func(v string) (cards, marks int, html string) {
		html = get(t, h, "/partials/live?since="+url.QueryEscape(v)).Body.String()
		return strings.Count(html, "<article"), strings.Count(html, "data-same="), html
	}
	v1 := version(t, get(t, h, "/").Body.String())
	if cards, marks, _ := since(v1); cards != 0 || marks != 3 {
		t.Errorf("nothing changed: %d cards, %d marks", cards, marks)
	}
	st.Record(checked("web", now.Add(time.Second)))
	cards, marks, html := since(v1)
	if cards != 1 || marks != 2 || !strings.Contains(html, `id="target-web"`) || !strings.Contains(html, `data-same="api"`) {
		t.Errorf("one check: %d cards, %d marks", cards, marks)
	}
	// Somebody asking in between doesn't take the change from those who come later.
	v2 := version(t, html)
	st.Record(checked("new", now.Add(2*time.Second)))
	if cards, _, _ := since(v2); cards != 1 {
		t.Errorf("since the second version: %d cards", cards)
	}
	if cards, _, _ := since(v1); cards != 2 {
		t.Errorf("since the first version: %d cards", cards)
	}
	for _, v := range []string{"", "x", "other-99", v1 + "x", strings.Replace(v1, "-", "--", 1), v1[:strings.Index(v1, "-")+1]} {
		if cards, marks, _ := since(v); cards != 3 || marks != 0 {
			t.Errorf("since %q: %d cards, %d marks", v, cards, marks)
		}
	}
	// With another config, targets may be gone or in another order.
	s.Update("New", "", targets[1:], []config.Maintenance{})
	if cards, marks, _ := since(v2); cards != 2 || marks != 0 {
		t.Errorf("after a reload: %d cards, %d marks", cards, marks)
	}
}
