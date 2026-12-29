#!/usr/bin/env bash
# Checks the Compose stack (docker compose up): Grafana serves the provisioned dashboard to a
# visitor who isn't logged in, and every query of the dashboard returns data through
# Grafana's Prometheus data source, from real checks.
set -euo pipefail

grafana=http://localhost:3000
dashboard=examples/grafana/dashboards/pulsewatch.json

for i in $(seq 1 60); do curl -fsS "$grafana/api/health" >/dev/null && break; sleep 2; done
curl -fsS "$grafana/api/health"

# Anonymous viewer: the dashboard is there, without credentials.
curl -fsS "$grafana/api/dashboards/uid/pulsewatch" | jq -e '.dashboard.title == "Pulsewatch"' >/dev/null
echo "dashboard provisioned and visible without a login"

# The job of the CI config's heartbeat, as cron would run it; and a stranger, who is sent away.
job=http://localhost:8080/ping/job
curl -fsS -m 10 --retry 7 --retry-connrefused -H "Authorization: Bearer only-for-the-ci-stack" "$job"
if curl -fsS -m 10 -H "Authorization: Bearer a-wrong-guess" "$job" 2>/dev/null; then
  echo "a ping with a wrong secret was taken"
  exit 1
fi

# The data source proxy needs a logged-in user (viewers can't call it).
query() {
  curl -fsS -u "admin:${GRAFANA_ADMIN_PASSWORD:-admin}" \
    "$grafana/api/datasources/proxy/uid/prometheus/api/v1/query" --data-urlencode "query=$1"
}

# Every query: the template variable and Grafana's range filled in as the dashboard would.
mapfile -t exprs < <(jq -r '
  [.panels[] | .targets[]?.expr] + [.templating.list[] | .query.query | sub("label_values\\((?<m>[^,]+), *[a-z_]+\\)"; "\(.m)")]
  | .[]' "$dashboard")
[ "${#exprs[@]}" -ge 8 ] || { echo "only ${#exprs[@]} queries in $dashboard"; exit 1; }

# rate(...[15m]) needs two scrapes (5s apart in CI) after the checks have run; wait for all queries.
deadline=$((SECONDS + 240))
while :; do
  missing=()
  for e in "${exprs[@]}"; do
    q=${e//\$target/.*}
    q=${q//\$__range/10m}
    n=$(query "$q" | jq '[.data.result[] | .value[1] | select(. != "NaN")] | length')
    [ "$n" -gt 0 ] || missing+=("$e")
  done
  [ "${#missing[@]}" -eq 0 ] && break
  if [ "$SECONDS" -ge "$deadline" ]; then
    printf 'no data for: %s\n' "${missing[@]}"
    exit 1
  fi
  sleep 2
done
echo "all ${#exprs[@]} dashboard queries return data"
