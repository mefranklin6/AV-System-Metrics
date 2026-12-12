#!/usr/bin/env bash
# Runs a throwaway AV System Metrics stack on this computer with made-up room
# data, for trying the Monitoring Dashboard and the Metrics Visualizer:
#
#   bash demo.sh up      # start PostgreSQL, ingest and the API server, then send data (Ctrl+C stops the data)
#   bash demo.sh data    # send data again to a running stack
#   bash demo.sh down    # remove the containers and all their data
#
# Dashboard:  http://localhost:18081/            user demo, password "demo password 1"
# Visualizer: http://localhost:18081/visualizer/ (same account)
# Ingest:     http://localhost:18080/metrics     token below
#
# The images default to the monitoring_dashboard branch builds on GHCR. Use
# your own with INGEST_IMAGE=... API_IMAGE=... bash demo.sh up.
# Everything listens on 127.0.0.1 only. Nothing here is for production.
set -Eeuo pipefail

INGEST_IMAGE="${INGEST_IMAGE:-ghcr.io/mefranklin6/av-system-metrics/metrics-ingest:monitoring_dashboard}"
API_IMAGE="${API_IMAGE:-ghcr.io/mefranklin6/av-system-metrics/avsm-api:monitoring_dashboard}"
HERE="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"

NET=avsm-demo PG=avsm-demo-postgres ING=avsm-demo-ingest API=avsm-demo-api
ADMIN_PW=demo_admin_4c1f7a9e2b TOKEN=demo_ingest_token_8e3b5d1a7c9f
READER_PW=demo_reader_6a2e9c4f1b AUTH_PW=demo_auth_3f8b1d6e9a
DEMO_USER=demo DEMO_PASSWORD='demo password 1'
ADMIN_URL="postgres://metrics_user:${ADMIN_PW}@postgres:5432/metrics?sslmode=disable"
HARDENING=(--cap-drop ALL --security-opt no-new-privileges:true --read-only
  --tmpfs /tmp:rw,noexec,nosuid,size=16m --user 65532:65532)

# Git Bash on Windows rewrites /paths in arguments to native programs.
docker() { MSYS_NO_PATHCONV=1 command docker "$@"; }
python() {
  if command -v python3 >/dev/null 2>&1 && python3 -c '' >/dev/null 2>&1; then command python3 "$@"; else command python "$@"; fi
}

wait_for() { # description, command...
  local what="$1"; shift
  for _ in {1..60}; do "$@" >/dev/null 2>&1 && return 0; sleep 1; done
  echo "$what did not become ready; see: docker logs ${*: -2:1}" >&2
  exit 1
}

down() {
  docker rm --force "$API" "$ING" "$PG" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
}

data() {
  echo "Sending data (rooms are named DEMO-...). Press Ctrl+C to stop; the stack keeps running."
  python -u "$HERE/simulate.py" --ingest http://127.0.0.1:18080/metrics --token "$TOKEN" "$@"
}

up() {
  down
  docker pull -q "$INGEST_IMAGE" >/dev/null 2>&1 || docker image inspect "$INGEST_IMAGE" >/dev/null 2>&1 ||
    { echo "Cannot pull $INGEST_IMAGE" >&2; exit 1; }
  docker pull -q "$API_IMAGE" >/dev/null 2>&1 || docker image inspect "$API_IMAGE" >/dev/null 2>&1 ||
    { echo "Cannot pull $API_IMAGE. Make the GHCR package public, run docker login ghcr.io, or set API_IMAGE to a local build." >&2; exit 1; }

  docker network create "$NET" >/dev/null
  echo "Starting PostgreSQL..."
  docker run -d --name "$PG" --network "$NET" --network-alias postgres \
    -e POSTGRES_USER=metrics_user -e POSTGRES_PASSWORD="$ADMIN_PW" -e POSTGRES_DB=metrics \
    postgres:18-alpine >/dev/null
  wait_for PostgreSQL docker exec "$PG" pg_isready -h 127.0.0.1 -U metrics_user -d metrics

  echo "Starting the ingest service on http://localhost:18080 ..."
  docker run -d --name "$ING" --network "$NET" -p 127.0.0.1:18080:8080 "${HARDENING[@]}" \
    -e DATABASE_URL="$ADMIN_URL" -e BEARER_TOKEN="$TOKEN" "$INGEST_IMAGE" >/dev/null
  wait_for "The ingest service" docker exec "$ING" /app/metrics-ingest healthcheck

  echo "Setting up the API's database roles..."
  docker run --rm --network "$NET" "${HARDENING[@]}" -e PROVISION_DATABASE_URL="$ADMIN_URL" \
    -e API_DB_PASSWORD="$READER_PW" -e API_AUTH_DB_PASSWORD="$AUTH_PW" "$API_IMAGE" provision | tail -1

  echo "Starting the API server on http://localhost:18081 ..."
  # A room counts as offline after 1 minute without a report, so the demo shows it quickly.
  docker run -d --name "$API" --network "$NET" -p 127.0.0.1:18081:8081 "${HARDENING[@]}" \
    -e ADDR=:8081 -e MONITOR_OFFLINE_MIN=1m \
    -e API_DATABASE_URL="postgres://metrics_reader:${READER_PW}@postgres:5432/metrics?sslmode=disable" \
    -e API_AUTH_DATABASE_URL="postgres://avsm_auth:${AUTH_PW}@postgres:5432/metrics?sslmode=disable" \
    "$API_IMAGE" >/dev/null
  wait_for "The API server" docker exec "$API" /app/avsm-api healthcheck
  printf '%s\n' "$DEMO_PASSWORD" | docker exec -i "$API" /app/avsm-api user add "$DEMO_USER" --password-stdin >/dev/null
  docker exec "$API" /app/avsm-api token create --name "Demo app" 2>/dev/null | sed -n 's/^\(avsm_[A-Za-z0-9_-]*\).*/API token for apps: \1/p'

  cat <<EOF

Ready.
  Monitoring Dashboard: http://localhost:18081/
  Metrics Visualizer:   http://localhost:18081/visualizer/
  Sign in as "$DEMO_USER" with the password "$DEMO_PASSWORD".
  Remove everything with: bash $HERE/demo.sh down

EOF
  data "$@"
}

command="${1:-}"
shift || true
case "$command" in
  up) up "$@" ;;
  data) data --history-days 0 "$@" ;;
  down) down; echo "Removed the demo containers and their data." ;;
  *) sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
