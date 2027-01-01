# Progress log

## 2027-01-01: heartbeats on a cron schedule

Plan, with the proof: docs/plans/2027-01-01-heartbeat-schedules.md. For users: the README's Heartbeats.

- `internal/config/schedule.go`: a parser and `Schedule.Next`. Between two changes of the clocks it reckons with a fixed offset.
- `heartbeat.rule.by(x)` is when the next run must have ended; `Excuse` and `State.limit` need only three properties of it, which
  a period has too. For a period every formula is the one from before.
- `schedule_sim_test.go` simulates schedules around the changes of the clocks, with times reckoned by going through all minutes:
  `HEARTBEAT_SEEDS=10000 go test ./internal/heartbeat -run AnySchedule`.
- `State.Rule` and `Before` are in the log of a cluster as version 4, only for schedules.

Next steps:
1. A cluster on servers far apart, for days.
2. A real cron on a schedule, over a change of the clocks.

## 2026-12-30: the leader hands over before it stops

Plan: docs/plans/2026-12-30-leadership-handover.md. For users: docs/cluster.md.

- `raft.Node.HandOver`, `appoint` and the message `take-over`; votes that follow it carry `Handed`. `cluster.Run` calls it
  once no alert is on its way (`handedOver` says when to leave). `shareLatest` also gives waiting pings to a new leader.
- Measured with real processes on one machine, from the order to stop until the others follow a new leader: v0.14.0
  2.2 to 2.9 s, now 0.3 s with the polling of the test (the hand-over itself 5 to 10 ms). v0.14.0 and this version in one cluster:
  works, and a new leader gives up after 2 s.
- The simulation's new random numbers found an older hole: a `hello-answer` from before a node lost its disk, or from
  a node that already knew of an election, let it join and vote twice in term 1. Seeds are only as good as the runs they
  make: a change of the simulation is worth 30,000 new ones.
- 19 deliberate mistakes: 18 caught. The one left (leaving as soon as the vote is given) changes only the log line, since the
  others are a majority by then.
- In the tests of `internal/cluster`, `stop` hands over now; `die` is for a crash.

Next steps:
1. A cron expression instead of `period`, to notice a run at the wrong time. The hard part is `heartbeat.Excuse`: its
   limit is proved for a fixed period, and doesn't hold for uneven gaps such as weekdays only.
2. A cluster on servers far apart, for days.

## 2026-12-29: heartbeats

Plan: docs/plans/2026-12-29-heartbeats.md. For users: the README's Heartbeats, docs/cluster.md.

- `internal/heartbeat`: `State.Apply`, `Judge` and `Excuse` are plain functions of state, config and time. `Excuse` is
  the hard part: which silence isn't the job's fault. An independent tester showed that a gap or window that keeps coming at
  the deadline hid a dead job for ever; `State.limit` ends that, and the plan has the proof. `sim_test.go` checks both
  sides with repeating outages, windows and crashes (`HEARTBEAT_SEEDS=60000 go test ./internal/heartbeat`; `HEARTBEAT_SEED=n` for one).
- A ping goes to the store (and to the disk before the answer); the target's loop is woken and judges. The
  verdict takes the way of any other, `monitor.Judge` and `Accept`, with one failure opening an incident.
- `check.Pending` is a new status: no `pulsewatch_up`, not in the uptime, not seen by the incident tracker.
- Cluster: `internal/cluster/heartbeat.go`. Pings are log entries of version 3. The leader doesn't judge a target
  while an entry about it is on its way, or it would say "down" right after the ping.
- Time is compared by the wall clock (`Round(0)`): the running one stands still while a machine sleeps.

Next steps:
1. Handing over the leadership at a normal stop, so an update of the leader has no gap of 2-4 seconds.
2. A cron expression instead of `period`, to notice a run at the wrong time (needs a parser, or a small one of
   our own).

## 2026-12-28: several Pulsewatches as one

Plan: docs/plans/2026-12-28-cluster.md. For users: docs/cluster.md.

- `internal/raft`: the algorithm without goroutines, clocks, files or sockets, and the simulation. 16
  deliberate mistakes in it (a vote not saved, a minority that decides, an old term's entry committed by
  counting...) were each caught by a test. Bugs the simulation found: a refused pre-vote raised the asker's
  term, so two nodes could go on refusing each other for ever.
- `internal/cluster`: the leader gathers observations into rounds (`rounds.go`, no clock of its own) and
  proposes verdicts; `apply` must depend on nothing but the entry. `monitor.CheckOnce` was split into `Judge` and
  `Accept` for it. A new leader acts only once an entry of its own term is committed (`raft.Node.Leads`):
  before that it doesn't know which alerts were sent.
- An independent tester found 12 bugs in the first version; `internal/cluster/hard_test.go` and
  `raft_test.go` keep them away. The worst: one message per request, so nodes far apart with many targets
  lost observations (now everything that gathered goes in one request); rounds that went by the clock; a node
  without its disk that believed a leader that had slept through an election.
- `cmd/pulsewatch/cluster_test.go` runs real processes when `PULSEWATCH_CHAOS` is set; CI does, with `-race`.

- `internal/cluster/history.go` takes over the history of a single Pulsewatch, in pieces of 32 kB through the
  log; `store.Merge` puts it under what the cluster has. A new cluster holds its first verdicts back until every
  node said whether it has one, so an outage that is going on stays the same incident.

Next steps:
1. Handing over the leadership at a normal stop, so an update of the leader has no gap of 2-4 seconds.

## 2026-12-28: conditions in `expect_json`

Plan: docs/plans/2026-12-28-json-conditions.md.

- `internal/config/condition.go` parses `at_least`, `at_most`, `one_of` and `newer_than`;
  `conditionProblem` in `internal/check/json.go` applies them. Limits are compared as decimals,
  like equality, so nothing is rounded above 2^53.
- The public message didn't change, so there is no new form in `public.go`. The log's `detail`
  says how a value failed, never the value or the limit.
- The demo's *Accounts API* has a `last_backup` with `newer_than`.

Next steps:
1. A heartbeat target: a cron job calls Pulsewatch after each run, and silence is an outage. For
   jobs that have no health endpoint to ask (needs a secret per target, and doesn't fit `-once`).
2. A dead man's switch and maintenance in the feed: as in the 2026-12-22 entry.

## 2026-12-28: work once per change instead of per visitor and per minute

- `internal/web/answers.go` keeps the cards (by the target's store revision and the hour) and the last
  answers (by config, store revision and second). `/partials/live?since=<version>` sends marks instead of
  the cards the page has. A reload starts a new era, so no version from before it is known.
- `internal/store/journal.go`: `SaveChanges` adds a line per save to a journal that the history file
  names, and writes the whole file every 60 saves, after an error and after `Forget`.
- Measured with a check every 5 minutes for 90 days, 10 / 100 targets: the page for 50 visitors after a
  check 331 -> 5 ms / 5.3 s -> 14 ms; one refresh 14.6 -> 3.1 kB / 127 -> 3.3 kB; bytes written per save, the
  hourly whole file included, 1.97 MB -> 35 kB / 19.6 MB -> 353 kB.
- Left as it is: loading at the start (13 / 150 ms), one check's bookkeeping (2 us), making the JSON.

## 2026-12-27: compressed live page

- `internal/web/compress.go` gzips `/`, `/partials/live` and `/api/status` (level 5, pooled writers).
  Not the event stream (it has to be flushed), nor the incident feed (its ETag is for one encoding).
- Measured on ten targets with a check every 5 minutes for 90 days: 182 kB -> 14 kB per refresh; on the
  demo 104 kB -> 8 kB. Building the page takes about 7 ms, half of it the response-time charts; writing the
  history once a minute 18 ms for 1.7 MB. Both left as they are.

## 2026-12-24: TCP and JSON checks, a week of response times, `-check-config`

Plan: docs/plans/2026-12-24-checks-and-response-times.md.

Done:
- `check.TCP` and `expect_json` (`internal/check/json.go`). The public messages are new forms on the
  allowlist in `public.go`; the JSON path goes to the log's `detail` only.
- `store.Latencies`: a histogram per hour, kept 8 days, dropped when a new hour begins.
  `internal/web/response.go` draws it in steps of 3 hours, with gaps where there's no data.
- `config.validate` gets the line of each list item from a second parse into nodes (decoding the
  items as nodes would lose the check for unknown keys).

Next steps: as in the entry below.

## 2026-12-22: undeliverable alerts, an incident feed, a faster compose job

Plan: docs/plans/2026-12-22-incident-feed.md.

Done, an alert when alerts can't be delivered (next step 2 of the entry below):
- `examples/prometheus.yml` scrapes Alertmanager through the same DNS lookup as `alerting:`; two
  rules, PulsewatchNotificationsFailing and PulsewatchAlertmanagerDown, with promtool tests and
  runbook sections. Go tests: Alertmanager metrics in rules come from a known list and name the
  scrape job; Alertmanager is scraped where alerts are sent.
- PulsewatchAlertmanagerDown counts the Alertmanagers seen in the last hour instead of
  `up == 0`: a stopped container can vanish from DNS, and then there is no `up` series.
- The *Alert delivery* target in `examples/pulsewatch.yaml` (commented out) reports both, and a
  dead Prometheus, through Pulsewatch's own alerts.
- `alertmanager-smoke.sh broken` stops Mailpit, then Alertmanager, and waits for both alerts.
- Checked by mutation: every rule's `for` one minute shorter or longer fails the promtool tests
  (18 of 18), and so do 3 of 3 changes to the new expressions.

Done, the incident feed:
- `internal/web/feed.go`: `Feed` builds Atom from the store's incidents and the config's
  windows; `GET /incidents.atom` with an ETag (no Last-Modified: an incident is dated to its
  first failed check but known only after the second, so it could be hidden), and
  `WriteSite` writes the same bytes. One entry per event, since readers announce new entries
  and often ignore changed ones. Ids are name-based UUIDs of `public_url` and the incident's ID.
- Run with the live status page's real history file: `-once -site` reads it and writes a valid
  feed (it has no incidents yet, so no entries).

Done, the compose CI job. Before, in its last 4 runs: 423 to 482 s. Where it went:
- 5 minutes of `for` before PulsewatchTargetDown fires, plus 30 s scrapes, evaluations and DNS
  lookups. `ci-config.sh` now writes copies of the example configs with shorter times
  and fails if it changed any other number of lines than expected. What it no longer waits for
  is in the promtool tests (see the mutation check above).
- `sleep 120` so the screenshot has something to show: it is taken last now.
- `playwright install --with-deps`: 20 to 208 s (apt took 190 s in one run). The runner has
  Chrome.
- `alertmanager-smoke.sh off` now has an alert firing without an Alertmanager. That showed
  that Prometheus counts such an alert as dropped; the check for 0 dropped only passed because
  nothing had fired yet. It now requires 0 errors.
- After: 256 s in the first run, 90 s of which are the new checks (mail server and
  Alertmanager stopped). 52 s of the rest was Prometheus's `--rules.alert.resend-delay` (a
  minute) before the firing alert went to the Alertmanager it had just found: 5 s in CI now.

After an independent test of the pull request:
- Check messages are published only in known forms (`internal/check/public.go`): a `*url.Error`
  had put the target's URL, token included, on the page. `store.Load` cleans old messages.

Next steps:
1. A dead man's switch: an always-firing alert to an outside service that reports its absence,
   which also covers the whole machine being down. Needs an account there (the owner's call).
2. Announce planned maintenance in the feed when it's added to the config (needs the time it was
   first seen in the history file).

## 2026-12-22: alerts arrive as emails (Mailpit); the web server starts before the checks

Why: next steps 1 and 2 of the 2026-12-19 entry. The templates were only ever rendered by
amtool, never delivered, and a target on Pulsewatch's own `/healthz` failed its first check.
Plan: docs/plans/2026-12-22-alert-email-delivery.md.

Done:
- Compose `alerts` profile: `mailpit` (`axllent/mailpit:v1.35.1`, inbox on 127.0.0.1:8025,
  relays nothing). Both receivers of alertmanager.yml have an `email_configs` with
  `pulsewatch.title` and `pulsewatch.body`; the mail server is set once under `global:`, with
  a real one (STARTTLS, login, password file) commented out below it.
- `examples/alertmanager/secrets/`: mounted into Alertmanager, git-ignored, in .dockerignore.
- `alertmanager-smoke.sh on` reads the firing email through Mailpit's API and compares sender,
  recipient, subject and the whole body; then starts a listener on the closed port (in
  Pulsewatch's network) and does the same with the resolved email; and requires that Self never
  failed a check. Deadlines, no fixed sleeps; a timeout prints the inbox and the logs. CI runs
  the repo's alertmanager.yml with `group_interval` 30s instead of 5m.
- `cmd/pulsewatch`: `listenAndRun` binds the address first, then serves, then runs the monitor.
  A taken port is an error before any check, alert or save. SIGHUP is handled before the first
  answer. `-once` never listens.
- Tests: `main_test.go` (taken port, `-once` with a taken port, first check of itself up +
  reload + stop saves and frees the port); `TestAlertmanagerReceivers` and
  `TestComposeAlertmanager` cover the emails, Mailpit and the lack of credentials;
  alertmanager-test.sh checks the real mail server block uncommented.
- docs/alerts.md said Pulsewatch logs every check; it logs those that aren't up.

Verified (Windows, Go 1.27.4, Docker Desktop):
- `go vet ./...`, `gofmt -l .` clean; `go test -count=1 ./...` all 11 packages pass. Mutation
  check 10/10 killed.
- Old and new binary with a Self target, 25 starts each: the first check failed 25 times
  before, 0 times now.
- The smoke script against the local stack (own ports): both emails as expected. Its failure
  paths: a wrong expected text prints the diff, a deadline prints the inbox and logs.
- The commented-out mail server block against a second Mailpit that requires STARTTLS and a
  login (test CA): delivered; with a wrong password Alertmanager logs `535 ... credentials
  invalid` and nothing arrives.

Not verified: a public mail provider.

Next steps:
1. Release the Unreleased section as v0.9.0, once the owner says so.
2. Alertmanager watched by Prometheus (its own scrape job and a rule for failed
   notifications), so a broken mail server is itself an alert.

## 2026-12-19: a runbook link on every alert

Why: next step 1 of the 2026-12-14 entry. An alert said what broke and linked to the status
page, but not what to do about it. Plan: docs/plans/2026-12-19-runbook-links.md.

Done:
- `docs/alerts.md`: a section per rule (`## PulsewatchTargetDown` ...): what it means, what
  to check first, how to fix or silence it, with the log line and commands for Compose.
- `runbook_url` annotation on all 7 rules: the GitHub URL of docs/alerts.md on `main` +
  `#<alert in lower case>` (GitHub's anchor for the heading). Fixed, not an external label:
  the runbook belongs to this version of the rules.
- `pulsewatch.body` prints `Runbook: <url>` under the status page line (also for the scrape
  alerts, which have no status page link); `webhook-log.py` prints `runbook: <url>`.
- Tests: `runbook_test.go` (every rule's URL; exactly one `##` section per rule, none for an
  alert that doesn't exist, none twice); `TestTemplatesUseRuleAnnotations` requires
  `runbook_url`; the 16 promtool `exp_annotations` expect it; alertmanager-test.sh compares
  the rendered bodies and webhook-log's lines with the runbook lines; the compose smoke waits
  for the real Closed port alert's runbook line.
- README (rules, templates, example output, Limits), CHANGELOG (Unreleased), plan.

Verified: `go vet ./...`, `gofmt -l .` clean; `go test -count=1 ./...` all 11 packages pass
(Windows, Go 1.27.4). Mutation check 6/6 killed (wrong anchor, missing annotation, renamed
section, section not a `##` heading, duplicate section, template showing status_page
instead). webhook-log's output for the three samples is identical to the script's expected
text (run locally with Python); the template body rendered with Go's text/template matches
the expected amtool text.

Not verified locally: promtool, amtool and the Compose stack (no binaries downloaded this
run); CI runs all three.

Next steps:
1. Start the web server before the first checks: in the smoke run, a Self target on
   `/healthz` failed its very first check because the monitor started before the listener.
2. See a templated message delivered in CI: Mailpit in the `alerts` profile with an
   `email_configs` receiver using the templates, and the compose smoke reading the email.
3. Release the Unreleased section as v0.9.0, once the owner says so.


## 2026-12-14: /healthz fails when a target is overdue

Why: next steps 1 and 2 of the 2026-12-12 dashboard entry. `/healthz` always said `ok`, so an
outside uptime check couldn't tell a Pulsewatch that runs but has stopped checking; and a
target that never finishes its first check after a start or reload had no series, so even
PulsewatchChecksStalled missed it. Plan: docs/plans/2026-12-14-healthz-overdue.md.

Done:
- `metrics.StallLimit(interval)` = max(3 × interval, 2 min) (`StallIntervals`, `StallFloor`),
  `Metrics.Watching(at)` (called by `Monitor.Run` with its clock, so a reload restarts the
  wait for targets still unchecked) and `Metrics.Overdue(now)`: targets, in config order,
  whose latest check finished more than the limit ago, or with no check and watched longer
  than it. Before any `Watching` an unchecked target isn't judged.
- `/healthz`: `200 ok`, or `503` with `overdue: <name> (<id>): latest check 9m ago, limit 3m`
  (or `no check in ... since Pulsewatch started watching it`) per target; `no-store`.
- Tests: `overdue_test.go` (limit edge, 2-minute floor, unchecked + reload, and
  `TestStallLimitMatchesTheRule` comparing the constants with the rule's expression),
  `TestRunMarksTheTargetsWatched` (a stuck checker), `healthz_test.go` (200 at the limit,
  503 bodies, HEAD). The web fixture's check now happens at `now` instead of year 1.
- README (endpoints, Limits), CHANGELOG (Unreleased), plan.

Verified: `go vet ./...`, `gofmt -l .` clean; `go test -count=1 ./...` all 11 packages pass
(Windows, Go 1.27.4). Mutation check 10/10 killed (`>` to `>=`, floor, multiple, checked
target using the watch time, unchecked never judged, Watching not storing, Run not calling
it, 503 to 200, the two messages swapped, no-store dropped). Real binary with a Self target
and a closed port: `/healthz` 200 `ok` with `Cache-Control: no-store` at start and after 13 s
(the closed port is down but checked, so it doesn't fail health).

Not verified: a real stall in the running binary (timeouts are shorter than the interval, so
it needs a bug or a wedged process; covered by the unit tests with a stuck checker).

Next steps:
1. A runbook link per alert (`runbook_url` to a docs/alerts.md section), shown by the
   template under the status page link.
2. Start the web server before the first checks: in the smoke run, a Self target on
   `/healthz` failed its very first check because the monitor started before the listener.
3. Release the Unreleased section as v0.9.0, once the owner says so.

## 2026-12-12: CI fails on merge conflict markers

Why: merging main into the Alertmanager branch (#18) left `<<<<<<<`/`=======`/`>>>>>>>` in
README.md; tests, promtool, amtool and workflow-guard all passed, and it stayed on main until
#21. Owner: add the check.

Done: `.github/scripts/no-conflict-markers.sh` (`git grep` over tracked text files for the
four marker lines) and a `conflict-markers` CI job running it.

Verified: passes on main; fails (exit 1, naming file and line) with a conflict block added to
README.md, and with a lone `=======` line.

Next steps: unchanged (see the entries below).

## 2026-12-12: alert messages (templates, status page link); stalled silences down/degraded

Why: next steps 1 and 2 of the "Compose Prometheus on 127.0.0.1" entry below. Chat and email receivers write their own message (only a
webhook gets the fixed JSON), and the alerts had no link to the status page. The owner (via
the lead) decided PulsewatchChecksStalled should silence its target's down and degraded
alerts. Plan: the follow-up section of docs/plans/2026-12-12-alertmanager.md.

Done:
- `examples/alertmanager/templates/pulsewatch.tmpl` (`templates:` in alertmanager.yml,
  mounted at /etc/alertmanager/templates in Compose): `pulsewatch.title`
  (`FIRING (critical): Closed port is down`) and `pulsewatch.body` (per alert: state,
  severity, summary, `Target: <name> (<id>)`, `Since ...` or `From ... to ...` in UTC,
  description, `Status page: <link>`; alerts separated by a blank line). alertmanager.yml
  shows a commented-out `chat` receiver with Slack, Discord and email using them, secrets in
  `*_file` paths.
- The link: `status_page` external label in examples/prometheus.yml
  (`http://localhost:8080`, the Compose page; documented as the place for `public_url`), a
  new `status_page` annotation on all 7 rules (`<page>#target-<id>` for target alerts,
  matching the page's `id="target-<id>"`, the page for the 2 scrape alerts, empty without
  the label), and `alert_relabel_configs` dropping the label from the alerts so a changed
  URL doesn't create new alerts. rules.test.yml sets the label per group (promtool 3.1.0 has
  no file-level `external_labels`) and two groups check the link is empty without it.
- webhook-log.py prints the description and `status page: <link>` under each alert line;
  the CI compose smoke waits for both for the real Closed port alert.
- Inhibit rule: PulsewatchChecksStalled silences PulsewatchTarget(Down|Degraded), `equal:
  [target]`, with the reason in a comment.
- Tests: alertmanager-test.sh renders title and body with `amtool template render` for
  firing, resolved and a two-alert scrape sample (examples/alertmanager/testdata) and
  compares exact text, checks webhook-log.py's exact output for the same, check-configs the
  example receiver uncommented, and adds stalled targets (12 alerts on 6 targets: 6
  inhibited, 6 active). Go: `templates_test.go` (4 tests: template annotations on every
  rule and labels on some alert; used templates defined; every rule's link form, external
  label is a URL, dropped from alerts, promtool tests use it; exact inhibition pairs) and the
  templates mount in `TestComposeAlertmanager`.
- Also fixed: README on main had unresolved merge conflict markers in Limits (both sides
  kept).
- README, CHANGELOG (Unreleased), plan.

Verified:
- `go vet ./...`, `gofmt -l .` clean; `go test -count=1 ./...` all 11 packages pass, 161
  top-level tests after merging main (Windows, Go 1.27.4).
- promtool 3.1.0: `check config examples/prometheus.yml`, `check rules`, `test rules` pass.
  amtool 0.35.1 (zips sha256-checked against the releases' sha256sums.txt): `check-config`
  passes; `alertmanager-test.sh` passes locally (`PYTHON=python`).
- Mutation check: 23/23 killed (Go: stalled rule removed / only Down, unknown annotation or
  label in the template, link dropped from the template, undefined template in the example,
  templates glob, rule link without anchor, labeldrop, external label changed, Compose
  mount; script: stalled rule removed / only Down / wrong `equal`, 4 template text changes,
  webhook-log without link or description, broken example receiver; promtool: link without
  anchor or without the `with` guard).
- workflow-guard (local checkout) on ci.yml and status.yml: 0 findings.
- Local end-to-end without Docker (pulsewatch.exe with a closed port target, prometheus.exe
  3.1.0 with the repo's rules and external label, alertmanager.exe 0.35.1 with the repo's
  config and templates, webhook-log.py): PulsewatchTargetDown fired after 5 minutes with
  `status_page="http://localhost:8080#target-closed-port"`; in Alertmanager the alert had
  the annotation and no `status_page` label (labeldrop works), on receiver `critical`; and
  webhook-log printed the alert line, the description and `status page: ...`.

Not verified: Docker isn't installed here, so the Compose part (templates mount, webhook-log
lines in the stack) is checked only by CI. No real Slack/Discord/email delivery (Discord
stays deferred); the receiver example is only checked by `amtool check-config`.

Next steps:
1. A runbook link per alert (a `runbook_url` annotation to a docs/alerts.md section saying
   what to check), shown by the template under the status page link.
2. See a templated message delivered in CI: Mailpit in the `alerts` profile with an
   `email_configs` receiver using the templates, and the compose smoke reading the email.
3. Release the Unreleased section as v0.9.0 (Alertmanager in Compose, stalled-checks alert,
   messages, dashboard panel), once the owner says so.
## 2026-12-12: dashboard screenshot and the "Since the last check" panel

Why: next step 3 below (owner: go on with the next steps). The CI screenshot cut the new
panel off, and it showed the 10s-interval "Self" target at 2.8 intervals (orange, close to
red) on a healthy stack: Prometheus scrapes every 30s, so a 10s target always looks 1-4
intervals old, while the rule's 2-minute floor keeps it from firing.

Done: the panel divides the age by `clamp_min(3 * interval, 120)` like the rule and shows a
percentage (orange from 67%, red at 100%); the CI screenshot is 1440x1450 so the panel fits;
`docs/grafana-dashboard.png` replaced by the CI artifact of this PR;
`TestLastCheckPanelMatchesStalledRule` keeps the panel's multiple, floor, unit and red step in
step with the rule. README, CHANGELOG.

Verified: `go vet`, `gofmt -l`, `go test -count=1 ./...`; 4/4 mutants of the panel (floor,
plain interval, unit, red step) fail the test; the CI compose job's panels all get data.

Next steps:
1. A Pulsewatch self-check endpoint (`/healthz` failing when a target is overdue).
2. A per-target registration time, so a target that never finishes its first check is caught.
3. A dashboard link from the alert messages (see the alert-messages entry once merged).

## 2026-12-12: Compose Prometheus on 127.0.0.1

Why: next step 1 below (owner said yes). Prometheus was published as `9090:9090`, so anyone
on the network could query it and see every target, without a login.

Done: `127.0.0.1:9090:9090` in docker-compose.yml; `TestComposeAlertmanager` now requires
127.0.0.1 for every published port except the status page's (it only checked the `alerts`
profile before); README and CHANGELOG.

Verified: `go vet`, `gofmt -l`, `go test -count=1 ./...` (see the PR); the test fails with
the old `9090:9090`. The CI compose job reaches Prometheus on localhost:9090 as before.

Next steps:
1. Alertmanager template for nicer webhook/chat messages, once a real receiver is chosen.
2. Decide whether PulsewatchChecksStalled should silence its target's down/degraded alerts.
3. Refresh docs/grafana-dashboard.png so it shows the *Since the last check* panel.

## 2026-12-12 (Friday sprint): optional Alertmanager in Compose

Why: next step 2. The Prometheus rules from 2026-12-11 went nowhere: Compose had no
Alertmanager, so a firing rule only showed on :9090/alerts. Plan:
docs/plans/2026-12-12-alertmanager.md.

Done:
- `docker compose --profile alerts up` adds `alertmanager` (prom/alertmanager:v0.35.1,
  127.0.0.1:9093, data in a volume) and `webhook-log` (python:3.15.3-alpine3.25 running
  `examples/alertmanager/webhook-log.py`, stdlib only, not published), which prints one line
  per alert: `critical: FIRING PulsewatchTargetDown target=closed-port: Closed port is down`.
  Plain `docker compose up` starts the same three services as before.
- `examples/prometheus.yml` `alerting:` finds Alertmanager with `dns_sd_configs` (A record
  `alertmanager`, port 9093): without the profile the name doesn't resolve, so Prometheus has
  no Alertmanager and sends nothing, instead of a static target failing at every evaluation.
  CI showed the lookup itself fails (Docker's DNS answers an unknown name with an error, also
  as the absolute `alertmanager.`), so Prometheus logs "Error refreshing DNS targets" every
  30s without the profile: harmless, documented, the smoke check prints the count.
- `examples/alertmanager/alertmanager.yml` (no secrets): grouped by `alertname` + `target`;
  `severity="critical"` to receiver `critical` (group_wait 10s, repeat 1h), the rest to
  `default` (30s, 12h); both webhooks to webhook-log with `send_resolved`. Inhibition: a
  certificate alert silences PulsewatchTargetDegraded of the same target (a certificate
  inside `warn_days` makes the check degraded too, so both fire today); VerySoon silences
  Soon and Down silences Degraded (they don't overlap with today's rules; kept so a changed
  rule still gives one alert per target).
- `internal/metrics/alertmanager_test.go` (5 tests): matchers select existing alerts and
  only use labels the alerts carry; each severity reaches one receiver and critical/warning
  different ones (a small route walker); receivers defined and used, webhooks only;
  `group_by`/`equal` labels on the alerts, an inhibit rule never silences itself or a more
  severe alert, never without `equal`; Compose: profile, pinned image, 127.0.0.1, config
  mount, webhook host in the profile, the default services without a profile, Prometheus's
  `dns_sd_configs` name/port and no static Alertmanager.
- `.github/scripts/alertmanager-test.sh` (CI `rules` job, Alertmanager 0.35.1 tarball checked
  against the release's sha256sums.txt): `amtool check-config`, `amtool config routes test`
  for every alert of rules.yml by its severity, and inhibition on a running Alertmanager fed
  by `amtool alert add` (7 alerts on 4 targets: 3 inhibited, the others, incl. another
  target's degraded alert, active).
- `.github/scripts/alertmanager-smoke.sh` (CI compose job): `off` after the default stack is
  up (Prometheus did DNS lookups, found no Alertmanager, 0 notification errors, 0 dropped); then `--profile alerts up -d --wait` before the screenshot, and `on` at the end:
  Prometheus found Alertmanager, the real PulsewatchTargetDown (`for: 5m`, rules unchanged)
  of "Closed port" is active in Alertmanager and webhook-log printed it on `critical`, no
  notification errors, no scrape alerts.
- README (commands, API and metrics, Running it, Development, Limits), CHANGELOG (new
  "Unreleased"), plan.

Verified:
- `go vet ./...`, `gofmt -l .` clean, `go test -count=1 ./...` all 11 packages pass, 156 top-level tests after merging main (Windows,
  Go 1.27.4).
- Alertmanager 0.35.1 for Windows (zip sha256 checked against the release's sha256sums.txt):
  `amtool check-config` passes; `alertmanager-test.sh` passes locally (all 7 alerts routed,
  3 inhibited, 4 active); promtool 3.1.0 `check config examples/prometheus.yml` passes.
- Local end-to-end without Docker: pulsewatch.exe (closed port target) + prometheus.exe 3.1.0
  (the repo's rules, a static Alertmanager since Windows has no Compose DNS) +
  alertmanager.exe with the example config (webhook URL pointed at 127.0.0.1) +
  webhook-log.py: PulsewatchTargetDown went pending, fired after 5 minutes, Alertmanager
  showed it on receiver `critical`, and webhook-log printed exactly
  `critical: FIRING PulsewatchTargetDown target=closed-port: Closed port is down` (the line the
  CI smoke greps for). A posted resolved payload printed `RESOLVED`; non-JSON got a 400.
- Mutation check: 25/25 killed (19 against the Go tests: severity typo, renamed target alert,
  `equal` label, undefined/merged receivers, `group_by` label, reversed inhibition, empty
  `equal`, webhook host, unused receiver, profile missing on either service or added to
  Prometheus, port on every interface, `latest` image, config mount, DNS name, port, static
  Alertmanager; 6 against `alertmanager-test.sh`: each inhibit rule removed or narrowed, the
  down rule without `equal`, the critical route matching warning, the critical route sending
  to default).
- workflow-guard (local checkout) on ci.yml: 0 findings.
- CI (run 48993920788) all 6 jobs green. compose: without the profile "2 DNS lookups, 2
  failed, no Alertmanager, 0 notification errors, 0 dropped"; with it Prometheus found
  Alertmanager, PulsewatchTargetDown for Closed port was active there and webhook-log printed
  `critical: FIRING PulsewatchTargetDown target=closed-port: Closed port is down` ("sent 1
  alert notifications, 0 errors"). rules: all 7 alerts routed (PulsewatchChecksStalled from
  #17 to `critical`), 3 inhibited, 4 active.

Not verified: Docker isn't installed here, so the Compose part (profile, DNS discovery with
and without the profile, delivery inside Compose) is checked only by CI. No real chat or
email receiver (Discord stays deferred by the owner).

Next steps:
1. Bind Prometheus to 127.0.0.1 in Compose (next step 2 below). If the DNS error line every
   30s without the profile bothers anyone: a longer `refresh_interval`, or an override file
   with its own `alerting:` instead of the profile.
2. Alertmanager template for nicer webhook/chat messages (summary + description + a link to
   the status page via `public_url`), once a real receiver is chosen.
3. PulsewatchChecksStalled (merged alongside, critical) is routed to `critical` and covered by
   the Go tests and `alertmanager-test.sh` as is; decide whether a stalled target should
   silence its own down/degraded alerts (their state is as old as its last check).

## 2026-12-12 (Friday sprint): alert when a target's checks stop

Why: next step 3. If a target's checks stopped while Pulsewatch kept running (a stuck
checker, a monitor that didn't come back after a reload), its series stayed at the last
value forever and no rule could notice: the target was silently unwatched.

Done:
- `/metrics`: `pulsewatch_last_check_timestamp_seconds{target}` (when the latest check
  finished: its start plus its duration, in Unix seconds with milliseconds) and
  `pulsewatch_check_interval_seconds{target}` (the configured interval, carried in
  `metrics.Target.Interval`). Like the other per-target series they appear with a target's
  first check; every finished check moves the timestamp, maintenance and failures included.
  A reload keeps a kept target's last check (resetting it would hide a stall) and takes its
  new interval; a removed target loses its series (so it can't look stalled forever).
- `examples/prometheus/rules.yml`: **PulsewatchChecksStalled** (critical, `for: 5m`):
  `time() - pulsewatch_last_check_timestamp_seconds > on(target) clamp_min(3 *
  pulsewatch_check_interval_seconds, 120)`, named via `group_left(name)` from `pulsewatch_up`.
  The threshold is documented in the rule: normal gaps are under 2 intervals (the loop waits
  an interval after each check, and a check ends within its timeout, which is shorter than
  the interval), plus waiting for `max_concurrent` and the 30 s scrape; at least 2 minutes for
  short intervals. A 1-minute target alerts 8 minutes after its last check, a 5-minute one
  after 20.
- `rules.test.yml`: 3 new promtool tests: 1-minute interval (exactly 3 intervals is not over:
  pending from 7m, firing at 12m not 11m, resolved by the next check, fires during
  maintenance, a target checked on time stays quiet); a removed target's series going stale
  resolves its firing alert; other intervals (10 s target held at the 2-minute floor, 5-minute
  target checked on time never alerts, a stuck 5-minute target fires at 31m not 30m, a reload
  that shortens the interval is only pending).
- Go tests: `TestLastCheckTimestamp` (value, every status counts, reload keeps / drops / adds),
  `TestWriteTo` and `TestSetTargetsKeepsTheCounters` extended, `TestReloadLeavesNoStaleLastCheck`
  through the real runner's `reload`, `TestStalledChecksUseTheTargetsInterval` (the rule
  compares with a multiple of the target's interval, its description names the same multiple,
  at least 2 intervals, a floor of at least two scrapes of `examples/prometheus.yml`). The
  dashboard and rule consistency tests pick the new metrics up from `/metrics` by themselves.
- Grafana: a *Since the last check* bar gauge (time since the latest check in intervals,
  green / orange from 2 / red from 3, as the alert).
- CI: `prometheus-smoke.sh` also fails if PulsewatchChecksStalled is pending or firing for the
  Compose stack, and checks every target has a last check within 3 intervals (the join works
  on real data).
- README (metrics, alert rules, dashboard, Limits), CHANGELOG: a new "Unreleased" section
  above the earlier one (which becomes v0.8.0).

Verified:
- `go vet ./...`, `gofmt -l .` clean, `go test -count=1 ./...` all 11 packages pass, 151
  top-level tests (148 before; Windows, Go 1.27.4), `go build` ok.
- promtool 3.1.0 for Windows (scratchpad, sha256 matches the release's sha256sums.txt):
  `check rules` (7 rules), `check config`, `test rules` pass.
- Mutation check: 20/20 killed (13 against the Go tests: start instead of end of the check,
  whole seconds, maintenance checks not counted, interval in ms, reload keeps the old interval,
  reload resets kept series, removed target kept, extra labels, interval not passed from the
  config, floor below two scrapes, 1 interval, description drift, metric renamed; 7 against
  the promtool tests: `>=` at the limit, no floor, a fixed 3-minute limit, 4 intervals, a
  3-minute floor, silenced by maintenance, `for: 4m`).
- workflow-guard (local checkout) on both workflows: 0 findings.

Not verified: the Compose smoke additions run only in CI (no Docker here). No real stall was
produced against a live Prometheus: the rule is checked by promtool and the metrics by Go.

Decisions: maintenance does not silence this alert, unlike the down and degraded ones:
checks go on during maintenance, so a stall then is still a Pulsewatch fault, and
`pulsewatch_maintenance` is only updated by checks, so a stall during a window would freeze it
at 1 and hide the stall for good. A target that never finishes its first check has no series
and isn't covered (checks always end at their timeout, so that needs a monitor that never
started; README Limits). No recording rule for the interval ratio (the rule stays readable
on its own).

Next steps (step 3 of the list below is done by this entry):
1. An "unwatched since start" signal: a per-target registration time, so a target that never
   gets its first check after a start or reload is caught too.
2. A Pulsewatch self-check endpoint (`/healthz` failing when any target is overdue), for
   setups without Prometheus, such as an outside uptime check.
3. Refresh docs/grafana-dashboard.png from the CI artifact so it shows the new panel (the
   CI viewport may need to be taller to include it).

## 2026-12-11 (Friday sprint): Prometheus alert rules

Why: next step 2. Compose scraped `/metrics` and Grafana showed it, but nothing alerted from
Prometheus: two commented, untested rules in `examples/prometheus.yml`. Plan:
docs/plans/2026-12-11-alert-rules.md.

Done:
- `examples/prometheus/rules.yml` (6 alerts, `severity` + `summary`/`description`):
  PulsewatchTargetDown (down 5m outside maintenance, critical), PulsewatchTargetDegraded
  (15m, warning), PulsewatchCertificateExpiresSoon (3–14 days, warning) and
  ...VerySoon (< 3 days or expired, critical; names from `pulsewatch_up` via
  `group_left(name)`), PulsewatchScrapeFailing (`up{job="pulsewatch"} == 0` 5m) and
  PulsewatchMissing (`absent(up{job="pulsewatch"})` 5m).
- `examples/prometheus/rules.test.yml`: promtool unit tests for each alert (before `for`,
  firing with exact labels/annotations, resolved; maintenance start and end; the 14 d and
  3 d boundaries to the minute).
- `examples/prometheus.yml`: `rule_files`, `evaluation_interval: 30s`; Compose mounts
  `examples/prometheus` next to the config.
- `internal/metrics/rules_test.go` (expression checks shared with `dashboard_test.go`):
  metrics, labels (matchers, `on`/`by`/`group_left`, `$labels.*`) and statuses written by
  `/metrics`; `up{job=...}` names the job in `prometheus.yml`; every alert complete and with
  a promtool test where it fires; `rule_files` and the Compose mount point at the file.
- CI: `rules` job (promtool 3.1.0 from the release tarball, sha256 from the release's
  `sha256sums.txt`: `check config` + `test rules`); the compose job runs
  `.github/scripts/prometheus-smoke.sh` (all rules loaded and healthy, PulsewatchTargetDown
  pending for the CI config's closed port, no scrape alerts).
- Dashboard: the State timeline's colour mode is `fixed`, so its legend lists the value
  mappings (Down / Degraded / Up / Maintenance) instead of the threshold ranges;
  `TestStateTimelineNamesStates` guards it.
- README (API and metrics, Running it, Development, Limits), CHANGELOG "Unreleased".

Verified:
- `go vet ./...`, `gofmt -l .` clean, `go test -count=1 ./...` all 11 packages pass, 148
  top-level tests after merging main (Windows, Go 1.27.4).
- promtool 3.1.0 for Windows (downloaded to the scratchpad, sha256 checked against the
  release's sha256sums.txt): `check config examples/prometheus.yml` and `test rules` pass.
- Mutation check: 25/25 killed (14 against the Go tests: renamed metric, label in `on`,
  job name, template label, severity, missing `for`, alert without a firing test,
  `rule_files` path, Compose mount, legend colour mode, state name, `group_left` label,
  duplicate alert, test file's `rule_files`; 11 against the promtool tests: maintenance
  ignored or inverted, `for` shortened (down, degraded), `<=` at 14 d and 3 d, the warning's
  lower bound, scrape alert inverted, `absent` without the job, name join dropped).
- workflow-guard (local checkout) on both workflows: 0 findings.
- CI (run 48819678489) all 6 jobs green: `rules` (promtool check config + test rules), compose
  ("Prometheus loaded all 6 alert rules", "every rule evaluates; PulsewatchTargetDown is
  pending for Closed port", all 10 dashboard queries return data). The CI screenshot (now
  docs/grafana-dashboard.png) shows the State legend as "Down / Up" in red and green, with
  the blocks still coloured: the legend lists the states that occur in the shown range.

Not verified: no Alertmanager anywhere (Compose has none on purpose), so no alert was
delivered; the rules were not run against a long-lived real Prometheus beyond the CI stack.

Decisions: the down alert waits 5 minutes rather than using `pulsewatch_incident_open`
(that one has no name label and stays 1 through maintenance once open); warning and critical
certificate alerts don't overlap, so no Alertmanager inhibition is needed; promtool from the
checksum-verified release tarball rather than a Docker image (no digest to keep in step).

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

1. Deferred by the owner (2026-12-11: the `DISCORD_WEBHOOK_URL` secret isn't needed yet;
   don't ask for it): a Discord (or email) alert from the Actions run, then one real email
   through a provider to check delivery.
2. ~~Grafana dashboard~~, ~~Prometheus alert rules~~ (done 2026-12-11), ~~optional
   Alertmanager in Compose~~ (done 2026-12-12). Next: bind Prometheus to 127.0.0.1 in
   Compose like Grafana and Alertmanager (today :9090 is open on every interface, without
   authentication).
3. ~~State legend names~~ (done 2026-12-11), ~~last-check gauge and PulsewatchChecksStalled~~
   (done 2026-12-12). Next: see the 2026-12-12 entries' next steps (an "unwatched since start"
   signal, Alertmanager message templates).
