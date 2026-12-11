# Plan: a Grafana dashboard on the Prometheus metrics (2026-12-11)

Why: PROGRESS next step 2. `/metrics` has been there since milestone 1 and the Compose file
starts Prometheus, but nothing shows the numbers: you get a bare Prometheus query box. A
provisioned dashboard turns `docker compose up` into a usable monitoring setup with no clicks.

## Acceptance criteria

1. `docker compose up --build` also starts Grafana on http://localhost:3000 (bound to
   127.0.0.1), with the Prometheus data source and a "Pulsewatch" dashboard provisioned from
   files in the repo. Opening it needs no login (anonymous viewer); editing needs the admin.
2. The dashboard shows: targets up now, open incidents, targets in maintenance, the soonest
   certificate expiry; each target's state over time (up / degraded / down / maintenance);
   uptime over the selected range with maintenance checks left out (as the status page
   counts it); p95 check duration; checks per minute by status; certificate expiry per target.
   A `target` variable (multi-select, All) filters the per-target panels.
3. A Go test fails when the dashboard uses a metric or label that `/metrics` doesn't
   write, when the JSON doesn't parse, when panel ids repeat or panels overlap, or when a
   panel's data source isn't the provisioned one.
4. CI starts the Compose stack and checks that Grafana has the dashboard, and that every
   panel query, run through Grafana's data source, returns data from real checks.
5. README: how to open it, a screenshot, limits. CHANGELOG + PROGRESS.

Out of scope: Prometheus alert rules, Grafana alerting, a dashboard for the GitHub Actions mode
(it has no `/metrics`).

## Tasks

1. Test first: `internal/metrics/dashboard_test.go` (criteria 3).
2. `examples/grafana/`: data source + dashboard provider YAML, `dashboards/pulsewatch.json`.
3. `docker-compose.yml`: a `grafana` service (pinned image, read-only mounts).
4. CI job `compose` (criteria 4), with a screenshot uploaded as an artifact.
5. Docs.
