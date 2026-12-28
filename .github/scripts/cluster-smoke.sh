#!/usr/bin/env bash
# Starts examples/cluster (from its directory), kills a node and checks that the others go on.
set -euo pipefail
PULSEWATCH_SECRET=$(openssl rand -hex 32)
export PULSEWATCH_SECRET

# wait_for <port> <text>: until the node's JSON has the text.
wait_for() {
  local body=""
  for _ in $(seq 1 90); do
    body=$(curl -fsS "http://localhost:$1/api/status" 2>/dev/null || true)
    if [[ "$body" == *"$2"* ]]; then
      echo "port $1: $2"
      return
    fi
    sleep 1
  done
  echo "port $1 never had: $2"
  echo "$body"
  docker compose logs
  exit 1
}

docker compose up -d --build
for port in 8081 8082 8083; do
  wait_for "$port" '"leader": "'
  wait_for "$port" '"node": "helsinki"'
done
docker compose kill helsinki
for port in 8081 8082; do
  wait_for "$port" '"cause": "no word from it"'
  curl -fsS "http://localhost:$port/healthz"
done
docker compose down -v
