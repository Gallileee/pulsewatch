# Heartbeats: jobs that call, and silence as an outage

Date: 2026-12-29.

## Problem

A nightly backup has no address to check. `expect_json` with `newer_than` helps when something publishes the
time of the last run; most cron jobs publish nothing, and one that stops running makes no error either.

## Change

- A target of `type: heartbeat` with `period`, `grace`, optionally `max_run`, and a `secret` (or `secret_file`).
- `/ping/{target}`, with `/start`, `/fail` or an exit code after it, by GET or POST.
- Down when the job reports a failure, a run exceeds `max_run`, or nothing ended well or badly within `period` and
  `grace`. It then is a target like any other: incidents, alerts, history, page, JSON, metrics, badge, feed.

## Decisions

- **The secret is in a header only** (Bearer, or Basic for tools that take a URL). In a path it would be in access
  logs, and a link preview would report a run. GET is allowed since a link without the header does nothing; HEAD is not.
- **One answer, 404, for whatever is wrong** before the secret is right, compared by SHA-256 in constant time. The config
  keeps only the sum. Refusals cost one hash, and one log line a minute.
- **What the job sends along goes to the log,** with the secret taken out, and nowhere public.
- **Late within the grace is up,** not degraded: the banner of a public page shouldn't turn yellow because a run took
  longer than yesterday.
- **One failure is enough** for an incident: the grace was the patience.
- **Gaps:** after more than 90 seconds without a check (Pulsewatch off, asleep, no majority) in which a ping could
  have been due, the job has until its next run. The other choices were shifting the deadline by the gap (still a false
  alarm if the job ran in it) and ignoring the gap. After a shorter one it gets 2 minutes, for curl's retries, which last
  127 seconds (`--retry 7`; so 503 has no `Retry-After`, which curl would obey instead).
  Maintenance is treated in the same way, from its start to its end, which is when no window covers the job any more,
  whether it ended as planned or was taken out of the config.
- **The excuses are bounded.** With A = `period + grace`, a silent job is down at the latest at

      last call + 2 A + 2 min + lost,   lost = the time that surely wasn't listened to

  *A dead job is noticed:* `lost` is never more than the time in gaps and maintenance (their union, by `LostUntil`), so once it was
  listened to for 2 A + 2 min, the limit has passed, however the gaps lie. *A good job isn't blamed:* say one gap
  took one run or more, and began before the job was due, so within A of the last call. The next run ends within A of
  the gap's end, that is before last call + A + gap + A. Only if another gap takes that run too, or holds it up, can the limit come first.
  The 2 minutes are for what isn't known: the last check before a gap may be a minute old, and after a crash the last
  save another one. So 2 minutes of each gap aren't counted as lost, or a Pulsewatch that crashes every minute would
  never notice anything.
- A failure in maintenance is forgiven once, until a run goes well: a job that fails in the maintenance of every night is broken.
  New time for a shorter `period` is given once per length and silence, since the nodes of a cluster may differ and lead in turns.
- Counting listened-to time alone was the simpler idea. It blames a job after a gap that is shorter than its period, unless
  the job always gets two periods, and then a plain silence is noticed late.
- **`ok` is said after the ping is durable:** on the disk, or in the log of a majority.
- **Cluster:** pings and excuses are entries of the replicated log, applied by ID once. Only the leader judges. The
  entries have version 3, so an older node stops instead of ignoring them.
- `-once` refuses the config rather than showing a target that can never be up.

## Acceptance criteria

1. No ping ever: pending, no alert, no uptime. Then up, late, down (one alert), recovered (one alert).
2. A ping answered with 200 survives `kill -9`. Restart, sleep, a clock set back, a reload with a shorter period and
   maintenance never make a job that runs as planned look down, unless two runs in a row fall into gaps, each into another one; a dead one is
   always noticed within the limit above (simulated, repeating gaps included).
3. An unknown target, another type, a wrong or missing secret: identical answers. The secret is in no page, JSON, metric,
   feed, log or history file.
4. In a cluster a ping to any node is on all of them, once; the leader's death loses none; a node without a majority
   says 503. Shown with real processes, too.
5. `-once` and `-check-config` say what is what.
