package config

import (
	"strings"
	"testing"
	"time"
)

// weekly is a window every Sunday 01:00–02:00 in Prague from 18 Oct 2026; clocks go back an
// hour on 25 Oct 2026 at 03:00.
func weekly(t *testing.T, zone string) Maintenance {
	t.Helper()
	extra := ""
	if zone != "" {
		extra = "\n    time_zone: " + zone
	}
	cfg, err := Parse([]byte(twoTargets + `
maintenance:
  - title: Backups
    start: "2026-10-18T01:00:00+02:00"
    end: "2026-10-18T02:00:00+02:00"
    repeat: weekly` + extra + `
`))
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Maintenance[0]
}

func utc(month time.Month, day, hour int) time.Time {
	return time.Date(2026, month, day, hour, 0, 0, 0, time.UTC)
}

func starts(ws []Maintenance) []time.Time {
	var out []time.Time
	for _, w := range ws {
		out = append(out, w.Start.UTC())
	}
	return out
}

func sameTimes(a, b []time.Time) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].Equal(b[i]) {
			return false
		}
	}
	return true
}

func TestWeeklyKeepsTheLocalTimeInItsZone(t *testing.T) {
	// On a machine in UTC, so it's time_zone that keeps the local time, not the machine's zone.
	local := time.Local
	time.Local = time.UTC
	defer func() { time.Local = local }()
	w := weekly(t, "Europe/Prague")
	got := w.Occurrences(utc(10, 1, 0), utc(11, 10, 0), 10)
	// 01:00 CEST is 23:00 UTC the day before; from 1 Nov 01:00 CET is 00:00 UTC.
	want := []time.Time{utc(10, 17, 23), utc(10, 24, 23), utc(11, 1, 0), utc(11, 8, 0)}
	if !sameTimes(starts(got), want) {
		t.Fatalf("starts %v, want %v", starts(got), want)
	}
	for _, one := range got {
		if one.Repeat != "" || one.End.Sub(one.Start.Time) != time.Hour || one.Title != "Backups" {
			t.Errorf("a time of the window: %+v", one)
		}
	}
	// Without a zone, the +02:00 of start is kept: midnight in Prague in winter. Even on a
	// machine in Prague, where time.Parse puts a +02:00 time into the local zone.
	prague, err := time.LoadLocation("Europe/Prague")
	if err != nil {
		t.Fatal(err)
	}
	time.Local = prague
	fixed := weekly(t, "").Occurrences(utc(10, 30, 0), utc(11, 2, 0), 10)
	if !sameTimes(starts(fixed), []time.Time{utc(10, 31, 23)}) {
		t.Errorf("fixed offset: %v", starts(fixed))
	}
}

func TestOccurrencesRangeAndLimit(t *testing.T) {
	w := weekly(t, "Europe/Prague")
	if got := w.Occurrences(utc(1, 1, 0), utc(10, 17, 23), 10); len(got) != 0 {
		t.Errorf("before the first time: %v", starts(got))
	}
	// One that started before from but hasn't ended counts; to is exclusive.
	got := w.Occurrences(utc(10, 17, 23).Add(30*time.Minute), utc(10, 24, 23), 10)
	if !sameTimes(starts(got), []time.Time{utc(10, 17, 23)}) {
		t.Errorf("overlap: %v", starts(got))
	}
	if got := w.Occurrences(utc(10, 1, 0), utc(12, 31, 0), 3); len(got) != 3 {
		t.Errorf("limit: %d", len(got))
	}
	// Two years on, it's still found without walking from the start.
	far := w.Occurrences(time.Date(2028, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2028, 6, 8, 0, 0, 0, 0, time.UTC), 10)
	if len(far) != 1 || far[0].Start.In(w.zone).Weekday() != time.Sunday || far[0].Start.In(w.zone).Hour() != 1 {
		t.Errorf("far: %v", starts(far))
	}
	once := Maintenance{Start: Time{utc(11, 1, 10)}, End: Time{utc(11, 1, 11)}}
	if len(once.Occurrences(utc(11, 1, 11), utc(11, 2, 0), 10)) != 0 || len(once.Occurrences(utc(11, 1, 0), utc(11, 2, 0), 10)) != 1 {
		t.Error("a one-off window")
	}
}

func TestRepeatingAtNextAndInMaintenance(t *testing.T) {
	w := weekly(t, "Europe/Prague")
	w.TargetIDs = []string{"website"}
	second := utc(10, 24, 23)
	for _, c := range []struct {
		at   time.Time
		want bool
	}{
		{second.Add(-time.Nanosecond), false},
		{second, true},
		{second.Add(59 * time.Minute), true},
		{second.Add(time.Hour), false},
		{utc(10, 17, 22), false}, // before the first
	} {
		if got := w.Active(c.at); got != c.want {
			t.Errorf("Active(%v) = %v", c.at, got)
		}
	}
	one, ok := InMaintenance([]Maintenance{w}, "website", second.Add(10*time.Minute))
	if !ok || !one.Start.Equal(second) || !one.End.Equal(second.Add(time.Hour)) {
		t.Errorf("InMaintenance: %+v %v", one, ok)
	}
	if _, ok := InMaintenance([]Maintenance{w}, "search-api", second.Add(10*time.Minute)); ok {
		t.Error("covers a target it doesn't name")
	}
	for _, c := range []struct{ at, want time.Time }{
		{utc(1, 1, 0), utc(10, 17, 23)},        // before the first: the first
		{second.Add(30 * time.Minute), second}, // going on
		{second.Add(time.Hour), utc(11, 1, 0)}, // just ended: the next
	} {
		if got, ok := w.Next(c.at); !ok || !got.Start.Equal(c.want) {
			t.Errorf("Next(%v) = %v %v, want %v", c.at, got.Start, ok, c.want)
		}
	}
	once := Maintenance{Start: Time{utc(11, 1, 10)}, End: Time{utc(11, 1, 11)}}
	if _, ok := once.Next(utc(11, 1, 11)); ok {
		t.Error("a one-off window that ended has no next time")
	}
}

func TestDailyWindow(t *testing.T) {
	cfg, err := Parse([]byte(twoTargets + `
maintenance:
  - title: Nightly restart
    start: 2026-11-01T03:00:00Z
    end: 2026-11-01T03:15:00Z
    repeat: daily
`))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Maintenance[0].Occurrences(utc(11, 3, 0), utc(11, 5, 3), 10) // to is exclusive
	if !sameTimes(starts(got), []time.Time{utc(11, 3, 3), utc(11, 4, 3)}) {
		t.Errorf("daily: %v", starts(got))
	}
}

func TestRepeatValidation(t *testing.T) {
	const once = "  - title: x\n    start: 2026-11-24T22:00:00Z\n"
	for _, c := range []struct{ yaml, want string }{
		{once + "    end: 2026-11-24T23:00:00Z\n    repeat: monthly\n", `repeat "monthly" isn't daily or weekly`},
		{once + "    end: 2026-11-25T22:00:00Z\n    repeat: daily\n", "a daily window must end before it starts again"},
		{once + "    end: 2026-11-24T23:00:00Z\n    repeat: weekly\n    time_zone: Mars/Base\n", `time_zone "Mars/Base" isn't a time zone`},
		{once + "    end: 2026-11-24T23:00:00Z\n    repeat: weekly\n    time_zone: Local\n", `time_zone "Local" isn't a time zone`},
		{once + "    end: 2026-11-24T23:00:00Z\n    time_zone: Europe/Prague\n", "time_zone is for repeating windows"},
	} {
		_, err := Parse([]byte(twoTargets + "maintenance:\n" + c.yaml))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: got %v, want %q", c.yaml, err, c.want)
		}
	}
	// Just under a day is fine for a daily window.
	if _, err := Parse([]byte(twoTargets + "maintenance:\n" + once + "    end: 2026-11-25T21:59:00Z\n    repeat: daily\n")); err != nil {
		t.Error(err)
	}
}
