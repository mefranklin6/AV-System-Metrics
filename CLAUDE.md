# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this repo is

AV control processors (Extron, Crestron, AMX, Q-SYS) send usage events (`clientname`, `timestamp`, `metric`, `action`) as authenticated JSON over HTTP to an ingest backend that stores them in a database. The repo has several independent components but no top-level build. Each component is built and tested on its own:

| Path | What it is |
| :--- | :--- |
| `Self_Hosted/` | Main backend: Go ingest service (`main.go`) + PostgreSQL, deployed with Docker Compose, plus Bash ops scripts (`update.sh`, `maintenance.sh`, `lifecycle-events.sh`) |
| `AWS_Serverless/` | Alternative backend: single-file Python Lambda (`lambda_function.py`) writing to DynamoDB; deployed by pasting into the AWS console |
| `Clients/` | Per-platform client modules (ingest contract v2) that run on control processors, and the Extron GCP driver's guide and package. `Clients/Extron ECS/metrics_client.py` is the reference implementation; the others are AI-generated and not field-tested |
| `Self_Hosted_OLD/` | Deprecated adapter that keeps the archived ExtronDatabaseConnector HTTP contract (no auth header) but writes the same `metric_events` schema. Leave it alone unless the task is about it |
| `Self_Hosted/api/` | Optional API server (`avsm-api`): a separate Go module and image that serves `metric_events` read-only to the visualizer and third-party apps (OpenAPI 3.1 spec in `openapi.yaml`). Off by default (`ENABLE_API` in `.env`). The visualizer's UI still calls it the "Analytics API" |
| `visualizer_app/metrics_visualizer/` | Flutter "Metrics Visualizer" for AV managers: loads a CSV/psql export or reads from the API server (user-account sign-in or API token), then computes usage, issue flags and forecasts on the client. Windows desktop is released; the `avsm-api` image serves the web build at `/visualizer/` |
| `monitoring_dashboard_app/monitoring_dashboard_app/` | Flutter "Monitoring Dashboard" for the help desk: live room and device status from the API server. Web first (the `avsm-api` image serves it at `/` when `ENABLE_DASHBOARD=true`); CI also builds Windows |
| `packages/avsm_client/` | Pure-Dart client for the API server (RFC 9457 errors, sign-in, desktop CA trust, SSE, `LiveStatusSync`), used by the dashboard and the visualizer |

## Commands

Self-hosted Go service (run from `Self_Hosted/`):

```sh
go test ./...                                  # all tests
go test -run TestName ./...                    # single test
go vet ./...
docker build -t metrics-ingest .               # image (Go 1.27 alpine -> distroless static)
```

API server (run from `Self_Hosted/api/`; it is its own Go module, so `go test` in `Self_Hosted/` does not cover it):

```sh
gofmt -l . && go vet ./... && go test ./...
bash ./Self_Hosted/api/api_integration_test.sh   # from repo root; needs Docker
```

`db_integration_test.go` is skipped unless `API_TEST_DATABASE_URL` points at an admin connection to a throwaway Postgres.

Self-hosted shell-script tests (run from repo root; need Bash, and on Windows Git Bash). CI runs all of them:

```sh
bash ./Self_Hosted/update_test.sh
bash ./Self_Hosted/maintenance_test.sh
bash ./Self_Hosted/maintenance_integration_test.sh   # needs Docker; starts a throwaway postgres:18-alpine
```

AWS Lambda tests (run from the **repo root**, because the test imports `AWS_Serverless.lambda_function` and stubs `boto3`):

```sh
python -m unittest AWS_Serverless.test_lambda_function
python -m unittest AWS_Serverless.test_lambda_function.ConfigTests.<test_name>
```

Python client tests (run from **inside** the client directory, because they `import metrics_client`; offline, no hardware needed):

```sh
cd "Clients/Extron ECS" && python -m unittest test_metrics_client
cd Clients/AMX_AI_Generated && python -m unittest test_metrics_client
```

Crestron client check (compiles `MetricsClient.cs` in-process via PowerShell):

```powershell
pwsh Clients/Crestron_AI_Generated/test_metrics_client.ps1
```

Q-SYS client check (Lua 5.3 + rapidjson with mock `Timer`/`HttpClient`; from `Clients/QSC_AI_Generated/`, needs Docker):

```sh
docker run --rm -v "$PWD:/src:ro" -w /src alpine:3.22 sh -c 'apk add --no-cache lua5.3 lua5.3-rapidjson >/dev/null && lua5.3 test_metrics_client.lua'
```

CI (`.github/workflows/clients.yml`, Ubuntu) runs all four client checks on changes under `Clients/`.

Flutter visualizer (from `visualizer_app/metrics_visualizer/`):

```sh
flutter pub get
flutter analyze
flutter test                                   # unit, widget and accessibility-guideline tests
flutter test test/analytics                    # one directory
flutter build windows --release                # what CI (.github/workflows/visualizer-app.yml, windows-latest) builds and ships
flutter run -d windows
flutter build web --release --no-web-resources-cdn --base-href /visualizer/   # what self-hosted-ghcr.yml puts in the avsm-api image; catches dart2js-only errors (e.g. int64 literals) that VM tests miss
```

The visualizer predates the current `dart format` style: do not run `dart format` on it (it rewrites whole files). Both visualizer workflows pin Flutter 3.50.1, like the dashboard's.

Monitoring dashboard (from `monitoring_dashboard_app/monitoring_dashboard_app/`) and its client package (from `packages/avsm_client/`). CI (`monitoring-dashboard-app.yml`) pins Flutter 3.50.1:

```sh
flutter analyze && flutter test                # includes meetsGuideline runs at 320/1280 px, 1x/2x text, every theme
flutter build web --release --no-web-resources-cdn
flutter build windows --release
dart format --output=none --set-exit-if-changed . && dart analyze --fatal-infos && dart test   # in packages/avsm_client
```

## Architecture and cross-cutting contracts

### Ingest contracts

Two contracts exist. **v2** ([Ingest_Contract_v2.md](Ingest_Contract_v2.md), JSON Schema `Ingest_Contract_v2.schema.json`) is what every client module and the GCP driver send, and only the self-hosted server accepts it (`POST /v2/ingest`, `Self_Hosted/ingest_v2.go`). **v1** stays for the AWS backend and for rooms not yet moved; the v1 client modules live at the `clients-v1-final` tag.

v2 in short: one request is one batch from one client and one program run (`run` UUID, records numbered by `seq` from 1), with `manifest`, `state`, `event` and `measure` records and an optional status snapshot every `interval_s`. Limits: 64 KB body, 50 records, 32 KB / 256 subjects per manifest, 8 KB status, 64-character IDs and labels. Success is `200` with `accepted` + `duplicates` + `rejected` adding up to the records sent; warnings never mean failure. Programmers pass names; IDs come from names by the contract's rule (`Projector 1` -> `projector-1`), and types and roles are guessed from the word lists in `Clients/Developer Guide/README.md`. A change to the v2 contract must be made in the contract, its schema, `ingest_v2.go`, the four client modules, the GCP driver (built in a separate private repo), the Developer Guide and the READMEs.

The v1 contract is still duplicated in `Self_Hosted/main.go` (`/metrics`) and `AWS_Serverless/lambda_function.py`, so keep those two copies in sync:

- Three body shapes: a single object, a bare list, or `{"messages": [...]}`.
- Limits: 10 KB body, 25 messages per request, 128 characters each for `clientname`/`metric`/`action`. All four fields are required.
- `Authorization: Bearer <token>` (constant-time compare), optional `ALLOWED_NET` CIDR allow-list.
- Success is `201 {"ok": true, "count": N}`. Validation failures return `400` with a per-index `errors` array, and the whole batch is rejected.
- Self-hosted only: a `Heartbeat` message may carry an optional `status` snapshot (`status.go`). An invalid snapshot is dropped with a `warnings` entry in the `201` response and never rejects the batch. The Lambda ignores the field.

### Data model

v1: `metric_events`. `sort_key` is `<UTC timestamp with nanoseconds>Z#<uuid v4>`. This is the DynamoDB sort key (`sk`, partition key `clientname`), and the self-hosted schema keeps the same column so the two backends produce comparable data. Standard actions are `Started`, `Stopped`, `Trace`, `Connected`, `Disconnected`, and `Heartbeat` (whose `metric` is `Ok`); `custom()` allows any other action. Production data mixes button traces like `Btn_Volume_Up Pressed`/`Trace` with device state like `Projector_1`/`Started`, plus `Program Audio Volume`/`Level 31 (Device -18.8)`.

v2 (self-hosted only): `v2_runs` (one row per client and run: manifest subjects keyed by ID, latest status, clock skew), `v2_records` (every accepted record, unique on client/run/seq, never purged) and `v2_contact` (accepted batches per client per UTC hour of receipt; the availability history, since v2 has no heartbeats). Client names are stored in upper case. `metric_events` stays as v1 history.

### Self-hosted service internals

- `schema.sql` is embedded with `//go:embed` and re-applied on every startup, so it must stay idempotent (`IF NOT EXISTS`, guarded `DO $$` migrations). It is also loaded directly by `maintenance_integration_test.sh`.
- `store.go` writes each request in one transaction: it upserts the per-client `client_status` row (presence, latest status snapshot), inserts `metric_events`, and sends one `pg_notify('avsm_events', ...)` per accepted message plus one per stored snapshot, for live monitoring. Payloads never include `source_ip`. Heartbeat rows are throttled to one per client per `HEARTBEAT_STORE_INTERVAL` bucket of `event_timestamp`; every heartbeat still updates `client_status`. `db_integration_test.go` covers this and runs only when `INGEST_TEST_DATABASE_URL` is set (CI provides a Postgres service).
- The heartbeat purge runs as a goroutine at startup and then every 24h. It deletes `action = 'Heartbeat'` rows older than `HEARTBEAT_RETENTION_DAYS` in committed batches, using the `id = ANY(ARRAY(...))` form on purpose; the comment in `main.go` explains the query-plan reason. Each pass records its state in the single-row `heartbeat_purge_status` table. `maintenance.sh` refuses to run unless that row shows a recent successful pass, and a crash that leaves `running` deliberately blocks maintenance.
- `ingest_v2.go` parses and checks a v2 batch (envelope problems are RFC 9457 `400`s; record problems reject that record only). `ingest_v2_store.go` stores it in one transaction: upserts `v2_runs`, inserts `v2_records` (duplicates by client/run/seq are counted, not stored), adds one to the hour's `v2_contact` row, and sends `v2_record` and `v2_batch` notices on the same `avsm_events` channel. There is no bridge into `metric_events` or `client_status`; the API server reads the v2 tables directly.
- The service refuses to start if `BEARER_TOKEN` or the password in `DATABASE_URL` still has the `.env.example` placeholder value. The Compose `postgres` entrypoint and the Lambda make the same check.
- `metrics-ingest healthcheck` is a subcommand used by the Docker healthcheck, because the distroless image has no curl.

### Self-hosted deployment and ops scripts

- Operators download the Compose files, `.env.example`, and the scripts straight from `raw.githubusercontent.com/.../main/Self_Hosted/`, and the GHCR image is published on every push touching `Self_Hosted/**` (tags `main`, `latest`, `sha-<commit>`). **Anything merged to `main` under `Self_Hosted/` reaches production installs on their next update.**
- `docker-compose.yml` is always combined with either `docker-compose.database-expose-false.yml` (a no-op) or `-true.yml` (publishes the Postgres port), selected through `COMPOSE_FILE` in `.env`.
- `update.sh` does a three-way merge of `.env` using the previously installed `.env.example` as the base. New settings must be added to `.env.example` to reach existing installs, and renaming or removing a key shows up as "retired". It validates the config before touching live files, refuses Postgres major-version changes, offers a `pg_dump` backup to `.avsm-backups/` or to a workstation over SCP, and never runs `down -v`.
- `lifecycle-events.sh` is sourced by both `update.sh` and `maintenance.sh`. It records their start and outcome as `Trace` rows with `clientname = 'AVSM-System'` by running `psql` inside the postgres container.
- The Compose stack is hardened on purpose: non-root users, `cap_drop: ALL`, read-only root filesystem, tmpfs, resource limits, and an internal-only `db_net`. Keep these settings when editing it.
- The shell tests copy the real scripts into temp dirs and put mock `docker` binaries on `PATH`. Update the mocks when a script starts calling Docker in a new way.

### Clients

Every client module (`Clients/Extron ECS/metrics_client.py` is the reference; AMX, Crestron and Q-SYS ports) sends contract v2 and exposes the same calls in its language's style: `declare`, `power`, `connection`, `source`, `mute`, `level`, `page`, `occupancy`, `sharing`, `fault`, `state`, `press`, `hold`, `release`, `event`, `measure`, `flush`. Invalid calls log an error and return false; they never raise into control code. Each client numbers records when they go into a batch, ends batches before the 60,000-byte budget, requeues failed records ahead of newer ones with the same `seq`, backs off (honoring `429 Retry-After`; an explicit flush skips the wait), caps its queue (dropping the oldest non-manifest records, counted in `status.dropped`), skips repeated states, keeps one queued `level` per subject, repeats a measure at most hourly, and sends a status snapshot on its own timer. The Extron client falls back to a mock `extronlib.Wait`, so it also runs as a plain Python 3 client on a workstation. Keep the four clients, the Developer Guide and the contract's "Client behavior" and "Client API" sections in sync. The GCP driver implements the same logic as rows of a driver.

### API server and visualizer

- The API server is optional and fully separate from ingest. `COMPOSE_FILE` also includes `docker-compose.api-${ENABLE_API}.yml`. The `-true` overlay runs a one-shot `api-db-provision` (the image's `provision` subcommand; it is the only API container that gets owner credentials) and then `avsm-api`. The `-false` overlay runs `api-db-disable`, which sets the API's database roles (`metrics_reader`, and `avsm_auth` once it exists) to `NOLOGIN` and ends their sessions, so turning the feature off revokes database access.
- `update.sh` renames settings through `RENAMED_SETTINGS` (old `ANALYTICS_*` keys to `API_*`) in both the local `.env` and the previous template before the three-way merge, so values carry over.
- Provisioning is idempotent. It creates the `metrics_reader` role with column-level `SELECT` that excludes `source_ip` and `sort_key`, read-only session defaults and a statement timeout; creates the admin-owned `avsm_auth` schema (`users`, `sessions`, `api_tokens`) and the `avsm_auth` role with DML on that schema only; grants the reader `SELECT` on `client_status` and `v2_contact` and column-level `SELECT` on `v2_runs` and `v2_records` (no `source_ip`); and builds five indexes `CONCURRENTLY` (three partial ones on `metric_events`, two on `v2_records`). The indexes live in provisioning rather than `schema.sql` because the ingest service applies the schema under a short startup timeout.
- At startup the API checks that `metrics_reader` cannot write and that `avsm_auth` cannot reach event data, and refuses to run otherwise. Every data query runs in a `READ ONLY` transaction on its own pool; sign-in data uses a second pool.
- Auth: apps send `Authorization: Bearer` with a named token created by the `token create` subcommand (`cli.go`); people sign in at `/auth/login` with users from `user add` and get a `__Host-avsm_session` cookie. Tokens and session IDs are stored as SHA-256 digests, passwords as argon2id (`credentials.go`). Lookups are cached for 30 s, so a revoke or disable takes up to 30 s. `API_ALLOWED_NET` applies to tokens and `DASHBOARD_ALLOWED_NET` (empty falls back to `API_ALLOWED_NET`) to sign-in and cookies; `X-Forwarded-For` is used only from `TRUSTED_PROXY_NET`. The username lockout is in memory, so the CLI cannot clear it.
- Live status (`monitor.go`, `monitor_pg.go`, `status_handlers.go`) is an in-memory engine. It loads `client_status` and the latest state events after every (re)connect, plus each v2 room's latest run and states (`monitor_v2.go`), then follows `LISTEN avsm_events`, so the ingest notify payloads in `Self_Hosted/store.go` and `ingest_v2_store.go` are its input contract. v2 devices are keyed by their manifest label; a room's `contract` says which contract it last used. `/api/v1/records` and `/api/v1/runs` serve v2 data, and `/api/v1/heartbeats` merges `v2_contact` batch counts for v2 rooms. Attention summaries (`monitor_text.go`) state facts only, with no causes, actions, clock times or elapsed times; `TestAttentionWording` checks them against a forbidden-word list.
- The live stream (`stream.go`, `GET /api/v1/stream`, Server-Sent Events) is fed by the engine's publish hook, which runs while the engine is locked, so the stream position in a snapshot response matches the state it returns. Streams bypass the 3-in-progress limiter and have their own caps (5 per token or user and address, 200 per server). They re-check their credential every 30 s, and set a write deadline on every flush because the server's `WriteTimeout` would otherwise end them.
- Errors are RFC 9457 `application/problem+json` with a `code` extension member. A change to endpoints, parameters or error codes must be made in `handlers.go`/`store.go`, `openapi.yaml`, `api/README.md`, the visualizer's `lib/data/api_client.dart`, and `packages/avsm_client`.
- The image serves the web apps (`webapp.go`, files from `/app/web`; each folder with an `index.html` is one app, and `/<dir>` redirects to `/<dir>/`) with their own CSP, `no-cache` and content-digest ETags, under `DASHBOARD_ALLOWED_NET`: the Monitoring Dashboard at `/` (only with `ENABLE_DASHBOARD=true`, default `false`; `main.go` drops the top-level build otherwise, while live status and its endpoints always run) and the visualizer at `/visualizer/` (built with `--base-href /visualizer/`). The Dockerfile takes them from optional `dashboard` and `visualizer` build contexts; `self-hosted-ghcr.yml` builds both with Flutter and passes them, so **changes under `monitoring_dashboard_app/`, `visualizer_app/` or `packages/avsm_client/` also publish the `avsm-api` image to production installs**. Without the contexts the image serves the API only (the Compose integration test builds it that way). Same-origin hosting is why the served apps need no `API_CORS_ORIGINS`; CORS stays for apps hosted elsewhere.
- TLS is built in (`tlsconf.go`): `TLS_MODE` is `self-signed` (Compose default; a name-constrained private CA and server certificate in the `api_tls` volume, CA served at `/ca.crt`), `provided` (`tls/tls.crt` and `tls/tls.key` mounted at `/tls`, reloaded on change) or `off` (the binary's default, for a TLS proxy). HSTS is sent only in `provided` mode. The port is 8443.
- `update.sh` duplicates the API database-password, session-duration, live-status (`MONITOR_*`, `STATUS_LOOKBACK_DAYS`), `ENABLE_DASHBOARD` and TLS checks from `config.go`/`provision.go`/`tlsconf.go`, and `api_integration_test.sh` repeats the `NOLOGIN` statement from the `-false` overlay. Keep those copies in sync.
- Visualizer layout:
  - `lib/data`: models (v1 `MetricEvent`, v2 `V2Record`/`V2Run`), the CSV/psql importer and the JSON Lines importer (`recommendedExportCommand` exports v1 events, v2 runs and records, and hourly contact counts in one file), the API client, demo data. `api_client.dart` keeps the visualizer's error wording and paging but delegates transport, sessions, retries, cancellation and CA trust to `packages/avsm_client` (`getJson`).
  - Sign-in: `AppState.signIn`/`restoreSession`/`signOut` hold one `AvsmClient` session; a `401` in session mode ends it. On the web, account sign-in is offered only when the API address is the page's own origin (`accountSignInPossible`), because the server accepts sign-in only from pages it serves. The password is never stored; the username, the sign-in choice and a trusted CA PEM (desktop) are in `SettingsState`.
  - `lib/analytics`: a pure-Dart engine with no Flutter imports; it runs in an isolate. Its `README.md` documents session semantics. Both contracts become one timeline of `ClassifiedEvent`s (a `TimelineEvent` with its meaning): v1 events through `MetricClassifier` (the Event recognition settings), v2 records through `v2_timeline.dart` (the contract's "What the data means"). `test/analytics/golden_test.dart` freezes every demo figure in `test/fixtures/golden_demo.txt` (regenerate with `AVSM_UPDATE_GOLDEN=1` only for an intended change), and `v2_timeline_test.dart` checks that the guide's example session gives the same figures from v1 events and v2 records.
  - `lib/state`: `ChangeNotifier`s.
  - `lib/ui`: theme, shared accessible widgets and screens.
- Event semantics come from the platform-neutral `Implementation_Guide.md` (repo root), which says what programs report, and the contract's "What the data means" section. For v1 data the classifier's defaults implement the guide's "v1 history" forms, and every rule is configurable in Settings. The Extron ControlScript template is only one implementation whose names the defaults accept, so do not add rules that assume a specific program. Never interpret what a control does: help-labelled events are counted, not explained. Issue text states what the data shows and suggests neutral follow-ups for AV analysts; it does not assume a help desk, tickets or training needs. `AVSM-System` is excluded from analysis.
- Monitoring dashboard: `LiveStatusSync` (in `packages/avsm_client`) applies a stream message to a dataset only when it comes from the same server instance with a position after that dataset's snapshot, and reloads everything on `reset`. Its wording follows the server's attention rules (facts only); `test/status/format_test.dart` uses the server's forbidden-word list. `lib/ui/theme/*` and `lib/ui/widgets/focus_ring.dart` are copies of the visualizer's files (same paths); keep them in sync. The app has its own `ACCESSIBILITY.md`.
- Accessibility is a release requirement for both Flutter apps: target WCAG 2.2 AA, VPAT and higher-ed ITPR. Every chart needs a text summary and a table view. Every animation must go through the app's motion settings, which honor reduce motion. Screens are tested with `meetsGuideline` at 200% text and narrow widths. `ACCESSIBILITY.md` is the ACR/VPAT basis, so update it when behavior changes.
- The root `.gitignore` started as a Python template. Its directory rules are anchored (`/lib/`, `/parts/`, ...) because unanchored ones silently excluded the app's `lib/` and `lib/ui/screens/parts/`, and `*.manifest` needs the explicit exception for `windows/runner/runner.exe.manifest`. Check `git status --ignored` when adding new folders.
