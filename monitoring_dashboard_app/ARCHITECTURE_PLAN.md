# Realtime Monitoring Dashboard: Architecture Plan

Branch: `monitoring_dashboard` (all work stays here until the whole feature is ready to merge).
Audience: principal architect. Sections 1–6 are the architecture overview; sections 7–10 are the build plan.

---

## 1. Context

AV System Metrics records usage events for later analysis. The Metrics Visualizer is built for AV managers looking back over weeks or months. The AV Help Desk needs something different: a live view of which rooms and devices are online, offline, disconnected, or changing state repeatedly *right now*, updated within seconds of a processor reporting a change.

Goals:

1. A Flutter **Monitoring Dashboard** (web and mobile web first, desktop supported) that updates within about 2 seconds of the server receiving a status change. From the device change to the dashboard, the delay is set by the client's normal flush timer (10 seconds by default). The accepted maximum is about 1 minute.
2. A **public API** (OpenAPI 3.1, bearer tokens) for custom apps, covering history *and* live status, so third parties see exactly what the dashboard sees.
3. **Built-in TLS** with a campus CA certificate or a generated self-signed one for testing, used by both the API and the dashboard.
4. **Dashboard sign-in** with admin-assigned usernames and passwords, plus a CIDR allow-list.
5. **Neutral, factual wording.** The dashboard reports what the data shows and never diagnoses. For example, it says "Projector 1 in SCI-101 changed between Connected and Disconnected 6 times in the last 30 minutes", never "Replace the network cable".

Decisions already made with you:

- Grow the untested `Self_Hosted/analytics_api` into **one API server** that also hosts the dashboard, and rename it now.
- Add an **optional `status` snapshot to heartbeats**. The change is backward compatible.
- **The hosting target is self-hosted.** AWS Serverless support will be planned separately later.
- **v1 is view-only.** Acknowledge and notes come in a later phase.
- **Scale target is 300 to 1,500 processors per server.**

---

## 2. Target architecture

```text
                                   private network
 ┌────────────────┐  HTTP POST /metrics   ┌──────────────────┐
 │ AV processors  │ ────────────────────> │ metrics-ingest   │  (unchanged contract; new optional
 │ Extron/Crestron│  events + heartbeats  │ (Go)             │   heartbeat "status" field)
 │ AMX / Q-SYS    │  (+ status snapshot)  └───────┬──────────┘
 └────────────────┘                               │ INSERT metric_events
                                                  │ UPSERT client_status
                                                  │ pg_notify('avsm_events')   ← new
                                          ┌───────▼──────────┐
                                          │ PostgreSQL 18    │
                                          └───────▲──────────┘
                     metrics_reader (read-only)   │   avsm_auth (own schema only)
                                          ┌───────┴──────────────────────────────┐
                                          │ avsm-api (Go)  ← evolved analytics_api│
                                          │  • TLS (campus CA or self-signed)     │
                                          │  • history API  /api/v1/events …      │
                                          │  • status engine (in memory) ← LISTEN │
                                          │  • status API   /api/v1/status/…      │
                                          │  • live stream  /api/v1/stream (SSE)  │
                                          │  • sign-in      /auth/…               │
                                          │  • hosts web apps: /  and /visualizer/│
                                          └───────┬──────────────────────────────┘
                              HTTPS (one port, one certificate, one origin)
              ┌───────────────────────┼──────────────────────────┐
     Monitoring Dashboard     Metrics Visualizer          Custom apps / scripts
     (web, mobile web,        (web or desktop;            (bearer token)
      desktop; sign-in)        sign-in or token)
```

The principles behind this layout:

- **Ingest stays small and stays on the critical path alone.** It gains one optional field, one small table write, and a `pg_notify`. It does not serve people.
- **PostgreSQL is the only message bus.** `LISTEN/NOTIFY` carries change notifications from ingest to the API, so no Redis, NATS, or MQTT is added to the stack.
- **The server owns status.** The server, not each browser, works out "offline", "disconnected", and "repeated changes". Every dashboard and every API client therefore sees the same answer.
- **One origin for people.** The dashboard and the visualizer web build are served by the API server, so there is no CORS. One certificate and one allow-list configuration cover everything people use.
- **Least privilege stays intact.** History and status queries still run as the read-only `metrics_reader` role, behind its existing startup self-check. Users, sessions, and tokens live in a separate schema reached through a separate role that cannot read events.

---

## 3. Key technology decisions

| Topic | Decision | Why |
| --- | --- | --- |
| Push to dashboard | **Server-Sent Events** (`GET /api/v1/stream`) | Updates only flow from server to client. SSE is plain HTTP, so it passes through campus proxies. IIS ARR only needs response buffering turned off (section 7). It reconnects on its own and resumes with `Last-Event-ID`, which suits phones switching networks. It works with `curl -N`, cookie auth in browsers, and bearer tokens elsewhere. WebSockets add a second protocol and buy nothing here. |
| Ingest → API signal | **PostgreSQL `LISTEN/NOTIFY`** plus a catch-up query on reconnect | Needs no new infrastructure. Notifications are delivered only after commit, and a catch-up query by `received_at` covers any gap. |
| Outbound webhooks | **Later phase** (optional) | Useful for pushing into Teams or ticketing tools. Custom apps can use the SSE stream in the meantime. |
| API description | **OpenAPI 3.1** (already used). Borrow OpenAV conventions; do not adopt OpenAV as the API. | See section 4. |
| Error format | **RFC 9457 `application/problem+json`**, keeping our `code` as an extension member | This matches OpenAV and the wider industry. It is a breaking change, but nothing has been deployed yet, so now is the cheapest time to make it. |
| Dashboard auth | Username + password (argon2id) → server-side session in an `HttpOnly; Secure; SameSite=Strict` `__Host-` cookie | This is standard practice for browser sessions. Tokens never sit in JavaScript-reachable storage. |
| API auth | Bearer tokens, **named and managed by CLI**, stored as SHA-256 hashes | Tokens can be revoked one app at a time without a restart. They replace the `ANALYTICS_API_TOKEN` list in `.env`. |
| TLS | Terminated in the Go server: `TLS_MODE=self-signed \| provided \| off` | Built-in TLS lets the IP allow-list see real client addresses, enables HTTP/2 (so many SSE tabs do not hit the browser's connection limit), and removes the reverse-proxy requirement. Reverse proxies remain supported. |

---

## 4. OpenAPI vs. a modified OpenAV API

**What OpenAV Cloud is.** OpenAV Cloud ([openav.cloud](https://www.openav.cloud/), [specifications repo](https://github.com/OpenAVCloud/specifications)) is a set of vendor-led *guidelines* for cloud-to-cloud REST APIs. Version 1.0 was released 2026-06 and a 1.1 PDF followed in 2026-08. It defines `GET /v1/devices`, `/v1/devices/{deviceId}`, and `/capabilities`; a `deviceState` field (for example `ONLINE`); cursor pagination; RFC 9457 errors; and OAuth 2.0 client credentials.

**What it lacks for our use:**

- It has no rooms or systems model. Our core unit is a room (`clientname`).
- It defines no event, history, or status-change resources. The section on events is marked "to be expanded".
- Its auth targets cloud-to-cloud OAuth. Our deployment is on-prem with static bearer tokens.
- No license is published, and there is no machine-readable spec to build against.

**Recommendation.** Keep our own OpenAPI 3.1 document and make it *OpenAV-informed*:

- Use `/v1` path versioning, as we already do.
- Use opaque cursor pagination, as we already do.
- Adopt RFC 9457 errors (new).
- Name device state values compatibly (`ONLINE`/`OFFLINE`-style enums).
- Prefer events over polling.

If a vendor aggregator later needs it, add a thin read-only `/openav/v1/devices` facade over the status engine. That facade is out of scope for this plan.

---

## 5. Status model (what the Help Desk sees)

### Inputs

| Source | Gives |
| --- | --- |
| Heartbeat (`action = Heartbeat`) and **any** accepted request | Room is reachable. "Last seen" is based on `received_at` (the server clock), never the processor clock. |
| `Connected` / `Disconnected` events | Communication state per device (`metric`). |
| `Started` / `Stopped` events | Power state per device and for system power. Matching uses the default names from `Implementation_Guide.md` and is configurable on the server. |
| Optional heartbeat `status` snapshot (new) | The processor's own last-known state of every device and of system power, plus its heartbeat interval. This corrects drift: if a `Disconnected` event was lost, or a device was removed from the program, the next heartbeat sets the record straight. |

### Derived states

| Level | State | Rule |
| --- | --- | --- |
| Room | **Online** | Last heard within the offline threshold. |
| | **Offline** | Nothing heard for `max(3 × declared or observed heartbeat interval, MONITOR_OFFLINE_MIN)`. |
| | **No heartbeats** | Never sent a heartbeat. Shown as unknown, not offline (the same convention the visualizer uses). |
| Device | **Connected / Disconnected** | The latest event by `event_timestamp`. Late buffered events never move state backwards, but they still count toward history. |
| Device or room | **Repeated changes** | At least `MONITOR_FLAP_MIN_CHANGES` changes within `MONITOR_FLAP_WINDOW` (defaults: 4 changes in 30 minutes). |

### Attention items

Attention items are the dashboard's main list. Each item carries structured facts plus a one-sentence summary. Items are ordered by kind and recency. Severity words are not used.

| Kind | Example summary |
| --- | --- |
| Room offline | "SCI-101 has not reported for 7 minutes. It normally reports every 60 seconds. Last report: 14:02." |
| Device disconnected | "Projector 1 in SCI-101 has been Disconnected since 13:55 (12 minutes)." |
| Repeated changes | "Projector 1 in SCI-101 changed between Connected and Disconnected 6 times in the last 30 minutes. Last change: Disconnected at 14:02." |
| Room repeatedly offline | "SCI-101 went offline and came back 3 times in the last 2 hours." |

**Wording rules** (enforced by tests on the templates, and documented the same way as the visualizer's issue text):

- State counts, durations, times, and last values.
- Never state a cause, a recommended action, or a judgement such as "failing", "bad", or "critical".
- Do not assume a ticketing system.
- Exclude `AVSM-System`.

---

## 6. Proposed changes to existing systems

| Component | Change | Compatibility |
| --- | --- | --- |
| **Ingest contract** (`Self_Hosted/main.go`, Developer Guide) | Accept an optional `status` object, only on `Heartbeat` messages. Limits: 4 KB serialized and at most 64 entries. If `status` is invalid, ingest keeps the message, drops the `status`, and returns `201` with a `warnings: [{index, warning}]` array. Rejecting the whole batch would make clients drop real events. | Old clients are unaffected. Clients check only `ok` and `count`, so the extra `warnings` field is safe. |
| **Ingest storage** (`schema.sql`, `main.go`) | New table `client_status`, one row per client: `last_seen_at`, `last_heartbeat_at`, `heartbeat_interval_s`, `status` JSONB, `status_at`, `client_version`, `program_start`. Ingest upserts it in the same transaction as the event insert. Ingest also sends `pg_notify('avsm_events', …)` with a compact payload for each accepted event and each status change. The payload never includes `source_ip`. | Additive and idempotent (`IF NOT EXISTS`). |
| **Heartbeat storage** | New setting `HEARTBEAT_STORE_INTERVAL` (default `5m`). Every heartbeat updates `client_status` and fires a notify, but a `metric_events` row is stored at most once per client per interval. With 60-second heartbeats from 1,500 processors, row volume stays at today's 5-minute level (about 430k rows a day). The visualizer's hourly coverage is unaffected. | The behaviour change is documented, and the per-hour heartbeat counts in the Analytics API README are updated. |
| **AWS Lambda** (`lambda_function.py`) | **Out of scope; AWS support will be planned separately later.** Nothing under `AWS_Serverless/` changes. Clients stay backend-agnostic, because the Lambda already ignores unknown message fields such as `status`. The Developer Guide marks `status` as "self-hosted only for now". | Unchanged. |
| **`Self_Hosted_OLD`** | None. It cannot drive the dashboard, and the README will say so. | Unchanged. |
| **Analytics API → `avsm-api`** | Rename `Self_Hosted/analytics_api` to `Self_Hosted/api`, and the image to `…/avsm-api`. Keep all history endpoints. Add status, stream, and auth endpoints; TLS; RFC 9457 errors; named tokens; two database roles; hosting for the web apps. Raise the per-token concurrency cap for streams separately (SSE connections are long-lived). | It is on `main` but has never been enabled at any known site. `update.sh` migrates the `ANALYTICS_*` keys (see below). The old env tokens stop working, and the updater says so. |
| **Database provisioning** (`provision.go`) | Keep `metrics_reader` (read-only, existing self-check) and add `SELECT` on `client_status`. Add role `avsm_auth` with DML on schema `avsm_auth` only (`users`, `sessions`, `api_tokens`, `login_failures`). Add a concurrent partial index on `(clientname, metric, event_timestamp DESC) WHERE action IN ('Connected','Disconnected','Started','Stopped')` so the status engine can rebuild quickly at startup. | Idempotent, using the existing pattern. |
| **Compose** | Replace `docker-compose.analytics-{true,false}.yml` with `docker-compose.api-{true,false}.yml`. Services: `api-db-provision`, `avsm-api`, and `api-db-disable` (which sets both roles to `NOLOGIN`). Add a `api_tls` volume for generated certificates and an optional `./tls:/tls:ro` mount for a provided certificate. Keep the hardening as it is: non-root user, `cap_drop: ALL`, read-only root filesystem, tmpfs. | `COMPOSE_FILE` in `.env.example` changes. |
| **`.env.example`** | New keys: `ENABLE_API`, `API_HOST`, `API_PORT` (default `8443`), `API_DB_PASSWORD`, `API_AUTH_DB_PASSWORD`, `API_ALLOWED_NET`, `DASHBOARD_ALLOWED_NET`, `TRUSTED_PROXY_NET`, `TLS_MODE`, `TLS_HOSTNAMES`, `SESSION_IDLE_TIMEOUT`, `SESSION_MAX_AGE`, `MONITOR_OFFLINE_MIN`, `MONITOR_FLAP_WINDOW`, `MONITOR_FLAP_MIN_CHANGES`, `HEARTBEAT_STORE_INTERVAL`, plus the image and limit keys. | `ANALYTICS_*` keys show as retired. |
| **`update.sh`** | Map `ENABLE_ANALYTICS_API` → `ENABLE_API` and `ANALYTICS_DB_PASSWORD` → `API_DB_PASSWORD`. Replace the analytics token checks with checks for the new secrets and TLS settings (mode, hostnames, and that a provided certificate and key exist). Update the mock `docker` binaries in `update_test.sh`. | Tested in `update_test.sh`. |
| **Clients** (all four) | See section 6a. | Backward compatible with every server. |
| **Metrics Visualizer** | Add sign-in with a dashboard account as an option; bearer tokens still work. Parse RFC 9457 errors. Trust a campus CA or a pinned self-signed certificate on desktop. Its web build is served from `/visualizer/` on the API server, so `ANALYTICS_CORS_ORIGINS` is no longer needed. Move its transport, auth, and error layer onto the shared Dart package (section 8). | Documented in its README and in `ACCESSIBILITY.md` (sign-in screen). |
| **CI** | `self-hosted-ghcr.yml` builds both Flutter web bundles (with CanvasKit/skwasm and fonts bundled, no CDN, because sites may have no internet access) and copies them into the `avsm-api` image. Add a new `monitoring-dashboard-app.yml` (analyze, test, web build, Windows build). Note: **changes to the dashboard app will now publish the API image to production installs.** | New GHCR package; ROLLOUT step 3 (make it public) applies. |
| **Docs** | Rewrite `analytics_api/README.md` and `ROLLOUT.md` as the API server docs. Update the Developer Guide (`status` field, `warnings`), `Implementation_Guide.md` (recommend a 60-second heartbeat for monitored rooms; explain that the snapshot is automatic and kept out of history), `Self_Hosted/README.md`, the root README (a short "Live monitoring" section in the owner's voice), and `CLAUDE.md` (new sync points). | — |

### 6a. Client changes

The Extron client (`Clients/Extron ECS/metrics_client.py`) is the reference and moves to version 2.2.0. The same changes then go into AMX (Python), Crestron (C#), and Q-SYS (Lua).

1. **Last-known-state table.** The client fills it automatically from the calls programs already make. `connected()` and `disconnected()` set a device's connection state, and `start()` and `stop()` set its power state. Traces and custom events are ignored. The table holds at most 64 entries and needs no extra code in the control program. Add `clear_status()` for programs that rebuild their device list.
2. **Status heartbeat.** `heartbeat()` attaches the snapshot and queues the heartbeat like any other event, so it is sent on the normal flush timer. If the snapshot would push a batch past the 10 KB body limit, the client closes that batch early and starts a new one. Example:

   ```json
   {"clientname":"SCI-101","timestamp":"2026-12-11T14:05:00Z","metric":"Ok","action":"Heartbeat",
    "status":{"v":1,"interval_s":60,"client":"extron-python/2.2.0","program_start":"2026-12-11T08:00:00Z",
              "devices":{"System Power":{"power":"Started"},
                         "Projector 1":{"connection":"Connected","power":"Started"}}}}
   ```

   It is controlled by the `send_status=True` and `heartbeat_interval` constructor options.
3. **No flushing changes.** Batching and the flush timer stay as they are, so the processor does no extra work. The 10-second default flush stays well inside the 1-minute target.
4. **Guidance.** Recommend a 60-second heartbeat for rooms the Help Desk monitors. The ingest server's `HEARTBEAT_STORE_INTERVAL` keeps storage flat.

---

## 7. API server design (`Self_Hosted/api`, Go module `avsm-api`)

### Endpoints

All endpoints are in `openapi.yaml`, which is embedded in the binary and served at `/openapi.yaml`.

| Path | Auth | Purpose |
| --- | --- | --- |
| `GET /health` | none | Health check (unchanged). |
| `GET /api/v1/info` | token or session | Server time, data coverage, purge status. New fields: `tls` (mode, `expires_at`) and the status engine's state. |
| `GET /api/v1/clients`, `/events`, `/summary`, `/heartbeats` | token or session | History (unchanged except the error format). |
| `GET /api/v1/status/clients` | token or session | Snapshot of every room: presence, device counts by state, attention count. |
| `GET /api/v1/status/clients/{clientname}` | token or session | Devices with state and `since`, recent events (last 24 hours, capped), and the room's attention items. |
| `GET /api/v1/status/attention` | token or session | Open attention items, with facts and summaries. |
| `GET /api/v1/stream` | token or session | SSE. Event types: `event` (new non-heartbeat row), `client` (presence or snapshot change), `device`, `attention` (opened, updated, closed), and `reset` (the client resumed too late and must reload the snapshot). Takes an optional repeatable `client=` filter. Sends a keep-alive comment every 15 seconds. `id` is a monotonic sequence held in a ring buffer of about 10,000 messages for `Last-Event-ID` resume. Individual heartbeats are **not** pushed; only transitions are. |
| `POST /auth/login`, `POST /auth/logout`, `GET /auth/session`, `POST /auth/password` | — / session | Dashboard sign-in, and users changing their own password. |
| `GET /` and `GET /visualizer/` | allow-list | Static Flutter web builds served with a strict CSP (`'wasm-unsafe-eval'` allowed for Flutter). |

### Internals

New packages sit alongside the existing `server.go`, `store.go`, `ratelimit.go`, and `cursor.go`, which are reused:

- **`tlsconf`.** In `self-signed` mode it generates a private CA and a server certificate on first start, with SANs from `TLS_HOSTNAMES`, stored in the `api_tls` volume. The server certificate renews itself when fewer than 30 days remain. The CA is served at `/ca.crt` so testers can install it, and its fingerprint is logged. In `provided` mode it loads `tls.crt` (full chain, including the campus intermediate) and `tls.key`, checks that they match and that the hostnames are covered, reloads them when the files change, and warns as expiry approaches. TLS 1.2 is the minimum. HSTS is sent **only** in `provided` mode, because HSTS would make self-signed certificate warnings impossible to click through. In `off` mode the server expects a TLS-terminating proxy listed in `TRUSTED_PROXY_NET`.
- **`auth`.** It keeps two `pgx` pools: `metrics_reader` for data and `avsm_auth` for identity. Passwords use argon2id with a minimum length of 12. Lockout has two layers: by username (5 failures in 15 minutes) and by IP address (the existing failed-sign-in limiter). Sessions are stored hashed, with idle and absolute timeouts. Disabling a user deletes that user's sessions and closes their open streams within 60 seconds. Admin CLI subcommands, run with `docker compose exec -it avsm-api /app/avsm-api …`:
  - `user add | passwd | disable | list`
  - `token create --name … | revoke | list` (`create` prints the token once)
- **Allow-lists.** `API_ALLOWED_NET` applies to bearer-token requests. `DASHBOARD_ALLOWED_NET` applies to the static apps, `/auth/*`, and cookie sessions. Both take CIDR lists. `X-Forwarded-For` is honoured only when the request comes from an address in `TRUSTED_PROXY_NET`.
- **`monitor` (status engine).**
  - **Startup:** loads `client_status`, the latest connection and power event per (client, metric) within `STATUS_LOOKBACK_DAYS`, the changes inside the repeated-changes window, and the last 24 hours of events.
  - **Live updates:** a dedicated connection runs `LISTEN avsm_events`. After every (re)connect, a catch-up query by `received_at` with a one-minute overlap runs, de-duplicated by `event_id`.
  - **Timer:** a 5-second ticker evaluates offline transitions.
  - **Output:** it publishes to the SSE hub.
  - **Design:** pure functions with an injected clock, matching the visualizer engine's style, so the rules are unit-testable.

### Reverse proxies (IIS ARR, nginx, Caddy)

A reverse proxy is **optional**. Built-in TLS is the default path. A site that already publishes services through IIS Application Request Routing (ARR) can put `avsm-api` behind it. The settings below go in the API README, next to the existing nginx, Caddy and IIS examples.

| Concern | IIS ARR setting | `avsm-api` setting |
| --- | --- | --- |
| TLS | IIS terminates TLS with the campus certificate. | On a trusted segment, use `TLS_MODE=off`. For an encrypted backend hop, use `self-signed` and install the generated CA on the IIS server. |
| Live stream (SSE) | Set **Response buffer threshold** to `0` in Server Proxy Settings. Turn off dynamic compression for `text/event-stream`. Raise the proxy **time-out** above the default 120 s. If ARR buffers or compresses the stream, events are held back. | The server sends a keep-alive comment every 15 s and `Cache-Control: no-store`. A connection that is cut anyway reconnects and resumes with `Last-Event-ID`. |
| IP allow-lists | Turn on **Preserve client IP in X-Forwarded-For**. Without it, every request seems to come from the IIS server. | Set `TRUSTED_PROXY_NET` to the IIS server's address. `API_ALLOWED_NET` and `DASHBOARD_ALLOWED_NET` then match the real client. |
| Sign-in cookies | Serve the dashboard over HTTPS on its own host name, not under a path prefix. | The `__Host-` session cookie is always `Secure` and `Path=/`. A path prefix would also need a Flutter `--base-href` rebuild, so it is not supported. |
| Long queries | `maxQueryString="8192"` (already documented). | — |

SSE needs only buffering turned off in ARR; WebSockets would also need the IIS WebSocket Protocol feature installed. This is one reason the plan uses SSE. No proxy is exercised in CI, so testing ARR is a manual verification step.

---

## 8. Monitoring Dashboard app (`monitoring_dashboard_app/monitoring_dashboard_app`)

**Layout.** It mirrors the visualizer:

- `lib/data`: models and the API/SSE client, via a shared package.
- `lib/status`: pure Dart. It applies stream messages to the snapshot and formats facts in local time.
- `lib/state`: `ChangeNotifier`s.
- `lib/ui`: the screens.

**Shared package** `packages/avsm_client` (pure Dart, no Flutter):

- HTTP base client and RFC 9457 errors.
- Session and token auth, plus `Retry-After` handling.
- SSE client. On the web it uses the browser `EventSource` with same-origin cookies; on native platforms it uses a streamed `package:http` request.
- Certificate trust hooks for desktop: a CA file or a pinned SHA-256 fingerprint.

Both apps use this package.

**Screens:**

1. **Sign in.** Username and password. On desktop the user also enters the server address and can pin a self-signed certificate.
2. **Attention** (home). Open items, newest first, filterable by building or kind.
3. **Rooms.** A list or grid grouped by building, with search and a "needs attention first" sort. Status chips always pair an icon with text.
4. **Room detail.** A device table (state, since, changes in the window), a live event timeline, and a link to that room in the visualizer.
5. **Live feed.** Every incoming non-heartbeat event, filterable.
6. **Settings and About.** Time zone display, motion, server health (ingest, purge, TLS expiry), and changing your own password.

**Freshness indicator.** It is always visible: "Live", "Reconnecting…", or "Paused", with "updated hh:mm:ss". After 30 seconds without a stream keep-alive it shows "Reconnecting".

**Responsive layout.** On phones: a single column with bottom navigation. Wide screens use a navigation rail with a master–detail view.

**Accessibility** (a release requirement, the same as the visualizer: WCAG 2.2 AA, VPAT, higher-ed ITPR):

- Users can **pause live updates** (WCAG 2.2.2).
- The screen-reader live region announces *batched* changes at most every 10 seconds, for example "2 rooms went offline".
- All animation goes through the motion settings.
- `meetsGuideline` tests run at 200% text size and on narrow widths.
- The app gets its own `ACCESSIBILITY.md`.

**Builds:**

- The web build is embedded in the `avsm-api` image.
- Windows builds are produced in CI; macOS and Linux are buildable.
- Mobile is served as mobile web, with a web manifest for "Add to Home Screen".

---

## 9. Delivery phases

Each phase ends green in CI. `ENABLE_API=false` stays the default, so ingest is the only part that reaches production installs before the feature is switched on.

1. **Ingest foundations (self-hosted).** `status` field, `client_status` table, `HEARTBEAT_STORE_INTERVAL`, `pg_notify`, `warnings`. Go tests, Developer Guide. *This is the highest-risk merge, because it reaches every install.*
2. **API server platform.** Rename, TLS modes, two roles and provisioning, auth (users, tokens, sessions, allow-lists), RFC 9457 errors, Compose overlays, `.env.example`, `update.sh` migration, and the rewritten integration test.
3. **Status engine, status endpoints, and SSE stream.** Plus the OpenAPI document and the README.
4. **Monitoring Dashboard v1.** Shared `avsm_client` package, screens, accessibility tests, CI workflow, and embedding into the image.
5. **Clients.** The Extron reference first (state table, status heartbeat), then AMX, Crestron, and Q-SYS. Then `Implementation_Guide.md`.
6. **Visualizer migration.** Shared package, sign-in, error format, certificate trust, served from `/visualizer/`.
7. **Later (not in v1):**
   - Acknowledge and notes with an audit trail.
   - Outbound webhooks (HMAC-signed).
   - Wallboard (TV) mode.
   - Browser push notifications.
   - OpenAV `/devices` facade.
   - Campus SSO (SAML/OIDC).
   - Optional TLS for ingest, reusing `tlsconf`.
   - AWS Serverless support for live status (a separate plan).

---

## 10. Verification

- **Go (ingest):** `go test ./...` in `Self_Hosted/`. Covers status validation and the drop-with-warning path, the 4 KB and 64-entry caps, heartbeat store throttling, the notify payload having no `source_ip`, and an idempotent schema.
- **Go (API):** `gofmt -l . && go vet ./... && go test -race ./...` in `Self_Hosted/api/`. Covers:
  - Status engine rules with a fake clock: offline thresholds, late buffered events, repeated changes, snapshot override, program restart.
  - Wording templates checked against a forbidden-word list.
  - SSE resume and `reset`.
  - Auth lockout, session expiry, both allow-lists, `TRUSTED_PROXY_NET`.
  - TLS: self-signed generation and renewal, provided-certificate validation and reload, no HSTS in self-signed mode.
  - OpenAPI route coverage, extending `TestOpenAPIDocumentsEveryRoute`.
- **Integration** (`api_integration_test.sh`, the successor to `analytics_integration_test.sh`, plus `compose_integration_test.sh`):
  - Start the stack with `TLS_MODE=self-signed`.
  - Create a user and a token through the CLI.
  - `curl --cacert` to log in with a cookie jar.
  - Open `curl -N /api/v1/stream`, POST a `Disconnected` event to ingest, and assert it arrives on the stream within 2 seconds.
  - POST a heartbeat with `status` and assert the device state.
  - Assert that requests from outside `DASHBOARD_ALLOWED_NET` get `403`.
  - Assert that `metrics_reader` still fails every write and that `avsm_auth` cannot read `metric_events`.
- **Shell:** `update_test.sh` (ANALYTICS_* migration, TLS checks), `maintenance_test.sh`, `maintenance_integration_test.sh` (confirm the new table does not upset `VACUUM FULL` or the purge gate).
- **Clients:** existing offline test suites, plus new tests for the state table, the snapshot shape and size cap, and closing a batch early before the 10 KB limit; also `pwsh Clients/Crestron_AI_Generated/test_metrics_client.ps1`.
- **Flutter** (both apps):
  - `flutter analyze` and `flutter test`, including the stream reducer, the freshness indicator, pause behaviour, and `meetsGuideline` at 200% text.
  - `flutter build web --release` (catches dart2js-only errors) and `flutter build windows --release`.
- **Manual end to end:**
  - Run the Extron client on a workstation (mock `extronlib`) against a local stack, toggling `connected`/`disconnected` for one device in a loop. The dashboard should update within one client flush interval (10 seconds by default; never more than about 1 minute) and show the repeated-changes item with factual wording.
  - Stop the heartbeat; the room should go Offline after three intervals.
  - Open the dashboard on a phone over Wi-Fi with the generated CA installed.
  - Optional, where a site uses IIS ARR: put `avsm-api` behind ARR with the settings in section 7. Confirm that stream events arrive without delay, that the allow-lists see the real client address, and that sign-in works.
- **Load sanity check:** simulate 1,500 clients at 60-second heartbeats plus event bursts against ingest (within its 128 MB / 0.5 CPU limits) and 25 dashboard streams. Record ingest p95 latency and API memory in the PR.

---

## Critical files

- Ingest: `Self_Hosted/main.go`, `Self_Hosted/schema.sql`, `Self_Hosted/main_test.go`, `Self_Hosted/.env.example`, `Self_Hosted/docker-compose*.yml`, `Self_Hosted/update.sh`, `Self_Hosted/update_test.sh`, `Self_Hosted/compose_integration_test.sh`.
- API server: `Self_Hosted/analytics_api/*` → `Self_Hosted/api/*`. Reuse `server.go` (security pipeline), `ratelimit.go`, `cursor.go`, `store.go` (self-check), and `provision.go`; extend `openapi.yaml`.
- Clients: `Clients/Extron ECS/metrics_client.py` (reference), `Clients/AMX_AI_Generated/metrics_client.py`, `Clients/Crestron_AI_Generated/MetricsClient.cs`, `Clients/QSC_AI_Generated/metrics_client.lua`, `Clients/Developer Guide/README.md`.
- Apps:
  - `monitoring_dashboard_app/monitoring_dashboard_app/` (new code).
  - New `packages/avsm_client/`.
  - Visualizer `lib/data/api_client.dart` and `lib/data/token_store.dart`. Reuse the `SecureTokenStore` pattern and the visualizer's `ui/theme/motion.dart` and accessible-widget patterns.
- CI: `.github/workflows/self-hosted-ghcr.yml`, new `.github/workflows/monitoring-dashboard-app.yml`.
- Docs: `Implementation_Guide.md`, `README.md`, `Self_Hosted/README.md`, `CLAUDE.md`.
