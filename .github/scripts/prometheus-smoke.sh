#!/usr/bin/env bash
# Checks the Compose stack's Prometheus: it loaded the alert rules from examples/prometheus
# without errors, and the CI config's target on a closed port makes PulsewatchTargetDown
# pending (it fires after 5 minutes) while Pulsewatch itself is scraped fine and every target's
# checks keep coming.
set -euo pipefail

prometheus=http://localhost:9090
rules=examples/prometheus/rules.yml

want=$(grep -c '^ *- alert: ' "$rules")
loaded=$(curl -fsS "$prometheus/api/v1/rules?type=alert" | jq '[.data.groups[].rules[]] | length')
[ "$loaded" -eq "$want" ] || { echo "Prometheus loaded $loaded alert rules, $rules has $want"; exit 1; }
echo "Prometheus loaded all $loaded alert rules"

# Rules are evaluated every 30s; a rule's health is "unknown" until its first evaluation.
deadline=$((SECONDS + 180))
while :; do
  alerts=$(curl -fsS "$prometheus/api/v1/alerts")
  bad=$(curl -fsS "$prometheus/api/v1/rules?type=alert" | jq -r '.data.groups[].rules[] | select(.health != "ok") | "\(.name): \(.health) \(.lastError // "")"')
  down=$(jq '[.data.alerts[] | select(.labels.alertname == "PulsewatchTargetDown" and .labels.name == "Closed port")] | length' <<<"$alerts")
  [ -z "$bad" ] && [ "$down" -gt 0 ] && break
  if [ "$SECONDS" -ge "$deadline" ]; then
    echo "rules not ok: ${bad:-none}"
    echo "alerts: $alerts"
    exit 1
  fi
  sleep 10
done
echo "every rule evaluates; PulsewatchTargetDown is $(jq -r '[.data.alerts[] | select(.labels.alertname == "PulsewatchTargetDown")][0].state' <<<"$alerts") for Closed port"

# Pulsewatch is scraped and checks every target, so the alerts about Prometheus not reaching
# it, or about checks that stopped, stay quiet.
if jq -e '.data.alerts[] | select(.labels.alertname | test("^Pulsewatch(ScrapeFailing|Missing|ChecksStalled)$"))' <<<"$alerts" >/dev/null; then
  echo "unexpected: $alerts"
  exit 1
fi

# PulsewatchChecksStalled joins the last check with the interval: every checked target has both.
targets=$(curl -fsS "$prometheus/api/v1/query" --data-urlencode 'query=count(pulsewatch_up)' | jq -r '.data.result[0].value[1]')
joined=$(curl -fsS "$prometheus/api/v1/query" \
  --data-urlencode 'query=count((time() - pulsewatch_last_check_timestamp_seconds) / on(target) pulsewatch_check_interval_seconds < 3)' |
  jq -r '.data.result[0].value[1] // 0')
[ "$joined" = "$targets" ] || { echo "$joined of $targets targets checked within 3 intervals"; exit 1; }
echo "all $targets targets were checked within their last 3 intervals"
