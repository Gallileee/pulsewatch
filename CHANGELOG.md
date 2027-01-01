# Changelog

## v0.16.0 — Heartbeats on a cron schedule (2027-01-01)

- **Heartbeats on a cron schedule:** `schedule: "30 2 * * 1-5"` with a `time_zone`, instead of `period`. A run that is missing on a
  Tuesday is noticed on Tuesday, a weekend is no outage, and a run at 14:00 doesn't stand in for the one at 02:30. `grace` then is
  how long after its time a run may end. The nights when the clocks change raise no false alarm. Mistakes in an expression, such as six
  fields, `*/90` or 30 February, are errors that say what is wrong. `/api/status` has `schedule` and `time_zone` instead of `period_s`
  for such a job. See the README's [Heartbeats](README.md#heartbeats).
- Heartbeats with a `period` work as before, and what is saved about them is the same.
- **In a cluster,** update all nodes before you add the first `schedule`: v0.15.0 doesn't know it, and stops when it
  finds one in the log. To go back to v0.15.0, take the schedules out of the config; a cluster that had one needs new data directories then.
- Tried with simulated jobs, across both changes of the clocks, and with real processes on one machine: not yet with a real cron over weeks.

## v0.15.0 — Cluster updates without a gap (2026-12-30)

- **A cluster can be updated without a gap.** A leader that is stopped (SIGTERM, Ctrl+C) hands over to another node
  before it goes. Until now the others noticed only by its silence, and for 2 to 4 seconds there were no verdicts and
  no alerts, and a job's call had to wait. A crash still takes that long. The hand-over needs a majority without the
  leader, so a cluster of two has none.
- After a crash, the calls of jobs that wait for an answer go to the new leader at once, not up to 2 seconds later.
- **Fixed:** a node that lost its disk within the first moments of a new cluster, after it had voted and before
  anything was in the log, could vote a second time in the same election. Two nodes could then both lead. Found by the
  simulation.
- **Updating from v0.14.0:** one node after another, as always. v0.14.0 doesn't know the hand-over: while such nodes
  are left, a leader waits 2 seconds for them and then stops as before. Start a *new* cluster with the same version on every node.
- Tried with 30,000 simulated clusters and with real processes on one machine, v0.14.0 among them: not yet on servers far apart.
- **The static page says how often it is really checked** ("Checked about every 5 hours"), measured from its history.
  It said "every few minutes" whatever the schedule did, and GitHub Actions drops most runs of a frequent one. The
  README no longer promises 5 minutes for that setup.

## v0.14.0 — Heartbeats for cron jobs and backups (2026-12-29)

- **Heartbeats:** a target of `type: heartbeat` isn't checked. A cron job or a backup calls
  `/ping/<target>` after each run, and silence for longer than its `period` and `grace` is an outage. The job
  can also say that it failed (`/fail`, or its exit code, `/ping/<target>/$?`) and when it begins (`/start`, for the
  run's length and a limit, `max_run`). Each has its own `secret`, sent in a header. Before the first call it is
  "waiting for the first ping", which is no outage. Time in which Pulsewatch was off, or the job was in planned
  maintenance, isn't held against it, but only up to a limit: a silent job is down at the latest once Pulsewatch has
  listened to it for twice its `period` and `grace`, and two minutes. New metrics, a panel on the Grafana dashboard, and `heartbeat` in
  `/api/status`. See the README's [Heartbeats](https://github.com/Gallileee/pulsewatch/blob/v0.14.0/README.md#heartbeats).
- **In a cluster** a job calls any one node, and gets its answer when a majority of the nodes has the call; a node
  that is cut off answers 503. **Update all nodes before you add the first heartbeat:** v0.13.0 doesn't know the new
  entries in the log, and stops when it finds one.
- To go back to v0.13.0, take the heartbeats out of the config; the history file still loads there.
- A request whose body never arrives is answered after 5 seconds, on every page.
- The demo has two jobs that call.
- Tried with simulated jobs and with real processes that were killed and cut off, on one machine: not yet with real cron jobs
  over days, nor on servers far apart.

## v0.13.0 — Several Pulsewatches as one (2026-12-28)

- **Several Pulsewatches as one:** with a `cluster:` block, three or more of them in different places check
  the same targets and keep one history. A target is down only if a majority saw it down; if fewer did, it is
  degraded ("down from 1 of 3 locations"), without an alert. When a node dies the others go on, send what it
  couldn't, and tell about it; one that comes back catches up, also with an empty disk. A node without a
  majority says so on its page, in `/healthz` and with an alert of its own. The page and the JSON show what
  each node saw, and `/metrics` the state of the cluster. Without the block nothing changes. See
  [docs/cluster.md](docs/cluster.md).
- **A cluster takes over the history of a single Pulsewatch:** leave its `data_file` in the config of one node.
  All nodes get the 90 days, and an outage that is going on stays the same incident.
- Clusters are new. They were tested with a simulation of 30,000 failing clusters, and with real processes that
  were killed, cut off and robbed of their disks, but on one machine: not yet on servers far apart, or for days.

## v0.12.0 — Conditions in JSON checks, and a much lighter status page (2026-12-28)

- **Conditions in `expect_json`:** a value can be a limit (`queue.waiting: {at_most: 500}`, also
  `at_least`), one of a list (`mode: {one_of: [normal, read-only]}`) or a recent time
  (`last_backup: {newer_than: 26h}`), so a nightly job that stopped running turns its target red.
  What the page says is as before; the log says whether the value was over or under its limit,
  too old, in the future, or not a number or a time. Plain values work as they did.
- **An open page fetches only the cards that changed.** After each check it used to get the whole live
  part again: with 100 targets and 90 days of history 127 kB, now 3 kB, and the browser keeps the
  other cards as they are.
- **The status page is made once, not once per visitor.** A target's card is made again only after a
  check of that target (or in a new hour), and everybody who asks within the same second gets the same
  answer. With 100 targets, 50 open pages took the server 5 s of work after every check, now 14 ms.
- **Saving writes only what changed.** The whole history (2 MB for 10 targets) was written every
  minute; now it's written about once an hour and on shutdown, and in between a few kB are added to
  `<data_file>.journal`. After a normal stop there is only the history file, as before. To go back to an
  older version, stop Pulsewatch normally first: it doesn't read the journal.
- **The status page and its JSON are sent gzipped** to clients that accept it. An open page fetches
  its live part again after the checks, at most once a second: with ten targets and 90 days of history
  that is 14 kB each time instead of 182 kB, for 0.5-2 ms more work on the server.

## v0.11.0 — TCP and JSON checks, a week of response times, and -check-config (2026-12-24)

- **TCP checks:** `type: tcp` with `host: db.example.com:5432` is up while the port accepts
  connections; `degraded_after` works for it too.
- **JSON checks:** `expect_json` on an HTTP target lists values the answer must have
  (`checks.database.ok: true`). A failure is published without the path or the values.
- **A week of response times on the status page:** the median and the 95th percentile of every 3
  hours, with a tooltip each, instead of a line of the last 60 checks (which stays until there
  is enough history). `status.json` has the week's numbers as `response_7d`. The history file
  gets a small histogram per hour; older files load as before, and v0.10.0 can read the new
  ones.
- **`pulsewatch -check-config`** says whether a config is right and lists its targets, without
  checking or writing anything. Config errors now have the line of the target, alert or window,
  and an unknown key names the likely one ("did you mean").
- **An argument that isn't an option is an error now** (`pulsewatch demo`); it used to be
  ignored, and Pulsewatch started with `pulsewatch.yaml`.
- The demo has a JSON and a TCP target, and starts with a generated week of history.

## v0.10.0 — No addresses in public errors, and an incident feed (2026-12-23)

- **Security: a failed check published the target's whole URL.** When a server closed the
  connection, answered something that isn't HTTP or redirected badly, the message on the status
  page, in `status.json` and in alerts was Go's error with the URL in it, including any token in
  its query. DNS, certificate and `expect_body` messages could name internal hosts, addresses and
  texts. Messages now say only what went wrong, from a list of known forms (see "What the public
  sees of a failure" in the README), and an existing history file is cleaned when it's loaded.
  A config error no longer prints a target's URL. **If a target's URL holds a token or an
  internal address, update, and replace the token:** it may have been published, sent to
  alert channels, logged, or kept in a copy of the page or the history file.
- **An alert when alerts can't be delivered:** Prometheus scrapes Alertmanager as well, and two
  new critical rules watch it. PulsewatchNotificationsFailing fires when Alertmanager gives up on
  a notification and names the kind of channel; the receiver's other channels deliver it.
  PulsewatchAlertmanagerDown fires when no Alertmanager answers Prometheus. If the broken channel
  is the only one, no message can come from Alertmanager: the README and the
  [runbook](docs/alerts.md) say so, and `examples/pulsewatch.yaml` has a commented-out *Alert
  delivery* target with which Pulsewatch reports it through its own alerts. Without the `alerts`
  profile nothing changes. CI breaks the mail server and Alertmanager for real and waits for
  both alerts.
- **`public_url` must be the page's address only.** One with a query, a `#`, a file name such as
  `index.html`, or a user name and password is a config error now, since links are made by
  adding to it.
- **An incident feed for visitors:** `incidents.atom`, linked from the status page and found by
  feed readers, has an entry when a target goes down and one when it's back, and the same for
  one-off maintenance windows, with links to the target on the page. It is made from the history
  Pulsewatch already keeps (the data file is unchanged) and also written by `-once -site`. Ids
  stay the same from run to run, an unchanged feed is answered with `304`, and it holds the 50
  newest entries. Set `public_url` for absolute links.
- The compose CI job no longer waits for real alert times, a fixed two minutes for the
  screenshot or a browser download: it runs the example configs with shorter times, and
  promtool keeps testing the real ones.

## v0.9.0 — Alerts that arrive, with a runbook (2026-12-22)

- **Alerts as emails in Compose:** the `alerts` profile also starts
  [Mailpit](https://mailpit.axllent.org/) (inbox on http://localhost:8025, 127.0.0.1 only), and
  both Alertmanager receivers email it, using the repo's templates. Mailpit delivers nothing
  outside and needs no credentials; plain `docker compose up` still sends nothing. For your own
  mail server, change the `global:` block of `alertmanager.yml` and put the password in
  `examples/alertmanager/secrets/`, which is mounted into the container, git-ignored and kept
  out of the image build. CI reads the delivered emails of a real alert, firing and resolved,
  and compares subject and body (runbook link included) with the expected text.
- **The web server listens before the first check:** a target on Pulsewatch's own `/healthz`
  no longer fails its first check, and a port that is already taken ends Pulsewatch before it
  checks a target, sends an alert or writes the history. `-once` still doesn't listen.
- **A runbook for every alert:** [docs/alerts.md](docs/alerts.md) has a section per alert
  rule saying what it means, what to check first and how to fix it, and every rule links to
  its section with a new `runbook_url` annotation. The message template prints it as
  `Runbook: <link>` under the status page link, and `webhook-log` as `runbook: <link>`. A Go
  test keeps exactly one section per rule, so a new or renamed rule can't ship without one.
- **`/healthz` fails when checks stop:** it answers `503` with a line per target whose latest
  check finished longer ago than the PulsewatchChecksStalled limit (3 intervals, at least
  2 minutes), or that has had no first check that long since Pulsewatch started (or
  reloaded) watching it, which the alert can't see. Without Prometheus, an outside uptime
  check on `/healthz` now notices a Pulsewatch that runs but no longer checks. A Go test
  keeps the limit equal to the rule's.
- **Alert messages for chat and email:** `examples/alertmanager/templates/pulsewatch.tmpl`
  (loaded by `alertmanager.yml`, mounted in Compose) gives Slack, Discord, email and other
  receivers a title like `FIRING (critical): Closed port is down` and a body with the
  severity, the target, since when (from when to when once resolved), the description and a
  link to the target on the status page. `alertmanager.yml` shows such receivers commented
  out, with their secrets in files. Every alert rule has a new `status_page` annotation,
  built from the `status_page` external label in `examples/prometheus.yml`
  (`http://localhost:8080` for Compose; set it to your `public_url`), and `webhook-log`
  prints the description and the link too. CI renders the templates with `amtool` for
  firing and resolved samples and compares the exact text; Go tests keep the templates'
  annotations on every rule.
- **Stalled checks silence their target's down and degraded alerts** in the example
  Alertmanager: those are frozen at the target's last check, and PulsewatchChecksStalled
  (critical, naming the target) is the one to act on.
- The dashboard's *Since the last check* panel shows each target's distance to the
  PulsewatchChecksStalled limit (3 intervals, at least 2 minutes) as a percentage, red at
  100%. It used to count intervals, which turned targets checked every 10 seconds orange
  while all was well (Prometheus scrapes every 30 seconds). The screenshot in the README is
  new and shows the panel.
- The Compose Prometheus listens on 127.0.0.1:9090 only, like Grafana and Alertmanager: it has
  no login, so it was open to the whole network. Use an SSH tunnel or a reverse proxy with
  authentication to reach it from elsewhere.
- **Alertmanager in Compose (optional):** `docker compose --profile alerts up` also starts
  Alertmanager on http://localhost:9093 (127.0.0.1 only) with
  `examples/alertmanager/alertmanager.yml`, and `webhook-log`, which prints every notification
  (`docker compose logs -f webhook-log`). The Prometheus rules' alerts are grouped by alert and
  target; critical ones go to a `critical` receiver, warnings to `default`; a certificate alert
  silences the degraded alert of the same target. No secrets: both receivers are webhooks to
  the logger, ready to be swapped for Slack, email or Discord. Prometheus finds Alertmanager
  by DNS, so plain `docker compose up` works as before and sends nothing. CI checks the config
  with a checksum-pinned `amtool`, tests routing and inhibition on a running Alertmanager, and
  waits for the real PulsewatchTargetDown of a closed port to reach the webhook in the Compose
  stack; a Go test keeps the config in step with the rules and Compose.
- **Alert when a target's checks stop:** `/metrics` has two new gauges per checked target,
  `pulsewatch_last_check_timestamp_seconds` (when its latest check finished) and
  `pulsewatch_check_interval_seconds` (its configured interval). The new
  **PulsewatchChecksStalled** rule (critical) fires when a target's latest check is more
  than 3 of its own intervals old (at least 2 minutes) for 5 minutes: Pulsewatch runs and is
  scraped, but that target is no longer watched, so no down alert could fire. Maintenance
  doesn't silence it (checks go on during maintenance). A config reload keeps a kept
  target's last check and drops a removed target's series, so neither fires falsely; promtool
  tests cover the limit to the minute, short and long intervals, a reload that shortens the
  interval and a removed target. The Grafana dashboard has a *Since the last check* panel.

## v0.8.0 — Prometheus alert rules (2026-12-12)

- **Prometheus alert rules** in `examples/prometheus/rules.yml`, loaded by the Compose
  Prometheus: a target down for 5 minutes outside maintenance (critical), degraded for 15
  minutes (warning), a certificate expiring in under 14 days (warning) or under 3 (critical),
  and Prometheus failing to scrape Pulsewatch or having no `pulsewatch` job. Each alert has
  `severity`, `summary` and `description` naming the target. `rules.test.yml` holds
  `promtool test rules` unit tests for all of them; CI runs them with a checksum-pinned
  promtool and checks the running Compose Prometheus evaluates the rules. A Go test keeps the
  rules in step with `/metrics`, as for the dashboard.
- The dashboard's *State* legend names the states (Down, Degraded, Up, Maintenance) instead
  of showing "<1 / 1+ / 2+ / 3+" (the states that occur in the shown range, in their
  colours).

## v0.7.0 — maintenance alerts, repeating windows, Grafana dashboard (2026-12-11)

- **Grafana dashboard:** `docker compose up` also starts Grafana on http://localhost:3000
  (127.0.0.1 only) with the Prometheus data source and a *Pulsewatch* dashboard provisioned
  from `examples/grafana`: down now, open incidents, maintenance, next certificate expiry,
  state over time, uptime over the range (maintenance left out), p95 check duration, checks
  per minute by result and certificate expiry per target, with a *Target* filter. Viewing
  needs no login. A test keeps the dashboard's metrics, labels and statuses in step with
  `/metrics`, and CI checks every panel gets data from the running stack.
- **Maintenance alerts:** `notify: true` on a maintenance window sends an alert to every
  alert channel when each of its times starts and when it's over, so a team channel knows a
  quiet spell is planned and when failures count again. Each time is announced once, also
  across `-once` runs (the history file keeps what was announced, as `"announced"`). A window
  removed or cut short while it's on is announced as over, with the time it really ended.
  Webhook JSON has `kind` `maintenance_started` / `maintenance_ended` and a `maintenance`
  object (and no empty `incident`); the "over" email answers the "started" one. `notify`
  without any `alerts` is a config error.
- "1 failed check" (and "1 check" in a day's tooltip) instead of "1 failed checks".
- **Repeating maintenance windows:** `repeat: daily` or `repeat: weekly` on a window, with an
  optional `time_zone` (IANA name) that keeps it at the same local time across daylight
  saving. Failures during any of its times are maintenance, the page shows its current or
  next time with "Every Sunday, 02:00 Europe/Prague", `status.json` has `"repeat"`, and
  `maintenance.ics` lists its times from 30 days back to 90 days ahead. Config errors for an
  unknown repeat, a window as long as its period, and a bad or misplaced `time_zone`.
- **A removed target's open incident is closed.** Taking a target that is down out of the
  config (by a reload, a restart or the next `-once` run) used to leave its incident
  "Ongoing" in the history forever, since no check would ever resolve it. It's now closed at
  that moment, shown as *Closed* with "down for …" and a note instead of *Resolved*, and
  carries `"removed": true` in `status.json`. The log names it; no recovery alert goes out.

## v0.6.0 — config reload (2026-12-01)

- **SIGHUP reloads the config** without a restart: `kill -HUP <pid>` or
  `docker kill -s HUP <container>`. Targets, alerts, maintenance windows, the title, the
  public URL and the incident settings change. The history, open incidents, failure streaks,
  metric counters and open live-update streams carry on, so an outage that started before the
  reload is resolved after it with the same incident (and one recovery alert).
- **A broken config never replaces a working one:** it's logged ("config not reloaded, the
  running one stays") and the checks go on as before.
- `listen` and `data_file` changes are logged and wait for a restart. The log names the
  targets a reload added and removed.
- Not on Windows (no SIGHUP) and not with `-demo` (its config isn't a file).

## v0.5.0 — email alerts, maintenance history and calendar (2026-11-30)

- **`format: email` alerts** send a plain-text email when an incident opens or is resolved:
  `smtp` (host:port), `security` (`starttls` by default, `tls` for port 465, `none` for a
  local test server), optional `username` and `password` (from `${VARIABLES}`), `from` and
  `to`.
- **Encrypted or not at all:** with `starttls`, nothing but the greeting goes out before the
  switch to TLS, and a server that doesn't offer STARTTLS gets no email. `security: none`
  with a password is a config error.
- **One thread per incident:** the recovery email answers the outage email (`In-Reply-To`,
  `References`), and both say `Auto-Submitted: auto-generated` so out-of-office replies leave
  them alone. Subjects are one line even when a check's error has a line break.
- **Retries** like the webhooks: a dropped connection or an SMTP 4xx reply is tried again after
  1 s, 2 s and 4 s; a 5xx reply (wrong password, unknown recipient) or an untrusted certificate
  is reported at once.
- **Completed maintenance in the history:** windows that ended in the last 90 days are listed
  with the incidents, the latest first ("Maintenance completed"), and in `status.json` as
  `past_maintenance`.
- **`maintenance.ics`:** every window as an iCalendar feed (RFC 5545) to subscribe to, served
  at `/maintenance.ics` and written by `-site`; linked from the maintenance section and the
  footer. Events are free time, keep their UID across runs (made from the title, start and
  end) and ask calendars to refresh hourly.
- The demo also has a window that ended two days before.

## v0.4.0 — maintenance windows (2026-11-23)

- **`maintenance:` in the config** lists planned downtime: a title, a start and an end (RFC 3339
  with a zone, at most 7 days), the targets it covers (all if left out) and a note.
- **During a window, a failed check of a covered target is `maintenance`, not `down`:** it opens
  no incident, sends no alert and is left out of the uptime (the hourly totals count it
  separately). Good checks count as usual. A failure streak or an incident from before the
  window carries on afterwards.
- **The status page** lists the windows going on ("In progress") and announced ("Scheduled"),
  marks a covered target with the window and its end, says "Maintenance in progress" in the
  banner unless something is really down, and colours a day that had only planned failures.
  The badge of a target under maintenance is blue.
- **Metrics:** `pulsewatch_maintenance` per target, and `status="maintenance"` in
  `pulsewatch_checks_total`.
- The demo plans two windows: one going on for Payments, one announced for the next evening.

## v0.3.0 — status badges (2026-11-21)

- `/badge/<id>.json` (and `badge/<id>.json` in a static site) gives each target's status in
  the [Shields.io endpoint badge](https://shields.io/badges/endpoint-badge) format: the status
  and its 7-day uptime, for example "operational · 100 % (7 d)", coloured green, yellow, red,
  or grey before the first check. A README can show it as a badge that follows the target's
  status.

## v0.2.0 — free hosting: `-once` and a static status page (2026-11-21)

### Run once, publish a static page

- `pulsewatch -once` checks every target once (in parallel, within `max_concurrent`), waits
  for the alerts, saves the history and exits. Targets being down isn't an error; a run cut
  short leaves the history as it was.
- `-site DIR` (with `-once`) writes the status page as static files: `index.html`,
  `status.json` and `static/`. The static page fetches itself again every minute instead of
  listening to the event stream, and links to `status.json` instead of the API.
- **Incident streaks are saved with the history.** A run can open an incident that the
  previous run's failure started, and a restarted server carries on mid-streak too (it used
  to start counting again).
- The page uses relative links and has its Content-Security-Policy in a `<meta>` tag, so it
  works under a path such as `/pulsewatch/` and without the server's headers.

### Deployed

[.github/workflows/status.yml](.github/workflows/status.yml) runs it on GitHub Actions every
5 minutes and publishes https://gallileee.github.io/pulsewatch/. It watches Market Pulse, the
GitHub Pages certificate and DNS, and GitHub. The history is carried from run to run as an
artifact.

## v0.1.0 — first milestone (2026-11-21)

The first version: checks, incidents, alerts, history, a live status page and metrics.

- **Checks:** HTTP(S) (status codes, body text, slow means degraded), TLS (the certificate
  verified and expiring soon means degraded), DNS (optionally to expected addresses). Each
  target has its own interval and timeout; a limit on checks at once.
- **Incidents** open after N failed checks in a row and are resolved after N good ones; an
  incident open at a restart continues.
- **Alerts** to Discord, Slack or any webhook (JSON), retried after network errors, 429 and
  5xx, sent in the background; webhook URLs from environment variables.
- **History:** the last 60 checks and 90 days of hourly totals per target, saved atomically to
  a JSON file.
- **Status page** with uptime for 24 hours, 7 days and 90 days, daily bars, response times and
  incidents, updated live over server-sent events; works without JavaScript.
- **`/api/status`** (JSON), **`/metrics`** (Prometheus), **`/healthz`**.
- **`-demo`:** a local service that misbehaves on purpose.
- **Docker** image (distroless, non-root) and a Compose file with Prometheus.
