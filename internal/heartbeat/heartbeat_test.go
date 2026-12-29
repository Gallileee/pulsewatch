package heartbeat

import (
	"reflect"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/config"
)

var (
	day    = time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	backup = config.Target{ID: "backup", Type: config.TypeHeartbeat, Period: config.Duration(24 * time.Hour), Grace: config.Duration(time.Hour), MaxRun: config.Duration(30 * time.Minute), Interval: config.Duration(time.Minute)}
)

// at is a time of the first day, or later: 26:30 is half past two on the next one.
func at(hours, minutes int) time.Time {
	return day.Add(time.Duration(hours)*time.Hour + time.Duration(minutes)*time.Minute)
}

func after(signals ...Signal) State {
	var s State
	for _, sig := range signals {
		s = s.Apply(sig)
	}
	return s
}

func TestJudge(t *testing.T) {
	good := Signal{Kind: Success, At: at(2, 5)}
	for name, test := range map[string]struct {
		state   State
		now     time.Time
		status  check.Status
		message string
	}{
		"never heard":               {State{}, at(500, 0), check.Pending, "no ping yet"},
		"on time":                   {after(good), at(26, 5), check.Up, "the last run went well"},
		"late, within the grace":    {after(good), at(27, 5), check.Up, "late, but within its grace"},
		"too late":                  {after(good), at(27, 6), check.Down, "no ping since 28 Dec 2026, 02:05 UTC"},
		"failed":                    {after(good, Signal{Kind: Fail, At: at(3, 0)}), at(3, 0), check.Down, "the job reported a failure"},
		"failed with a code":        {after(good, Signal{Kind: Fail, At: at(3, 0), Code: 12}), at(300, 0), check.Down, "the job reported a failure (exit code 12)"},
		"recovered":                 {after(Signal{Kind: Fail, At: at(1, 0)}, good), at(2, 6), check.Up, "the last run went well"},
		"a start after a failure":   {after(Signal{Kind: Fail, At: at(1, 0)}, Signal{Kind: Start, At: at(2, 0)}), at(2, 1), check.Down, "the job reported a failure"},
		"running":                   {after(good, Signal{Kind: Start, At: at(26, 0)}), at(26, 30), check.Up, "a run is going on"},
		"runs too long":             {after(good, Signal{Kind: Start, At: at(26, 0)}), at(26, 31), check.Down, "a run started 29 Dec 2026, 02:00 UTC and didn't finish in time"},
		"the first run, too long":   {after(Signal{Kind: Start, At: at(2, 0)}), at(2, 31), check.Down, "a run started 28 Dec 2026, 02:00 UTC and didn't finish in time"},
		"a clock that was set back": {after(good), at(1, 0), check.Up, "the last run went well"},
	} {
		r := Judge(backup, test.state, test.now)
		if r.Status != test.status || r.Message != test.message {
			t.Errorf("%s: %s %q, want %s %q", name, r.Status, r.Message, test.status, test.message)
		}
		if check.Public(r.Message) != r.Message {
			t.Errorf("%s: %q isn't a message that may be published", name, r.Message)
		}
	}
}

// Without max_run, a job that hangs every night, and starts anew every night, is down in the end.
func TestAJobThatOnlyEverStartsIsNoticed(t *testing.T) {
	target := backup
	target.MaxRun = 0
	s := after(Signal{Kind: Start, At: at(2, 0)}, Signal{Kind: Start, At: at(26, 0)})
	if r := Judge(target, s, at(27, 1)); r.Status != check.Down || r.Message != "no run has finished since 28 Dec 2026, 02:00 UTC" {
		t.Errorf("%s %q", r.Status, r.Message)
	}
}

func TestApply(t *testing.T) {
	s := after(Signal{Kind: Start, At: at(2, 0)}, Signal{Kind: Success, At: at(2, 5)})
	if s.Run != 5*time.Minute || !s.Started.IsZero() || !s.First.Equal(at(2, 0)) {
		t.Errorf("after a run: %+v", s)
	}
	if s = s.Apply(Signal{Kind: Success, At: at(3, 0)}); s.Run != 0 {
		t.Errorf("a run whose start wasn't told took %s", s.Run)
	}
	if s = after(Signal{Kind: Success, At: at(2, 5)}, Signal{Kind: Start, At: at(2, 0)}); !s.Started.IsZero() {
		t.Error("a start that came after the end of its run began a new one")
	}
	if s = after(Signal{Kind: Start, At: at(2, 0)}, Signal{Kind: Success, At: at(1, 0)}); s.Run != 0 {
		t.Errorf("a clock set back during a run: it took %s", s.Run)
	}
}

func TestASignalCountsOnce(t *testing.T) {
	success, fail := Signal{ID: "a", Kind: Success, At: at(1, 0)}, Signal{ID: "b", Kind: Fail, At: at(2, 0)}
	once, twice := after(success, fail), after(success, fail, success, fail, success)
	if !reflect.DeepEqual(once, twice) {
		t.Errorf("sent again, it changed the state: %+v, want %+v", twice, once)
	}
	s := State{}
	for i := range 100 {
		before := len(s.Seen)
		s = s.Apply(Signal{ID: string(rune('0' + i)), Kind: Success, At: at(i, 0)})
		if len(s.Seen) < before || len(s.Seen) > remembered {
			t.Fatalf("%d IDs kept after %d signals", len(s.Seen), i+1)
		}
	}
}

// known is a job that was judged by a period and grace before.
func known(allowed time.Duration, signals ...Signal) State {
	s := State{Excuses: Excuses{Allowed: allowed, Least: allowed}}
	for _, sig := range signals {
		s = s.Apply(sig)
	}
	return s
}

func window(from, to time.Time) []config.Maintenance {
	return []config.Maintenance{{Start: config.Time{Time: from}, End: config.Time{Time: to}}}
}

func TestExcuse(t *testing.T) {
	good := known(25*time.Hour, Signal{Kind: Success, At: at(2, 0)}) // due at 26:00, down after 27:00
	planned := func(s State, since time.Time) State {
		s.Planned = since
		return s
	}
	for name, test := range map[string]struct {
		state   State
		windows []config.Maintenance
		checked time.Time
		now     time.Time
		began   bool
		down    time.Time // the first full minute at which it is down
	}{
		"nothing happened":                   {state: good, checked: at(26, 59), now: at(27, 0), down: at(27, 1)},
		"off long before it was due":         {state: good, checked: at(10, 0), now: at(20, 0), down: at(27, 1)},
		"off when it was due":                {state: good, checked: at(25, 50), now: at(26, 20), down: at(51, 21)},
		"off just before, a quick run":       {state: good, checked: at(25, 0), now: at(25, 10), down: at(50, 11)},
		"off for days":                       {state: good, checked: at(10, 0), now: at(100, 0), down: at(125, 1)},
		"off when it was down already":       {state: good, checked: at(27, 1), now: at(30, 0), down: at(27, 1)},
		"off for longer than retries last":   {state: good, checked: at(25, 59), now: at(26, 2), began: true, down: at(51, 3)},
		"a quick restart, a ping on its way": {state: good, checked: at(26, 59), now: at(27, 0), began: true, down: at(27, 3)},
		"a quick restart, long before":       {state: good, checked: at(20, 0), now: at(20, 1), began: true, down: at(27, 1)},
		"maintenance when it was due":        {state: planned(good, at(25, 0)), windows: window(at(25, 0), at(27, 30)), checked: at(27, 29), now: at(27, 30), down: at(52, 31)},
		"maintenance that was cut short":     {state: planned(good, at(25, 0)), checked: at(27, 29), now: at(27, 30), down: at(52, 31)},
		"maintenance long before":            {state: planned(good, at(10, 0)), checked: at(11, 59), now: at(12, 0), down: at(27, 1)},
		"still in maintenance":               {state: planned(good, at(25, 0)), windows: window(at(25, 0), at(28, 0)), checked: at(27, 29), now: at(27, 30), down: at(27, 1)},
		"a failure in maintenance":           {state: planned(known(25*time.Hour, Signal{Kind: Fail, At: at(26, 0)}), at(25, 0)), checked: at(26, 59), now: at(27, 0), down: at(51, 1)},
		"a failure before maintenance":       {state: planned(known(25*time.Hour, Signal{Kind: Fail, At: at(24, 0)}), at(25, 0)), checked: at(26, 59), now: at(27, 0), down: at(0, 0)},
		"a shorter period":                   {state: known(80*time.Hour, Signal{Kind: Success, At: at(2, 0)}), checked: at(39, 59), now: at(40, 0), down: at(65, 1)},
		"much shorter, late in the old one":  {state: known(200*time.Hour, Signal{Kind: Success, At: at(2, 0)}), checked: at(149, 59), now: at(150, 0), down: at(175, 1)},
		"a clock that was a month ahead":     {state: known(25*time.Hour, Signal{Kind: Success, At: at(700, 0)}), checked: at(700, 0), now: at(2, 0), down: at(27, 1)},
		"never heard":                        {state: State{}, checked: at(10, 0), now: at(100, 0), down: time.Time{}},
	} {
		s := test.state
		if sig, ok := Excuse(backup, s, test.windows, test.checked, test.now, test.began); ok {
			s = s.Apply(sig)
			if again, ok := Excuse(backup, s, test.windows, test.now, test.now.Add(time.Minute), false); ok {
				t.Errorf("%s: excused twice: %+v", name, again)
			}
		}
		var down time.Time
		for now := at(0, 0); now.Before(at(200, 0)); now = now.Add(time.Minute) {
			if Judge(backup, s, now).Status == check.Down {
				down = now
				break
			}
		}
		if !down.Equal(test.down) {
			t.Errorf("%s: down at %s, want %s", name, down, test.down)
		}
	}
}

// A run that was going on while Pulsewatch was off may have ended unheard.
func TestARunThatEndedUnheardIsNotTooLong(t *testing.T) {
	s := after(Signal{Kind: Success, At: at(2, 0)}, Signal{Kind: Start, At: at(26, 0)})
	sig, ok := Excuse(backup, s, nil, at(26, 5), at(26, 40), true)
	if s = s.Apply(sig); !ok || Judge(backup, s, at(26, 41)).Status != check.Up || Judge(backup, s, at(52, 0)).Status != check.Down {
		t.Errorf("%+v", s)
	}
}

func TestAnExcuseIsVoidWhenTheJobCalledInBetween(t *testing.T) {
	s := known(25*time.Hour, Signal{Kind: Success, At: at(2, 0)}, Signal{Kind: Start, At: at(26, 0)})
	sig, ok := Excuse(backup, s, nil, at(25, 50), at(26, 20), true)
	s = s.Apply(Signal{Kind: Fail, At: at(26, 20)})
	if got := s.Apply(sig); !ok || !reflect.DeepEqual(got, s) {
		t.Errorf("%+v, want %+v", got, s)
	}
}

// Nodes that lead in turns, with different configs, don't give a dead job new time each time.
func TestAlternatingConfigsGiveNewTimeOnce(t *testing.T) {
	short := backup
	short.Period = config.Duration(6 * time.Hour)
	s, checked := known(25*time.Hour, Signal{Kind: Success, At: at(0, 0)}), at(0, 0)
	for now := at(0, 1); now.Before(at(48, 0)); now = now.Add(time.Minute) {
		target := backup
		if now.Hour()%2 == 1 {
			target = short
		}
		if sig, ok := Excuse(target, s, nil, checked, now, false); ok {
			s = s.Apply(sig)
		}
		if checked = now; Judge(target, s, now).Status == check.Down {
			return
		}
	}
	t.Error("never down")
}

// A job that fails in the maintenance of every night is noticed at the second time.
func TestAFailureIsForgivenOnce(t *testing.T) {
	windows := []config.Maintenance{{Start: config.Time{Time: at(4, 0)}, End: config.Time{Time: at(5, 0)}, Repeat: config.RepeatDaily}}
	s, checked := known(25*time.Hour, Signal{Kind: Success, At: at(0, 0)}), at(0, 0)
	for now := at(0, 1); now.Before(at(72, 0)); now = now.Add(time.Minute) {
		if now.Hour() == 4 && now.Minute() == 30 {
			s = s.Apply(Signal{Kind: Fail, At: now})
		}
		if sig, ok := Excuse(backup, s, windows, checked, now, false); ok {
			s = s.Apply(sig)
		}
		checked = now
		if _, planned := config.InMaintenance(windows, "backup", now); planned {
			continue
		}
		if down := Judge(backup, s, now).Status == check.Down; down != !now.Before(at(29, 0)) {
			t.Fatalf("down is %v at %s", down, now)
		}
	}
}
