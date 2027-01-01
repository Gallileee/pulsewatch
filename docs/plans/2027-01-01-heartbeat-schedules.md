# Heartbeats on a cron schedule

Date: 2027-01-01.

## Problem

A heartbeat has a fixed `period`. A job that runs on weekdays at 02:30 needs `period: 72h` to last over the weekend, so a
run missed on Tuesday is noticed on Friday; and a run at the wrong time passes for the right one.

## Change

`schedule: "30 2 * * 1-5"` with `time_zone: Europe/Prague`, instead of `period`. `grace` then is how long after a time of
the schedule the run may *end*. A `period` works as before.

## Decisions

- **A parser of our own** (`internal/config/schedule.go`): five fields of `*`, numbers, names, ranges, lists and steps. What
  crons disagree about or silently misread is an error that says so: six fields, `@daily`, `5/15`, a step longer than its field.
- **The zone is required.** The job's cron has one, and Pulsewatch's machine often another.
- **Day of month and day of week** as in Vixie cron and cronie: one of them is enough, unless one begins with `*`; then both must match.
- **Never, or too rarely:** the parser goes through 28 years, in which each date meets each weekday. No day (30 February) or more
  than 400 days between two (29 February) is an error. The search for the next time ends after 5 years in any case.
- **Clocks change.** A time that doesn't exist is not expected: some crons skip it, others run the job right after. A time
  that comes twice is expected once, the first time, unless the hour is `*`: then the job runs by the real time.
  Where crons differ, less is expected, so a good job isn't blamed; a dead one is noticed at its next time.
- **A call may be a minute early** (`early`) and still count for the time to come: clocks differ, and a cluster's leader
  accepts a ping's time that is up to a minute old.

## The rule for uneven gaps

Let `by(x)` be when the next run has ended if one ended at `x`, or if nobody listened until `x`.
For a period `by(x) = x + A`, with `A = period + grace`. For a schedule `by(x) = next(x + early) + grace`.
What `Excuse` needs of it holds for both:

1. `by` never goes down: `x <= y` gives `by(x) <= by(y)`.
2. If a run of a good job ended at `x`, the next one ends by `by(x)`. A run of time `c` ends within `[c - early, c + grace]`, so
   `next(x + early)` is after `c`.
3. The first run of a good job that ends after `x` ends by `by(x)`. Its time `c` is either after `x + early`, and then it is `next`,
   or it isn't, and then `c + grace <= x + early + grace < by(x)`.

With `s` the last call, silence is an outage after `by(s)`; after a gap that ended at `g`, after `by(g)`; and whatever comes, after

    limit = by(by(s) + 2 min + lost)

*For a period this is the formula there was,* `s + 2 A + 2 min + lost`: nothing changes.

*A good job isn't blamed:* say one gap took its runs. It began before `by(s)` (by 2) and lasted at most `lost + 2 min` from there on,
so it ended before `by(s) + lost + 2 min`. The next run ends by `by(end of the gap)` (by 3), which is at most the limit (by 1).

*A dead job is noticed:* `by(x) <= x + M`, with `M` the longest time between two runs, `grace` and `early`. `lost` is at most the
time nobody listened. So the limit has passed once the job was listened to for `2 M + 2 min`. Having passed, it doesn't
move: only a gap that began before the deadline adds to `lost`.

The old limit with the longest gap as the period would be safe but too late; with the shortest, a job would be blamed after any Monday gap.

**A new schedule** gives new time, `by(now)`, as a shorter period does: once per schedule and silence, since the nodes of a cluster may
differ and lead in turns. The state keeps which ones it had (`Rule`, `Before`), at most 16. A longer grace alone gives none.

**In a cluster** nothing else is new: the leader judges, and its excuses are entries in the log. Those that name a schedule have
version 4, so an older node stops instead of dropping half of one. Entries about periods stay at 3.

## Acceptance criteria

1. `30 2 * * 1-5` in Europe/Prague: silent from Friday's run to Monday 02:30 + grace is up, a minute later down. A call at 14:00
   doesn't stand in for the next 02:30.
2. Both nights when the clocks change, in Prague, New York and Lord Howe (half an hour), raise no alarm for a job that skips, repeats or
   postpones its run; an hourly job is expected in each real hour.
3. Simulated with random schedules, zones, outages, windows and crashes, across both changes of the clocks: a good job is down only
   after two gaps took runs in a row; a dead one never stays up past the limit, reckoned by a second, simpler implementation.
4. Each bad expression has an error that says what is wrong with which field.
5. Period configs: the same states, byte for byte, the same verdicts and log versions. All old tests pass unchanged.
6. In a cluster a schedule works on every node, survives a change of leader, and a snapshot of it has version 4.
