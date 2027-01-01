# Pulsewatch

An uptime monitor and status page in Go. It checks websites, JSON health endpoints, TLS
certificates, DNS names and TCP ports on a schedule, notices when a cron job stops calling, keeps 90 days of history, opens an incident when something stays down, sends an
alert to Discord, Slack or any webhook, and serves a public status page that updates itself
live. One binary, one YAML file, Prometheus metrics included. Several of them in different places
can work [as one](docs/cluster.md), so it doesn't go down with the machine it runs on.

**Live status page: https://gallileee.github.io/pulsewatch/**. It watches my other projects,
runs on GitHub Actions and costs nothing, but GitHub starts it only every few hours ([how](#free-hosting-on-github-actions-and-pages)).

![The status page of the demo](docs/status-page.jpg)

```
$ pulsewatch -demo                      # a local demo service with outages, page on :8090
$ pulsewatch -config pulsewatch.yaml    # your own targets
$ pulsewatch -check-config              # is pulsewatch.yaml right? lists every problem, with its line
$ pulsewatch -once -site site           # check once, write a static page (cron, CI)
$ docker compose up --build             # Pulsewatch + Prometheus + a Grafana dashboard
$ docker compose --profile alerts up    # ... + Alertmanager, emailing a local test inbox
```

## Why

Every project I put online should say whether it's up, and I'd like to know before someone
tells me. Hosted monitors do this, but a monitor is also a good systems exercise. It needs
concurrent work on a schedule, timeouts everywhere and state that survives restarts. It has to
tell a hiccup from an outage, retry flaky notifications, and push live updates to browsers. It
watches my other projects, [Market Pulse](https://gallileee.github.io/market-pulse/) among them.

## What it does

- **Checks**
  - **HTTP(S):** GET a URL. A status code outside 200–399 means down; `expect_status` sets
    your own list. `expect_body` text must be in the answer. Answers slower than
    `degraded_after` count as degraded.
  - **JSON:** with `expect_json` the answer must be JSON (up to 1 MB) with the values you list, so
    a health endpoint that answers `200` with `"status": "degraded"` counts as down. A path
    has dots between names and array indexes (`checks.0.ok`); the type must match too: `"1"`
    isn't `1`. Instead of a value it can have conditions, which must all hold: `at_least` and
    `at_most` for a number (the limits included), `one_of` for a list of values, and
    `newer_than` for a time. The last one catches what no error reports: a nightly backup that
    stopped running. The time is RFC 3339 with a zone, or Unix time in seconds or milliseconds;
    one more than 5 minutes ahead of Pulsewatch's clock is down too, since a wrong clock would
    hide a dead job.
  - **TLS:** make a handshake and verify the certificate. A certificate that doesn't verify
    (expired, wrong name, unknown issuer) means down. One that expires within `warn_days`
    (14 by default) is degraded.
  - **DNS:** resolve a name, optionally to one of `expect_addresses`.
  - **TCP:** connect to `host:port`, for what doesn't speak HTTP: a database, a mail server. It
    sends nothing, so it says that the port is open, not that the service behind it works.
    `degraded_after` applies to the time it takes to connect.
  - **Heartbeats:** the other way round, for a cron job or a backup, which has no address to ask. The job
    calls Pulsewatch after each run, and silence is an outage. See [Heartbeats](#heartbeats).
- **Schedule:** each target runs at its own interval (at least 5 s), with a timeout. The
  targets start spread over their interval, and at most `max_concurrent` checks run at once.
- **Incidents:** an incident opens after `failures_to_open` failed checks in a row (2 by
  default). It counts from the first failed check, so a single blip opens nothing. It's
  resolved after `successes_to_resolve` good checks. Degraded counts as good, so slow isn't an
  outage. An incident that was open at a restart continues and closes when the target recovers.
- **Maintenance windows:** planned downtime, listed in the config. While a window is on, a
  failed check of a target it covers is recorded as `maintenance`: it opens no incident, sends
  no alert and is left out of the uptime. Good checks count as usual, so a recovery still
  closes an incident that was open before the window. The page lists the windows going on and
  those announced, marks the target ("Planned maintenance: …, until …") and the daily bar, and
  the banner says "Maintenance in progress" unless something is really down. Windows that
  ended in the last 90 days are listed with the incidents ("Maintenance completed").
- **Repeating maintenance:** `repeat: daily` or `repeat: weekly` makes a window come back at
  the same time for good (the start and end are its first time). With `time_zone:
  Europe/Prague` it stays at 02:00 local time across daylight saving changes; without one,
  the offset written in `start` is kept. The page shows its current or next time ("Every
  Sunday, 02:00 Europe/Prague · 6 Dec 2026, 01:00–02:00 UTC"); its past times aren't listed
  in the history, since they're routine.
- **Maintenance alerts:** `notify: true` on a window sends an alert, to every channel under
  `alerts`, when each of its times starts ("🔧 Maintenance started: Weekly backups (13 Dec
  01:00–02:00 UTC, all targets). Failures won't alert until it ends.") and when it's over
  ("✅ Maintenance over: … Failures alert again."), so the team channel knows the quiet is
  planned. Each time is announced once, also across `-once` runs (the history file keeps what
  was announced). The change is noticed by the next check, and a window removed or cut short
  while it's on is announced as over then, with the time it really ended. Webhooks get `kind`
  `maintenance_started` / `maintenance_ended` and a `maintenance` object; the "over" email
  answers the "started" one in the same thread.
- **Maintenance calendar:** `maintenance.ics` is every window as an iCalendar feed. Subscribe
  to it in Google Calendar, Outlook or Apple Calendar and planned downtime shows up there
  (as free time, refreshed hourly); editing a window's note updates its event in place. A
  repeating window is listed as its times from 30 days ago to 90 days ahead, each an event in
  UTC (no RRULE, so daylight saving needs no time zone definitions in the feed).
- **Incident feed:** `incidents.atom` tells visitors of an outage without opening the page.
  Follow it in a feed reader (the page links to it, and readers find it from the page's
  address). A target that goes down is an entry, its recovery another, and so are the start and
  the end of a one-off maintenance window; repeating windows are routine and only in the
  calendar. It has the 50 newest entries. A recovery is dated to the first good check, an outage
  to the first failed one, so its entry appears a check or so after its time. Set `public_url`:
  the links and the entries' ids are made from it (without it the links are relative), so
  changing it later makes readers show the entries as new once. A maintenance entry is known
  by the window's start: correcting its title, note, targets or end doesn't make it new, a
  different start does.
- **Alerts** go out when an incident opens or is resolved:
  - **Formats:** a Discord or Slack message, the whole incident as JSON to any webhook, or an
    email.
  - **Email:** plain text over SMTP with STARTTLS (port 587, the default) or TLS (port 465);
    if the server doesn't offer STARTTLS, nothing is sent rather than sent unencrypted. The
    recovery email answers the outage email, so mail apps keep both in one thread.
    `security: none` is only for a local test server such as Mailpit, and then without a
    password.
  - **Retries:** network errors, 429 and 5xx (and SMTP 4xx replies) are retried after 1 s, 2 s
    and 4 s. A 4xx webhook reply, an SMTP 5xx reply (a wrong password, an unknown recipient)
    and an untrusted certificate aren't retried.
  - **Never blocking:** sending happens in the background, so a slow webhook never delays a
    check.
  - **Secrets:** webhook URLs and SMTP passwords come from `${ENVIRONMENT_VARIABLES}`. Errors
    and logs never show them.
- **What the public sees of a failure:** the kind of error, never where it happened. Check
  messages are on the status page, in `status.json`, in the incident feed and in alerts, so they
  are limited to a list of known forms: an HTTP status, `EOF`, `timed out after 10s`, `dial:
  connect: connection refused`, `no such host`, `certificate: signed by an unknown authority`,
  `a JSON value isn't as expected`, how many addresses a name resolves to. URLs (with their tokens and passwords), redirect
  addresses, host names, IP addresses, certificate names, `expect_body` texts, `expect_json` paths, values and limits, and what a server
  answered are left out; an error of any other form is just `request failed`. The log of a
  running Pulsewatch adds a `detail` with the host, address, certificate name or JSON path when that is
  what failed, but never a URL, an expected text or an answer. `-once` logs no details, since
  a GitHub Actions log may be public. Messages in an older history file are cleaned when it's
  loaded. Target names, maintenance titles and notes are published as you write them.
- **History:** the last 60 checks, hourly totals for 90 days and the spread of response times for
  8 days, per target. It's saved to a
  JSON file on shutdown and about once an hour, written to a temporary file and renamed so a crash
  can't corrupt it. Every minute in between, only what changed is added to `<data_file>.journal`:
  a few kB instead of megabytes. Copy both files to back up a running Pulsewatch. A file that can't
  be read is moved aside, not overwritten.
- **Config reload:** `kill -HUP <pid>` (or `docker kill -s HUP <container>`) reads the config
  file again without a restart. Targets, alerts, maintenance windows, the title and the
  incident settings change; the history, open incidents, failure streaks, metric counters and
  open status pages carry on. A config with an error is logged and the running one stays.
  `listen` and `data_file` still need a restart (the log says so). A target taken out of the
  config while it's down has its incident closed then, marked *Closed* (not *Resolved*) in the
  history and `"removed": true` in `status.json`, and logged; no alert goes out, since the
  target never came back.
- **Status page:**
  - **Contents:** an overall banner, then per target its status, last message, uptime for
    24 hours, 7 days and 90 days, 90 daily bars (each with a tooltip) and the response times of the last 7 days: the median
    and the 95th percentile of every 3 hours, and of the week.
    The history (incidents and completed maintenance, the latest first) is listed below, and
    planned maintenance above the targets.
  - **Live updates:** the page listens to **server-sent events**. After each check, and once a
    second at most, it fetches the cards that changed. The server makes a card once per check, not
    once per visitor. Without JavaScript it still works, as a plain page.
  - **Look:** light and dark themes, phone to desktop, and a strict Content-Security-Policy
    (no inline scripts or styles).
- **API and metrics:**
  - `/api/status` gives the page as JSON (CORS open: it's public), with the week's median and
    95th percentile as `response_7d`.
  - `/metrics` is Prometheus text format: `pulsewatch_up`, `pulsewatch_degraded`,
    `pulsewatch_checks_total`, a `pulsewatch_check_duration_seconds` histogram,
    `pulsewatch_incident_open`, `pulsewatch_maintenance`,
    `pulsewatch_tls_cert_expiry_timestamp_seconds`,
    `pulsewatch_last_check_timestamp_seconds` (when the latest check finished, Unix time) and
    `pulsewatch_check_interval_seconds` (the configured interval), and for heartbeats
    `pulsewatch_heartbeat_last_ping_timestamp_seconds`, `pulsewatch_heartbeat_deadline_timestamp_seconds` and
    `pulsewatch_heartbeat_run_duration_seconds`. `pulsewatch_up` is 0 for a
    failure during maintenance too, so an alert rule can say `pulsewatch_up == 0 unless
    on(target) pulsewatch_maintenance == 1`.
  - **Prometheus alert rules:** [examples/prometheus/rules.yml](examples/prometheus/rules.yml)
    alerts when a target is down for 5 minutes outside maintenance (critical), degraded for
    15 minutes (warning), when a certificate expires in under 14 days (warning) or under 3
    (critical), when a target's checks have stopped (its latest check is more than 3 of its
    intervals old, at least 2 minutes, for 5 minutes; critical, also during maintenance,
    which doesn't pause the checks), when Prometheus can't scrape Pulsewatch or has no
    `pulsewatch` job at all, and when the alerts themselves aren't delivered: Alertmanager gave
    up on a notification, or doesn't answer Prometheus (both critical, see
    [When alerts can't be delivered](#when-alerts-cant-be-delivered)).
    Each alert names the target and has `severity`, `summary`, `description`,
    `status_page`, a link to the target on the status page (to the page for the scrape
    alerts), and `runbook_url`, a link to its section of the [alert runbook](docs/alerts.md)
    (what it means, what to check, how to fix it), ready for an Alertmanager. The link's address is the `status_page` external label
    in [examples/prometheus.yml](examples/prometheus.yml) (`http://localhost:8080`, the
    Compose status page; put your `public_url` there; without it the link is empty). Unit
    tests next to it: `promtool test rules examples/prometheus/rules.test.yml`.
  - **Alertmanager example:**
    [examples/alertmanager/alertmanager.yml](examples/alertmanager/alertmanager.yml) routes
    those alerts, one notification per alert and target: critical ones to a `critical`
    receiver (after 10 seconds, repeated hourly), warnings to `default` (repeated every 12
    hours). A certificate alert silences the degraded alert of the same target (a certificate
    inside `warn_days` makes the check degraded too), and stalled checks silence the target's
    down and degraded alerts (they are frozen at its last check; the stalled alert is the one
    to act on). Both receivers email a local [Mailpit](https://mailpit.axllent.org/), which
    delivers nothing, and post to a small logger, so it needs no secrets; put in your own mail
    server, or add Slack or Discord. For those,
    [templates/pulsewatch.tmpl](examples/alertmanager/templates/pulsewatch.tmpl) writes the
    message: a title like `FIRING (critical): Closed port is down` and a body with the
    target, since when (from when to when once resolved), the description, the status page
    link and the runbook link. The config shows, commented out, a mail server with a login and a
    Slack and Discord receiver.
  - **Grafana dashboard:** [examples/grafana](examples/grafana) holds a dashboard on these
    metrics and the files that provision it, used by `docker compose up` (see
    [Running it](#running-it)).
  - `/healthz` says whether Pulsewatch is still checking every target, for an outside uptime
    check: `200 ok`, or `503` with a line per target whose latest check finished longer ago
    than its stall limit (3 intervals, at least 2 minutes: the same limit as the
    PulsewatchChecksStalled alert), or that has had no check that long since Pulsewatch
    started watching it, for example
    `overdue: Website (web): latest check 9m ago, limit 3m`. A target that is down doesn't
    fail it: its checks still run.
  - `/badge/<id>.json` is a target's status and 7-day uptime for a
    [Shields.io endpoint badge](https://shields.io/badges/endpoint-badge). A README can show
    it, for example ![status](https://img.shields.io/endpoint?url=https%3A%2F%2Fgallileee.github.io%2Fpulsewatch%2Fbadge%2Fmarket-pulse.json):

    ```markdown
    ![status](https://img.shields.io/endpoint?url=https%3A%2F%2Fgallileee.github.io%2Fpulsewatch%2Fbadge%2Fmarket-pulse.json)
    ```

    The static site (`-site`) writes the same files under `badge/`.

- **Cluster:** three or more Pulsewatches in different places check the same targets and keep one
  history. A target is down only if a majority saw it down, so one node's broken network raises no
  alarm. When a node dies, the others go on and send an alert about it. Nodes can be updated one
  after another without a gap: the leader hands over before it stops. See
  [docs/cluster.md](docs/cluster.md).

## Configuration

```yaml
title: Gallileee status
listen: ":8080"
data_file: pulsewatch-data.json   # leave out to keep the history in memory only
public_url: https://status.example.com   # the page's address (no query, # or file name), linked from alerts and the feed
incidents:
  failures_to_open: 2
  successes_to_resolve: 2
alerts:
  - name: team chat
    format: discord          # webhook, discord, slack or email
    url: ${DISCORD_WEBHOOK_URL}
  - name: on-call
    format: email
    smtp: smtp.example.com:587     # host:port
    security: starttls             # default; tls for port 465, none for a local test server
    username: ${SMTP_USERNAME}     # both or neither
    password: ${SMTP_PASSWORD}
    from: pulsewatch <alerts@example.com>
    to: [ops@example.com]
targets:
  - name: Market Pulse
    url: https://gallileee.github.io/market-pulse/
    interval: 1m             # default 1m
    timeout: 10s             # default: 10s, or half the interval if that's shorter
    expect_body: Market Pulse
    degraded_after: 2s
  - name: Certificate
    type: tls
    host: gallileee.github.io   # host or host:port (443 by default)
    interval: 1h
    warn_days: 14
  - name: DNS
    type: dns
    host: github.com
    # expect_addresses: [192.0.2.10]   # optional: must resolve to one of these
  - name: Accounts API
    url: https://accounts.example.com/health
    expect_json:                 # path: value (text, number, true, false or null)
      status: ok
      checks.database.ok: true
      queue.waiting: {at_most: 500}            # or conditions: at_least, at_most,
      mode: {one_of: [normal, read-only]}      # one_of,
      last_backup: {newer_than: 26h}           # newer_than
  - name: Database
    type: tcp
    host: db.example.com:5432    # the port is required
    degraded_after: 500ms        # optional, for http and tcp
  - name: Nightly backup
    type: heartbeat              # it calls /ping/nightly-backup by itself
    period: 24h                  # how often it runs; or a schedule, see Heartbeats
    grace: 1h                    # how late it may be (default: a tenth of the period, 1m to 1h)
    max_run: 2h                  # optional: how long a run may take, if the job also calls /start
    secret: ${BACKUP_SECRET}     # or secret_file: /run/secrets/backup
maintenance:
  - title: Database upgrade
    start: 2026-11-24T22:00:00Z    # RFC 3339 with a zone (Z or +01:00)
    end: 2026-11-24T23:30:00Z      # at most 7 days after the start
    targets: [Market Pulse]        # names; leave out to cover every target
    note: Search may be slow for a few minutes.
  - title: Weekly backups
    start: "2026-11-29T02:00:00+01:00"   # the first time
    end: "2026-11-29T03:00:00+01:00"
    repeat: weekly                 # or daily; it must end before it starts again
    time_zone: Europe/Prague       # optional: keep 02:00 local time all year
    notify: true                   # optional: alert when each time starts and ends
```

[examples/pulsewatch.yaml](examples/pulsewatch.yaml) is a complete file. The config is
checked when Pulsewatch starts, and all its problems are listed at once: an unknown key, a bad
duration, a duplicate name, a URL that isn't http(s), a timeout as long as the interval, a
maintenance time without a zone or for a target that doesn't exist, and so on. Problems of a
target, an alert or a window name its line, and a misspelled key the likely one.

`pulsewatch -check-config` does only that and exits, with 1 if something is wrong. It runs no
check, opens no port and writes no file, so use it before a reload or in CI (the
`${VARIABLES}` in the file must be set, to any value of the right form):

```
$ pulsewatch -check-config -config pulsewatch.yaml
pulsewatch: reading the config: line 14: unknown key "intervall"; did you mean "interval"?
line 15: unknown key "tpye"; did you mean "type"?
```

## Heartbeats

A job without an address of its own calls Pulsewatch when it is done. If the call doesn't come within
`period` and `grace` of the last one, or says that the job failed, the target is down: an incident, an alert,
the page and the feed, as for any other target.

![Two heartbeats on the status page: a backup that is fine, and an export that reported a failure](docs/heartbeats.png)

```yaml
targets:
  - name: Nightly backup
    type: heartbeat
    period: 24h
    grace: 1h
    secret: ${BACKUP_SECRET}     # openssl rand -hex 24
```

**On a cron schedule:** with a `period`, a job that runs on weekdays needs one that lasts over the weekend, and a run
missed on Tuesday is noticed on Friday. With a `schedule` it is noticed on Tuesday, and the weekend is no outage:

```yaml
  - name: Weekday backup
    type: heartbeat
    schedule: "30 2 * * 1-5"     # the line in the crontab, in quotes
    time_zone: Europe/Prague     # the one of the job's cron; required
    grace: 1h                    # how long after 02:30 the run may end
    secret: ${BACKUP_SECRET}
```

- **`grace` is counted from the schedule's time to the end of the run,** so it has to cover how long the run takes. By default it is a
  tenth of the shortest time between two of the schedule's times of day, 1 minute to 1 hour.
- **The five fields** are minute, hour, day of month, month and day of week, with `*`, lists (`1,15`), ranges (`1-5`), steps (`*/10`,
  `8-18/2`) and names (`mon`, `jan`). Sunday is 0 or 7. If both days are set, one of them is enough, as in cron; if one begins with
  `*`, as in `*/2`, both must match. `@daily`, seconds, `L`, `#` and `?` are errors, and so is a schedule that never comes
  (30 February) or can leave more than 400 days between two runs (29 February).
- **When the clocks change,** crons differ, and Pulsewatch expects the least of them: a run at 02:30 isn't expected
  in the night without 02:30, and once, at the first 02:30, in the night with two. If the hour is `*`, the job is expected in each hour that passes.
- **A call at another time** doesn't stand in for the next run. One that comes up to a minute early does, since clocks differ.

`pulsewatch -check-config` shows the path to call, which is made from the name. GET and POST both work:

| Call | Says |
| --- | --- |
| `/ping/nightly-backup` | a run went well |
| `/ping/nightly-backup/start` | a run begins (optional: the page then shows how long runs take, and `max_run` works) |
| `/ping/nightly-backup/fail` | a run failed |
| `/ping/nightly-backup/$?` | the exit code: 0 is well, 1 to 255 a failure |

If the job waits for `/start` with retries, make `grace` longer than about two minutes: while Pulsewatch is briefly away, the
retries hold up the run itself.

The secret goes into a header, `Authorization: Bearer <secret>`, never into the address, which ends up in the
logs of proxies and in chats, where link previews open it. For a tool that only takes a URL, write
`https://:<secret>@status.example.com/ping/nightly-backup`: it sends the secret as a password in a header. Use
HTTPS, with a proxy in front of Pulsewatch, unless the network is yours.

**cron:** put the header into a file that only the job's user can read, so it isn't in the list of processes
either (`-H @file` needs curl 7.55):

```bash
echo "Authorization: Bearer $BACKUP_SECRET" > /etc/pulsewatch-backup && chmod 600 /etc/pulsewatch-backup
```

```
0 2 * * *  /usr/local/bin/backup.sh; curl -fsS -m 10 --retry 7 --retry-connrefused -H @/etc/pulsewatch-backup https://status.example.com/ping/nightly-backup/$?
```

With `--retry 7`, curl keeps trying for about two minutes, so a restart of Pulsewatch loses no call. What is sent
as the body (`--data-binary @-`, for instance the end of the job's output) goes to Pulsewatch's log, up
to 500 characters, and is never published.

**A systemd timer:** in the service that the timer starts. `ExecStopPost` runs after a crash or a
timeout, too.

```ini
[Service]
Type=oneshot
ExecStartPre=-/usr/bin/curl -fsS -m 10 -H @/etc/pulsewatch-backup https://status.example.com/ping/nightly-backup/start
ExecStart=/usr/local/bin/backup.sh
ExecStopPost=-/bin/sh -c 'if [ "$$SERVICE_RESULT" = success ]; then r=0; else r=fail; fi; \
  exec curl -fsS -m 10 --retry 7 --retry-connrefused -H @/etc/pulsewatch-backup https://status.example.com/ping/nightly-backup/$$r'
```

**GitHub Actions:** as the last step of a scheduled workflow, which GitHub may start late or, after 60 days
without activity, not at all.

```yaml
      - name: Tell Pulsewatch
        if: always()
        env:
          SECRET: ${{ secrets.BACKUP_SECRET }}
          RESULT: ${{ job.status == 'success' && '0' || 'fail' }}
        run: >-
          curl -fsS -m 10 --retry 7 --retry-connrefused -H "Authorization: Bearer $SECRET"
          "https://status.example.com/ping/nightly-backup/$RESULT"
```

How it is judged:

- **Before the first call** the target is "waiting for the first ping": not down, and not in the uptime. It
  stays so until the job calls, so look at the page once after you set a job up.
- **Late, but within the grace,** it is still up; the page says that it is late. A run that takes a little longer
  than yesterday's is no news.
- **After that, or after a failure,** it is down at once. `failures_to_open` is for hiccups of a network, and
  doesn't apply. One good call brings it back.
- **A `start` doesn't count as a sign of life:** a job that hangs every night is down although it starts every
  night.
- **While Pulsewatch was off** (or its machine asleep) for more than 90 seconds, a call may have been lost. If one could have been due in that
  time, the job gets until its next run: `period` and `grace` from when Pulsewatch is back, or the schedule's next time and `grace`. So a restart raises no
  false alarm, but a job that died in that very time is noticed one run later. What was down before stays down.
- **There is an end to that,** also when Pulsewatch restarts every night, or a window repeats: a silent job is down at the
  latest when Pulsewatch has listened to it, outside maintenance, for twice `period` and `grace` and 2 minutes since its last
  call (with a schedule, its longest time between two runs is the period). A job that runs is only blamed if two of its runs in a row fall into gaps, each into another one.
- **Planned maintenance** works in the same way: a run that was left out because of it, or failed in it, is
  forgiven, and the next one counts, also when the window ends early. Two failures in a row count, if both were in maintenance too.
- **Shorten the `period`, or change the `schedule`,** and the job has the new time from the reload on. A new name is a new target,
  with a new path.
- **Uptime** is the share of time that the job was fine, not of its runs. A period is a plain length of
  time; for a job that runs on weekdays only, use a schedule.

An answer of `200 ok` means that the call is on the disk, if there is a `data_file` (in a cluster, on a majority of the nodes); `503` means
try again, and curl does. `404` is for a wrong secret and an unknown target alike. A target takes 10 calls at once and
then one in 3 seconds; more get `429`. Pulsewatch keeps only the secret's SHA-256, so it can't get into a page or
the history, and takes it out of what the job sends along, also in base64, before that is logged.

`-once` refuses a config with heartbeats: nobody is there to be called.

## Running it

From source, with Go 1.25 or newer:

```bash
go run ./cmd/pulsewatch -demo                       # http://127.0.0.1:8090
go run ./cmd/pulsewatch -config examples/pulsewatch.yaml
go build -o pulsewatch ./cmd/pulsewatch             # one static binary
```

With Docker, `docker compose up --build` starts Pulsewatch on :8080 with the example config,
Prometheus on :9090 scraping it, and Grafana on http://localhost:3000, which opens the
Pulsewatch dashboard: how many targets are down now (outside maintenance), open incidents,
targets in maintenance, the next certificate to expire, each target's state over time,
uptime over the chosen range, p95 check duration, checks per minute by result, the time
left on each certificate, and how close each target's latest check is to the stalled-check limit (as a percentage). A *Target* filter at the top narrows it down. Viewing needs no
login; to edit, sign in as `admin` (password `admin`, or `GRAFANA_ADMIN_PASSWORD` from
`.env`). Prometheus and Grafana listen on 127.0.0.1 only (neither asks for a login to look). The dashboard is provisioned from the repo, so
changes made in Grafana can't be saved: edit
[examples/grafana/dashboards/pulsewatch.json](examples/grafana/dashboards/pulsewatch.json)
instead (a test checks it only uses metrics and labels that `/metrics` writes).

Prometheus also loads the alert rules (`rule_files` in
[examples/prometheus.yml](examples/prometheus.yml)); http://localhost:9090/alerts shows them,
pending or firing. To route them, add the `alerts` profile:

```bash
docker compose --profile alerts up --build
# http://localhost:8025                 # the emails Alertmanager sends
docker compose logs -f webhook-log      # the same notifications as webhooks
```

That also starts Alertmanager on http://localhost:9093 (127.0.0.1 only) with
[examples/alertmanager/alertmanager.yml](examples/alertmanager/alertmanager.yml), Mailpit, a
mail server that keeps every email in its inbox on http://localhost:8025 (127.0.0.1 only) and
delivers none, and `webhook-log`, a few lines of Python that print each notification it is sent, with the
alert's description and its links to the status page and the runbook:

```
critical: FIRING PulsewatchTargetDown target=closed-port: Closed port is down
  The latest checks of Closed port (target closed-port, http) have failed for 5 minutes, outside any maintenance window.
  status page: http://localhost:8080#target-closed-port
  runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchtargetdown
critical: RESOLVED PulsewatchTargetDown target=closed-port: Closed port is down
  ...
```

A webhook always gets Alertmanager's fixed JSON. A chat or email receiver writes a message
instead, and [examples/alertmanager/templates](examples/alertmanager/templates) (mounted next
to the config) makes it read like this. In the Mailpit inbox, this is a resolved alert with the
subject `RESOLVED (critical): Closed port is down`:

```
RESOLVED (critical): Closed port is down
Target: Closed port (closed-port)
From 2026-12-12 09:55 UTC to 2026-12-12 10:41 UTC
The latest checks of Closed port (target closed-port, tcp) have failed for 5 minutes, outside any maintenance window.
Status page: http://localhost:8080#target-closed-port
Runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchtargetdown
```

![The resolved alert in the Mailpit inbox](docs/alert-email.png)

Prometheus finds Alertmanager by its Compose name (`dns_sd_configs` under `alerting:`), so
without the profile it has no Alertmanager and doesn't try to send, rather than failing to
reach one (it logs that the name doesn't resolve every 30 seconds then, which is harmless).

To get the emails in your own inbox:

1. In `alertmanager.yml`, replace the three `smtp_` lines under `global:` with the
   commented-out ones below them (your server, sender and user name), and change the `to:`
   addresses.
2. Put the password in `examples/alertmanager/secrets/smtp-password`. Git ignores everything in
   that directory, and Compose mounts it into Alertmanager, which runs as `nobody`, so the file
   has to be readable by other users (`chmod 644`).
3. `docker compose --profile alerts up -d --force-recreate alertmanager`. If a delivery fails,
   `docker compose logs alertmanager` says why.

For chat, `alertmanager.yml` shows a Slack and a Discord receiver using the templates, each
reading its secret from a file in the same directory. For links that work from other machines, set the
`status_page` external label in `examples/prometheus.yml` to your status page's address. Pulsewatch's own alerts (`alerts:` in its config) don't need Alertmanager at all. To
use the rules with your own Prometheus, copy `rules.yml` and keep the scrape job named
`pulsewatch` (or rename it in both).

#### When alerts can't be delivered

A wrong password or a revoked webhook makes Alertmanager fail quietly: only its log says so.
Prometheus therefore scrapes Alertmanager too, and two rules watch the way out:

| Alert | Fires when | Who is told |
| --- | --- | --- |
| `PulsewatchNotificationsFailing` | Alertmanager gave up on a notification: after retrying for `group_interval` (5 minutes), or at once for a 4xx from a webhook | The receiver's other channels. In the example the webhook reports a broken email, and the other way round. |
| `PulsewatchAlertmanagerDown` | no Alertmanager has answered for 5 minutes, though one did in the last hour | Nobody: Alertmanager sends the messages. It shows on Prometheus's Alerts page. |

**If the broken channel is your only one, no message about it can reach you**: the alert is
only on http://localhost:9090/alerts and in Alertmanager, for whoever looks. Being told takes a
way out that doesn't go through Alertmanager, and Pulsewatch has one, its own `alerts:`. The
commented-out *Alert delivery* target at the end of
[examples/pulsewatch.yaml](examples/pulsewatch.yaml) asks Prometheus whether Alertmanager is up
and delivering. It goes down when either isn't so, or Prometheus is gone, and Pulsewatch then
reports it like any other outage. Give those alerts another mail server or service than
Alertmanager's. The [runbook](docs/alerts.md#pulsewatchnotificationsfailing) says what to check.

![The Grafana dashboard after five minutes of checks (from the CI run: one target is down on purpose)](docs/grafana-dashboard.png)

 The image is distroless and runs as a non-root user; the
history lives in a volume. For alerts, put `DISCORD_WEBHOOK_URL=...` in a `.env` file next to
`docker-compose.yml` (it's git-ignored) and uncomment the alert in the config. To try email
alerts without a mail account, use the Mailpit of the `alerts` profile (from Pulsewatch in
Compose, `smtp: mailpit:1025` with `security: none`), or run one for a Pulsewatch outside it
(`docker run -p 8025:8025 -p 1025:1025 axllent/mailpit`) and point an email alert at
`smtp: localhost:1025` with `security: none`; the emails show up on http://localhost:8025.

After editing the config, reload it in place: `kill -HUP $(pidof pulsewatch)`, or
`docker compose kill -s HUP pulsewatch`. The log says what changed:

```
level=INFO msg="config reloaded" targets=3 added=[Extra] removed=[] alerts=0 maintenance=1
```

### Free hosting on GitHub Actions and Pages

Pulsewatch doesn't have to run all the time. `pulsewatch -once` checks every target once,
saves the history and exits, and `-site DIR` also writes the status page as static files
(`index.html`, `status.json`, `maintenance.ics`, `incidents.atom`, `badge/`, `static/`). The incident streaks are saved with the history, so
two runs in a row that fail open an incident like two checks in a row do. Nothing about the
history changes between modes, so a `pulsewatch-data.json` from a server works here too.

[.github/workflows/status.yml](.github/workflows/status.yml) runs it on a schedule with
[deploy/status.yaml](deploy/status.yaml):

1. It builds Pulsewatch.
2. It downloads the history that the last run uploaded as an artifact.
3. It checks the targets.
4. It uploads the new history.
5. It publishes `site/` to GitHub Pages.

On a public repository this costs nothing. The trade-offs:
- The static page has no live stream: it reloads its content once a minute.
- There's no `/metrics`.
- **Runs are rare.** The workflow asks for one every 5 minutes, but GitHub drops most scheduled runs: in December
  2026 one came about every 5 hours, and the longest wait was almost 20. An outage between two runs isn't seen, and
  an incident needs two failed runs. So this suits a public overview; to be told about an outage in
  minutes, run Pulsewatch on a server. The page says how often it was really checked, from its history.
- GitHub pauses scheduled workflows after 60 days without activity in the repository.
- The history artifacts are kept for 3 days, so the history survives an outage of the
  workflow shorter than that.

To use it in a fork:
1. Set **Settings → Pages → Source** to "GitHub Actions".
2. Change `deploy/status.yaml`.
3. For alerts, add the webhook as a repository secret and pass it to the run step in `env:`.

### The demo

The **demo** (`-demo`) runs a small local service that misbehaves on purpose:
- one endpoint is always fine;
- one is slow, so it's degraded;
- one fails a quarter of the time, which is not enough for an incident;
- one has an outage every 6 minutes, so incidents open, alerts would go out and they resolve;
- one answers JSON, checked with `expect_json`;
- the service's port is checked with `tcp`;
- and two jobs call by themselves: a backup every minute, which tells when it starts and ends, and an export
  that fails and falls silent for half of every 6 minutes.

The page starts with a generated week of good checks, so that the bars and the response times
have something to show. The checks since the start are real.

It also plans three maintenance windows: the flaky endpoint is under maintenance for the
first 20 minutes (its failures open no incident), a window for everything is announced for the
next evening, and one for the outage endpoint ended two days before (it's in the history).

## How it's built

| Package | Role |
| --- | --- |
| `internal/config` | YAML (strict: unknown keys are errors), defaults, `${ENV}` in values, validation. |
| `internal/check` | The HTTP (text and JSON), TLS, DNS and TCP checks; a result is up, degraded or down (or maintenance), with a message. |
| `internal/heartbeat` | What a job said, whether it is late, and what doesn't count against it: plain functions of the state and the time. |
| `internal/incident` | A small state machine per target: failure and success streaks, incidents. |
| `internal/store` | Recent checks, hourly totals and response-time histograms; uptime and daily bars; atomic JSON save and a journal of the changes. |
| `internal/monitor` | One goroutine per target, a semaphore for concurrency, and the event broker for live updates. |
| `internal/notify` | Webhook, Discord and Slack formats, retries with backoff, sending in the background. |
| `internal/metrics` | Prometheus text format written by hand: a handful of series need no client library. |
| `internal/web` | Status page (`html/template`, embedded files) made once per change, JSON, calendar, incident feed, SSE, metrics, security headers. |
| `internal/raft` | The Raft consensus algorithm as a pure state machine, tested by simulating thousands of failing clusters. |
| `internal/cluster` | Several Pulsewatches as one: signed messages, a synced log, a majority's verdicts, alerts that survive a node. |
| `internal/clock` | Real and fake clocks, so tests move time instead of sleeping. |
| `internal/demo` | The misbehaving demo service, and jobs that call. |

Some decisions:

- **Time goes through an interface.** The scheduler and the TLS check read a `clock.Clock`.
  In tests, a fake clock is moved forward by hand: the scheduler test checks the intervals and
  start offsets without sleeping. The TLS test sets the clock to 5 days before the test
  certificate expires, then past it, because verification uses the same clock.
- **One goroutine per target, one semaphore for all.** Simple to follow. A slow target only
  delays itself, and `max_concurrent` caps the sockets open at once.
- **Server-sent events, not WebSockets.** The page only listens. SSE works over plain HTTP,
  reconnects by itself and needs no library. The events are small ("target X was checked").
  The page then fetches the HTML the server renders, so there is one renderer, the Go
  template. A browser that falls behind loses events instead of slowing the checks.
- **Hourly totals, not every check.** 90 days of one-minute checks is about 130,000 results
  per target. Hourly totals are 2,160 rows and still give uptime and daily bars. The last 60
  checks are kept one by one; the page draws them until
  there are good checks in two of the 3-hour steps.
- **Percentiles from a histogram, not from averages.** The median of a week can't be computed
  from hourly averages, nor from hourly medians. Each hour therefore counts its response times
  in buckets, each 10 % wider than the last (the idea of
  [DDSketch](https://arxiv.org/abs/1908.10693)). Histograms add up, so any span of hours gives
  its percentiles to within 5 %, and an hour takes a few numbers however many checks it had.
- **Maintenance is decided when a check is recorded, not when the page is drawn.** The
  monitor turns a failure inside a window into a `maintenance` result before the store, the
  metrics and the incident tracker see it. So the history stays right if the window is later
  removed from the config, and the tracker simply never sees the planned failures: a failure
  streak neither grows nor resets, and an incident from before the window stays open.
- **A reload replaces the monitor, not the state around it.** On SIGHUP the new config is
  read and its checks built first; if that fails, nothing has changed. Then the old monitor
  is stopped and waited for, so its incident trackers have written their last state to the
  store, and a new one is built from the new config on the same store, metrics, alert
  dispatcher and event broker. The trackers restore from the store, exactly as after a
  restart. One goroutine owns the monitor, so a reload can't race the shutdown; the web
  server swaps its title, targets and windows under a lock.
- **The web server listens before the first check.** A target may be Pulsewatch's own
  `/healthz`, which would otherwise be down at the first check. And when the port is taken,
  Pulsewatch exits with an error before it has checked anything, sent an alert or written the
  history file. `-once` has no web server and never listens.
- **The cluster replicates verdicts, not checks.** The leader makes one verdict of what the nodes
  saw and puts it into a replicated log with all that decides what follows from it (thresholds,
  maintenance, time). Applying it is what a single Pulsewatch does with a check, so every node comes
  to the same history, and there is one code path. The consensus algorithm has no clocks, files or
  sockets of its own, so a test can run it through every fault at once and repeat a failure from
  its seed. More in [docs/cluster.md](docs/cluster.md#how-it-works).
- **A lost call is never held against the job.** After a gap Pulsewatch can't tell a dead job from one that called
  in vain, and one false alarm a week teaches people to ignore the true ones. So it waits for one more run.
  A test runs 500 made-up jobs, each through its own mix of restarts, long gaps and maintenance, and checks that a good
  one is never down and a dead one always noticed within that limit. The limit came from an independent test: at first a
  reboot at the same time every night hid a dead job for ever.
- **Only one dependency,** `gopkg.in/yaml.v3`. Everything else is the standard library.

## Development

```bash
go test ./...          # all tests (add -race on Linux or with cgo)
go vet ./...
gofmt -l .             # lists files that need formatting
```

CI runs those on Linux (with `-race`) and Windows, and a test that kills, cuts off, wipes and updates nodes of a
cluster of real processes (`PULSEWATCH_CHAOS=1 go test ./cmd/pulsewatch -run Chaos -v`). It also builds the Docker image and runs a
smoke test of the demo inside it, and starts the Compose stack to check that every query of
the Grafana dashboard returns data from real checks (it uploads a screenshot of the dashboard)
and that Prometheus evaluates the alert rules; then it adds the `alerts` profile and waits
for the closed port target's PulsewatchTargetDown to reach
Alertmanager, the `critical` webhook and the Mailpit inbox, where the email's subject and whole
body (runbook link included) are compared with the expected text. Then it opens the port and
does the same with the resolved email. Last, it stops the mail server and waits for
PulsewatchNotificationsFailing at the webhook, and stops Alertmanager and waits for
PulsewatchAlertmanagerDown in Prometheus. That job runs the example configs with shorter times
(`.github/scripts/ci-config.sh`: scrapes every 5 seconds, alerts pending for 20 seconds) and
nothing else changed; the real times are tested by the rules' unit tests, which fail if any
rule waits a minute more or less. A separate job runs `promtool check config` and the
rules' unit tests with a checksum-pinned promtool, and checks the Alertmanager config with
`amtool` from the matching release (also with the example mail server and chat receiver uncommented):
the message templates rendered for sample firing and resolved notifications
(`examples/alertmanager/testdata`) and compared with the exact text, `webhook-log.py`'s
output for the same, every alert routed by severity, and the inhibitions tested on a running
Alertmanager. Locally:

```bash
promtool test rules examples/prometheus/rules.test.yml
amtool check-config examples/alertmanager/alertmanager.yml
bash .github/scripts/alertmanager-test.sh <directory with alertmanager and amtool>   # PYTHON=python on Windows
```

A Go test keeps the rules (like the dashboard) to the metrics and labels `/metrics` writes,
and checks every alert has a unit test in which it fires. Another keeps the Alertmanager
config to the rules (its matchers select existing alerts and severities, critical and warning
reach different receivers, `equal` and `group_by` name labels the alerts have, exactly which
alert silences which) and to Compose, and the templates to the rules (every annotation they
show is on every rule, every rule links to the status page). The workflow itself is checked by
[workflow-guard](https://github.com/Gallileee/workflow-guard).

## Limits

- A single Pulsewatch can't watch itself. Run a [cluster](docs/cluster.md), or point an outside check at `/healthz`, which fails when checks stop. On GitHub Actions, a failed run
  shows on the Actions tab, and the page's "Updated" time stops moving.
- Uptime counts whole hours, so "24 hours" may include up to one more hour. Days are in UTC.
- The history is saved every minute. A Pulsewatch killed (`kill -9`, a power cut) within a minute
  of an outage opening forgets that incident; after the restart the same outage opens as a new
  one, a second entry for readers of the feed. A normal stop saves first.
- The incident feed is one for the whole page, not per target, and doesn't announce maintenance
  ahead of time (the calendar does). A maintenance window removed from the config leaves it.
- Response times are of good checks only: a timeout would say more about `timeout` than about the
  target. Percentiles are within 5 %. After an update from v0.10.0 or older the chart begins with
  the first checks, since older history files have only sums.
- A heartbeat with a schedule is down when a run is missing, not when there is one too many, or one at a time that isn't in the schedule.
  A cron that runs a job only at the second of two 02:30s needs a `grace` of more than an hour. Two runs of one job at the same time are taken for one.
- `expect_json` can't reach a key with a dot in it, or look for a value in every item of an array.
- No authentication for private pages (see [PROGRESS.md](PROGRESS.md)).
- Email alerts are plain text, one email per incident change, sent with `AUTH PLAIN` only
  (what Gmail app passwords, Fastmail, Mailgun and most providers accept); no OAuth2 login,
  no HTML. Each alert goes to every recipient in one email, so recipients see each other.
- Maintenance windows come from the config, so changing them means a reload (SIGHUP), a
  restart or the next `-once` run. A window removed from the config also leaves the history
  and the calendar.
- Windows has no SIGHUP, so there the config only changes with a restart. Renaming a target
  gives it a new ID, so its history starts over (and an open incident of the old name is
  closed as removed).
- Maintenance alerts come from the checks: a time that starts and ends between two checks
  (with `-once`, a window shorter than the wait between two runs) may not be announced at all, and
  a start or end is announced up to one check interval late. They go to every alert channel;
  there is no per-window list of recipients.
- The Grafana dashboard reads Prometheus, so it needs a running instance (Compose or a
  server); the GitHub Actions mode has no `/metrics` and no dashboard. Uptime there counts
  checks in the chosen range since Prometheus began scraping, not the hourly history of the
  status page, so the two can differ. Targets checked less often than every 15 minutes leave
  gaps in the duration and checks-per-minute graphs. A target shows up once it has been
  checked, and first checks are spread over the interval: in the example config the hourly
  certificate check runs about 30 minutes after the start.
- The Prometheus rules see the latest check only: `pulsewatch_up` stays 0 until the next
  check, so a target checked hourly that fails once is "down" for the hour (Pulsewatch's own
  alerts wait for `failures_to_open` failed checks instead). The maintenance gauge is also
  as of the latest check, so a window that starts between two checks counts from the first
  check in it. The stalled-checks alert covers a target once it has been checked: one that
  never finishes its first check after a start or reload has no last check to compare
  (`/healthz` does catch it).
- The Compose Alertmanager is a single instance, and its emails stay in Mailpit (in memory: a
  restart empties the inbox) until you set your own mail server. CI proves the delivery to
  Mailpit, not to a public provider, which may still reject or junk a message. A resolved email
  can come up to 5 minutes after the fact (`group_interval`). The status page link
  in the alerts is one URL for the whole Prometheus (`external_labels` in its config). The
  runbook links point to `docs/alerts.md` on this repository's `main` branch, so a copied
  older `rules.yml` links to the latest runbook; change the URLs in your copy to keep your own.
- PulsewatchAlertmanagerDown needs to have seen an Alertmanager: one that never started, or that
  was gone when Prometheus restarted, looks the same as having none (plain `docker compose up`)
  and doesn't fire. The *Alert delivery* target does notice.
- Repeating windows are daily or weekly only (no "first Sunday of the month"), have no end
  date (remove them from the config), and can't skip one time.

## License

MIT, see [LICENSE](LICENSE).
