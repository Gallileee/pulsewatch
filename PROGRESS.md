# Progress log

## 2026-12-11 (scheduled run): Grafana dashboard

Why: next step 2. `/metrics` and Prometheus in Compose were there since milestone 1, but
nothing showed the numbers. Plan: docs/plans/2026-12-11-grafana-dashboard.md.

Done:
- `examples/grafana/`: Prometheus data source (uid `prometheus`), a file provider, and
  `dashboards/pulsewatch.json` (9 panels: down now outside maintenance, open incidents, in
  maintenance, next certificate expiry, state timeline, uptime over the range without
  maintenance checks, p95 duration, checks per minute by status, certificate expiry per
  target; a multi-select *Target* variable).
- `docker-compose.yml`: `grafana/grafana:13.3.3` on 127.0.0.1:3000, anonymous viewer, the
  dashboard as home page, admin password from `GRAFANA_ADMIN_PASSWORD`.
- `internal/metrics/dashboard_test.go`: the dashboard only uses metrics, labels (matchers,
  `by`/`on`, legends) and statuses that `/metrics` writes; unique ids, no overlapping panels,
  every panel and the variable on the provisioned data source.
- CI job `compose`: `docker compose up --wait`, `.github/scripts/grafana-smoke.sh` (dashboard
  visible without login; every query, with `$target` and `$__range` filled in, returns
  non-NaN data through Grafana's data source proxy), a Playwright screenshot as an artifact.
- README (Running it, API and metrics, Development, Limits, screenshot), CHANGELOG.

Verified:
- `go vet ./...`, `gofmt -l .` clean, `go test -count=1 ./...` all 11 packages pass (Windows).
- Mutation check on the dashboard tests: 9/9 killed (renamed metric, label in `by`, status
  value, legend label, data source uid, duplicate id, overlapping panel, matcher label,
  variable query).
- CI compose job (no Docker on this PC): dashboard visible without a login, all 10 queries
  return data; screenshot looked at (docs/grafana-dashboard.png).

Found on the way: the example config's hourly certificate check starts 30 minutes after the
monitor (first checks are spread over the interval), so CI uses its own short-interval config.
The *State* timeline ignored the value mappings for its colours (grey blocks); the colours now
come from thresholds. Its legend still reads "<1 / 1+ / 2+ / 3+" rather than the state names.

Decisions: dashboard JSON in the repo, provisioned read-only (no UI saves, so the repo stays
the source); fixed 15m windows for rates (targets are checked every 1m–1h, so
`$__rate_interval` would mostly give gaps); legends by target ID (only `pulsewatch_up` and
`pulsewatch_degraded` carry the name label).

## 2026-12-09 (scheduled run): maintenance alerts

Why: next step 2. Windows repeat without anyone editing the config now, so nobody is reminded
that one starts; a team channel that gets "down" alerts should also hear that a quiet spell is
planned, and when failures count again. Plan: docs/plans/2026-12-09-maintenance-alerts.md.

Acceptance criteria:
- `notify: true` on a window sends an alert to every alert channel when each of its times
  starts and when it ends; windows without it send nothing.
- Each time is announced once: further checks, a restart with a data file and the next
  `-once` run don't repeat it; a repeating window is announced again at its next time, also
  when two times follow each other with no check in between.
- A window removed (or its notify dropped, or cut short) while it's on is announced as over,
  with the time it really ended. A check stopped by shutdown announces nothing.
- Chat text, webhook JSON (no empty `incident`), email (the "over" email answers the
  "started" one). `notify` without `alerts` is a config error.

Done:
- `config.Maintenance.Notify` + validation.
- `notify.Window`, kinds `maintenance_started` / `maintenance_ended`, `Alert.Maintenance`,
  `Text`, `Message` (subject, body, footer, Message-ID threading), `Alert.Incident` is
  `omitzero`; the dispatcher logs `about` (incident ID or window title).
- `store.Announced` / `SetAnnounced`, saved as `"announced"` (omitted when empty; file
  version unchanged, old files load).
- `monitor.announce`, called after each finished check under a mutex, reading the clock then
  (not the check's start: checks finishing out of order could otherwise see a window end and
  start again).
- README (feature, config example, limits), example config, CHANGELOG.

Verified:
- `go vet ./...`, `gofmt -l .` clean, `go test -count=1 ./...` all 11 packages pass
  (Windows, Go 1.27.4; `-race` needs cgo here, CI runs it on Linux).
- Mutation check: 13/13 killed (after adding the back-to-back test for the one survivor:
  matching announced times by title only).
- Real binary, `-once` three times against a local webhook receiver (webhook + discord
  formats): run 1 sent "started" to both, run 2 sent nothing, run 3 (window cut short in the
  config) sent "over" with the real end time (18:10–18:15 instead of the planned 19:15).
  The README's config example still loads.

Decisions: announce from the checks (no new ticker or goroutine); every alert channel gets
them (no per-window recipients); a time that falls between two checks isn't announced.

## 2026-12-05 (same scheduled run): repeating maintenance windows

Why: next step 2. Routine work (a weekly backup, a nightly restart) meant a new window in the
config every week; with reload editing is cheap, but forgetting one still pages people for a
planned failure. "Every Sunday 02:00" is what Statuspage and Uptime Kuma call recurring
maintenance.

Acceptance criteria:
- `repeat: daily | weekly` on a window: start and end are its first time; it comes back at the
  same time, for good. `time_zone` (IANA) keeps the local time across daylight saving; without
  it the offset written in `start` is kept (not the machine's zone).
- A failure during any of its times is maintenance (no incident, no alert); between them,
  failures count.
- The page shows the current or next time with "Every Sunday" (or "Every day, 02:00
  Europe/Prague" with a zone); past times aren't put in the history. `status.json` has
  `"repeat"`. `maintenance.ics` lists the times from 30 days back to 90 days ahead.
- Config errors: unknown repeat, a window as long as its period, a bad `time_zone`, a
  `time_zone` on a one-off window.

Done:
- `config.Maintenance`: `Repeat`, `TimeZone`, `nth`, `Occurrences(from, to, limit)`, `At`,
  `Next`; `Active` and `InMaintenance` use them (InMaintenance returns the concrete time, so
  "until …" on a target is right). `time/tzdata` embedded so zones work anywhere.
- `web`: `MaintenanceView.Repeat` / `RepeatText` (`repeatText`), the template line; the
  calendar expands repeating windows (at most 130 events each).
- README (feature, calendar, config example, limits), example config, CHANGELOG.
- Tests: `config/repeat_test.go` (DST in Prague both ways, fixed offset even with the machine
  in Prague, range/limit/far future, At/Next/InMaintenance, daily, validation),
  `web/repeat_test.go` (view, page, JSON, calendar, repeatText), a monitor test.

Found by the tests: `Next` long before the first time panicked (fixed), and `time.Parse` puts
a time whose offset matches the machine's zone into that zone, so a "fixed offset" window
followed Prague's daylight saving on this machine only (fixed with `time.FixedZone`; the test
swaps `time.Local` so CI in UTC catches it too).

Verified:
- `go vet`, `gofmt -l`, `go test -count=1 ./...` pass (Windows, Go 1.27.4).
- Mutation check: 13/14 killed, then the zone survivor (it passed only because this machine
  is in Prague) was killed after pinning `time.Local` in the test; the last survivor was a
  redundant branch in `maintenanceViews`, removed.
- Real binary (`-once -site`) with a weekly Prague window and a daily one: the failing target
  was recorded as maintenance, the page said "Every day · 5 Dec 2026, 00:00–23:30 UTC" and
  "Every Sunday · 6 Dec 2026, 01:00–02:00 UTC" (02:00 CET), the calendar had 138 events.
  Screenshots (Playwright + Edge) light/dark 390 px and 1200 px, no horizontal scroll. The
  README's config example loads.

Decisions: expanded events instead of an RRULE in the calendar (exact across DST without a
VTIMEZONE; subscribed calendars refresh hourly). No `until` and no skipping one time: remove
the window or add a one-off for changes.

## 2026-12-05 (scheduled run): closing the incident of a removed target

Why: next step 3, a correctness bug. Taking a target that was down out of the config (a
reload, a restart or the next `-once` run) dropped its history and tracker but left its
incident open: the history said "Ongoing · going on for 3d" forever, for a target that wasn't
watched any more, and nothing could ever resolve it.

Acceptance criteria:
- When a target leaves the config while it has an open incident, the incident is closed at
  that moment (never before it started, if the clock went back) and marked as removed.
- The same on a reload, at start-up (restart) and in `-once` runs; resolved incidents and the
  incidents of kept targets don't change, and a second pass closes nothing.
- The history shows *Closed* (not *Resolved*), "down for …" and a note; `status.json` has
  `"removed": true`. The log names it. No alert: "back up" would be untrue.

Done:
- `incident.Incident.Removed`; `store.Forget(keep, now)` closes and returns those incidents,
  and now drops trackers of removed targets even when they have no series.
- `runner.logClosed`, called from `newRunner` (start-up, `-once`) and `reload`.
- Template: `pill-closed` (muted text on the grey pill, 5.3:1 in light mode), "down for", the
  note. README (feature + limits) and CHANGELOG "Unreleased".
- Tests: `TestForgetClosesTheOpenIncidentsOfRemovedTargets` (store), and in `cmd/pulsewatch`
  `TestRemovingADownTargetClosesItsIncident` (reload, log, no alert, page) and
  `TestStartingWithoutADownTargetClosesItsIncident` (restart).

Verified:
- `go vet ./...`, `gofmt -l .` clean, `go test ./...` all packages pass (Windows, Go 1.27.4).
- Mutation check (scratch script, each restored): 9/9 killed (no closing, no clamp, no
  `Removed`, closing resolved ones too, trackers kept, no log on reload, no log at start-up,
  no pill, no note).
- Real binary: `-once` with a refused-connection target opened an incident; a second `-once`
  without it logged "its open incident is closed", wrote `"removed":true` and a static page.
  Screenshots of that page (Playwright with Edge, the pane can't capture local files): light
  and dark at 390 px and 1200 px, no horizontal scroll.

Decision: no alert on removal. Whoever removed the target knows; a recovery alert would claim
the service came back. Trade-off: other people who got the "down" alert hear nothing.

## 2026-12-01 (scheduled run): config reload on SIGHUP

Released as v0.6.0 on 2026-12-01 at the owner's OK.

Why: next step 3, the one with the most engineering in it, and more useful since maintenance
windows live in the config: announcing a window meant a restart, and a restart drops the live
page streams and re-runs every check. Hot reload is what Prometheus, nginx and Caddy offer
(SIGHUP), so it's also what operators expect.

Acceptance criteria:
- SIGHUP reads the config file again. Targets, alerts, maintenance, title, public URL and the
  incident settings change; history, open incidents (same ID, one recovery alert later),
  failure streaks, metric counters and open event streams carry on.
- A config that doesn't parse or can't be checked is logged and the running one stays.
- `listen` and `data_file` changes are logged and kept for a restart.
- Removed targets leave the page, the metrics and the stored series; added ones start fresh.

Done:
- `cmd/pulsewatch/reload.go`: `runner` (store, metrics, dispatcher, web server and broker are
  shared; the monitor is replaced), `serve` (one goroutine owns the monitor: runs it, reloads
  on the signal channel), `reload`, `reloadSignal`, `targetChanges`. `main` builds the runner;
  `-once` uses the same wiring.
- `metrics.SetTargets` keeps the counters of targets that stay; `web.Server.Update` swaps the
  title, targets and windows under an RWMutex (all handlers and `WriteSite` read through it).
- CI: a Docker smoke test edits a mounted config, sends `docker kill -s HUP` and checks the
  page and the log.
- README (feature, how to reload, design note, limits), CHANGELOG (Unreleased; v0.5.0 heading
  dated 2026-11-30).

Verified locally:
- `go vet ./...` (also `GOOS=linux`), `gofmt -l`: clean; `go test ./...`: all pass, the new
  tests 20 times in a row too. 8 new test functions.
- Hand-made mutants, 12 of 12 caught (one survived at first: a removed target's counters
  lingered in the map; the test now re-adds the target and expects zero).
- In WSL (Ubuntu), the Linux build: the unix-only test sends a real SIGHUP to itself; the
  real binary with a config watching its own `/healthz` and a 404: a broken config + `kill
  -HUP` kept the old one, the fixed config + `kill -HUP` added a target, changed the title,
  warned about `listen`, and the incident opened before the reload was resolved after it with
  the same ID; counters went on (3 checks of Self across the reload).

Not verified: the new Docker step runs only on CI (no Docker locally); `-race` runs only on
CI (no cgo locally).

## 2026-11-28 (scheduled run, second milestone): maintenance history and calendar

Why: next step 4. After a window ends, the page forgot it, so a visitor who saw a red day bar
couldn't tell it was planned; hosted status pages (Checkly, Statuspage) keep completed
maintenance next to incidents and offer a calendar to subscribe to.

Acceptance criteria:
- Windows that ended in the last 90 days are in the history with the incidents, by start,
  the latest first; older ones are left out; the JSON has them as `past_maintenance`.
- `maintenance.ics` (live route and static site) lists every window: valid RFC 5545 (CRLF,
  escaped text, lines folded at 75 octets without splitting a UTF-8 character), stable UIDs,
  free time, hourly refresh. Linked from the page.

Done:
- `web.maintenanceViews` returns current and past; `Page.PastMaintenance`, `Page.History`
  (`HistoryEntry` with an incident or a window); the template renders both kinds;
  `.window-done`, `.section-head`.
- `web.Calendar`, `escapeText`, `fold`; `GET /maintenance.ics`; `WriteSite` writes it.
- 4 new tests (calendar content and folding, route and site file, history order and the
  90-day cutoff); `TestPageShowsMaintenance` now expects the ended window in the history.
- README, CHANGELOG (added to the untagged v0.5.0), the demo plans a window that ended.

Verified locally:
- `go vet ./...`, `gofmt -l`: clean; `go test ./...`: all pass.
- Hand-made mutants, 7 of 7 caught (after two tests were made stricter: the past windows were
  already in order in the fixture, and no test line needed a second continuation).
- The static site from two `-once -site` runs (a past and an announced window, two targets
  down), screenshotted with Playwright (Edge) at 1280 px dark and 375 px light: the completed
  window in the history, "Add to calendar" next to the heading, the footer link, no sideways
  scrolling, no console errors. `preview_start` was declined in this unattended run.

Not verified: subscribing to the feed in a real calendar app (needs a public URL).

## 2026-11-28 (scheduled run): email alerts

Why: next step 1. Chat webhooks need a team chat; email is what a solo maintainer already has,
and it's what every hosted monitor offers first. The SMTP part needs no mail account to build
and test (a fake server in the tests, Mailpit for a try-out); only the Discord alert from the
Actions run needs a repository secret, so that half stays for the owner.

Acceptance criteria:
- `format: email` with `smtp` (host:port), `security` (`starttls` default, `tls`, `none`),
  optional `username`/`password`, `from`, `to`; `${VARIABLES}` in all of them; every problem
  reported at once, never the password.
- With `starttls`, nothing but EHLO and STARTTLS before TLS; a server without STARTTLS gets no
  email. `none` with a password is a config error.
- The outage and recovery emails are one thread; subjects stay one line.
- Retries like the webhooks: 4xx and network errors again, 5xx and bad certificates not.

Done:
- `config.Alert` email fields, `FormatEmail`, `Security*`, `emailProblems`; webhook URL checks
  only for webhook formats.
- `notify.Email` (net/smtp with a context: the connection closes when it ends), `Message`
  (quoted-printable text, RFC 2047 subject folded under 78 characters a line, Message-ID from
  the incident, `In-Reply-To`/`References` on the recovery, `Auto-Submitted`), `smtpError` /
  `tlsError` decide what is retried. The webhook retry loop became `retry` for both.
  `FromConfig` returns a `Notifier`.
- 10 new tests (8 against a fake SMTP server: STARTTLS + login, no STARTTLS, implicit TLS,
  plain, untrusted certificate, 4xx retried / 5xx not, a server that never answers, the
  message; 2 config). One existing case changed on purpose: "email" was the example of an
  unknown format.
- README (features, config, Mailpit try-out, limits), CHANGELOG v0.5.0 (v0.4.0 heading dated),
  example config.

Verified locally:
- `go vet ./...`, `gofmt -l`: clean; `go test ./...`: all pass (103 test functions).
- Hand-made mutants, 7 of 7 caught: no STARTTLS check, 5xx retried, no `In-Reply-To`, bad
  certificate retried, line breaks kept in the subject, `none` allowed with a password,
  `none` as the default.
- The real binary: two `-once` runs against a refused port with an email alert to a local
  fake SMTP server (`security: none`): the second run opened the incident and the email
  arrived with the folded subject, the error, "Failed checks: 2 in a row".

Not verified: delivery through a real provider (Gmail, Fastmail...) over the internet.

## 2026-11-23 (scheduled run): maintenance windows

Why: next step 3, and the one with the most to learn: it touches every layer (config, monitor,
store, metrics, page) and has real decisions in it. Hosted monitors agree on the behaviour:
alerts held, planned downtime left out of uptime, the window shown on the status page
(Checkly, Uptime.com, incident.io docs). Email alerts (step 1) need a mail account and a
repository secret, which a scheduled run shouldn't set up alone.

Acceptance criteria:
- `maintenance:` entries with a title, RFC 3339 start/end with a zone, optional targets and a
  note; validated (zone, end after start, at most 7 days, known targets), all errors at once.
- A failed check of a covered target inside a window is `maintenance`: no incident, no alert,
  not in the uptime; the tracker doesn't see it. Good checks count as usual.
- The page lists active and announced windows, marks covered targets and the daily bars,
  shows "Maintenance in progress"; a blue badge; `pulsewatch_maintenance` metric.
- The demo shows it.

Done:
- `config.Maintenance`, `config.Time` (strict RFC 3339), `InMaintenance`; `check.Maintenance`;
  `Monitor.Maintenance`; `Hour.Maintenance`/`Day.Maintenance` in the store (saved with the
  history, older files read fine); `Metrics.SetMaintenance`; `web.MaintenanceView`, `span`,
  the template section and target note, CSS tokens `--maint`/`--maint-soft` for both themes.
- A target whose last check was `maintenance` but whose window has ended shows as down until
  the next check.
- 15 new tests (92 in total). Hand-made mutants: 8 of 9 caught, the other is equivalent (the
  `maintenance` case in `overall` can't be reached when something is down).
- README, CHANGELOG v0.4.0 (v0.3.0 heading dated), example config.

Verified locally:
- `go vet`, `gofmt -l`: clean; `go test ./...`: all pass.
- `pulsewatch -demo` in the browser: "Scheduled maintenance" with "In progress" and
  "Scheduled"; Payments failed twice during its window, recorded as `maintenance`, no
  incident (only the Reports outage opened one); the Payments note with the end time;
  `/metrics` had `pulsewatch_maintenance{target="payments"} 1`; dark desktop and light 375 px
  with no sideways scrolling; no console errors.

Not verified: the GitHub Pages deployment with a window in `deploy/status.yaml` (none planned).

## 2026-11-21 (interactive, user picked "Odkaz z ostatních README"): status badges

Why: linking the status page from the projects it watches. Shields.io's dynamic JSON badge
can't filter `status.json` by target ID ("query not supported"), and an index would break when
the targets change, so Pulsewatch writes a badge file per target.

Done:
- `web.BadgeFor` and `/badge/{id}.json` (CORS open, cached a minute); `WriteSite` writes
  `badge/<id>.json` for every target.
- Tests: the badge for each status, the route (unknown ID, no `.json` → 404), the files in a
  static site.
- README (badge example), CHANGELOG v0.3.0, v0.2.0 heading dated.
- Then: the Market Pulse README links its status badge and the status page (a PR there).

Verified locally: `go vet`, `gofmt`, `go test ./...` clean and passing.

## 2026-11-21 (interactive, user picked "Nasazení Pulsewatch", then free hosting on GitHub Actions + Pages)

Why: next step 1. Always-on free hosts sleep (Render, Koyeb) or need a card (Fly.io now has
only a short trial; Oracle's free VMs). The user chose GitHub Actions + Pages: no server, no
cost, no live stream.

Acceptance criteria:
- `-once`: every target checked once, alerts waited for, history saved, exit 0 even with
  targets down; nothing saved if interrupted.
- `-site DIR`: a static page (relative links, CSP in a meta tag, reloads itself every minute)
  plus `status.json` and the assets.
- Incident streaks survive between runs (and restarts): saved in the history file.
- A scheduled workflow that carries the history between runs and deploys to Pages; checked
  by workflow-guard.

Done:
- `incident.State` with `State()`/`Restore()`; the store saves it per target; the monitor
  restores it (falling back to the open incident for older files) and saves it after every
  check; `Monitor.RunOnce`.
- `web.Server.WriteSite`; the template's static mode; `app.js` polls the page itself in
  static mode; relative URLs everywhere.
- `deploy/status.yaml` and `.github/workflows/status.yml` (history as an artifact from the
  newest earlier run that has one, kept 3 days; `upload-pages-artifact` + `deploy-pages`).
- Tests: tracker state across trackers, trackers saved/forgotten, `RunOnce`, a streak across
  two runs, the static site's files and links; 77 tests in total.
- README (free hosting section, live link), CHANGELOG v0.2.0, v0.1.0 heading dated.

Verified locally:
- `go vet`, `gofmt`, `go test ./...`: clean, all pass.
- `pulsewatch -once` twice against a dead local port: the second run opened the incident
  (`failures: 2`, "Ongoing" on the page); the static site has `data-mode="static"` and links
  `status.json`.
- `deploy/status.yaml` run once: all 4 targets up (certificate valid 38 more days).
- workflow-guard on both workflows: 0 findings.

Not verified locally: the workflow itself (artifacts, Pages deploy) runs only on GitHub. Pages
has to be switched to "GitHub Actions" in the repository settings before the first deploy.

## 2026-11-21 (interactive, user picked "Pulsewatch"): milestone 1

Why: the portfolio had a React frontend (fitness-workout-log, market-pulse), a Java backend
(LendLoop), a Python DevSecOps CLI (workflow-guard), algorithms (transit-raptor) and LLM apps
(recipe-suggester, ask-your-pdfs). It had no Go, no long-running service with metrics and
alerting, and nothing pushed to browsers live. Pulsewatch covers those, and it watches the
other projects' demos.

Acceptance criteria:
- HTTP, TLS and DNS checks with timeouts; up, degraded and down, each with a message.
- A scheduler with an interval per target, start offsets and a limit on concurrent checks;
  tested with a fake clock, without sleeping.
- Incidents from failure and success streaks; resumed after a restart.
- Alerts to webhook, Discord or Slack, with retries; secrets from the environment, never
  logged.
- 90 days of history, saved atomically; a broken file kept aside.
- A status page that works without JavaScript and updates over SSE; JSON API; Prometheus
  metrics.
- A Docker image and Compose file; CI on Linux (race detector) and Windows; workflow-guard.

Done:
- 10 packages, one dependency (yaml.v3).
- Tests in every package: config validation, every check against `httptest` servers (TLS
  expiry by moving the clock), the incident state machine, store totals and save/load,
  webhook formats and retries, the metrics format, the scheduler and concurrency limit, the
  page, the JSON, SSE and the demo.
- README with the design decisions, CHANGELOG v0.1.0, an example config, a Prometheus config.

Verified locally:
- `go vet ./...`, `gofmt -l .`: clean. `go test ./...`: all packages pass. The race detector
  needs cgo, which isn't set up on this Windows machine; CI runs it on Linux.
- `pulsewatch -demo` in the browser:
  - the overall banner went from partial outage to all operational as the demo's outage
    ended;
  - the slow endpoint showed as degraded, and the outage endpoint opened an incident after 2
    failures;
  - "Live" was on, and the page updated by itself;
  - light and dark themes, and a 375 px width with no sideways scrolling;
  - `/metrics` and `/api/status` matched the page;
  - no console errors.
- workflow-guard on `.github/workflows/ci.yml`: 0 findings.
- Docker isn't installed on this machine: the image and the demo smoke test run in CI.

## Next steps (in order)

1. A Discord (or email) alert from the Actions run: needs a repository secret, so the owner
   adds `DISCORD_WEBHOOK_URL` and the alert goes into `deploy/status.yaml`. Then send one
   real email through a provider to check delivery.
2. ~~A Grafana dashboard~~ (done 2026-12-11). Next: Prometheus alert rules in a
   `rule_files` file (down outside maintenance, certificate expiring), checked with
   `promtool test rules` in CI.
3. State timeline legend with the state names (Down/Degraded/Up/Maintenance) instead of the
   threshold ranges; check it in the CI screenshot.
