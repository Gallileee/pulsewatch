package heartbeat

import (
	"math/rand/v2"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/config"
)

// pattern is a schedule written twice: for the parser, and as what it means, so the simulation doesn't
// depend on the code that it checks.
type pattern struct {
	text  string
	runs  func(t time.Time) bool
	every bool // it goes by the real time when the clocks go back
	days  int  // the length of a story
}

func clockIs(hours ...int) func(t time.Time) bool { // 230 is 02:30
	return func(t time.Time) bool {
		for _, h := range hours {
			if t.Hour()*100+t.Minute() == h {
				return true
			}
		}
		return false
	}
}

func weekday(t time.Time) bool { return t.Weekday() != time.Saturday && t.Weekday() != time.Sunday }

var patterns = []pattern{
	{text: "30 2 * * *", runs: clockIs(230), days: 20},
	{text: "30 2 * * 1-5", runs: func(t time.Time) bool { return weekday(t) && clockIs(230)(t) }, days: 25},
	{text: "0 1,3,22 * * mon-fri", runs: func(t time.Time) bool { return weekday(t) && clockIs(100, 300, 2200)(t) }, days: 12},
	{text: "15 2 * * 6,7", runs: func(t time.Time) bool { return !weekday(t) && clockIs(215)(t) }, days: 30},
	{text: "0 4 1,2,15 * *", runs: func(t time.Time) bool {
		return (t.Day() <= 2 || t.Day() == 15) && clockIs(400)(t)
	}, days: 50},
	{text: "0 2 1 * tue", runs: func(t time.Time) bool {
		return (t.Day() == 1 || t.Weekday() == time.Tuesday) && clockIs(200)(t)
	}, days: 30},
	{text: "*/20 9-16 * * 1-5", runs: func(t time.Time) bool {
		return weekday(t) && t.Hour() >= 9 && t.Hour() < 17 && t.Minute()%20 == 0
	}, days: 12},
	{text: "10 * * * *", runs: func(t time.Time) bool { return t.Minute() == 10 }, every: true, days: 10},
	{text: "*/5 * * * *", runs: func(t time.Time) bool { return t.Minute()%5 == 0 }, every: true, days: 4},
}

// timesOf goes through all minutes.
func (p pattern) timesOf(loc *time.Location, begins time.Time, days int) (times []int) {
	seen := map[string]bool{}
	for s := 0; s < days*86400; s += 60 {
		t := begins.Add(time.Duration(s) * time.Second).In(loc)
		if !p.runs(t) {
			continue
		}
		if local := t.Format("01-02 15:04"); p.every || !seen[local] {
			seen[local] = true
			times = append(times, s)
		}
	}
	return times
}

func TestAnyScheduleUnderAnyOutages(t *testing.T) {
	from, to := seeds(t, 60)
	// Stories begin up to three weeks before the clocks change, in spring and in autumn.
	changes := map[string][2]time.Time{
		"Europe/Prague":       {time.Date(2027, 3, 28, 0, 0, 0, 0, time.UTC), time.Date(2027, 10, 31, 0, 0, 0, 0, time.UTC)},
		"America/New_York":    {time.Date(2027, 3, 14, 0, 0, 0, 0, time.UTC), time.Date(2027, 11, 7, 0, 0, 0, 0, time.UTC)},
		"Australia/Lord_Howe": {time.Date(2027, 4, 3, 0, 0, 0, 0, time.UTC), time.Date(2027, 10, 2, 0, 0, 0, 0, time.UTC)},
		"UTC":                 {time.Date(2027, 2, 20, 0, 0, 0, 0, time.UTC), time.Date(2027, 12, 20, 0, 0, 0, 0, time.UTC)},
	}
	// The stories are independent, and long.
	next := make(chan uint64)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for seed := range next {
				if st, err := scheduleStory(t, seed, changes); err != nil {
					t.Errorf("seed %d: %v\n%s", seed, err, st)
				}
			}
		})
	}
	for seed := from; seed < to && !t.Failed(); seed++ {
		next <- seed
	}
	close(next)
	wg.Wait()
}

func scheduleStory(t *testing.T, seed uint64, changes map[string][2]time.Time) (story, error) {
	zones := []string{"Europe/Prague", "America/New_York", "Australia/Lord_Howe", "UTC"}
	random := rand.New(rand.NewPCG(seed, 7))
	between := func(a, b int) int { return a + random.IntN(max(1, b-a)) }
	pick := func(of ...int) int { return of[random.IntN(len(of))] }
	p, zone := patterns[random.IntN(len(patterns))], zones[random.IntN(len(zones))]
	schedule, err := config.ParseSchedule(p.text, zone)
	if err != nil {
		return story{}, err
	}
	loc, _ := time.LoadLocation(zone)
	st := story{schedule: schedule, crash: random.IntN(2) == 0, end: p.days * 86400}
	st.begins = changes[zone][random.IntN(2)].Add(-time.Duration(between(0, min(p.days, 21)*86400)) * time.Second).Truncate(time.Minute)
	st.times = p.timesOf(loc, st.begins, p.days+70)
	st.period = 86400
	shortest := 86400
	for i := 1; i < len(st.times); i++ {
		shortest = min(shortest, st.times[i]-st.times[i-1])
	}
	if shortest < 3600 {
		st.period = shortest // how often it is judged, and how long the outages are
	}
	st.grace = pick(30, 60, 300, max(60, shortest/10), shortest/2, shortest, between(30, 2*shortest))
	st.dies = st.end + 1
	if random.IntN(3) > 0 {
		st.dies = between(0, st.end*3/4)
	}
	if random.IntN(3) == 0 {
		st.takes = between(1, st.grace)
	}
	// A run ends within its grace; or, with a clock that is ahead, a little before its time.
	jitter := make([]int, 60)
	for i := range jitter {
		jitter[i] = st.takes + random.IntN(st.grace-st.takes)
		if st.takes == 0 && random.IntN(4) == 0 {
			jitter[i] = -random.IntN(60)
		}
	}
	st.ends = func(n int) int {
		if n > len(st.times) {
			return 1 << 40
		}
		return st.times[n-1] + jitter[n%len(jitter)]
	}

	long := func() int {
		return pick(between(1, 90), between(90, 300), between(300, 3600), between(1, 3*st.period), between(1, 5*86400))
	}
	switch random.IntN(5) {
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
	case 2: // every day at the same time
		for at, l := between(0, 86400), min(long(), 86000); at < st.end; at += 86400 {
			st.off = append(st.off, span{at, at + l})
		}
	case 3: // around each run but every third or so: what hurts most
		before, after, leave := between(0, 600), between(1, 7200), between(2, 5)
		for i, at := range st.times {
			if o := (span{at - before, at + after}); i%leave > 0 && at < st.end && o.from > 0 && (len(st.off) == 0 || o.from > st.off[len(st.off)-1].to) {
				st.off = append(st.off, o)
			}
		}
	}
	switch random.IntN(3) {
	case 0:
		start, l := between(0, 86400), between(60, 80000)
		st.windows = window(st.begins.Add(time.Duration(start)*time.Second), st.begins.Add(time.Duration(start+l)*time.Second))
		st.windows[0].Repeat = config.RepeatDaily
		for at := start; at < st.end; at += 86400 {
			st.planned = append(st.planned, span{at, at + l})
		}
	case 1:
		start, l := between(0, st.end/2), between(60, 6*86400)
		st.windows = window(st.begins.Add(time.Duration(start)*time.Second), st.begins.Add(time.Duration(start+l)*time.Second))
		st.planned = []span{{start, start + l}}
	}
	return st, st.run()
}
