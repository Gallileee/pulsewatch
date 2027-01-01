package heartbeat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/config"
)

// on is a job with this schedule in Prague.
func on(t *testing.T, text string, grace time.Duration) config.Target {
	t.Helper()
	cron, err := config.ParseSchedule(text, "Europe/Prague")
	if err != nil {
		t.Fatal(err)
	}
	return config.Target{ID: "backup", Type: config.TypeHeartbeat, Cron: cron, Grace: config.Duration(grace), Interval: config.Duration(time.Minute)}
}

func when(t *testing.T, text string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// downAt goes on from checked, minute by minute, until the job is down.
func downAt(target config.Target, s State, checked time.Time) time.Time {
	for now := checked; now.Before(checked.AddDate(0, 2, 0)); now = now.Add(time.Minute) {
		if sig, ok := Excuse(target, s, nil, checked, now, false); ok {
			s = s.Apply(sig)
		}
		if checked = now; Judge(target, s, now).Status == check.Down {
			return now
		}
	}
	return time.Time{}
}

func TestSilenceOnASchedule(t *testing.T) {
	for name, test := range map[string]struct{ schedule, last, down string }{
		"over a weekend":                  {"30 2 * * 1-5", "2027-01-08T02:40:00+01:00", "2027-01-11T03:31:00+01:00"},
		"in the week":                     {"30 2 * * 1-5", "2027-01-11T02:40:00+01:00", "2027-01-12T03:31:00+01:00"},
		"a run at the wrong time":         {"30 2 * * 1-5", "2027-01-11T14:00:00+01:00", "2027-01-12T03:31:00+01:00"},
		"a clock that is a little ahead":  {"30 2 * * 1-5", "2027-01-11T02:29:10+01:00", "2027-01-12T03:31:00+01:00"},
		"too early to be the run":         {"30 2 * * 1-5", "2027-01-11T02:28:50+01:00", "2027-01-11T03:31:00+01:00"},
		"the night without 02:30":         {"30 2 * * *", "2027-03-27T02:40:00+01:00", "2027-03-29T03:31:00+02:00"},
		"run late that night":             {"30 2 * * *", "2027-03-28T03:00:10+02:00", "2027-03-29T03:31:00+02:00"},
		"the night with two, no run":      {"30 2 * * *", "2027-10-30T02:40:00+02:00", "2027-10-31T02:31:00+01:00"},
		"the first of the two is enough":  {"30 2 * * *", "2027-10-31T02:31:00+02:00", "2027-11-01T03:31:00+01:00"},
		"so is the second":                {"30 2 * * *", "2027-10-31T02:31:00+01:00", "2027-11-01T03:31:00+01:00"},
		"every hour, in the second 02:00": {"0 * * * *", "2027-10-31T02:01:00+02:00", "2027-10-31T03:01:00+01:00"},
	} {
		last := when(t, test.last)
		if got, want := downAt(on(t, test.schedule, time.Hour), after(Signal{Kind: Success, At: last}), last), when(t, test.down); got.Truncate(time.Minute).Sub(want).Abs() > time.Minute || !got.After(want.Add(-time.Minute)) {
			t.Errorf("%s: down at %s, want %s", name, got, want)
		}
	}
}

func TestGapsOnASchedule(t *testing.T) {
	target := on(t, "30 2 * * 1-5", time.Hour)
	for name, test := range map[string]struct{ last, from, to, down string }{
		"Friday's run may be lost":  {"2027-01-07T02:40:00+01:00", "2027-01-08T02:00:00+01:00", "2027-01-08T05:00:00+01:00", "2027-01-11T03:31:00+01:00"},
		"Monday's, after a weekend": {"2027-01-08T02:40:00+01:00", "2027-01-11T02:00:00+01:00", "2027-01-11T05:00:00+01:00", "2027-01-12T03:31:00+01:00"},
		"off all weekend":           {"2027-01-08T02:40:00+01:00", "2027-01-08T10:00:00+01:00", "2027-01-11T02:00:00+01:00", "2027-01-11T03:31:00+01:00"},
		"off for two weeks":         {"2027-01-08T02:40:00+01:00", "2027-01-08T10:00:00+01:00", "2027-01-22T10:00:00+01:00", "2027-01-25T03:31:00+01:00"},
		"off when it was down":      {"2027-01-07T02:40:00+01:00", "2027-01-08T03:31:00+01:00", "2027-01-08T05:00:00+01:00", "2027-01-08T05:00:00+01:00"},
	} {
		s := after(Signal{Kind: Success, At: when(t, test.last)})
		if sig, ok := Excuse(target, s, nil, when(t, test.from), when(t, test.to), true); ok {
			s = s.Apply(sig)
		}
		if got, want := downAt(target, s, when(t, test.to)), when(t, test.down); !got.Equal(want) {
			t.Errorf("%s: down at %s, want %s", name, got, want)
		}
	}
}

// A reload with another schedule.
func TestANewScheduleGivesNewTime(t *testing.T) {
	period := config.Target{ID: "backup", Type: config.TypeHeartbeat, Period: config.Duration(7 * 24 * time.Hour), Grace: config.Duration(time.Hour), Interval: config.Duration(time.Minute)}
	daily := period
	daily.Period = config.Duration(24 * time.Hour)
	nightly := on(t, "30 2 * * *", time.Hour)
	for name, test := range map[string]struct {
		old, now      config.Target
		last, changed string
		down          string
	}{
		"weekly, now nightly":            {on(t, "0 4 * * 1", time.Hour), nightly, "2027-01-04T04:10:00+01:00", "2027-01-07T12:00:00+01:00", "2027-01-08T03:31:00+01:00"},
		"a period, now nightly":          {period, nightly, "2027-01-04T04:10:00+01:00", "2027-01-07T12:00:00+01:00", "2027-01-08T03:31:00+01:00"},
		"weekly, now a period":           {on(t, "0 4 * * 1", time.Hour), daily, "2027-01-04T04:10:00+01:00", "2027-01-07T12:00:00+01:00", "2027-01-08T13:01:00+01:00"},
		"a shorter grace, late":          {on(t, "30 2 * * *", 12*time.Hour), nightly, "2027-01-04T04:10:00+01:00", "2027-01-05T10:00:00+01:00", "2027-01-06T03:31:00+01:00"},
		"a longer grace forgives no run": {nightly, on(t, "30 2 * * *", 2*time.Hour), "2027-01-04T02:40:00+01:00", "2027-01-05T03:00:00+01:00", "2027-01-05T04:31:00+01:00"},
		"down already":                   {nightly, on(t, "0 4 * * *", time.Hour), "2027-01-04T02:40:00+01:00", "2027-01-05T06:00:00+01:00", "2027-01-05T06:00:00+01:00"},
	} {
		s, changed := after(Signal{Kind: Success, At: when(t, test.last)}), when(t, test.changed)
		if sig, ok := Excuse(test.old, s, nil, when(t, test.last), when(t, test.last), false); ok {
			s = s.Apply(sig)
		}
		if sig, ok := Excuse(test.now, s, nil, changed.Add(-time.Minute), changed, false); ok {
			s = s.Apply(sig)
		}
		if got, want := downAt(test.now, s, changed), when(t, test.down); !got.Equal(want) {
			t.Errorf("%s: down at %s, want %s", name, got, want)
		}
	}
}

// As TestAlternatingConfigsGiveNewTimeOnce, with schedules, a period among them.
func TestAlternatingSchedulesGiveNewTimeOnce(t *testing.T) {
	configs := []config.Target{on(t, "30 2 * * *", time.Hour), on(t, "0 */3 * * *", time.Hour), backup, on(t, "30 2 * * *", 2*time.Hour)}
	s, start := after(Signal{Kind: Success, At: at(0, 0)}), at(0, 0)
	checked := start
	for now := start; now.Before(at(4*24, 0)); now = now.Add(time.Minute) {
		target := configs[now.Hour()%len(configs)]
		if sig, ok := Excuse(target, s, nil, checked, now, false); ok {
			s = s.Apply(sig)
		}
		if checked = now; Judge(target, s, now).Status == check.Down {
			return
		}
	}
	t.Errorf("never down: %+v", s)
}

func TestTwoSchedulesInTurnsGiveNewTimeOnce(t *testing.T) {
	var configs []config.Target
	for _, text := range []string{"30 2 * * *", "0 2 * * *"} {
		configs = append(configs, on(t, text, time.Hour))
	}
	s, checked := after(Signal{Kind: Success, At: at(12, 0)}), at(12, 0)
	for now := checked; Judge(configs[now.Hour()%2], s, now).Status != check.Down; now = now.Add(time.Minute) {
		if now.After(at(4*24, 0)) {
			t.Fatalf("never down: %+v", s)
		}
		if sig, ok := Excuse(configs[now.Hour()%2], s, nil, checked, now, false); ok {
			s = s.Apply(sig)
		}
		checked = now
	}
}

// However often the config changes in one silence, the state stays small, and the new time ends.
func TestManySchedulesInOneSilence(t *testing.T) {
	s, now := after(Signal{Kind: Success, At: at(0, 0)}), at(0, 1)
	for i := range 3 * maxRules {
		cron, err := config.ParseSchedule(fmt.Sprintf("%d 2 * * *", i), "UTC")
		if err != nil {
			t.Fatal(err)
		}
		target := on(t, "0 0 * * *", time.Hour)
		target.Cron = cron
		before := s.NotBefore
		if sig, ok := Excuse(target, s, nil, now, now.Add(time.Minute), false); ok {
			s = s.Apply(sig)
		}
		if i > maxRules+1 && !s.NotBefore.Equal(before) {
			t.Fatalf("schedule %d still gives new time", i+1)
		}
		now = now.Add(time.Minute)
	}
	if n := strings.Count(s.Before, "\n") + 1; n > maxRules+1 {
		t.Errorf("%d schedules kept", n)
	}
}

// Only what has to be known gets into a cluster's log.
func TestNothingToExcuse(t *testing.T) {
	target := on(t, "30 2 * * 1-5", time.Hour)
	friday := when(t, "2027-01-08T02:40:00+01:00")
	s := after(Signal{Kind: Success, At: friday})
	sig, ok := Excuse(target, s, nil, time.Time{}, friday, false)
	if s = s.Apply(sig); !ok || s.Excuses != (Excuses{Rule: "30 2 * * 1-5 Europe/Prague 1h0m0s"}) {
		t.Errorf("the first check noted %+v", s.Excuses)
	}
	if sig, ok := Excuse(target, s, nil, friday.Add(10*time.Hour), friday.Add(50*time.Hour), true); ok {
		t.Errorf("off on a weekend, when nothing runs: %+v", sig.Excuses)
	}
	s = s.Apply(Signal{Kind: Success, At: friday.Add(72 * time.Hour)})
	if sig, ok := Excuse(target, s, nil, friday.Add(72*time.Hour), friday.Add(72*time.Hour), false); ok {
		t.Errorf("after another ping: %+v", sig.Excuses)
	}
}

// What is saved and sent about a job with a period is what v0.15.0 wrote, so it can read it. The text was
// written by that version.
func TestAPeriodIsSavedAsBefore(t *testing.T) {
	s, checked := State{}, at(2, 0)
	for _, sig := range []Signal{{ID: "a", Kind: Start, At: at(2, 0)}, {ID: "b", Kind: Success, At: at(2, 5)}} {
		s = s.Apply(sig)
	}
	for _, now := range []time.Time{at(2, 6), at(28, 0)} {
		if sig, ok := Excuse(backup, s, nil, checked, now, false); ok {
			s = s.Apply(sig)
		}
		checked = now
	}
	got, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != savedByV0150 {
		t.Errorf("got  %s\nwant %s", got, savedByV0150)
	}
}

const savedByV0150 = `{"first":"2026-12-28T02:00:00Z","last":"2026-12-28T02:05:00Z","run_ns":300000000000,"not_before":"2026-12-30T05:00:00Z","lost_ns":93120000000000,"lost_until":"2026-12-29T04:00:00Z","allowed_ns":90000000000000,"least_ns":90000000000000,"seen":["a","b"]}`
