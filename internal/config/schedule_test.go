package config

import (
	"strings"
	"testing"
	"time"
)

func mustSchedule(t *testing.T, text, zone string) *Schedule {
	t.Helper()
	s, err := ParseSchedule(text, zone)
	if err != nil {
		t.Fatalf("%q in %s: %v", text, zone, err)
	}
	return s
}

// The times have their offsets, so the test doesn't depend on the machine's zone.
func TestNext(t *testing.T) {
	for _, test := range []struct {
		name, text, zone, from string
		want                   []string
	}{
		{"weekdays, over a weekend", "30 2 * * 1-5", "Europe/Prague", "2027-01-07T12:00:00+01:00",
			[]string{"2027-01-08T02:30:00+01:00", "2027-01-11T02:30:00+01:00", "2027-01-12T02:30:00+01:00"}},
		{"strictly after", "30 2 * * *", "UTC", "2027-01-07T02:30:00Z", []string{"2027-01-08T02:30:00Z"}},
		{"just before", "30 2 * * *", "UTC", "2027-01-07T02:29:59.9Z", []string{"2027-01-07T02:30:00Z"}},
		{"the zone's day, not UTC's", "0 0 * * mon", "Asia/Tokyo", "2027-01-09T00:00:00Z", []string{"2027-01-10T15:00:00Z"}},
		{"an offset of 45 minutes", "0 6 * * *", "Asia/Kathmandu", "2027-01-09T00:10:00Z", []string{"2027-01-09T00:15:00Z"}},
		{"steps, lists, ranges", "*/20,5 8-10/2 * * *", "UTC", "2027-01-07T08:30:00Z",
			[]string{"2027-01-07T08:40:00Z", "2027-01-07T10:00:00Z", "2027-01-07T10:05:00Z", "2027-01-07T10:20:00Z"}},
		{"names", "0 4 1 Jan,JUL *", "UTC", "2027-01-07T00:00:00Z", []string{"2027-07-01T04:00:00Z", "2028-01-01T04:00:00Z"}},
		{"Sunday is 0", "0 4 * * 0", "UTC", "2027-01-07T00:00:00Z", []string{"2027-01-10T04:00:00Z"}},
		{"and 7", "0 4 * * 6-7", "UTC", "2027-01-07T00:00:00Z", []string{"2027-01-09T04:00:00Z", "2027-01-10T04:00:00Z", "2027-01-16T04:00:00Z"}},
		{"the 31st only where there is one", "0 0 31 * *", "UTC", "2027-02-01T00:00:00Z", []string{"2027-03-31T00:00:00Z", "2027-05-31T00:00:00Z"}},

		{"either day is enough", "0 0 13 * fri", "UTC", "2027-01-07T00:00:00Z",
			[]string{"2027-01-08T00:00:00Z", "2027-01-13T00:00:00Z", "2027-01-15T00:00:00Z"}},
		{"but not with a star: the day of the month", "0 0 13 * *", "UTC", "2027-01-07T00:00:00Z", []string{"2027-01-13T00:00:00Z", "2027-02-13T00:00:00Z"}},
		{"the weekday", "0 0 * * fri", "UTC", "2027-01-08T00:00:00Z", []string{"2027-01-15T00:00:00Z"}},
		{"a step from a star needs both", "0 0 */2 * mon", "UTC", "2027-01-01T00:00:00Z", []string{"2027-01-11T00:00:00Z", "2027-01-25T00:00:00Z"}},

		// Prague: 2027-03-28 has no 02:00 to 03:00, 2027-10-31 has it twice.
		{"a time that is left out isn't expected", "30 2 * * *", "Europe/Prague", "2027-03-27T02:30:00+01:00", []string{"2027-03-29T02:30:00+02:00"}},
		{"the hours around it are", "0 1-4 * * *", "Europe/Prague", "2027-03-28T00:30:00+01:00",
			[]string{"2027-03-28T01:00:00+01:00", "2027-03-28T03:00:00+02:00", "2027-03-28T04:00:00+02:00"}},
		{"every half an hour goes on", "*/30 * * * *", "Europe/Prague", "2027-03-28T01:00:00+01:00", []string{"2027-03-28T01:30:00+01:00", "2027-03-28T03:00:00+02:00"}},
		{"a time that comes twice is expected once", "30 2 * * *", "Europe/Prague", "2027-10-30T12:00:00+02:00",
			[]string{"2027-10-31T02:30:00+02:00", "2027-11-01T02:30:00+01:00"}},
		{"so are several", "0,30 1-3 * * *", "Europe/Prague", "2027-10-31T01:30:00+02:00",
			[]string{"2027-10-31T02:00:00+02:00", "2027-10-31T02:30:00+02:00", "2027-10-31T03:00:00+01:00"}},
		{"every hour goes by the real time", "15 * * * *", "Europe/Prague", "2027-10-31T01:15:00+02:00",
			[]string{"2027-10-31T02:15:00+02:00", "2027-10-31T02:15:00+01:00", "2027-10-31T03:15:00+01:00"}},
		{"New York, spring", "30 2 * * *", "America/New_York", "2027-03-13T12:00:00-05:00", []string{"2027-03-15T02:30:00-04:00"}},
		{"New York, autumn", "30 1 * * *", "America/New_York", "2027-11-06T12:00:00-04:00", []string{"2027-11-07T01:30:00-04:00", "2027-11-08T01:30:00-05:00"}},
		{"Lord Howe goes back half an hour", "15,45 1,2 * * *", "Australia/Lord_Howe", "2027-04-04T01:00:00+11:00",
			[]string{"2027-04-04T01:15:00+11:00", "2027-04-04T01:45:00+11:00", "2027-04-04T02:15:00+10:30"}},
		{"and forward", "15,45 2 * * *", "Australia/Lord_Howe", "2027-10-03T00:00:00+10:30", []string{"2027-10-03T02:45:00+11:00", "2027-10-04T02:15:00+11:00"}},
		{"a midnight that doesn't exist", "0 0 * * *", "Africa/Cairo", "2027-04-29T12:00:00+02:00", []string{"2027-05-01T00:00:00+03:00"}},
		{"a yearly time that is left out", "30 2 28 3 *", "Europe/Prague", "2027-01-01T00:00:00+01:00", []string{"2028-03-28T02:30:00+02:00"}},
	} {
		s := mustSchedule(t, test.text, test.zone)
		at, err := time.Parse(time.RFC3339, test.from)
		if err != nil {
			t.Fatal(err)
		}
		for i, text := range test.want {
			want, err := time.Parse(time.RFC3339, text)
			if err != nil {
				t.Fatal(err)
			}
			if at = s.Next(at); !at.Equal(want) {
				t.Errorf("%s: %q, time %d is %s, want %s", test.name, test.text, i+1, at.Format(time.RFC3339), text)
				break
			}
		}
	}
}

func TestScheduleProblems(t *testing.T) {
	for text, want := range map[string]string{
		"":                                      "has 0 fields",
		"30 2 * *":                              "has 4 fields",
		"0 30 2 * * 1-5":                        "has 6 fields",
		"@daily":                                "write the five fields",
		"60 2 * * *":                            `minute "60" isn't within 0-59`,
		"0 24 * * *":                            `hour "24" isn't within 0-23`,
		"0 0 0 * *":                             `day of month "0" isn't within 1-31`,
		"0 0 32 * *":                            `day of month "32" isn't within 1-31`,
		"0 0 * 13 *":                            `month "13" isn't within 1-12`,
		"0 0 * * 8":                             `day of week "8" isn't within 0-7`,
		"0 0 * * funday":                        `day of week "funday" isn't`,
		"jan 0 * * *":                           `minute "jan" isn't`,
		"-5 0 * * *":                            `minute "-5" isn't`,
		"+5 0 * * *":                            `minute "+5" isn't`,
		"1.5 0 * * *":                           `minute "1.5" isn't`,
		"1,,2 0 * * *":                          `minute "1,,2" has an empty part`,
		"1, 0 * * *":                            `minute "1," has an empty part`,
		"0 5-1 * * *":                           `hour "5-1" goes backwards`,
		"0 0 * * fri-mon":                       `day of week "fri-mon" goes backwards`,
		"0 1-2-3 * * *":                         `hour "1-2-3" isn't`,
		"*/0 * * * *":                           `minute "*/0": the step`,
		"*/90 * * * *":                          `minute "*/90": the step`,
		"0 1-5/9 * * *":                         `hour "1-5/9": the step`,
		"*/x * * * *":                           `minute "*/x": the step`,
		"*/2/2 * * * *":                         `minute "*/2/2": the step`,
		"0 0 * * */8":                           `day of week "*/8": the step must be a number from 1 to 7`,
		"5/15 * * * *":                          `minute "5/15": a step needs a range`,
		"? * * * *":                             `minute "?" isn't`,
		"0 0 L * *":                             `day of month "L" isn't`,
		"0 0 * * 5#2":                           `day of week "5#2" isn't`,
		"0 0 30 2 *":                            "never comes",
		"0 0 31 2,4,6 *":                        "never comes",
		"0 0 29 2 *":                            "more than 400 days",
		"0 0 29 2 */7":                          "more than 400 days",
		"99999999999999999999 0 * * *":          "isn't within 0-59",
		strings.Repeat("1,", 200) + "1 0 * * *": "too long",
	} {
		s, err := ParseSchedule(text, "UTC")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, %v, want %q", text, s, err, want)
		}
	}
	for _, text := range []string{"0 0 1 1 *", "0 0 29-31 2 mon", "0 0 1-7 12 */7", "0-59 0-23 1-31 1-12 0-7", "\t0  0 * * *  ", "0 0 31 1,2 *"} {
		mustSchedule(t, text, "UTC")
	}
	for zone, want := range map[string]string{"": "time_zone is missing", "Local": "isn't a time zone", "Mars/Base": "isn't a time zone", "../zone": "isn't a time zone", "CEST+2": "isn't a time zone"} {
		if _, err := ParseSchedule("0 0 * * *", zone); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("zone %q: %v, want %q", zone, err, want)
		}
	}
}

func TestAScheduleOfAHeartbeat(t *testing.T) {
	for text, want := range map[string]struct{ grace, interval time.Duration }{
		"30 2 * * 1-5":   {time.Hour, time.Minute},
		"*/5 * * * *":    {time.Minute, 30 * time.Second},
		"* * * * *":      {time.Minute, 6 * time.Second},
		"0 */2 * * *":    {12 * time.Minute, time.Minute},
		"0 23,0,8 * * *": {6 * time.Minute, time.Minute},
	} {
		cfg, err := Parse([]byte(heartbeat("    schedule: \"" + text + "\"\n    time_zone: Europe/Prague\n    secret: " + secret + "\n")))
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.Targets[0]; time.Duration(got.Grace) != want.grace || time.Duration(got.Interval) != want.interval || got.Cron == nil || got.Cron.String() != text+" Europe/Prague" {
			t.Errorf("%q: grace %v, interval %v, %v", text, got.Grace, got.Interval, got.Cron)
		}
	}
	rest := "    secret: " + secret + "\n"
	for lines, want := range map[string]string{
		"    schedule: \"0 2 * * *\"\n":                                      "time_zone is missing",
		"    schedule: \"0 2 * * *\"\n    time_zone: Local\n":                `time_zone "Local" isn't a time zone`,
		"    schedule: \"0 2 * * *\"\n    time_zone: UTC\n    period: 24h\n": "period or schedule, not both",
		"    schedule: \"\"\n    time_zone: UTC\n":                           "schedule has 0 fields",
		"    schedule: \"0 0 30 2 *\"\n    time_zone: UTC\n":                 "line 2: target \"Backup\": schedule \"0 0 30 2 *\" never comes",
		"    period: 24h\n    time_zone: UTC\n":                              "time_zone is for a schedule",
		"    schedule: \"0 2 * * *\"\n    time_zone: UTC\n    grace: 0s\n":   "grace must be more than 0",
		"    schedule: */5 * * * *\n    time_zone: UTC\n":                    "needs quotes",
	} {
		if _, err := Parse([]byte(heartbeat(lines + rest))); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", lines, err, want)
		}
	}
	_, err := Parse([]byte("targets:\n  - {name: Web, url: http://example.com, schedule: \"0 2 * * *\"}\n"))
	if err == nil || !strings.Contains(err.Error(), "are for heartbeat targets") {
		t.Errorf("a schedule on an http target: %v", err)
	}
}
