#!/usr/bin/env bash
set -Eeuo pipefail

# End-to-end test of the optional API server against a throwaway
# PostgreSQL 18 on a private, --internal Docker network: no published ports,
# no host mounts, no persistent volumes, no internet access for the test
# containers. It
#   1. builds the production image with the dashboard and visualizer web
#      builds (the real ones from API_IT_WEB_DIR and API_IT_VISUALIZER_DIR,
#      or one-file stand-ins), or uses API_IT_IMAGE, which must include both,
#   2. applies ../schema.sql (the ingest schema) and seeds sample rows,
#   3. runs `avsm-api provision` twice (idempotency),
#   4. proves the server refuses to start with the superuser role,
#   5. starts the API as metrics_reader and avsm_auth, creates a token and a
#      user with the admin commands, and probes it from another container
#      (bearer tokens, sign-in, session cookie, sign-out, cross-site sign-in,
#      revoking a token and disabling a user on the running server, and
#      serving the dashboard (ENABLE_DASHBOARD=true) and the visualizer),
#   6. restarts it with allow-lists and a trusted proxy and checks them with
#      real container addresses, plus the username lockout across addresses
#      and that the dashboard is not served without ENABLE_DASHBOARD,
#   7. runs the database-backed Go tests (db_integration_test.go) from another
#      container so scram-sha-256 password authentication is really exercised,
#   8. checks the ENABLE_API=false statement revokes both logins.
# Requires Docker with BuildKit and Go (to cross-compile the test binary).

SOURCE_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
SCHEMA_FILE="$SOURCE_DIR/../schema.sql"
RUN_ID="$$-$RANDOM"
NETWORK="avsm-api-it-$RUN_ID"
PG="avsm-api-it-pg-$RUN_ID"
API="avsm-api-it-api-$RUN_ID"
RUNNER="avsm-api-it-runner-$RUN_ID"
IMAGE="${API_IT_IMAGE:-avsm-api:integration-$RUN_ID}"
WORK_DIR="$(mktemp -d)"

docker() { MSYS_NO_PATHCONV=1 command docker "$@"; }
random_hex() { od -An -N16 -tx1 /dev/urandom | tr -d ' \n'; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
step() { printf '==> %s\n' "$*"; }

ADMIN_PASSWORD="admin_$(random_hex)"
READER_PASSWORD="reader_$(random_hex)"
AUTH_PASSWORD="auth_$(random_hex)"
USER_PASSWORD="user pass $(random_hex)"
ADMIN_URL="postgres://metrics_user:${ADMIN_PASSWORD}@postgres:5432/metrics?sslmode=disable&connect_timeout=5"
READER_URL="postgres://metrics_reader:${READER_PASSWORD}@postgres:5432/metrics?sslmode=disable&connect_timeout=5"
AUTH_URL="postgres://avsm_auth:${AUTH_PASSWORD}@postgres:5432/metrics?sslmode=disable&connect_timeout=5"
HARDENING=(--cap-drop ALL --security-opt no-new-privileges:true --read-only --tmpfs /tmp:rw,noexec,nosuid,size=16m --user 65532:65532)

cleanup() {
  local status=$?
  if (( status != 0 )); then
    printf -- '--- avsm-api container log (tail) ---\n' >&2
    docker logs "$API" 2>&1 | tail -n 40 >&2 || true
  fi
  docker rm --force "$API" "$RUNNER" "$PG" >/dev/null 2>&1 || true
  docker network rm "$NETWORK" >/dev/null 2>&1 || true
  if [[ -z "${API_IT_IMAGE:-}" ]]; then docker image rm "$IMAGE" >/dev/null 2>&1 || true; fi
  rm -rf "$WORK_DIR"
  exit "$status"
}
trap cleanup EXIT

[[ -f "$SCHEMA_FILE" ]] || fail "ingest schema not found at $SCHEMA_FILE"

if [[ -z "${API_IT_IMAGE:-}" ]]; then
  step "Building avsm-api image"
  WEB_DIR="${API_IT_WEB_DIR:-}"
  if [[ -z "$WEB_DIR" ]]; then
    WEB_DIR="$WORK_DIR/web"
    mkdir -p "$WEB_DIR"
    printf '<!DOCTYPE html><html lang="en"><title>AV Monitoring Dashboard</title></html>\n' > "$WEB_DIR/index.html"
  fi
  [[ -f "$WEB_DIR/index.html" ]] || fail "no dashboard web build in $WEB_DIR"
  VISUALIZER_DIR="${API_IT_VISUALIZER_DIR:-}"
  if [[ -z "$VISUALIZER_DIR" ]]; then
    VISUALIZER_DIR="$WORK_DIR/visualizer"
    mkdir -p "$VISUALIZER_DIR"
    printf '<!DOCTYPE html><html lang="en"><title>AV Metrics Visualizer</title></html>\n' > "$VISUALIZER_DIR/index.html"
  fi
  [[ -f "$VISUALIZER_DIR/index.html" ]] || fail "no visualizer web build in $VISUALIZER_DIR"
  docker build --quiet --tag "$IMAGE" --build-context dashboard="$WEB_DIR" \
    --build-context visualizer="$VISUALIZER_DIR" "$SOURCE_DIR" >/dev/null
fi

step "Cross-compiling the Go test binary"
ARCH="$(docker version --format '{{.Server.Arch}}')"
(cd "$SOURCE_DIR" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go test -c -o "$WORK_DIR/api.test" .)

step "Starting PostgreSQL on an internal network"
docker network create --internal "$NETWORK" >/dev/null
docker run --detach --name "$PG" --network "$NETWORK" --network-alias postgres \
  -e POSTGRES_USER=metrics_user -e POSTGRES_PASSWORD="$ADMIN_PASSWORD" -e POSTGRES_DB=metrics \
  postgres:18-alpine >/dev/null
# TCP readiness only succeeds once the final server (not the init server) runs.
for attempt in {1..60}; do
  if docker exec "$PG" pg_isready -h 127.0.0.1 -U metrics_user -d metrics >/dev/null 2>&1; then break; fi
  [[ "$attempt" != 60 ]] || fail "PostgreSQL did not start"
  sleep 1
done

psql_admin() { docker exec -i "$PG" psql -X -q -v ON_ERROR_STOP=1 -U metrics_user -d metrics "$@"; }

step "Applying ingest schema and seeding sample rows"
tr -d '\r' < "$SCHEMA_FILE" | psql_admin >/dev/null
psql_admin >/dev/null <<'SQL'
INSERT INTO metric_events (clientname, sort_key, event_timestamp, metric, action, event_id, received_at, source_ip)
SELECT c, 'seed', now() - interval '1 hour' + (n * interval '1 minute'), m, a, gen_random_uuid(), now(), '192.0.2.10'
FROM (VALUES
  ('BSS_245', 1, 'System - User', 'Started'),
  ('BSS_245', 2, 'hdmi', 'Started'),
  ('BSS_245', 3, 'Projector_1', 'Started'),
  ('BSS_245', 4, 'Ok', 'Heartbeat'),
  ('BSS_245', 5, 'Btn_Volume_Up Pressed', 'Trace'),
  ('BSS_245', 6, 'System - Inactivity', 'Stopped'),
  ('HOLT_155', 7, 'Ok', 'Heartbeat'),
  ('AVSM-System', 8, 'Update Started', 'Trace')
) AS v(c, n, m, a);
INSERT INTO heartbeat_purge_status VALUES (1, 'succeeded', now() - interval '2 hours', now() - interval '119 minutes', now() - interval '30 days', 30, 0);
INSERT INTO v2_runs (clientname, run, first_seen_at, last_seen_at, agent, max_seq, subjects, status, status_at)
VALUES ('GCP_101', '6f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f', now() - interval '1 hour', now(), 'it/2.0', 2,
  '{"main-display":{"id":"main-display","kind":"output","label":"Main Display","main":true},"pc":{"id":"pc","kind":"source","label":"Lectern PC"}}',
  '{"interval_s":30,"states":{"room":{"power":"on"}}}', now());
INSERT INTO v2_records (clientname, run, seq, at, type, subject, key, value, received_at, source_ip, record) VALUES
  ('GCP_101', '6f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f', 1, now() - interval '50 minutes', 'state', 'room', 'power', '"on"', now(), '192.0.2.10', '{}'),
  ('GCP_101', '6f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f', 2, now() - interval '49 minutes', 'state', 'main-display', 'source', '"pc"', now(), '192.0.2.10', '{}');
SQL

provision() {
  docker run --rm --network "$NETWORK" "${HARDENING[@]}" \
    -e PROVISION_DATABASE_URL="$ADMIN_URL" -e API_DB_PASSWORD="$READER_PASSWORD" -e API_AUTH_DB_PASSWORD="$AUTH_PASSWORD" \
    "$IMAGE" provision 2>&1
}

step "Provisioning metrics_reader and avsm_auth (twice, must be idempotent)"
first="$(provision)" || { printf '%s\n' "$first" >&2; fail "first provisioning run failed"; }
[[ "$first" == *"role metrics_reader created"* && "$first" == *"role avsm_auth created"* && "$first" == *"idx_metric_events_activity_ts created"* \
  && "$first" == *"idx_metric_events_state_client_metric_ts created"* ]] \
  || { printf '%s\n' "$first" >&2; fail "unexpected first provisioning summary"; }
second="$(provision)" || { printf '%s\n' "$second" >&2; fail "second provisioning run failed"; }
[[ "$second" == *"role metrics_reader updated"* && "$second" == *"role avsm_auth updated"* && "$second" == *"idx_metric_events_heartbeat_client_ts present"* \
  && "$second" == *"idx_metric_events_state_client_metric_ts present"* ]] \
  || { printf '%s\n' "$second" >&2; fail "unexpected second provisioning summary"; }
for output in "$first" "$second"; do
  [[ "$output" != *"$READER_PASSWORD"* && "$output" != *"$AUTH_PASSWORD"* && "$output" != *"$ADMIN_PASSWORD"* ]] || fail "provisioning output leaked a password"
done
[[ "$(psql_admin -Atc "SELECT has_column_privilege('metrics_reader','metric_events','source_ip','SELECT')")" == f ]] \
  || fail "metrics_reader can read source_ip"
[[ "$(psql_admin -Atc "SELECT rolconfig::text FROM pg_roles WHERE rolname='metrics_reader'")" == *"default_transaction_read_only=on"* ]] \
  || fail "metrics_reader is not read-only by default"
[[ "$(psql_admin -Atc "SELECT has_database_privilege('metrics_reader', current_database(), 'CREATE, TEMPORARY') OR has_function_privilege('metrics_reader', 'lo_from_bytea(oid, bytea)', 'EXECUTE')")" == f ]] \
  || fail "metrics_reader can create temporary tables, schemas, or large objects"
[[ "$(psql_admin -Atc "SELECT has_schema_privilege('metrics_reader', 'avsm_auth', 'USAGE')")" == f ]] \
  || fail "metrics_reader can use the avsm_auth schema"
[[ "$(psql_admin -Atc "SELECT has_any_column_privilege('avsm_auth', 'metric_events', 'SELECT') OR has_any_column_privilege('avsm_auth', 'client_status', 'SELECT') OR has_schema_privilege('avsm_auth', 'avsm_auth', 'CREATE')")" == f ]] \
  || fail "avsm_auth can read event data or create objects"

step "Server must refuse to start with the superuser role"
for urls in "$ADMIN_URL $AUTH_URL" "$READER_URL $ADMIN_URL"; do
  read -r data_url auth_url <<< "$urls"
  if unsafe="$(docker run --rm --network "$NETWORK" "${HARDENING[@]}" \
      -e API_DATABASE_URL="$data_url" -e API_AUTH_DATABASE_URL="$auth_url" "$IMAGE" 2>&1)"; then
    fail "server started with a superuser database role"
  fi
  [[ "$unsafe" == *"refusing to start"* && "$unsafe" == *"superuser"* ]] || { printf '%s\n' "$unsafe" >&2; fail "missing unsafe-role message"; }
  [[ "$unsafe" != *"$ADMIN_PASSWORD"* && "$unsafe" != *"$AUTH_PASSWORD"* ]] || fail "startup error leaked a secret"
done

# start_api [-e NAME=VALUE ...] (re)starts the API server with extra settings.
start_api() {
  docker rm --force "$API" >/dev/null 2>&1 || true
  docker run --detach --name "$API" --network "$NETWORK" --network-alias avsm-api "${HARDENING[@]}" \
    -e ADDR=:8081 -e API_DATABASE_URL="$READER_URL" -e API_AUTH_DATABASE_URL="$AUTH_URL" "$@" \
    "$IMAGE" >/dev/null
  for attempt in {1..30}; do
    if docker exec "$API" /app/avsm-api healthcheck >/dev/null 2>&1; then return; fi
    [[ "$attempt" != 30 ]] || fail "avsm-api did not become healthy"
    sleep 1
  done
}
# add_user NAME PASSWORD creates a dashboard user with the admin command.
add_user() {
  printf '%s\n' "$2" | docker exec -i "$API" /app/avsm-api user add "$1" --password-stdin >/dev/null || fail "user add $1 failed"
}

step "Starting the API as metrics_reader and avsm_auth, with the dashboard"
start_api -e ENABLE_DASHBOARD=true

step "Creating an API token and a dashboard user with the admin commands"
TOKEN="$(docker exec "$API" /app/avsm-api token create --name "Integration test")" || fail "token create failed"
[[ "$TOKEN" =~ ^avsm_[A-Za-z0-9_-]{43}$ ]] || fail "token create printed an unexpected token"
UNUSED_TOKEN="$(docker exec "$API" /app/avsm-api token create --name "Revoked before use")" || fail "second token create failed"
docker exec "$API" /app/avsm-api token revoke "revoked before use" >/dev/null || fail "token revoke failed"
add_user Tester "$USER_PASSWORD"
if docker exec "$API" /app/avsm-api user add nobody >/dev/null 2>&1; then
  fail "user add without a terminal or --password-stdin succeeded"
fi
[[ "$(docker exec "$API" /app/avsm-api user list)" == *"tester"*"enabled"*"never"* ]] || fail "user list does not show the new user"
[[ "$(psql_admin -Atc "SELECT count(*) FROM avsm_auth.api_tokens WHERE token_hash = sha256(convert_to('$TOKEN', 'UTF8'))")" == 1 ]] \
  || fail "the token is not stored as its SHA-256 digest"
[[ "$(psql_admin -Atc "SELECT password_hash LIKE '\$argon2id\$v=19\$m=19456,t=2,p=1\$%' FROM avsm_auth.users WHERE username = 'tester'")" == t ]] \
  || fail "the password is not stored as an argon2id hash"

step "Starting the test runner container"
docker run --detach --name "$RUNNER" --network "$NETWORK" --user 65532:65532 \
  --cap-drop ALL --security-opt no-new-privileges:true --entrypoint sleep postgres:18-alpine 900 >/dev/null
docker exec -i "$RUNNER" sh -c 'cat > /tmp/api.test && chmod 0755 /tmp/api.test' < "$WORK_DIR/api.test"
tr -d '\r' < "$SCHEMA_FILE" | docker exec -i "$RUNNER" sh -c 'cat > /tmp/schema.sql'

# The HTTP helpers run busybox wget in the runner container, or in the
# container named by FROM. Extra arguments are request headers.
# http_get PATH [TOKEN] [COOKIE] [HEADER...] -> prints "<status line>\n<body>"
http_get() {
  local target="http://avsm-api:8081$1" token="${2:-}" cookie="${3:-}"
  shift "$(( $# < 3 ? $# : 3 ))"
  docker exec -e TOKEN="$token" -e COOKIE="$cookie" -e TARGET="$target" "${FROM:-$RUNNER}" sh -c '
    n=$#; for h in "$@"; do set -- "$@" --header "$h"; done; shift "$n"
    if [ -n "$TOKEN" ]; then set -- "$@" --header "Authorization: Bearer $TOKEN"; fi
    if [ -n "$COOKIE" ]; then set -- "$@" --header "Cookie: $COOKIE"; fi
    out=$(wget -S -O /tmp/body "$@" "$TARGET" 2>&1); status=$(printf "%s\n" "$out" | grep -m1 "HTTP/1.1" | sed "s/^ *//")
    printf "%s\n" "$status"; cat /tmp/body 2>/dev/null; rm -f /tmp/body' sh "$@"
}
# http_post PATH JSON [COOKIE] [HEADER...] -> prints the response status line and headers
http_post() {
  local target="http://avsm-api:8081$1" body="$2" cookie="${3:-}"
  shift "$(( $# < 3 ? $# : 3 ))"
  docker exec -e BODY="$body" -e COOKIE="$cookie" -e TARGET="$target" "${FROM:-$RUNNER}" sh -c '
    n=$#; for h in "$@"; do set -- "$@" --header "$h"; done; shift "$n"
    if [ -n "$COOKIE" ]; then set -- "$@" --header "Cookie: $COOKIE"; fi
    wget -S -O /dev/null --header "Content-Type: application/json" --post-data "$BODY" "$@" "$TARGET" 2>&1 || true' sh "$@"
}
# expect_post PATH JSON STATUS [COOKIE] [HEADER...] -> prints the response
expect_post() {
  local path="$1" body="$2" want="$3" response
  shift 3
  response="$(http_post "$path" "$body" "$@")"
  [[ "$response" == *"HTTP/1.1 $want"* ]] || { printf '%s\n' "$response" >&2; fail "POST $path: expected HTTP $want"; }
  printf '%s' "$response"
}
# session_cookie RESPONSE -> the Cookie header value from a sign-in response
session_cookie() {
  printf '%s\n' "$1" | grep -m1 -i 'Set-Cookie: __Host-avsm_session=' | sed 's/.*\(__Host-avsm_session=[^;]*\);.*/\1/'
}
login_body() { printf '{"username":"%s","password":"%s"}' "$1" "$2"; }
expect() { # expect PATH TOKEN STATUS BODY_FRAGMENT [COOKIE] [HEADER...]
  local path="$1" token="$2" want="$3" fragment="$4" response
  shift 4
  response="$(http_get "$path" "$token" "$@")"
  [[ "$response" == *"HTTP/1.1 $want"* ]] || { printf '%s\n' "$response" >&2; fail "GET $path: expected HTTP $want"; }
  [[ -z "$fragment" || "$response" == *"$fragment"* ]] || { printf '%s\n' "$response" >&2; fail "GET $path: body lacks $fragment"; }
  printf '%s' "$response"
}
# wait_for_status PATH TOKEN COOKIE STATUS: the documented 30-second cache
# means a revoked credential may keep working briefly. Each credential fails
# at most once here, so the failed-sign-in lockout is never reached.
wait_for_status() {
  local start=$SECONDS
  until [[ "$(http_get "$1" "$2" "$3")" == *"HTTP/1.1 $4"* ]]; do
    (( SECONDS - start <= 40 )) || fail "GET $1 did not return $4 within 40 seconds"
    sleep 2
  done
  (( SECONDS - start <= 35 )) || fail "GET $1 took $((SECONDS - start)) seconds to return $4, want at most 30"
}

step "Probing the running API"
expect /health "" 200 '{"ok":true}' >/dev/null
expect /openapi.yaml "" 200 'openapi: 3.1.0' >/dev/null
# busybox wget does not save error bodies; error shapes are covered by Go tests.
expect /api/v1/info "" 401 "" >/dev/null
expect /api/v1/info "wrong-token-wrong-token-wrong-token-1234" 403 "" >/dev/null
expect /api/v1/info "$UNUSED_TOKEN" 403 "" >/dev/null
expect /api/v1/info "$TOKEN" 200 '"enabled_status":"succeeded"' >/dev/null
expect /api/v1/clients "$TOKEN" 200 '"clientname":"HOLT_155"' >/dev/null
events="$(expect '/api/v1/events?client=BSS_245&limit=2' "$TOKEN" 200 '"next_cursor":"')"
[[ "$events" != *Heartbeat* && "$events" != *192.0.2.10* ]] || fail "events leaked heartbeats or source_ip"
expect '/api/v1/events?client=BSS_245&include_heartbeats=true' "$TOKEN" 200 '"action":"Heartbeat"' >/dev/null
expect '/api/v1/summary?client=BSS_245' "$TOKEN" 200 '"metric":"hdmi"' >/dev/null
expect '/api/v1/heartbeats?bucket=day' "$TOKEN" 200 '"bucket":"day"' >/dev/null
expect '/api/v1/events?limit=0' "$TOKEN" 400 "" >/dev/null
expect /api/v1/clients "$TOKEN" 200 '"clientname":"GCP_101"' >/dev/null
records="$(expect '/api/v1/records?client=GCP_101&key=source' "$TOKEN" 200 '"value_label":"Lectern PC"')"
[[ "$records" != *192.0.2.10* ]] || fail "records leaked source_ip"
expect '/api/v1/runs?client=GCP_101' "$TOKEN" 200 '"agent":"it/2.0"' >/dev/null
expect /api/v1/nope "$TOKEN" 404 "" >/dev/null
expect / "" 200 '<title>AV Monitoring Dashboard</title>' >/dev/null
expect /index.html "" 200 '<title>AV Monitoring Dashboard</title>' >/dev/null
expect /visualizer/ "" 200 '<title>AV Metrics Visualizer</title>' >/dev/null
visualizer_redirect="$(docker exec "$RUNNER" sh -c 'wget -S -O /dev/null http://avsm-api:8081/visualizer 2>&1' || true)"
[[ "$visualizer_redirect" == *" 301 "* && "${visualizer_redirect,,}" == *"location: /visualizer/"* ]] ||
  { printf '%s\n' "$visualizer_redirect" >&2; fail "/visualizer does not redirect to /visualizer/"; }
web_headers="$(docker exec "$RUNNER" sh -c 'wget -S -O /dev/null http://avsm-api:8081/ 2>&1' || true)"
[[ "$web_headers" == *"'wasm-unsafe-eval'"* && "$web_headers" == *"Cache-Control: no-cache"* && "${web_headers,,}" == *'etag: "'* ]] ||
  { printf '%s\n' "$web_headers" >&2; fail "the dashboard is served without its CSP, Cache-Control or ETag"; }
token_line="$(docker exec "$API" /app/avsm-api token list | grep 'Integration test')" || fail "token list does not show the token"
[[ "$token_line" != *never* && "$token_line" != *"$TOKEN"* ]] || fail "token list does not show when the token was last used, or shows the token"

step "Signing in to the dashboard with a session cookie"
LOGIN_BODY="$(login_body TESTER "$USER_PASSWORD")"
expect_post /auth/login "$(login_body tester 'wrong password')" 401 >/dev/null
login="$(expect_post /auth/login "$LOGIN_BODY" 200)"
set_cookie="$(printf '%s\n' "$login" | grep -m1 -i 'Set-Cookie: __Host-avsm_session=')"
for attribute in "Path=/" "HttpOnly" "Secure" "SameSite=Strict"; do
  [[ "$set_cookie" == *"$attribute"* ]] || fail "session cookie lacks $attribute"
done
COOKIE="$(session_cookie "$login")"
SESSION="${COOKIE#__Host-avsm_session=}"
expect /auth/session "" 200 '"username":"tester"' "$COOKIE" >/dev/null
expect /api/v1/clients "" 200 '"clientname":"HOLT_155"' "$COOKIE" >/dev/null
expect_post /auth/logout '{}' 204 "$COOKIE" >/dev/null
expect /api/v1/info "" 401 "" "$COOKIE" >/dev/null
[[ "$(psql_admin -Atc "SELECT count(*) FROM avsm_auth.sessions")" == 0 ]] || fail "sign-out left the session in the database"

step "Refusing sign-in requests from other sites"
expect_post /auth/login "$LOGIN_BODY" 403 "" "Origin: https://evil.example.edu" >/dev/null
expect_post /auth/login "$LOGIN_BODY" 403 "" "Sec-Fetch-Site: cross-site" >/dev/null
expect_post /auth/login "$LOGIN_BODY" 200 "" "Origin: http://avsm-api:8081" "Sec-Fetch-Site: same-origin" >/dev/null

step "Revoking a token and disabling a user on the running server"
REVOKED_PASSWORD="revoked pass $(random_hex)"
add_user revoked "$REVOKED_PASSWORD"
REVOKED_COOKIE="$(session_cookie "$(expect_post /auth/login "$(login_body revoked "$REVOKED_PASSWORD")" 200)")"
# Use both once more so the server has them cached.
expect /api/v1/info "$TOKEN" 200 "" >/dev/null
expect /api/v1/info "" 200 "" "$REVOKED_COOKIE" >/dev/null
docker exec "$API" /app/avsm-api token revoke "Integration test" >/dev/null || fail "token revoke failed"
docker exec "$API" /app/avsm-api user disable revoked >/dev/null || fail "user disable failed"
wait_for_status /api/v1/info "$TOKEN" "" 403
wait_for_status /api/v1/info "" "$REVOKED_COOKIE" 401
expect_post /auth/login "$(login_body revoked "$REVOKED_PASSWORD")" 401 >/dev/null
docker exec "$API" /app/avsm-api user enable revoked >/dev/null || fail "user enable failed"
expect_post /auth/login "$(login_body revoked "$REVOKED_PASSWORD")" 200 >/dev/null

api_logs="$(docker logs "$API" 2>&1)"
for secret in "$TOKEN" "$UNUSED_TOKEN" "$READER_PASSWORD" "$AUTH_PASSWORD" "$USER_PASSWORD" "$SESSION" "$REVOKED_PASSWORD" "${REVOKED_COOKIE#*=}"; do
  [[ "$api_logs" != *"$secret"* ]] || fail "API logs leaked a secret"
done

step "Restarting with allow-lists and a trusted proxy"
# The runner acts as the reverse proxy. The dashboard network is a
# documentation range that only appears through X-Forwarded-For.
RUNNER_IP="$(docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$RUNNER")"
[[ "$RUNNER_IP" =~ ^[0-9.]+$ ]] || fail "could not read the runner's address"
start_api -e API_ALLOWED_NET="$RUNNER_IP/32" -e DASHBOARD_ALLOWED_NET=203.0.113.0/24 -e TRUSTED_PROXY_NET="$RUNNER_IP/32"
ALLOW_TOKEN="$(docker exec "$API" /app/avsm-api token create --name "Allow-list test")" || fail "token create failed"
expect /api/v1/info "$ALLOW_TOKEN" 200 "" >/dev/null
expect /api/v1/info "$ALLOW_TOKEN" 403 "" "" "X-Forwarded-For: 203.0.113.9" >/dev/null
expect_post /auth/login "$LOGIN_BODY" 403 >/dev/null
expect_post /auth/login "$LOGIN_BODY" 200 "" "X-Forwarded-For: 203.0.113.10" >/dev/null
# The client is the rightmost address that is not a trusted proxy, so an
# address the client wrote itself on the left is ignored.
expect_post /auth/login "$LOGIN_BODY" 200 "" "X-Forwarded-For: 198.51.100.7, 203.0.113.10" >/dev/null
expect_post /auth/login "$LOGIN_BODY" 403 "" "X-Forwarded-For: 203.0.113.10, 198.51.100.7" >/dev/null
expect_post /auth/login "$LOGIN_BODY" 403 "" "X-Forwarded-For: not-an-address" >/dev/null
# The web apps follow DASHBOARD_ALLOWED_NET, like sign-in.
expect /visualizer/ "" 403 "" >/dev/null
expect /visualizer/ "" 200 '<title>AV Metrics Visualizer</title>' "" "X-Forwarded-For: 203.0.113.10" >/dev/null
# Without ENABLE_DASHBOARD=true the dashboard's build is not served.
expect / "" 404 "" "" "X-Forwarded-For: 203.0.113.10" >/dev/null
# Another container is not a trusted proxy: its X-Forwarded-For is ignored,
# and only /health is open to it.
FROM="$PG" expect_post /auth/login "$LOGIN_BODY" 403 "" "X-Forwarded-For: 203.0.113.10" >/dev/null
FROM="$PG" expect /api/v1/info "$ALLOW_TOKEN" 403 "" >/dev/null
FROM="$PG" expect /health "" 200 '{"ok":true}' >/dev/null

step "Locking a username after 5 failed sign-ins from different addresses"
LOCKED_PASSWORD="locked pass $(random_hex)"
add_user locked "$LOCKED_PASSWORD"
for host in 21 22 23 24 25; do
  expect_post /auth/login "$(login_body locked 'wrong password')" 401 "" "X-Forwarded-For: 203.0.113.$host" >/dev/null
done
# Each address failed only once, so this is the username lockout: even the
# right password is refused, while other users still sign in.
expect_post /auth/login "$(login_body locked "$LOCKED_PASSWORD")" 429 "" "X-Forwarded-For: 203.0.113.26" >/dev/null
expect_post /auth/login "$LOGIN_BODY" 200 "" "X-Forwarded-For: 203.0.113.26" >/dev/null

api_logs="$(docker logs "$API" 2>&1)"
for secret in "$ALLOW_TOKEN" "$USER_PASSWORD" "$LOCKED_PASSWORD"; do
  [[ "$api_logs" != *"$secret"* ]] || fail "API logs leaked a secret"
done

step "Running database-backed Go tests"
docker exec -e API_TEST_DATABASE_URL="${ADMIN_URL}" -e API_TEST_SCHEMA_FILE=/tmp/schema.sql \
  -e TMPDIR=/tmp -w /tmp "$RUNNER" /tmp/api.test -test.run 'TestDatabaseIntegration' -test.v -test.count=1

step "Disabling the feature revokes both database logins"
# Same statement as docker-compose.api-false.yml.
psql_admin -c "DO \$\$ DECLARE r record; BEGIN FOR r IN SELECT rolname FROM pg_roles WHERE rolname IN ('metrics_reader', 'avsm_auth') LOOP EXECUTE format('ALTER ROLE %I NOLOGIN', r.rolname); PERFORM pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = r.rolname; END LOOP; END \$\$;" >/dev/null
[[ "$(psql_admin -Atc "SELECT bool_or(rolcanlogin) FROM pg_roles WHERE rolname IN ('metrics_reader', 'avsm_auth')")" == f ]] \
  || fail "metrics_reader or avsm_auth can still log in"
for attempt in {1..10}; do
  if [[ "$(http_get /health)" == *"HTTP/1.1 503"* ]]; then break; fi
  [[ "$attempt" != 10 ]] || fail "API still healthy after the login was revoked"
  sleep 1
done
step "Re-provisioning restores the login"
provision >/dev/null || fail "re-provisioning failed"
[[ "$(psql_admin -Atc "SELECT bool_and(rolcanlogin) FROM pg_roles WHERE rolname IN ('metrics_reader', 'avsm_auth')")" == t ]] \
  || fail "logins not restored"

echo 'API server PostgreSQL integration tests passed'
