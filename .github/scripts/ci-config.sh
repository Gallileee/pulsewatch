#!/usr/bin/env bash
# Writes the configs that the compose CI job mounts (.github/ci/docker-compose.ci.yml) to
# .github/ci/generated: the example configs with shorter times and nothing else changed, so the
# job doesn't spend its minutes waiting. The times themselves are tested elsewhere: each rule's
# `for` by promtool (examples/prometheus/rules.test.yml fails if one is a minute longer or
# shorter), in the rules job.
#   bash .github/scripts/ci-config.sh
set -euo pipefail

out=.github/ci/generated
mkdir -p "$out/prometheus"

# shorten <file> <copy> <lines that must change> <sed expression>...
shorten() {
  local from=$1 to=$2 want=$3 got
  shift 3
  sed "$@" "$from" >"$to"
  got=$(diff "$from" "$to" | grep -c '^>') || true
  [ "$got" -eq "$want" ] || { echo "$from: $got lines changed, want $want"; exit 1; }
}

# Scrapes and evaluations every 5s instead of 30s, and the same for looking up Alertmanager's
# name (30s by default), for sending alerts and for scraping it.
shorten examples/prometheus.yml "$out/prometheus.yml" 4 \
  -e 's/^\(  scrape_interval\|  evaluation_interval\): 30s$/\1: 5s/' \
  -e 's/^\( *\)port: 9093$/&\n\1refresh_interval: 5s/'
# Alerts are pending for 20s instead of 1 to 15 minutes.
shorten examples/prometheus/rules.yml "$out/prometheus/rules.yml" "$(grep -c '^ *- alert: ' examples/prometheus/rules.yml)" \
  -e 's/^        for: [0-9]*m$/        for: 20s/'
# A resolved alert waits for group_interval, which is also how long a failing notification is
# retried: 10s instead of 5 minutes.
shorten examples/alertmanager/alertmanager.yml "$out/alertmanager.yml" 1 \
  -e 's/^  group_interval: 5m$/  group_interval: 10s/'
