#!/usr/bin/env bash
# Tests examples/alertmanager/alertmanager.yml with the Alertmanager release itself:
#   .github/scripts/alertmanager-test.sh <directory with alertmanager and amtool>
# 1. amtool check-config.
# 2. Each alert of examples/prometheus/rules.yml is routed by its severity: critical to the
#    "critical" receiver, the rest to "default" (amtool config routes test).
# 3. Inhibition, on a running Alertmanager fed with alerts by amtool: a certificate alert
#    silences the degraded alert of its target, the critical certificate alert the warning
#    one, a down target its degraded alert, and none of them another target's alert.
# The webhook receiver isn't running here, so Alertmanager logs failed deliveries; that's fine.
set -euo pipefail

bin=${1:?usage: $0 <directory with alertmanager and amtool>}
config=examples/alertmanager/alertmanager.yml
rules=examples/prometheus/rules.yml
port=19093
url=http://127.0.0.1:$port

"$bin/amtool" check-config "$config"

# alert: and severity: lines of the rules, in order: "<alert> <severity>" per alert.
pairs=$(awk '/^ *- alert: / { a = $3 } /^ *severity: / && a { print a, $2; a = "" }' "$rules")
[ "$(wc -l <<<"$pairs")" -eq "$(grep -c '^ *- alert: ' "$rules")" ] || { echo "can't read the severities of $rules"; exit 1; }
while read -r alert severity; do
  want=default
  [ "$severity" = critical ] && want=critical
  "$bin/amtool" config routes test --config.file="$config" --verify.receivers="$want" \
    alertname="$alert" severity="$severity" target=t >/dev/null \
    || { echo "$alert ($severity) isn't routed to $want"; exit 1; }
  echo "$alert ($severity) -> $want"
done <<<"$pairs"

data=$(mktemp -d)
"$bin/alertmanager" --config.file="$config" --storage.path="$data" \
  --web.listen-address="127.0.0.1:$port" --cluster.listen-address= >"$data/log" 2>&1 &
am=$!
trap 'kill $am 2>/dev/null || true' EXIT
for _ in $(seq 1 30); do curl -fsS "$url/-/ready" >/dev/null 2>&1 && break; sleep 1; done
curl -fsS "$url/-/ready" >/dev/null || { cat "$data/log"; exit 1; }

add() { "$bin/amtool" alert add --alertmanager.url="$url" "$@"; }
add alertname=PulsewatchCertificateExpiresSoon severity=warning target=cert
add alertname=PulsewatchTargetDegraded severity=warning target=cert
add alertname=PulsewatchCertificateExpiresVerySoon severity=critical target=expiring
add alertname=PulsewatchCertificateExpiresSoon severity=warning target=expiring
add alertname=PulsewatchTargetDown severity=critical target=down
add alertname=PulsewatchTargetDegraded severity=warning target=down
add alertname=PulsewatchTargetDegraded severity=warning target=slow

# count <query args>: how many alerts match (amtool hides inhibited ones unless --inhibited).
count() { "$bin/amtool" alert query --alertmanager.url="$url" -o simple "$@" | tail -n +2 | grep -c . || true; }
# state <alertname> <target>: inhibited, active or missing.
state() {
  if [ "$(count "alertname=$1" "target=$2")" -eq 1 ]; then echo active
  elif [ "$(count --inhibited "alertname=$1" "target=$2")" -eq 1 ]; then echo inhibited
  else echo missing; fi
}
expect() {
  local got
  # The inhibitor sees new alerts shortly after they arrive.
  for _ in $(seq 1 20); do
    got=$(state "$1" "$2")
    [ "$got" = "$3" ] && break
    sleep 0.5
  done
  [ "$got" = "$3" ] || { echo "$1 for $2 is $got, want $3"; cat "$data/log"; exit 1; }
  echo "$1 for $2: $3"
}
expect PulsewatchTargetDegraded cert inhibited
expect PulsewatchCertificateExpiresSoon cert active
expect PulsewatchCertificateExpiresSoon expiring inhibited
expect PulsewatchCertificateExpiresVerySoon expiring active
expect PulsewatchTargetDegraded down inhibited
expect PulsewatchTargetDown down active
expect PulsewatchTargetDegraded slow active
