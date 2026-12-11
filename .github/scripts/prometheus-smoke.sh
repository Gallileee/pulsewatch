#!/usr/bin/env bash
# Checks the Compose stack's Prometheus: it loaded the alert rules from examples/prometheus
# without errors, and the CI config's target on a closed port makes PulsewatchTargetDown
# pending (it fires after 5 minutes) while Pulsewatch itself is scraped fine.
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

# Pulsewatch is scraped, so the alerts about Prometheus not reaching it stay quiet.
if jq -e '.data.alerts[] | select(.labels.alertname | test("^Pulsewatch(ScrapeFailing|Missing)$"))' <<<"$alerts" >/dev/null; then
  echo "unexpected: $alerts"
  exit 1
fi
