package heartbeat

import (
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/config"
)

var (
	day    = time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	backup = config.Target{ID: "backup", Type: config.TypeHeartbeat, Period: config.Duration(24 * time.Hour), Grace: config.Duration(time.Hour), MaxRun: config.Duration(30 * time.Minute)}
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

func TestExcuse(t *testing.T) {
	good := after(Signal{Kind: Success, At: at(2, 0)}, Signal{Kind: Excused, At: at(2, 0), Allowed: 25 * time.Hour}) // due at 26:00, down at 27:00
	window := func(from, to time.Time) []config.Maintenance {
		return []config.Maintenance{{Start: config.Time{Time: from}, End: config.Time{Time: to}}}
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
		"a quick restart, a ping on its way": {state: good, checked: at(26, 59), now: at(27, 0), began: true, down: at(27, 3)},
		"a quick restart, long before":       {state: good, checked: at(20, 0), now: at(20, 1), began: true, down: at(27, 1)},
		"maintenance when it was due":        {state: good, windows: window(at(25, 0), at(27, 30)), checked: at(27, 29), now: at(27, 30), down: at(52, 31)},
		"maintenance long before":            {state: good, windows: window(at(10, 0), at(12, 0)), checked: at(11, 59), now: at(12, 0), down: at(27, 1)},
		"still in maintenance":               {state: good, windows: window(at(25, 0), at(28, 0)), checked: at(27, 29), now: at(27, 30), down: at(27, 1)},
		"a failure in maintenance": {state: after(Signal{Kind: Fail, At: at(26, 0)}, Signal{Kind: Excused, At: at(26, 0), Allowed: 25 * time.Hour}),
			windows: window(at(25, 0), at(27, 0)), checked: at(26, 59), now: at(27, 0), down: at(51, 1)},
		"a failure before maintenance": {state: after(Signal{Kind: Fail, At: at(24, 0)}, Signal{Kind: Excused, At: at(24, 0), Allowed: 25 * time.Hour}),
			windows: window(at(25, 0), at(27, 0)), checked: at(26, 59), now: at(27, 0), down: at(0, 0)},
		"a shorter period": {state: after(Signal{Kind: Success, At: at(2, 0)}, Signal{Kind: Excused, At: at(2, 0), Allowed: 80 * time.Hour}),
			checked: at(39, 59), now: at(40, 0), down: at(65, 1)},
		"a clock that was a month ahead": {state: after(Signal{Kind: Success, At: at(700, 0)}, Signal{Kind: Excused, At: at(700, 0), Allowed: 25 * time.Hour}),
			checked: at(700, 0), now: at(2, 0), down: at(27, 1)},
		"never heard": {state: State{}, checked: at(10, 0), now: at(100, 0), down: time.Time{}},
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

// Many weeks of jobs that are watched by a Pulsewatch that is off now and then, with maintenance in between.
// A job that runs as it should is never down; one that stops is noticed, however often Pulsewatch restarts.
func TestAJobIsNeverBlamedForWhatPulsewatchMissed(t *testing.T) {
	const retry = 2 * time.Minute // how long the job goes on trying to send a ping
	seeds := uint64(500)
	if testing.Short() {
		seeds = 30
	}
	for seed := range seeds {
		random := rand.New(rand.NewPCG(seed, 1))
		between := func(a, b time.Duration) time.Duration { return a + time.Duration(random.Int64N(int64(b-a))) }
		target := config.Target{ID: "job", Type: config.TypeHeartbeat, Period: config.Duration(between(20*time.Minute, 6*time.Hour))}
		period := time.Duration(target.Period)
		target.Grace = config.Duration(between(period/20+3*time.Minute, period/2))
		grace := time.Duration(target.Grace)
		var windows []config.Maintenance
		end := day.Add(60 * period)
		dies := day.Add(between(40*period, 45*period))
		var off [][2]time.Time
		for from := day.Add(between(period, 5*period)); from.Before(end); from = from.Add(between(period/2, 8*period)) {
			long := between(time.Second, 2*time.Minute)
			if random.IntN(2) == 0 {
				long = between(4*time.Minute, 3*period)
			}
			off = append(off, [2]time.Time{from, from.Add(long)})
			from = from.Add(long)
		}
		isOff := func(at time.Time) bool {
			for _, o := range off {
				if !at.Before(o[0]) && at.Before(o[1]) {
					return true
				}
			}
			return false
		}
		if start := day.Add(between(10*period, 30*period)); random.IntN(2) == 0 {
			windows = append(windows, config.Maintenance{Start: config.Time{Time: start}, End: config.Time{Time: start.Add(between(period/10, 2*period))}})
		}

		var s State
		var checked, noticed time.Time
		run, began := 0, true
		// Each run ends a little later than planned, but less than the grace.
		ends := func(n int) time.Time { return day.Add(time.Duration(n) * period).Add(between(0, grace-time.Minute)) } // the clock here ticks every 30 s
		next := ends(1)
		for now := day; now.Before(end); now = now.Add(30 * time.Second) {
			if isOff(now) {
				began = true
				if now.Sub(next) > retry { // it gave up
					run++
					next = ends(run + 1)
				}
				continue
			}
			if began || !checked.IsZero() {
				if sig, ok := Excuse(target, s, windows, checked, now, began); ok {
					s = s.Apply(sig)
				}
			}
			began = false
			if !now.Before(next) {
				if _, planned := config.InMaintenance(windows, "job", now); !planned && now.Before(dies) {
					s = s.Apply(Signal{Kind: Success, At: now})
				}
				run++
				next = ends(run + 1)
			}
			r := Judge(target, s, now)
			_, planned := config.InMaintenance(windows, "job", now)
			if r.Status == check.Down && !planned {
				if now.Before(dies) {
					t.Fatalf("seed %d: a good job was down at %s: %s (period %s, grace %s, state %+v)", seed, now, r.Message, period, grace, s)
				}
				if noticed.IsZero() {
					noticed = now
				}
			}
			checked = now
		}
		if noticed.IsZero() {
			t.Fatalf("seed %d: the job died at %s, and nobody noticed", seed, dies)
		}
	}
}
