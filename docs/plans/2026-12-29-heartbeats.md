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
- **Gaps:** after more than 3 minutes without a check (Pulsewatch off, asleep, no majority) in which a ping could
  have been due, the job has until its next run. The other choices were shifting the deadline by the gap (still a false
  alarm if the job ran in it) and ignoring the gap. After a shorter one it gets 2 minutes, for curl's retries.
  Maintenance is treated in the same way, from its start to its end.
- **`ok` is said after the ping is durable:** on the disk, or in the log of a majority.
- **Cluster:** pings and excuses are entries of the replicated log, applied by ID once. Only the leader judges. The
  entries have version 3, so an older node stops instead of ignoring them.
- `-once` refuses the config rather than showing a target that can never be up.

## Acceptance criteria

1. No ping ever: pending, no alert, no uptime. Then up, late, down (one alert), recovered (one alert).
2. A ping answered with 200 survives `kill -9`. Restart, sleep, a clock set back, a reload with a shorter period and
   maintenance never make a job that runs as planned look down; a dead one is always noticed (simulated).
3. An unknown target, another type, a wrong or missing secret: identical answers. The secret is in no page, JSON, metric,
   feed, log or history file.
4. In a cluster a ping to any node is on all of them, once; the leader's death loses none; a node without a majority
   says 503. Shown with real processes, too.
5. `-once` and `-check-config` say what is what.
