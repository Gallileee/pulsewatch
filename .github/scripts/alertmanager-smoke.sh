#!/usr/bin/env bash
# Checks the Compose stack's Prometheus with and without the "alerts" profile:
#   alertmanager-smoke.sh off   plain `docker compose up`: Prometheus looked Alertmanager up,
#                               found none, and a firing alert is no error: there's nowhere to
#                               send it.
#                               (The lookups themselves fail: Docker's DNS answers the unknown
#                               name with errors, which Prometheus logs at each lookup.)
#   alertmanager-smoke.sh on    after `docker compose --profile alerts up`: Prometheus found
#                               Alertmanager, the CI config's "Closed port" target's real
#                               PulsewatchTargetDown reached it and was delivered to
#                               the "critical" receiver: printed by webhook-log, and as an
#                               email that Mailpit received, with exactly the expected subject
#                               and body (description, status page and runbook links). Then
#                               the port is opened, and the resolved email has to arrive too.
#                               Self (Pulsewatch's own /healthz) never failed a check.
#   alertmanager-smoke.sh broken  after "on": with the mail server stopped, an alert that can't be
#                               emailed makes PulsewatchNotificationsFailing arrive at the
#                               webhook, and the "Alert delivery" target of
#                               examples/pulsewatch.yaml goes down; both alerts are emailed once
#                               the mail server is back. With Alertmanager stopped,
#                               PulsewatchAlertmanagerDown fires in Prometheus.
set -euo pipefail

prometheus=http://localhost:9090
alertmanager=http://localhost:9093
mailpit=http://localhost:8025
compose=(docker compose -f docker-compose.yml -f .github/ci/docker-compose.ci.yml --profile alerts)

# metric <name>: the sum of a metric of Prometheus's own /metrics (0 if it has no series).
metric() {
  curl -fsS "$prometheus/metrics" | awk -v m="$1" '$1 == m || index($1, m "{") == 1 { s += $2 } END { print s + 0 }'
}
alertmanagers() { curl -fsS "$prometheus/api/v1/alertmanagers" | jq '.data.activeAlertmanagers | length'; }

# wait_for <condition> <what>: polls until $deadline (seconds of this script).
wait_for() {
  until eval "$1"; do
    if [ "$SECONDS" -ge "$deadline" ]; then
      echo "timed out waiting for: $2"
      echo "Prometheus alertmanagers: $(curl -fsS "$prometheus/api/v1/alertmanagers")"
      echo "Prometheus alerts: $(curl -fsS "$prometheus/api/v1/alerts")"
      echo "Alertmanager alerts: $(curl -fsS "$alertmanager/api/v2/alerts" || true)"
      echo "Inbox: $(curl -fsS "$mailpit/api/v1/messages" | jq -c '[.messages[] | {Created, Subject, To}]' || true)"
      "${compose[@]}" logs alertmanager webhook-log mailpit
      exit 1
    fi
    sleep 2
  done
  echo "ok: $2"
}
# email_id <subject>: the ID of the newest email with exactly this subject, if there is one.
email_id() {
  curl -fsS "$mailpit/api/v1/messages?limit=200" | jq -r --arg s "$1" 'first(.messages[] | select(.Subject == $s) | .ID) // empty'
}
# check_email <subject>: waits for that email and compares it with the text on stdin: sender,
# recipient and the plain text, each time in it replaced by <time>. It must have no HTML.
check_email() {
  local subject=$1 want got
  want=$(cat)
  wait_for '[ -n "$(email_id "'"$subject"'")" ]' "email in the inbox: $subject"
  got=$(curl -fsS "$mailpit/api/v1/message/$(email_id "$subject")" | jq -r '
    "From: \(.From.Address)", "To: \([.To[].Address] | join(", "))", "HTML: \(.HTML | length) bytes", "",
    (.Text | gsub("\r"; "") | gsub("[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2} UTC"; "<time>") | rtrimstr("\n"))')
  if [ "$got" != "$want" ]; then
    echo "the email \"$subject\" isn't as expected:"
    diff <(printf '%s\n' "$want") <(printf '%s\n' "$got") || true
    exit 1
  fi
  printf 'ok: its text is as expected:\n%s\n' "$got"
}
# delivery <up|down>: the "Alert delivery" target, commented out in examples/pulsewatch.yaml,
# checked once by the Pulsewatch image in Pulsewatch's own network.
delivery() {
  local container image want=0 got
  [ "$1" = up ] || want=1
  { echo 'targets:'; sed -n '/^  # - name: Alert delivery$/,$ s/^  # /  /p' examples/pulsewatch.yaml; } >.github/ci/alert-delivery.yaml
  container=$("${compose[@]}" ps -q pulsewatch)
  image=$(docker inspect -f '{{.Config.Image}}' "$container")
  got=$(docker run --rm --network "container:$container" \
    -v "$PWD/.github/ci/alert-delivery.yaml:/etc/pulsewatch/pulsewatch.yaml:ro" "$image" \
    -config /etc/pulsewatch/pulsewatch.yaml -once 2>&1)
  grep -q "msg=\"checked every target once\" targets=1 down=$want " <<<"$got" || { echo "Alert delivery isn't $1: $got"; exit 1; }
  echo "ok: the Alert delivery target is $1"
}

case "${1:-}" in
off)
  # An alert that fires is what Prometheus would send (its `for` is 20s in CI).
  deadline=$((SECONDS + 120))
  wait_for 'curl -fsS "$prometheus/api/v1/alerts" | jq -e '"'"'any(.data.alerts[]; .labels.alertname == "PulsewatchTargetDown" and .state == "firing")'"'"' >/dev/null' \
    "PulsewatchTargetDown fires in Prometheus"
  lookups=$(metric prometheus_sd_dns_lookups_total)
  [ "$lookups" -gt 0 ] || { echo "Prometheus made no DNS lookup for Alertmanager"; exit 1; }
  [ "$(alertmanagers)" -eq 0 ] || { echo "Prometheus has an Alertmanager without the profile"; exit 1; }
  failures=$(metric prometheus_sd_dns_lookup_failures_total)
  errors=$(metric prometheus_notifications_errors_total)
  dropped=$(metric prometheus_notifications_dropped_total)
  echo "without the alerts profile: $lookups DNS lookups, $failures failed, no Alertmanager, $errors notification errors, $dropped dropped"
  # (Prometheus counts an alert without an Alertmanager as dropped, not as an error.)
  [ "$errors" -eq 0 ] || exit 1
  # Nor is a missing Alertmanager an alert: its scrape job has no target.
  if curl -fsS "$prometheus/api/v1/alerts" | jq -e 'any(.data.alerts[]; .labels.alertname | test("^Pulsewatch(NotificationsFailing|AlertmanagerDown)$"))' >/dev/null; then
    echo "an alert about an Alertmanager that was never there"
    exit 1
  fi
  ;;
on)
  # The alert fires already: Prometheus looks the name up again within 5s and sends it at the
  # next evaluation, then group_wait (10s).
  deadline=$((SECONDS + 180))
  wait_for '[ "$(alertmanagers)" -eq 1 ]' "Prometheus found Alertmanager"
  wait_for 'curl -fsS "$alertmanager/api/v2/alerts" | jq -e '"'"'any(.[]; .labels.alertname == "PulsewatchTargetDown" and .labels.name == "Closed port" and .status.state == "active")'"'"' >/dev/null' \
    "PulsewatchTargetDown for Closed port is active in Alertmanager"
  wait_for '"${compose[@]}" logs --no-log-prefix webhook-log | grep -q "^critical: FIRING PulsewatchTargetDown target=.*: Closed port is down$"' \
    "webhook-log got PulsewatchTargetDown for Closed port on the critical receiver"
  # The alert carries the description and the link to the target on the status page
  # (status_page annotation, from the external label in prometheus.yml), and the link to its
  # runbook section (runbook_url).
  wait_for '"${compose[@]}" logs --no-log-prefix webhook-log | grep -q "^  The latest checks of Closed port (target closed-port, http) have failed for 5 minutes"' \
    "webhook-log printed the description"
  wait_for '"${compose[@]}" logs --no-log-prefix webhook-log | grep -qx "  status page: http://localhost:8080#target-closed-port"' \
    "webhook-log printed the status page link"
  wait_for '"${compose[@]}" logs --no-log-prefix webhook-log | grep -qx "  runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchtargetdown"' \
    "webhook-log printed the runbook link"
  check_email "FIRING (critical): Closed port is down" <<'EOT'
From: pulsewatch@example.com
To: oncall@example.com
HTML: 0 bytes

FIRING (critical): Closed port is down
Target: Closed port (closed-port)
Since <time>
The latest checks of Closed port (target closed-port, http) have failed for 5 minutes, outside any maintenance window.
Status page: http://localhost:8080#target-closed-port
Runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchtargetdown
EOT

  # Something answers on the closed port now: webhook-log.py on port 9 of Pulsewatch's own
  # network. Next check (10s), scrape and rule evaluation (5s each), then group_interval (10s).
  image=$(docker inspect -f '{{.Config.Image}}' "$("${compose[@]}" ps -q webhook-log)")
  opened=$(docker run -d --network "container:$("${compose[@]}" ps -q pulsewatch)" \
    -v "$PWD/examples/alertmanager/webhook-log.py:/webhook-log.py:ro" "$image" python /webhook-log.py 9)
  trap 'docker rm -f "$opened" >/dev/null' EXIT
  deadline=$((SECONDS + 180))
  check_email "RESOLVED (critical): Closed port is down" <<'EOT'
From: pulsewatch@example.com
To: oncall@example.com
HTML: 0 bytes

RESOLVED (critical): Closed port is down
Target: Closed port (closed-port)
From <time> to <time>
The latest checks of Closed port (target closed-port, http) have failed for 5 minutes, outside any maintenance window.
Status page: http://localhost:8080#target-closed-port
Runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchtargetdown
EOT

  # Pulsewatch logs every check that isn't up. Its web server listens before the first check, so
  # not even the first one of its own /healthz may fail.
  if "${compose[@]}" logs --no-log-prefix pulsewatch | grep 'msg=check target=self '; then
    echo "a check of Pulsewatch's own /healthz failed"
    exit 1
  fi
  echo "ok: Self never failed a check"
  "${compose[@]}" logs --no-log-prefix webhook-log
  # Prometheus scrapes Alertmanager, and no notification failed.
  delivery up
  sent=$(metric prometheus_notifications_sent_total)
  errors=$(metric prometheus_notifications_errors_total)
  echo "Prometheus sent $sent alert notifications, $errors errors"
  [ "$errors" -eq 0 ] || exit 1
  # Pulsewatch and Alertmanager are scraped and every notification arrived, so none of the
  # alerts about those reached Alertmanager.
  if curl -fsS "$alertmanager/api/v2/alerts" | jq -e 'any(.[]; .labels.alertname | test("^Pulsewatch(ScrapeFailing|Missing|NotificationsFailing|AlertmanagerDown)$"))' >/dev/null; then
    echo "unexpected scrape or delivery alert in Alertmanager"
    exit 1
  fi
  ;;
broken)
  # Any alert will do; this one is new, so Alertmanager emails it at once (after group_wait).
  deadline=$((SECONDS + 180))
  "${compose[@]}" stop -t 1 mailpit
  curl -fsS -H 'Content-Type: application/json' "$alertmanager/api/v2/alerts" \
    -d '[{"labels": {"alertname": "SmokeTest", "severity": "critical"}, "annotations": {"summary": "Sent while the mail server is off"}}]'
  wait_for '"${compose[@]}" logs --no-log-prefix webhook-log | grep -q "^critical: FIRING PulsewatchNotificationsFailing: Alertmanager can.t deliver alerts by email$"' \
    "the webhook got PulsewatchNotificationsFailing for email"
  delivery down
  # The mail server is back: what is still firing arrives, the undelivered alert included.
  "${compose[@]}" start mailpit
  wait_for '[ -n "$(email_id "FIRING (critical): Sent while the mail server is off")" ]' "the undelivered alert is in the inbox"
  subject="FIRING (critical): Alertmanager can't deliver alerts by email"
  wait_for '[ -n "$(email_id "$subject")" ]' "so is PulsewatchNotificationsFailing"

  deadline=$((SECONDS + 180))
  "${compose[@]}" stop -t 1 alertmanager
  wait_for 'curl -fsS "$prometheus/api/v1/alerts" | jq -e '"'"'any(.data.alerts[]; .labels.alertname == "PulsewatchAlertmanagerDown" and .state == "firing")'"'"' >/dev/null' \
    "PulsewatchAlertmanagerDown fires in Prometheus"
  "${compose[@]}" start alertmanager
  ;;
*)
  echo "usage: $0 off|on|broken" >&2
  exit 2
  ;;
esac
