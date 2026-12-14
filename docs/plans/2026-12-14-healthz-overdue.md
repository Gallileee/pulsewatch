# /healthz fails when a target is overdue

Date: 2026-12-14. Next steps 1 and 2 of the 2026-12-12 dashboard entry in PROGRESS.md.

## Problem

`/healthz` always answers `ok`. A Pulsewatch that runs but has stopped checking a target
(stuck goroutine, a bug after a reload) looks healthy to an outside uptime check, and only
setups with Prometheus get `PulsewatchChecksStalled`. A target that never finishes its first
check after a start or a reload has no series at all, so even that rule can't see it.

## Change

- `metrics` records when each target started being watched (`New` and `SetTargets` take the
  time; a target kept across a reload keeps its time).
- `Metrics.Overdue(now)` lists targets whose latest check finished more than the stall limit
  ago, or that have no check yet and were registered more than the limit ago. The limit is
  the alert rule's: `max(3 × interval, 2 min)`.
- `/healthz`: `200 ok` when nothing is overdue; otherwise `503` with one line per overdue
  target (name, id, how long, the limit). `Cache-Control: no-store`.

## Acceptance criteria

1. A target checked within its limit: 200 `ok\n`.
2. A target whose last check is older than its limit: 503, its line names it and both times.
3. Exactly at the limit is not overdue (the rule uses `>`).
4. A never-checked target registered more than the limit ago: 503, "no check yet".
5. Interval 0 or short: the 2-minute floor applies.
6. Reload keeps the registration time of a kept target; a new target gets the reload time.
7. A Go test keeps the limit (multiple 3, floor 120 s) equal to the stall rule's expression.
8. README (endpoints, Limits) and CHANGELOG say what `/healthz` now means.

## Out of scope

A JSON body, per-target health endpoints, `-once` mode (no server runs there).
