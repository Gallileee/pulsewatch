package heartbeat

import (
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/check"
	"github.com/Gallileee/pulsewatch/internal/config"
)

// A job and the Pulsewatch that listens to it, second by second where something happens. Both sides are
// checked:
//
//   - A job that runs is never down, unless two runs in a row fell into outages, each into another one.
//   - One that died is down once it was listened to, outside maintenance, for 2 x (period + grace) + 2 minutes,
//     whatever the outages look like.

type span struct{ from, to int } // seconds since the start; to isn't in it

// in is which of the spans, in order, a time is in, or -1.
func in(spans []span, at int) int {
	i, found := slices.BinarySearchFunc(spans, at, func(s span, at int) int { return s.from - at })
	if !found {
		i-- // the last one that begins before
	}
	if i >= 0 && at < spans[i].to {
		return i
	}
	return -1
}

type story struct {
	period, grace int
	off           []span // Pulsewatch isn't there, in order
	windows       []config.Maintenance
	planned       []span // the same
	crash         bool   // it goes without saving; else it saves at the end
	takes         int    // how long a run is; it tells when it begins. 0: it doesn't, and there is no max_run
	dies          int    // the job's last run is before
	ends          func(n int) int
	end           int

	// With a schedule instead of a period: the times it has, by ours, and the day on which the story begins.
	schedule *config.Schedule
	times    []int
	begins   time.Time
}

// by is when a run has to be heard after one at x, if there is a schedule.
func (st story) by(x int) int {
	i, _ := slices.BinarySearch(st.times, x+60+1)
	if i == len(st.times) {
		return 1 << 40
	}
	return st.times[i] + st.grace
}

// longest is the most time between two calls.
func (st story) longest() int {
	if st.schedule == nil {
		return st.period + st.grace
	}
	longest := 0
	for i := 1; i < len(st.times); i++ {
		longest = max(longest, st.times[i]-st.times[i-1])
	}
	return longest + st.grace + 60
}

func (st story) String() string {
	return fmt.Sprintf("schedule %v from %s, takes %ds, period %ds, grace %ds, crash %v, dies %d, off %v, planned %v", st.schedule, st.begins.Format(time.RFC3339), st.takes, st.period, st.grace, st.crash, st.dies, st.off[:min(len(st.off), 8)], st.planned[:min(len(st.planned), 8)])
}

// tries is when curl --retry 7 calls again.
var tries = []int{0, 1, 3, 7, 15, 31, 63, 127}

func (st story) run() error {
	target := config.Target{ID: "job", Type: config.TypeHeartbeat, Period: config.Duration(time.Duration(st.period) * time.Second), Grace: config.Duration(time.Duration(st.grace) * time.Second)}
	target.MaxRun = config.Duration(time.Duration(st.takes) * time.Second)
	interval := min(max(st.period/10, 5), 60)
	target.Interval = config.Duration(time.Duration(interval) * time.Second)
	if st.begins.IsZero() {
		st.begins = day
	}
	if st.schedule != nil {
		target.Period, target.Cron = 0, st.schedule
	}
	date := func(s int) time.Time { return st.begins.Add(time.Duration(s) * time.Second) }

	type memory struct {
		s       State
		checked time.Time
	}
	var m, disk memory
	// The calls that get through, by when, and the runs that got lost, with the outage that took each.
	var calls, starts []int
	type loss struct{ at, outage int } // one for each outage that one of its tries fell into
	var losses []loss
	lost := map[int]bool{}
	for n := 1; ; n++ {
		at := st.ends(n)
		if at >= min(st.dies, st.end) {
			break
		}
		if i := in(st.planned, at); i >= 0 {
			losses = append(losses, loss{at, 1000000 + i}) // the job doesn't run in maintenance
			continue
		}
		if begins := at - st.takes; st.takes > 0 && begins > 0 && in(st.off, begins) < 0 {
			starts = append(starts, begins)
		}
		for _, wait := range tries {
			outage := in(st.off, at+wait)
			if outage < 0 {
				calls = append(calls, at+wait)
				break
			}
			losses = append(losses, loss{at, outage}) // until it gets through, if it does
		}
	}
	slices.Sort(calls)
	slices.Sort(starts)
	outages := func(now int) int { // that took runs since the last call
		for len(losses) > 0 && losses[0].at <= now {
			lost[losses[0].outage] = true
			losses = losses[1:]
		}
		return len(lost)
	}
	heard, silence, listened := -1, 0, 0
	longest := st.longest()
	judge := func(now int, began bool) error {
		if sig, ok := Excuse(target, m.s, st.windows, m.checked, date(now), began); ok {
			m.s = m.s.Apply(sig)
		}
		m.checked = date(now)
		r := Judge(target, m.s, date(now))
		down := r.Status == check.Down && in(st.planned, now) < 0
		if now < st.dies && down && outages(now) < 2 {
			return fmt.Errorf("a good job is down at %d: %s, %+v", now, r.Message, m.s)
		}
		limit := 2*longest + 120
		if st.schedule != nil && heard >= 0 && !down && in(st.planned, now) < 0 {
			if latest := st.by(st.by(heard) + 120 + now - heard - listened); now > latest+interval {
				return fmt.Errorf("the limit was %d, and it is up at %d: %+v", latest, now, m.s)
			}
		}
		if heard >= 0 && listened > limit+interval && !down && in(st.planned, now) < 0 {
			return fmt.Errorf("silent for %d s, listened to for %d of them, and it is up at %d: %+v", silence, listened, now, m.s)
		}
		return nil
	}
	for i, from := 0, 0; from < st.end; i++ {
		to := st.end
		if i < len(st.off) {
			to = st.off[i].from
		}
		if from >= to {
			from = st.off[i].to
			continue
		}
		if err := judge(from, true); err != nil {
			return err
		}
		disk = m
		check, save, last := from+interval, from+60, from
		for {
			at := min(check, save)
			if len(calls) > 0 {
				at = min(at, calls[0])
			}
			if len(starts) > 0 {
				at = min(at, starts[0])
			}
			if at >= to {
				break
			}
			if in(st.planned, last) < 0 && in(st.planned, at) < 0 {
				listened += at - last
			}
			silence += at - last
			last = at
			if len(starts) > 0 && at == starts[0] {
				starts = starts[1:]
				m.s = m.s.Apply(Signal{Kind: Start, At: date(at)})
				disk = m
				check = at
			}
			if len(calls) > 0 && at == calls[0] {
				for len(calls) > 0 && at == calls[0] {
					calls = calls[1:]
				}
				outages(at)
				m.s = m.s.Apply(Signal{Kind: Success, At: date(at)})
				disk = m
				heard, silence, listened = at, 0, 0
				clear(lost)
				check = at // it is judged at once
			}
			if at == check {
				if err := judge(at, false); err != nil {
					return err
				}
				check += interval
			}
			if at == save {
				disk = m
				save += 60
			}
		}
		if st.crash {
			m = disk
		}
		if i >= len(st.off) {
			break
		}
		from = st.off[i].to
	}
	return nil
}

func seeds(t *testing.T, usual uint64) (from, to uint64) {
	if one, err := strconv.ParseUint(os.Getenv("HEARTBEAT_SEED"), 10, 64); err == nil {
		return one, one + 1
	}
	if n, err := strconv.ParseUint(os.Getenv("HEARTBEAT_SEEDS"), 10, 64); err == nil {
		return 0, n
	}
	return 0, usual
}

func TestAnyJobUnderAnyOutages(t *testing.T) {
	from, to := seeds(t, 500)
	for seed := from; seed < to; seed++ {
		random := rand.New(rand.NewPCG(seed, 2))
		between := func(a, b int) int { return a + random.IntN(max(1, b-a)) }
		pick := func(of ...int) int { return of[random.IntN(len(of))] }
		st := story{period: pick(30, 60, 300, 900, 3600, 6*3600, 86400, 7*86400, between(30, 90000)), crash: random.IntN(2) == 0}
		st.grace = max(1, pick(st.period/10, st.period/20, st.period/4, st.period, between(1, st.period)))
		st.end = 40 * st.period
		if random.IntN(3) > 0 {
			st.dies = between(3*st.period, 12*st.period)
		} else {
			st.dies = st.end + 1
		}
		if random.IntN(3) == 0 {
			st.takes = between(1, st.period/2)
		}
		phase, jitter := between(0, st.period), make([]int, 60)
		for i := range jitter {
			jitter[i] = random.IntN(st.grace)
		}
		st.ends = func(n int) int { return phase + n*st.period + jitter[n%len(jitter)] }

		long := func() int { return pick(between(1, 90), between(90, 300), between(300, 3600), between(1, 3*st.period)) }
		switch random.IntN(4) {
		case 0: // now and then
			for at := between(0, 4*st.period); at < st.end; at += between(1, 8*st.period) {
				l := long()
				st.off = append(st.off, span{at, at + l})
				at += l
			}
		case 1: // on and off
			on, off := pick(between(10, 60), between(60, 300), between(60, 2*st.period)), long()
			for at := between(0, st.period); at < st.end && len(st.off) < 20000; at += on + off {
				st.off = append(st.off, span{at, at + off})
			}
		case 2: // at the same time of every period
			at, l := between(0, st.period), min(long(), st.period-1)
			for ; at < st.end; at += st.period {
				st.off = append(st.off, span{at, at + l})
			}
		}
		switch random.IntN(3) {
		case 0:
			start, l := between(0, 86400), between(60, 80000)
			w := window(day.Add(time.Duration(start)*time.Second), day.Add(time.Duration(start+l)*time.Second))
			w[0].Repeat = config.RepeatDaily
			st.windows = w
			for at := start; at < st.end; at += 86400 {
				st.planned = append(st.planned, span{at, at + l})
			}
		case 1:
			start, l := between(0, 20*st.period), between(60, min(3*st.period, 6*86400))
			st.windows = window(day.Add(time.Duration(start)*time.Second), day.Add(time.Duration(start+l)*time.Second))
			st.planned = []span{{start, start + l}}
		}
		if err := st.run(); err != nil {
			t.Fatalf("seed %d: %v\n%s", seed, err, st)
		}
	}
}

// The patterns that once hid a dead job for ever.
func TestADeadJobBehindARepeatingOutage(t *testing.T) {
	const hour = 3600
	repeat := func(from, long, every, end int) (out []span) {
		for ; from < end; from += every {
			out = append(out, span{from, from + long})
		}
		return out
	}
	for name, st := range map[string]story{
		"a reboot of 5 minutes every night":       {period: 24 * hour, grace: hour, off: repeat(4*hour, 300, 24*hour, 40*24*hour)},
		"asleep every night":                      {period: 24 * hour, grace: hour, off: repeat(0, 7*hour, 24*hour, 40*24*hour)},
		"a weekly job, asleep every night":        {period: 7 * 24 * hour, grace: 6 * hour, off: repeat(0, 7*hour, 24*hour, 300*24*hour)},
		"90 seconds on, 195 off":                  {period: 60, grace: 60, off: repeat(90, 195, 285, 9000)},
		"a crash every 50 seconds":                {period: 3600, grace: 360, off: repeat(50, 100, 150, 200000), crash: true},
		"a crash after a check and before a save": {period: 3600, grace: 360, off: repeat(119, 200, 319, 300000), crash: true},
	} {
		st.dies, st.end = 7*hour, st.off[len(st.off)-1].to
		if st.period <= hour {
			st.dies = st.period + 1
		}
		st.ends = func(n int) int { return (n-1)*st.period + st.period/2 }
		if st.period > hour {
			st.ends = func(n int) int { return (n-1)*st.period + 3*hour + 1800 }
		}
		if name == "asleep every night" || name == "a weekly job, asleep every night" {
			st.dies, st.ends = 10*hour, func(n int) int { return (n-1)*st.period + 9*hour }
		}
		if err := st.run(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	window := []config.Maintenance{{Start: config.Time{Time: at(4, 0)}, End: config.Time{Time: at(5, 0)}, Repeat: config.RepeatDaily}}
	s, checked := after(Signal{Kind: Success, At: at(3, 30)}), at(3, 30)
	for now := at(3, 31); ; now = now.Add(time.Minute) {
		if sig, ok := Excuse(backup, s, window, checked, now, false); ok {
			s = s.Apply(sig)
		}
		checked = now
		if Judge(backup, s, now).Status == check.Down {
			break
		}
		if now.After(at(3*24, 0)) {
			t.Fatal("a daily window: still up after three days")
		}
	}
}
