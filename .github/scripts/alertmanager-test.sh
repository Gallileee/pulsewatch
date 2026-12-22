#!/usr/bin/env bash
# Tests examples/alertmanager/alertmanager.yml with the Alertmanager release itself:
#   .github/scripts/alertmanager-test.sh <directory with alertmanager and amtool>
# 1. amtool check-config, also with the commented-out examples enabled: your own mail server
#    (global) and the chat receiver.
# 2. The message templates (templates/pulsewatch.tmpl), rendered by amtool for the sample
#    notifications in examples/alertmanager/testdata: exactly the expected text, with the
#    status page and runbook links.
# 3. webhook-log.py prints exactly the expected lines for the same notifications.
# 4. Each alert of examples/prometheus/rules.yml is routed by its severity: critical to the
#    "critical" receiver, the rest to "default" (amtool config routes test).
# 5. Inhibition, on a running Alertmanager fed with alerts by amtool: a certificate alert
#    silences the degraded alert of its target, the critical certificate alert the warning
#    one, a down target its degraded alert, stalled checks the down and degraded alerts, and
#    none of them another target's alert.
# The webhook receiver and Mailpit aren't running here, so Alertmanager logs failed deliveries; that's fine.
# Python 3 for webhook-log.py: $PYTHON, python3 by default.
set -euo pipefail

bin=${1:?usage: $0 <directory with alertmanager and amtool>}
python=${PYTHON:-python3}
config=examples/alertmanager/alertmanager.yml
rules=examples/prometheus/rules.yml
testdata=examples/alertmanager/testdata
port=19093
url=http://127.0.0.1:$port

"$bin/amtool" check-config "$config"

# The examples, uncommented, in a copy of the directory (templates: is relative).
example=$(mktemp -d)
trap 'rm -rf "$example"' EXIT
cp -R examples/alertmanager/. "$example"
sed -i -e '/^  # - name: chat$/,/^  #       message: / s/^  # /  /' \
  -e '/^  smtp_/d' -e 's/^  # smtp_/  smtp_/' "$example/alertmanager.yml"
grep -q '^  - name: chat$' "$example/alertmanager.yml" && grep -q '^        message: ' "$example/alertmanager.yml" \
  || { echo "can't find the example receiver in $config"; exit 1; }
grep -q '^  smtp_auth_password_file: ' "$example/alertmanager.yml" && ! grep -q mailpit:1025 "$example/alertmanager.yml" \
  || { echo "can't find the example mail server in $config"; exit 1; }
"$bin/amtool" check-config "$example/alertmanager.yml" | tee "$example/check"
grep -q ' - 3 receivers' "$example/check" || { echo "the example receiver wasn't loaded"; exit 1; }

# expect_text <what> <command...>: the command prints exactly the text on stdin.
expect_text() {
  local what=$1 got want
  shift
  got=$("$@")
  want=$(cat)
  if [ "$got" != "$want" ]; then
    echo "$what:"
    diff <(printf '%s\n' "$want") <(printf '%s\n' "$got") || true
    exit 1
  fi
  echo "ok: $what"
}
render() {
  "$bin/amtool" template render --template.glob='examples/alertmanager/templates/*.tmpl' \
    --template.text="{{ template \"pulsewatch.$1\" . }}" --template.data="$testdata/$2.json"
}
expect_text "title, firing" render title firing <<'EOF'
FIRING (critical): Closed port is down
EOF
expect_text "body, firing" render body firing <<'EOF'
FIRING (critical): Closed port is down
Target: Closed port (closed-port)
Since 2026-12-12 09:55 UTC
The latest checks of Closed port (target closed-port, tcp) have failed for 5 minutes, outside any maintenance window.
Status page: http://localhost:8080#target-closed-port
Runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchtargetdown
EOF
expect_text "title, resolved" render title resolved <<'EOF'
RESOLVED (critical): Closed port is down
EOF
expect_text "body, resolved" render body resolved <<'EOF'
RESOLVED (critical): Closed port is down
Target: Closed port (closed-port)
From 2026-12-12 09:55 UTC to 2026-12-12 10:41 UTC
The latest checks of Closed port (target closed-port, tcp) have failed for 5 minutes, outside any maintenance window.
Status page: http://localhost:8080#target-closed-port
Runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchtargetdown
EOF
# Two alerts without a target or a link, one firing, one resolved, different summaries.
expect_text "title, two scrape alerts" render title scrape <<'EOF'
FIRING (critical): PulsewatchScrapeFailing, 2 alerts
EOF
expect_text "body, two scrape alerts" render body scrape <<'EOF'
FIRING (critical): Prometheus can't scrape Pulsewatch at pulsewatch-a:8080
Since 2026-12-12 08:00 UTC
The scrape of pulsewatch-a:8080 (job pulsewatch) has failed for 5 minutes: Pulsewatch is down or unreachable, so its targets aren't watched.
Runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchscrapefailing

RESOLVED (critical): Prometheus can't scrape Pulsewatch at pulsewatch-b:8080
From 2026-12-12 08:00 UTC to 2026-12-12 08:20 UTC
The scrape of pulsewatch-b:8080 (job pulsewatch) has failed for 5 minutes: Pulsewatch is down or unreachable, so its targets aren't watched.
Runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchscrapefailing
EOF

# webhook-log.py, sent the same notifications as Alertmanager would post them.
hook_port=18080
"$python" -I examples/alertmanager/webhook-log.py "$hook_port" >"$example/hook.log" 2>&1 &
hook=$!
for _ in $(seq 1 30); do curl -fsS "http://127.0.0.1:$hook_port/" >/dev/null 2>&1 && break; sleep 0.5; done
for f in firing resolved scrape; do
  curl -fsS -H 'Content-Type: application/json' --data-binary "@$testdata/$f.json" "http://127.0.0.1:$hook_port/critical"
done
kill "$hook"
wait "$hook" 2>/dev/null || true
# (tr: Python on Windows prints CRLF.)
hook_lines() { grep -v '^webhook-log listening' "$example/hook.log" | tr -d '\r'; }
expect_text "webhook-log output" hook_lines <<'EOF'
critical: FIRING PulsewatchTargetDown target=closed-port: Closed port is down
  The latest checks of Closed port (target closed-port, tcp) have failed for 5 minutes, outside any maintenance window.
  status page: http://localhost:8080#target-closed-port
  runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchtargetdown
critical: RESOLVED PulsewatchTargetDown target=closed-port: Closed port is down
  The latest checks of Closed port (target closed-port, tcp) have failed for 5 minutes, outside any maintenance window.
  status page: http://localhost:8080#target-closed-port
  runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchtargetdown
critical: FIRING PulsewatchScrapeFailing: Prometheus can't scrape Pulsewatch at pulsewatch-a:8080
  The scrape of pulsewatch-a:8080 (job pulsewatch) has failed for 5 minutes: Pulsewatch is down or unreachable, so its targets aren't watched.
  runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchscrapefailing
critical: RESOLVED PulsewatchScrapeFailing: Prometheus can't scrape Pulsewatch at pulsewatch-b:8080
  The scrape of pulsewatch-b:8080 (job pulsewatch) has failed for 5 minutes: Pulsewatch is down or unreachable, so its targets aren't watched.
  runbook: https://github.com/Gallileee/pulsewatch/blob/main/docs/alerts.md#pulsewatchscrapefailing
EOF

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
trap 'kill $am 2>/dev/null || true; rm -rf "$example"' EXIT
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
add alertname=PulsewatchChecksStalled severity=critical target=stalled
add alertname=PulsewatchTargetDown severity=critical target=stalled
add alertname=PulsewatchTargetDegraded severity=warning target=stalled
# Degraded alone (above, the down alert would silence it anyway).
add alertname=PulsewatchChecksStalled severity=critical target=stalled-slow
add alertname=PulsewatchTargetDegraded severity=warning target=stalled-slow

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
# A stalled target's down and degraded alerts are frozen at its last check.
expect PulsewatchTargetDown stalled inhibited
expect PulsewatchTargetDegraded stalled inhibited
expect PulsewatchChecksStalled stalled active
expect PulsewatchTargetDegraded stalled-slow inhibited
expect PulsewatchChecksStalled stalled-slow active
# 12 alerts on 6 targets: 6 inhibited, the other 6 active (none lost).
# (Without flags amtool shows the active alerts; with --inhibited only the inhibited ones.)
active=$(count)
inhibited=$(count --inhibited)
all=$(count --active --inhibited)
echo "$all alerts: $active active, $inhibited inhibited"
[ "$all" -eq 12 ] && [ "$active" -eq 6 ] && [ "$inhibited" -eq 6 ] || { echo "want 12 alerts: 6 active, 6 inhibited"; exit 1; }
