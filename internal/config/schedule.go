package config

import (
	"errors"
	"fmt"
	"math/bits"
	"strconv"
	"strings"
	"time"
)

// Schedule is when a job runs, as in a crontab: five fields and a time zone.
type Schedule struct {
	text, zone string
	loc        *time.Location
	// A bit for each value that matches. Sunday is 0.
	minutes, hours, days, months, weekdays uint64
	// both: the day of the month and the day of the week must match, not just one of them.
	both bool
	// everyHour: the hour is *, so the job runs by the time that passes, also when the clocks change.
	everyHour bool
}

type field struct {
	name      string
	low, high int
	names     []string // of the values from low on
}

var fields = [5]field{
	{name: "minute", low: 0, high: 59},
	{name: "hour", low: 0, high: 23},
	{name: "day of month", low: 1, high: 31},
	{name: "month", low: 1, high: 12, names: []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}},
	{name: "day of week", low: 0, high: 7, names: []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}},
}

const (
	// maxSchedule is more than any real expression needs.
	maxSchedule = 200
	// maxDays may be between two runs: a year, and what "the first Sunday of December" needs more.
	maxDays = 400
	// maxSearch is where Next gives up. A yearly run can fall into the hour that is left out in spring, but not five times in a row.
	maxSearch = 5 * 366 * 24 * time.Hour
)

// ParseSchedule reads the five fields of a crontab line, for a job whose cron has this time zone.
func ParseSchedule(text, zone string) (*Schedule, error) {
	s, err := readSchedule(text, zone)
	if err != nil {
		return nil, err
	}
	switch longest := s.longest(); {
	case longest == 0:
		return nil, fmt.Errorf("schedule %q never comes: no year has such a day", s.text)
	case longest > maxDays:
		return nil, fmt.Errorf("schedule %q can have more than %d days between two runs, which is too rare to watch", s.text, maxDays)
	}
	return s, nil
}

// readSchedule is ParseSchedule without the look at the calendar.
func readSchedule(text, zone string) (*Schedule, error) {
	s := &Schedule{zone: zone}
	parts := strings.Fields(text)
	switch {
	case len(text) > maxSchedule:
		return nil, fmt.Errorf("schedule is too long: more than %d characters", maxSchedule)
	case strings.HasPrefix(strings.TrimSpace(text), "@"):
		return nil, fmt.Errorf("schedule %q: write the five fields instead, like \"0 0 * * *\" for every midnight", text)
	case len(parts) != len(fields):
		return nil, fmt.Errorf("schedule has %d fields, and needs five: minute, hour, day of month, month, day of week (no seconds, no year), like \"30 2 * * 1-5\"", len(parts))
	}
	s.text = strings.Join(parts, " ")
	for i, to := range []*uint64{&s.minutes, &s.hours, &s.days, &s.months, &s.weekdays} {
		var err error
		if *to, err = fields[i].parse(parts[i]); err != nil {
			return nil, fmt.Errorf("schedule: %w", err)
		}
	}
	s.weekdays = (s.weekdays | s.weekdays>>7) & (1<<7 - 1) // 7 is Sunday too
	s.both = strings.HasPrefix(parts[2], "*") || strings.HasPrefix(parts[4], "*")
	s.everyHour = parts[1] == "*"
	if zone == "" {
		return nil, errors.New("time_zone is missing: the one of the job's cron, like Europe/Prague or UTC")
	}
	loc, err := time.LoadLocation(zone)
	if err != nil || loc == time.Local {
		return nil, fmt.Errorf("time_zone %q isn't a time zone like Europe/Prague", zone)
	}
	s.loc = loc
	return s, nil
}

func (f field) parse(text string) (uint64, error) {
	var set uint64
	for part := range strings.SplitSeq(text, ",") {
		if part == "" {
			return 0, fmt.Errorf("%s %q has an empty part", f.name, text)
		}
		span, every, stepped := strings.Cut(part, "/")
		from, to, ranged := strings.Cut(span, "-")
		low, high := f.low, f.high
		if f.high == 7 {
			high = 6 // * is each day once
		}
		if span != "*" {
			var ok bool
			if low, ok = f.value(from); !ok {
				return 0, f.wrong(part)
			}
			if high = low; ranged {
				if high, ok = f.value(to); !ok {
					return 0, f.wrong(part)
				}
			}
		}
		if high < low {
			return 0, fmt.Errorf("%s %q goes backwards; write two parts with a comma", f.name, part)
		}
		step := 1
		if stepped {
			if span != "*" && !ranged {
				return 0, fmt.Errorf("%s %q: a step needs a range, like %s-%d/%s", f.name, part, from, f.high, every)
			}
			var ok bool
			// A cron takes a longer step without a word, and it isn't what anybody meant: */90 is every hour.
			if step, ok = digits(every); !ok || step < 1 || step > high-low+1 {
				return 0, fmt.Errorf("%s %q: the step must be a number from 1 to %d", f.name, part, high-low+1)
			}
		}
		for v := low; v <= high; v += step {
			set |= 1 << v
		}
	}
	return set, nil
}

func (f field) wrong(part string) error {
	names := ""
	if f.names != nil {
		names = " or a name like " + f.names[1]
	}
	return fmt.Errorf("%s %q isn't within %d-%d%s", f.name, part, f.low, f.high, names)
}

func (f field) value(text string) (int, bool) {
	for i, name := range f.names {
		if strings.EqualFold(text, name) {
			return f.low + i, true
		}
	}
	v, ok := digits(text)
	return v, ok && v >= f.low && v <= f.high
}

// digits is strconv.Atoi without signs.
func digits(text string) (int, bool) {
	v, err := strconv.ParseUint(text, 10, 16)
	return int(v), err == nil
}

// String is the schedule and its zone, in the form that ReadSchedule takes.
func (s *Schedule) String() string { return s.text + " " + s.zone }

// Text is the five fields, Zone the time zone.
func (s *Schedule) Text() string { return s.text }
func (s *Schedule) Zone() string { return s.zone }

// ReadSchedule is the opposite of String, for one that was good before.
func ReadSchedule(text string) (*Schedule, error) {
	i := strings.LastIndexByte(text, ' ')
	if i < 0 {
		return nil, errors.New("not a schedule with its zone")
	}
	return readSchedule(text[:i], text[i+1:])
}

func has(set uint64, v int) bool { return set&(1<<v) != 0 }

// on is whether the job runs on this day.
func (s *Schedule) on(t time.Time) bool {
	day, weekday := has(s.days, t.Day()), has(s.weekdays, int(t.Weekday()))
	if s.both {
		return has(s.months, int(t.Month())) && day && weekday
	}
	return has(s.months, int(t.Month())) && (day || weekday)
}

// longest is the most days between two days with a run; 0 if there are no such days. After 28 years
// the dates fall on the same weekdays again.
func (s *Schedule) longest() int {
	first, last, longest := -1, 0, 0
	day := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	const cycle = 28*365 + 7
	for i := range cycle {
		if s.on(day.AddDate(0, 0, i)) {
			if first < 0 {
				first = i
			} else {
				longest = max(longest, i-last)
			}
			last = i
		}
	}
	if first < 0 {
		return 0
	}
	return max(longest, first+cycle-last)
}

// shortest is the least time between two of its times of day.
func (s *Schedule) shortest() time.Duration {
	first, last, shortest := -1, 0, 24*60
	for m := range 24 * 60 {
		if has(s.hours, m/60) && has(s.minutes, m%60) {
			if first < 0 {
				first = m
			} else {
				shortest = min(shortest, m-last)
			}
			last = m
		}
	}
	return time.Duration(min(shortest, first+24*60-last)) * time.Minute
}

// Next is the schedule's first time after t.
//
// When the clocks go forward, a time that is left out doesn't count: some crons skip it, others run the
// job right after. When they go back, a time that comes twice counts once, the first time, unless the job
// runs every hour. Where crons differ, this is the one that expects less of the job.
func (s *Schedule) Next(t time.Time) time.Time {
	t = t.In(s.loc)
	end := t.Add(maxSearch)
	// Whole minutes of the local time, which a zone's offset may be off by.
	t = t.Add(time.Minute - time.Duration(t.Second())*time.Second - time.Duration(t.Nanosecond()))
	for t.Before(end) {
		// Until the clocks change, they show the real time and a fixed offset.
		start, change := t.ZoneBounds()
		_, seconds := t.Zone()
		offset, until := time.Duration(seconds)*time.Second, end
		if !change.IsZero() && change.Before(end) {
			until = change
		}
		if first := start.Add(repeated(start)); !s.everyHour && !start.IsZero() && t.Before(first) {
			t = first
		}
		for local := t.UTC().Add(offset); local.Add(-offset).Before(until); {
			switch hour, minute := local.Hour(), local.Minute(); {
			case !s.on(local):
				local = local.Add(time.Duration(24*60-hour*60-minute) * time.Minute)
			case !has(s.hours, hour):
				local = local.Add(time.Duration(60-minute) * time.Minute)
			case !has(s.minutes, minute):
				local = local.Add(time.Duration(min(bits.TrailingZeros64(s.minutes>>minute), 60-minute)) * time.Minute)
			default:
				return local.Add(-offset).In(s.loc)
			}
		}
		t = until
	}
	return end
}

// repeated is how much of the local time comes a second time after this change of the clocks.
func repeated(change time.Time) time.Duration {
	_, before := change.Add(-time.Second).Zone()
	_, after := change.Zone()
	return time.Duration(max(0, before-after)) * time.Second
}
