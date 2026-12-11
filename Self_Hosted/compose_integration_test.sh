#!/usr/bin/env bash
set -Eeuo pipefail

# End-to-end test of the real Compose stack as operators run it: the shipped
# docker-compose*.yml files selected through COMPOSE_FILE in a .env made from
# .env.example, locally built images, and "docker compose up --wait" exactly as
# update.sh runs it. It checks, in order:
#   1. the default install (ENABLE_API=false) becomes healthy and the
#      one-shot api-db-disable job exits 0,
#   2. enabling the API server provisions metrics_reader and avsm_auth, the
#      admin commands create a token and a user, and the server answers both
#      over HTTPS with a generated certificate that survives re-creation,
#      then with a provided certificate in tls/ (reloaded when replaced), and
#      the sign-in settings in .env reach the server,
#   3. disabling it removes the API containers and disables the database logins,
#   4. stopping ingestion and restarting it by container ID (as maintenance.sh
#      does) works even after the exited one-shot job has been pruned.
# Step 1 also sends a heartbeat status snapshot and checks client_status.
# Requires Docker with Compose 2.20 or newer and openssl. Ports are published
# on 127.0.0.1.

SOURCE_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
RUN_ID="$$-$RANDOM"
export COMPOSE_PROJECT_NAME="avsm-compose-it-$RUN_ID"
INGEST_IMAGE="avsm-compose-it/metrics-ingest:$RUN_ID"
API_IMAGE_TAG="avsm-compose-it/avsm-api:$RUN_ID"
APP_PORT="${AVSM_IT_APP_PORT:-18080}"
API_PORT="${AVSM_IT_API_PORT:-18443}"
WORK_DIR="$(mktemp -d)"

docker() { MSYS_NO_PATHCONV=1 command docker "$@"; }
openssl() { MSYS_NO_PATHCONV=1 command openssl "$@"; }
random_hex() { od -An -N16 -tx1 /dev/urandom | tr -d ' \n'; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
step() { printf '==> %s\n' "$*"; }

BEARER="ingest-$(random_hex)$(random_hex)"
DATABASE_PASSWORD="db_$(random_hex)"
READER_PASSWORD="reader_$(random_hex)"
AUTH_PASSWORD="auth_$(random_hex)"
USER_PASSWORD="user pass $(random_hex)"

cleanup() {
  local status=$?
  if [[ -n "${stream_pid:-}" ]]; then kill "$stream_pid" 2>/dev/null || true; fi
  if ((status != 0)); then
    (cd "$WORK_DIR" && docker compose ps --all >&2 && docker compose logs --tail 40 >&2) || true
  fi
  (cd "$WORK_DIR" && docker compose down --volumes --remove-orphans >/dev/null 2>&1) || true
  # tls/ belongs to UID 65532 (or to root, when Docker created it).
  if [[ -d "$WORK_DIR/tls" ]]; then
    docker run --rm -v "$WORK_DIR/tls:/tls" --entrypoint sh postgres:18-alpine \
      -c 'find /tls -mindepth 1 -delete' >/dev/null 2>&1 || true
  fi
  docker image rm "$INGEST_IMAGE" "$API_IMAGE_TAG" >/dev/null 2>&1 || true
  rm -rf -- "$WORK_DIR"
  exit "$status"
}
trap cleanup EXIT

step "Building the ingest and API server images"
docker build --quiet --tag "$INGEST_IMAGE" "$SOURCE_DIR" >/dev/null
docker build --quiet --tag "$API_IMAGE_TAG" "$SOURCE_DIR/api" >/dev/null

for stack_file in docker-compose.yml docker-compose.database-expose-false.yml docker-compose.database-expose-true.yml \
  docker-compose.api-false.yml docker-compose.api-true.yml .env.example; do
  tr -d '\r' < "$SOURCE_DIR/$stack_file" > "$WORK_DIR/$stack_file"
done
cd "$WORK_DIR"

# set_env NAME VALUE replaces one setting in .env (values never contain '|').
set_env() {
  grep -q "^$1=" .env || fail "$1 is missing from .env.example"
  sed -i "s|^$1=.*|$1=$2|" .env
}
cp .env.example .env
set_env BEARER_TOKEN "$BEARER"
set_env POSTGRES_PASSWORD "$DATABASE_PASSWORD"
set_env APP_PORT "$APP_PORT"
set_env METRICS_INGEST_IMAGE "$INGEST_IMAGE"
set_env METRICS_INGEST_PULL_POLICY never
set_env API_IMAGE "$API_IMAGE_TAG"
set_env API_PULL_POLICY never
set_env API_PORT "$API_PORT"
set_env API_DB_PASSWORD "$READER_PASSWORD"
set_env API_AUTH_DB_PASSWORD "$AUTH_PASSWORD"
set_env TLS_HOSTNAMES localhost,127.0.0.1

# The same command update.sh runs after installing the files.
compose_up() { docker compose up -d --remove-orphans --wait --wait-timeout 300; }

# service_containers SERVICE lists the project's containers for a service,
# including stopped ones and services no longer in the configuration.
service_containers() {
  docker ps --all --quiet \
    --filter "label=com.docker.compose.project=$COMPOSE_PROJECT_NAME" \
    --filter "label=com.docker.compose.service=$1"
}

expect_exited_zero() {
  local container state
  container="$(service_containers "$1")"
  [[ -n "$container" && "$container" != *$'\n'* ]] || fail "expected exactly one $1 container"
  state="$(docker inspect --type container --format '{{.State.Status}} {{.State.ExitCode}}' "$container")"
  [[ "$state" == 'exited 0' ]] || fail "$1 finished as '$state', want 'exited 0'"
}

# reader_can_login prints true, false, or missing for both API roles, which
# are always enabled and disabled together.
reader_can_login() {
  docker compose exec -T postgres psql -X -U metrics_user -d metrics -Atc \
    "SELECT COALESCE((SELECT string_agg(DISTINCT rolcanlogin::text, ',') FROM pg_roles WHERE rolname IN ('metrics_reader', 'avsm_auth')), 'missing')"
}

expect_ingest_healthy() {
  curl -fsS "http://127.0.0.1:$APP_PORT/health" >/dev/null || fail "ingest /health failed"
}

step "Starting the default stack (API server disabled)"
grep -qx 'ENABLE_API=false' .env || fail ".env.example must default to ENABLE_API=false"
compose_up
expect_ingest_healthy
expect_exited_zero api-db-disable
[[ "$(reader_can_login)" == missing ]] || fail "metrics_reader exists on a fresh install"
[[ -z "$(service_containers avsm-api)" ]] || fail "avsm-api runs while disabled"

step "Sending a heartbeat status snapshot"
now="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
batch='{"messages":[
  {"clientname":"IT-ROOM","timestamp":"'"$now"'","metric":"Projector 1","action":"Disconnected"},
  {"clientname":"IT-ROOM","timestamp":"'"$now"'","metric":"Ok","action":"Heartbeat",
   "status":{"v":1,"interval_s":60,"client":"it/1.0","devices":{"Projector 1":{"connection":"Disconnected"}}}},
  {"clientname":"IT-ROOM","timestamp":"'"$now"'","metric":"Projector 1","action":"Trace","status":{"v":1}}]}'
response="$(curl -fsS -H "Authorization: Bearer $BEARER" -H 'Content-Type: application/json' \
  --data "$batch" "http://127.0.0.1:$APP_PORT/metrics")" || fail "POST /metrics failed"
[[ "$response" == *'"count":3'* && "$response" == *'"index":2'* ]] \
  || fail "unexpected ingest response: $response"
client_row="$(docker compose exec -T postgres psql -X -U metrics_user -d metrics -Atc \
  "SELECT heartbeat_interval_s, client_version, status->'devices'->'Projector 1'->>'connection',
          last_heartbeat_at IS NOT NULL
   FROM client_status WHERE clientname = 'IT-ROOM'")"
[[ "$client_row" == '60|it/1.0|Disconnected|t' ]] || fail "client_status row is '$client_row'"

step "Enabling the API server"
set_env ENABLE_API true
compose_up
expect_ingest_healthy
expect_exited_zero api-db-provision
[[ -z "$(service_containers api-db-disable)" ]] || fail "--remove-orphans kept api-db-disable"
[[ "$(reader_can_login)" == true ]] || fail "metrics_reader or avsm_auth cannot log in after enabling"
API_TOKEN="$(docker compose exec -T avsm-api /app/avsm-api token create --name "Compose test")" || fail "token create failed"
printf '%s\n' "$USER_PASSWORD" | docker compose exec -T avsm-api /app/avsm-api user add tester --password-stdin >/dev/null \
  || fail "user add failed"
# TLS_MODE defaults to self-signed: fetch the generated CA, then verify with it.
API_URL="https://127.0.0.1:$API_PORT"
curl -fsS --insecure "$API_URL/ca.crt" -o ca.crt || fail "could not download /ca.crt"
grep -q 'BEGIN CERTIFICATE' ca.crt || fail "/ca.crt is not a PEM certificate"
headers="$(curl -fsS --cacert ca.crt -D - -o /dev/null "$API_URL/health")" || fail "API /health failed over verified HTTPS"
[[ "${headers,,}" != *strict-transport-security* ]] || fail "HSTS sent with a self-signed certificate"
curl -fsS --cacert ca.crt -H "Authorization: Bearer $API_TOKEN" "$API_URL/api/v1/info" | grep -q '"tls":{"mode":"self-signed","expires_at":"' \
  || fail "authenticated /api/v1/info failed or lacks the TLS status"
[[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$API_PORT/health")" == 400 ]] \
  || fail "plain HTTP to the HTTPS port was not refused"
# Dashboard sign-in: curl keeps the __Host- cookie only over HTTPS.
curl -fsS --cacert ca.crt -c cookies.txt -H 'Content-Type: application/json' \
  --data "{\"username\":\"tester\",\"password\":\"$USER_PASSWORD\"}" "$API_URL/auth/login" >/dev/null \
  || fail "dashboard sign-in failed"
grep -q '__Host-avsm_session' cookies.txt || fail "no session cookie after sign-in"
curl -fsS --cacert ca.crt -b cookies.txt "$API_URL/api/v1/clients" | grep -q '"clients"' \
  || fail "the session cookie does not authenticate API requests"
docker compose up -d --no-deps --force-recreate --wait --wait-timeout 120 avsm-api >/dev/null
curl -fsS --cacert ca.crt "$API_URL/ca.crt" | cmp -s - ca.crt || fail "re-creating the API container replaced the CA"
curl -fsS --cacert ca.crt -H "Authorization: Bearer $API_TOKEN" "$API_URL/api/v1/info" >/dev/null \
  || fail "the API token stopped working after re-creating the container"
curl -fsS --cacert ca.crt -b cookies.txt "$API_URL/auth/session" | grep -q '"username":"tester"' \
  || fail "the session ended when the container was re-created"
status="$(curl -s --cacert ca.crt -o /dev/null -w '%{http_code} %{content_type}' -H 'Authorization: Bearer wrong-token-wrong-token-wrong-token-0' \
  "$API_URL/api/v1/info")"
[[ "$status" == '403 application/problem+json'* ]] || fail "wrong token returned '$status', want 403 application/problem+json"
api_logs="$(docker compose logs api-db-provision avsm-api 2>&1)"
for secret in "$API_TOKEN" "$READER_PASSWORD" "$AUTH_PASSWORD" "$USER_PASSWORD" "$DATABASE_PASSWORD"; do
  [[ "$api_logs" != *"$secret"* ]] || fail "API server logs contain a secret"
done

step "Following live status from ingestion"
# Wait for the first load, which also shows that the snapshot sent before
# enabling the API is read from client_status.
room_url="$API_URL/api/v1/status/clients/IT-ROOM"
for _ in $(seq 1 30); do
  room="$(curl -fsS --cacert ca.crt -H "Authorization: Bearer $API_TOKEN" "$room_url" 2>/dev/null)" && break
  sleep 1
done
[[ "$room" == *'"name":"Projector 1","connection":{"state":"Disconnected"'* ]] \
  || fail "live status did not load IT-ROOM's disconnected projector: $room"
[[ "$room" == *'"id":"device_disconnected/IT-ROOM/Projector%201"'* ]] || fail "no attention item for the disconnected projector: $room"
# Follow the live stream from the snapshot's position, as the dashboard does.
position="$(sed -n 's/.*"stream_position":"\([^"]*\)".*/\1/p' <<<"$room")"
[[ -n "$position" ]] || fail "the room snapshot has no stream_position: $room"
curl -sSN --max-time 60 --cacert ca.crt -H "Authorization: Bearer $API_TOKEN" \
  "$API_URL/api/v1/stream?client=IT-ROOM&last_event_id=$position" > stream.out 2>&1 &
stream_pid=$!
for _ in $(seq 1 50); do
  grep -q '^retry: ' stream.out && break
  sleep 0.1
done
grep -q '^retry: ' stream.out || fail "the live stream did not open: $(cat stream.out)"
later="$(date -u -d "@$(($(date +%s) + 5))" +%Y-%m-%dT%H:%M:%SZ)"
curl -fsS -H "Authorization: Bearer $BEARER" -H 'Content-Type: application/json' \
  --data '{"clientname":"IT-ROOM","timestamp":"'"$later"'","metric":"Projector 1","action":"Connected"}' \
  "http://127.0.0.1:$APP_PORT/metrics" >/dev/null || fail "POST /metrics failed"
# Notifications arrive within about a second; allow 5.
for _ in $(seq 1 10); do
  room="$(curl -fsS --cacert ca.crt -H "Authorization: Bearer $API_TOKEN" "$room_url")" || fail "live status request failed"
  [[ "$room" == *'"name":"Projector 1","connection":{"state":"Connected"'* ]] && break
  sleep 0.5
done
[[ "$room" == *'"name":"Projector 1","connection":{"state":"Connected"'* ]] || fail "live status did not follow a new event: $room"
attention="$(curl -fsS --cacert ca.crt -H "Authorization: Bearer $API_TOKEN" "$API_URL/api/v1/status/attention")" \
  || fail "GET /api/v1/status/attention failed"
[[ "$attention" != *'device_disconnected/IT-ROOM/'* ]] || fail "the attention item stayed open: $attention"
# The stream had the change by the time the status endpoint did; allow 2 s.
for _ in $(seq 1 20); do
  grep -q '"op":"closed"' stream.out && break
  sleep 0.1
done
grep -q '^event: device$' stream.out && grep -q '"name":"Projector 1","connection":{"state":"Connected"' stream.out \
  && grep -q '"op":"closed"' stream.out || fail "the live stream did not deliver the change: $(cat stream.out)"
! grep -q '^event: reset$' stream.out || fail "the live stream could not resume from the snapshot: $(cat stream.out)"
kill "$stream_pid" 2>/dev/null || true
wait "$stream_pid" 2>/dev/null || true
stream_pid=

step "Switching to a provided certificate and sign-in settings from .env"
# A private CA and a server certificate, as a campus CA would issue them.
mkdir certs
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 90 \
  -subj '/CN=AVSM integration test CA' -keyout certs/ca.key -out certs/test-ca.crt \
  -addext 'basicConstraints=critical,CA:TRUE' -addext 'keyUsage=critical,keyCertSign,cRLSign' 2>/dev/null \
  || fail "openssl could not create the test CA"
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj '/CN=localhost' \
  -keyout certs/tls.key -out certs/server.csr 2>/dev/null || fail "openssl could not create the server key"
printf '%s\n' 'subjectAltName=DNS:localhost,IP:127.0.0.1' 'basicConstraints=CA:FALSE' \
  'keyUsage=critical,digitalSignature' 'extendedKeyUsage=serverAuth' > certs/server.ext
# issue_certificate signs a new server certificate for the same key and
# writes it with the CA appended (the full chain), as operators install it.
issue_certificate() {
  openssl x509 -req -in certs/server.csr -CA certs/test-ca.crt -CAkey certs/ca.key -set_serial "0x$(random_hex)" \
    -days 90 -extfile certs/server.ext -out certs/server.crt 2>/dev/null || fail "openssl could not sign the server certificate"
  cat certs/server.crt certs/test-ca.crt > certs/tls.crt
}
issue_certificate
# install_tls_files: copy into tls/ owned by UID 65532 as the README tells
# operators to; the certificate is renamed into place so the server never
# reads a half-written file.
install_tls_files() {
  docker run --rm -v "$WORK_DIR/certs:/src:ro" -v "$WORK_DIR/tls:/tls" --entrypoint sh postgres:18-alpine -c '
    set -e
    cp /src/tls.key /tls/tls.key.new && cp /src/tls.crt /tls/tls.crt.new
    chown 65532:65532 /tls /tls/tls.key.new /tls/tls.crt.new
    chmod 700 /tls && chmod 600 /tls/tls.key.new && chmod 644 /tls/tls.crt.new
    mv /tls/tls.key.new /tls/tls.key && mv /tls/tls.crt.new /tls/tls.crt' || fail "could not install the certificate files in tls/"
}
install_tls_files
served_serial() {
  openssl s_client -connect "127.0.0.1:$API_PORT" -servername localhost </dev/null 2>/dev/null \
    | openssl x509 -noout -serial 2>/dev/null
}
set_env TLS_MODE provided
set_env DASHBOARD_ALLOWED_NET 192.0.2.0/24
# Requests to the published port arrive from Docker's gateway: trusting it
# lets X-Forwarded-For stand in for a client in DASHBOARD_ALLOWED_NET.
set_env TRUSTED_PROXY_NET 127.0.0.0/8,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16
set_env SESSION_IDLE_TIMEOUT 30m
set_env SESSION_MAX_AGE 2d
compose_up
headers="$(curl -fsS --cacert certs/test-ca.crt -D - -o /dev/null "$API_URL/health")" \
  || fail "API /health failed with the provided certificate"
[[ "${headers,,}" == *strict-transport-security* ]] || fail "HSTS missing with a provided certificate"
if curl -fsS --cacert ca.crt -o /dev/null "$API_URL/health" 2>/dev/null; then
  fail "the generated certificate is still served in provided mode"
fi
[[ "$(curl -s --cacert certs/test-ca.crt -o /dev/null -w '%{http_code}' "$API_URL/ca.crt")" == 404 ]] \
  || fail "/ca.crt is served in provided mode"
curl -fsS --cacert certs/test-ca.crt -H "Authorization: Bearer $API_TOKEN" "$API_URL/api/v1/info" | grep -q '"tls":{"mode":"provided","expires_at":"' \
  || fail "/api/v1/info does not report the provided certificate"
login_status="$(curl -s --cacert certs/test-ca.crt -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' \
  --data "{\"username\":\"tester\",\"password\":\"$USER_PASSWORD\"}" "$API_URL/auth/login")"
[[ "$login_status" == 403 ]] || fail "sign-in from outside DASHBOARD_ALLOWED_NET returned $login_status, want 403"
login="$(curl -fsS --cacert certs/test-ca.crt -D - -H 'Content-Type: application/json' -H 'X-Forwarded-For: 192.0.2.5' \
  --data "{\"username\":\"tester\",\"password\":\"$USER_PASSWORD\"}" "$API_URL/auth/login")" \
  || fail "sign-in through the trusted proxy address failed"
[[ "$login" == *'"idle_timeout_seconds":1800'* ]] || fail "SESSION_IDLE_TIMEOUT did not reach the server"
[[ "${login,,}" == *'max-age=172800'* ]] || fail "SESSION_MAX_AGE did not reach the server"

step "Reloading a replaced certificate without a restart"
before="$(served_serial)"
issue_certificate
want="$(openssl x509 -in certs/server.crt -noout -serial)"
[[ -n "$before" && "$before" != "$want" ]] || fail "could not read the served certificate"
install_tls_files
# The server checks the files once a minute.
for attempt in {1..30}; do
  [[ "$(served_serial)" != "$want" ]] || break
  [[ "$attempt" != 30 ]] || fail "the replaced certificate was not loaded within 150 seconds"
  sleep 5
done
# Logged once at startup and once for the reload; no chain warning.
provided_logs="$(docker compose logs avsm-api)"
(( $(grep -c 'loaded the certificate from TLS_CERT_FILE' <<< "$provided_logs") >= 2 )) \
  || fail "the API did not log reloading the certificate"
[[ "$provided_logs" != *'TLS: WARNING'* ]] || fail "the API warned about the provided certificate"

step "Disabling the API server"
set_env ENABLE_API false
compose_up
expect_ingest_healthy
expect_exited_zero api-db-disable
[[ -z "$(service_containers avsm-api)" && -z "$(service_containers api-db-provision)" ]] \
  || fail "API server containers remain after disabling"
[[ "$(reader_can_login)" == false ]] || fail "metrics_reader or avsm_auth can still log in after disabling"

step "Restarting ingestion by container ID after pruning the one-shot job"
docker rm "$(service_containers api-db-disable)" >/dev/null
ingest_container="$(docker compose ps --all --quiet metrics-ingest)"
docker compose stop --timeout 30 metrics-ingest >/dev/null
docker start "$ingest_container" >/dev/null
for attempt in {1..90}; do
  health="$(docker inspect --type container --format '{{.State.Health.Status}}' "$ingest_container")"
  [[ "$health" != healthy ]] || break
  [[ "$attempt" != 90 ]] || fail "ingestion did not become healthy after docker start"
  sleep 1
done
expect_ingest_healthy

echo 'Compose stack integration tests passed'
