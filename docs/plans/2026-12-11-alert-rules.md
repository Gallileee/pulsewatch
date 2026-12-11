# Plan: Prometheus alert rules for the metrics (2026-12-11)

Why: PROGRESS next step 2. Compose scrapes `/metrics` and Grafana shows it, but nothing
alerts from Prometheus: the only rules were two commented lines in `examples/prometheus.yml`,
untested. Anyone running Pulsewatch next to an existing Prometheus/Alertmanager wants rules
they can drop in, and a check that they still match the metrics after a rename.

## Acceptance criteria

1. `examples/prometheus/rules.yml`, one group, alerts with a `severity` label and
   `summary` / `description` annotations naming the target:
   - **PulsewatchTargetDown** (critical): `pulsewatch_up == 0` for 5 minutes, not while the
     target is in a maintenance window.
   - **PulsewatchTargetDegraded** (warning): `pulsewatch_degraded == 1` for 15 minutes, not
     during maintenance.
   - **PulsewatchCertificateExpiresSoon** (warning): a certificate expires in less than 14
     days (and at least 3).
   - **PulsewatchCertificateExpiresVerySoon** (critical): less than 3 days (or expired).
   - **PulsewatchScrapeFailing** (critical): `up{job="pulsewatch"} == 0` for 5 minutes.
   - **PulsewatchMissing** (critical): no `up{job="pulsewatch"}` series at all for 5 minutes
     (the scrape job is gone or renamed).
2. `examples/prometheus/rules.test.yml`: `promtool test rules` unit tests for each alert:
   fires after its `for`, not before, not during maintenance, and resolves; certificate
   boundaries at 14 and 3 days.
3. `examples/prometheus.yml` loads the rules (`rule_files`), and the Compose Prometheus
   mounts them; `promtool check config` passes.
4. CI: a job that downloads a pinned promtool (checksum from the release's sha256sums.txt)
   and runs `promtool check config`, `check rules` and `test rules`. The compose job checks
   that the running Prometheus loaded the rules with no errors and that the CI config's
   closed port target makes PulsewatchTargetDown pending or firing. workflow-guard stays at
   0 findings.
5. A Go test fails when a rule uses a metric, label or status `/metrics` doesn't write, when
   `up{job=...}` names another job than `examples/prometheus.yml`, when an alert has no
   severity / summary or no unit test, or when `rule_files` doesn't point at the file.
6. Dashboard nit: the State timeline legend shows Down / Degraded / Up / Maintenance instead
   of "<1 / 1+ / 2+ / 3+", with the same colours (checked on the CI screenshot). If that
   can't be done without losing the colours, leave it as a next step.
7. README, CHANGELOG (Unreleased), PROGRESS (Discord step marked deferred by the owner).

Out of scope: Alertmanager in Compose (where alerts go is the user's choice; Pulsewatch
already alerts by itself), Grafana alerting, recording rules.

## Tasks

1. Test first: `internal/metrics/rules_test.go`, sharing the expression checks with
   `dashboard_test.go`.
2. `examples/prometheus/rules.yml` + `rules.test.yml`; run them with promtool 3.1.0 (same
   version as the Compose image), downloaded into the scratchpad and checked against
   sha256sums.txt.
3. `examples/prometheus.yml` (`rule_files`, `evaluation_interval`), `docker-compose.yml`
   mount.
4. CI: `rules` job, compose job checks.
5. Dashboard legend: colour mode `fixed` so the legend lists the value mappings (text and
   colour) instead of the threshold steps.
6. Docs; checks; mutation check of the Go test and the promtool tests.
