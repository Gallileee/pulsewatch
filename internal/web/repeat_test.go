package web

import (
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/config"
)

// repeating windows around now (Saturday 21 Nov 2026, 12:00 UTC): a daily one going on, and a
// weekly one on Sunday nights, both first set up on 1 Nov.
func repeating() []config.Maintenance {
	first := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	daily := config.Maintenance{Title: "Cache flush", Repeat: config.RepeatDaily, TargetIDs: []string{"web"},
		Start: config.Time{Time: first.Add(11*time.Hour + 30*time.Minute)}, End: config.Time{Time: first.Add(12*time.Hour + 30*time.Minute)}}
	weekly := config.Maintenance{Title: "Backups", Repeat: config.RepeatWeekly,
		Start: config.Time{Time: first.Add(2 * time.Hour)}, End: config.Time{Time: first.Add(3 * time.Hour)}}
	return []config.Maintenance{weekly, daily}
}

func TestBuildShowsTheCurrentOrNextTimeOfRepeatingWindows(t *testing.T) {
	p := Build("Acme", targets, repeating(), fixture(), now)
	if len(p.Maintenance) != 2 || len(p.PastMaintenance) != 0 {
		t.Fatalf("maintenance %+v, past %+v", p.Maintenance, p.PastMaintenance)
	}
	daily, weekly := p.Maintenance[0], p.Maintenance[1]
	if !daily.Active || daily.RepeatText != "Every day" || daily.Repeat != "daily" || daily.When != "21 Nov 2026, 11:30–12:30 UTC" {
		t.Errorf("daily %+v", daily)
	}
	if weekly.Active || weekly.RepeatText != "Every Sunday" || weekly.When != "22 Nov 2026, 02:00–03:00 UTC" ||
		!weekly.Start.Equal(time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC)) {
		t.Errorf("weekly %+v", weekly)
	}
	if web := p.Targets[0]; web.Maintenance != "Cache flush" || !web.MaintenanceEnd.Equal(now.Add(30*time.Minute)) {
		t.Errorf("web %+v", web)
	}
	for _, h := range p.History {
		if h.Maintenance != nil {
			t.Errorf("a routine time in the history: %+v", h.Maintenance)
		}
	}
}

func TestPageAndJSONShowRepeat(t *testing.T) {
	s, _ := newServer(fixture())
	s.Maintenance = repeating()
	body := get(t, s.Handler(), "/").Body.String()
	for _, want := range []string{"Every Sunday · <time", "Every day · <time", "<strong>Backups</strong>"} {
		if !strings.Contains(body, want) {
			t.Errorf("page: missing %q", want)
		}
	}
	status := get(t, s.Handler(), "/api/status").Body.String()
	if !strings.Contains(status, `"repeat": "weekly"`) || !strings.Contains(status, `"start": "2026-11-22T02:00:00Z"`) {
		t.Errorf("status:\n%s", status)
	}
}

func TestCalendarListsTheTimesOfRepeatingWindows(t *testing.T) {
	ics := string(Calendar("Acme", repeating()[:1], targets, now))
	// From 30 days back (1 Nov is the first) to 90 days ahead (19 Feb 2027): 16 Sundays.
	if n := strings.Count(ics, "BEGIN:VEVENT"); n != 16 {
		t.Errorf("%d events", n)
	}
	joined := strings.Join(unfold(t, ics), "\n")
	for _, want := range []string{
		"UID:20261101T020000Z-20261101T030000Z-backups@pulsewatch",
		"UID:20261122T020000Z-20261122T030000Z-backups@pulsewatch\nDTSTAMP:20261121T120000Z\nDTSTART:20261122T020000Z\nDTEND:20261122T030000Z",
		"UID:20270214T020000Z-20270214T030000Z-backups@pulsewatch",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(joined, "RRULE") || strings.Contains(joined, "20270221T") {
		t.Error("an RRULE, or a time beyond 90 days")
	}
}

func TestRepeatText(t *testing.T) {
	prague, err := time.LoadLocation("Europe/Prague")
	if err != nil {
		t.Fatal(err)
	}
	// Sunday 00:30 in Prague is Saturday 23:30 UTC.
	sunday := time.Date(2026, 12, 6, 0, 30, 0, 0, prague)
	fixed := config.Maintenance{Start: config.Time{Time: sunday.In(time.FixedZone("", 3600))}}
	zoned := config.Maintenance{Start: config.Time{Time: sunday}, TimeZone: "Europe/Prague"}
	for _, c := range []struct {
		repeat string
		w      config.Maintenance
		want   string
	}{
		{config.RepeatWeekly, fixed, "Every Saturday"}, // as the UTC time on the page says
		{config.RepeatWeekly, zoned, "Every Sunday, 00:30 Europe/Prague"},
		{config.RepeatDaily, fixed, "Every day"},
		{config.RepeatDaily, zoned, "Every day, 00:30 Europe/Prague"},
		{"", fixed, ""},
	} {
		if got := repeatText(c.repeat, c.w); got != c.want {
			t.Errorf("%s %v: %q, want %q", c.repeat, c.w.Start, got, c.want)
		}
	}
}
