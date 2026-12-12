# Plan: optional Alertmanager in the Compose example (2026-12-12)

Why: the Prometheus alert rules (2026-12-11-alert-rules.md) go nowhere: Compose starts no
Alertmanager, so a firing rule is only visible on Prometheus's /alerts page. The owner wants
the rules routable without a chat service secret (Discord is deferred).

## Acceptance criteria

1. `docker compose --profile alerts up` also starts Alertmanager (pinned image, on
   127.0.0.1:9093 only) and a small webhook receiver that prints every notification it gets
   to its log; `docker compose up` without the profile starts the same stack as before.
2. `examples/prometheus.yml` sends alerts to the Compose Alertmanager without breaking the
   default stack: it finds Alertmanager by DNS (`dns_sd_configs`), so with the profile off the
   name doesn't resolve, the list of Alertmanagers is empty and Prometheus sends nothing (no
   notification errors; CI showed it logs the failed lookup every 30s), and with the profile on
   it is found within the refresh interval.
3. `examples/alertmanager/alertmanager.yml`, no secrets: alerts grouped by alert and target;
   critical alerts to a `critical` receiver (sooner, repeated hourly), the rest to `default`;
   both are webhooks to the receiver, which logs which receiver got what. Inhibition:
   a certificate alert silences the degraded alert of the same target (a certificate inside
   `warn_days` also makes the target degraded), the critical certificate alert the warning
   one and a down target its degraded alert (neither overlaps with today's rules; they keep
   one alert per target if the rules are changed).
4. Checks: `amtool check-config`; routing and inhibition tested against a running
   Alertmanager from the same checksum-pinned release (`amtool config routes test`, alerts
   posted with `amtool alert add`, `amtool alert query --inhibited`). A Go test keeps the
   config in step with the rules (matchers name existing alerts and severities, every
   severity reaches its own receiver, `equal`/`group_by` labels are on the alerts, a source
   alert is never less severe than its target) and with Compose (profile, 127.0.0.1, config
   mount, webhook host, Prometheus's `dns_sd_configs` name and port).
5. CI compose job: with the profile off Prometheus has no Alertmanager and no notification
   errors or drops; then the profile is started and the real PulsewatchTargetDown of the CI
   config's "Closed port" target (the rule unchanged, `for: 5m`) reaches Alertmanager and is
   delivered to the `critical` receiver.
6. README, CHANGELOG (new "Unreleased"), PROGRESS.

Out of scope: Discord/Slack/email receivers (the owner's choice, needs secrets), Alertmanager
clustering, Grafana alerting.
