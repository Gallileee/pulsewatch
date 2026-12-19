#!/usr/bin/env bash
# Checks the Compose stack's Prometheus with and without the "alerts" profile:
#   alertmanager-smoke.sh off   plain `docker compose up`: Prometheus looked Alertmanager up,
#                               found none, and neither failed nor dropped a notification.
#                               (The lookups themselves fail: Docker's DNS answers the unknown
#                               name with errors, which Prometheus logs every 30s.)
#   alertmanager-smoke.sh on    after `docker compose --profile alerts up`: Prometheus found
#                               Alertmanager, the CI config's "Closed port" target's real
#                               PulsewatchTargetDown (for: 5m) reached it and was delivered to
#                               the "critical" receiver, printed by webhook-log with its
#                               description and its links to the status page and the runbook.
set -euo pipefail

prometheus=http://localhost:9090
alertmanager=http://localhost:9093
compose=(docker compose -f docker-compose.yml -f .github/ci/docker-compose.ci.yml --profile alerts)

# metric <name>: the sum of a metric of Prometheus's own /metrics (0 if it has no series).
metric() {
  curl -fsS "$prometheus/metrics" | awk -v m="$1" '$1 == m || index($1, m "{") == 1 { s += $2 } END { print s + 0 }'
}
alertmanagers() { curl -fsS "$prometheus/api/v1/alertmanagers" | jq '.data.activeAlertmanagers | length'; }

case "${1:-}" in
off)
  # DNS service discovery runs at start-up and every 30s.
  lookups=$(metric prometheus_sd_dns_lookups_total)
  [ "$lookups" -gt 0 ] || { echo "Prometheus made no DNS lookup for Alertmanager"; exit 1; }
  [ "$(alertmanagers)" -eq 0 ] || { echo "Prometheus has an Alertmanager without the profile"; exit 1; }
  failures=$(metric prometheus_sd_dns_lookup_failures_total)
  errors=$(metric prometheus_notifications_errors_total)
  dropped=$(metric prometheus_notifications_dropped_total)
  echo "without the alerts profile: $lookups DNS lookups, $failures failed, no Alertmanager, $errors notification errors, $dropped dropped"
  [ "$errors" -eq 0 ] && [ "$dropped" -eq 0 ] || exit 1
  ;;
on)
  # Up to 30s until Prometheus looks the name up again, then 5 minutes of `for` from the time
  # the rule went pending (about a minute after the stack started), then group_wait.
  deadline=$((SECONDS + 480))
  wait_for() {
    until eval "$1"; do
      if [ "$SECONDS" -ge "$deadline" ]; then
        echo "timed out waiting for: $2"
        echo "Prometheus alertmanagers: $(curl -fsS "$prometheus/api/v1/alertmanagers")"
        echo "Prometheus alerts: $(curl -fsS "$prometheus/api/v1/alerts")"
        echo "Alertmanager alerts: $(curl -fsS "$alertmanager/api/v2/alerts" || true)"
        "${compose[@]}" logs alertmanager webhook-log
        exit 1
      fi
      sleep 10
    done
    echo "ok: $2"
  }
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
  "${compose[@]}" logs --no-log-prefix webhook-log
  sent=$(metric prometheus_notifications_sent_total)
  errors=$(metric prometheus_notifications_errors_total)
  echo "Prometheus sent $sent alert notifications, $errors errors"
  [ "$errors" -eq 0 ] || exit 1
  # Pulsewatch is scraped, so the scrape alerts never reach Alertmanager.
  if curl -fsS "$alertmanager/api/v2/alerts" | jq -e 'any(.[]; .labels.alertname | test("^Pulsewatch(ScrapeFailing|Missing)$"))' >/dev/null; then
    echo "unexpected scrape alert in Alertmanager"
    exit 1
  fi
  ;;
*)
  echo "usage: $0 off|on" >&2
  exit 2
  ;;
esac
