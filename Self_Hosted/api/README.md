# AV-System-Metrics: API server (optional)

The API server is an **optional, read-only** web service that lets the
[Metrics Visualizer](../../visualizer_app/) and your own reporting tools read
the room and device usage events stored by the self-hosted ingest service.

- It is **off by default**. Turning it on or off never affects data collection.
- It **only reads** event data. It cannot add, change, or delete events, and it
  never exposes the IP addresses of your control processors.
- **People sign in** with an account you create for them. **Apps use a named
  API token** you create for each one and can revoke on its own.
- It keeps a **live status** of every room: which rooms are reporting, which
  devices are connected, and what may need someone's attention, updated
  within about a second of a processor's report arriving.
- It hosts the web build of the **[Metrics Visualizer](../../visualizer_app/metrics_visualizer/README.md)**
  at `https://<server>:8443/visualizer/` and, when `ENABLE_DASHBOARD=true`,
  the **[Monitoring Dashboard](../../monitoring_dashboard_app/monitoring_dashboard_app/README.md)**,
  the help desk's live view of every room, at `https://<server>:8443/`.
- It is a separate program (`avsm-api`) in its own container image
  (`ghcr.io/mefranklin6/av-system-metrics/avsm-api`) with its own database
  accounts.

The machine-readable API description is [`openapi.yaml`](openapi.yaml)
(OpenAPI 3.1). A running server also serves it at `/openapi.yaml`, so you can
load it into Swagger UI, Postman, Insomnia, or a client code generator.

```text
Dashboard / Visualizer / your app ──HTTPS──> avsm-api ──(metrics_reader, read-only)──────> PostgreSQL
                                                      ──(avsm_auth, users and tokens only)──┘
Control processors ──HTTP──> metrics-ingest ──(metrics_user)────────────────────────────────┘
```

## Contents

- [Security model](#security-model)
- [Enable the API](#enable-the-api)
- [Users and API tokens](#users-and-api-tokens)
- [Certificates](#certificates)
- [Reverse proxy examples](#reverse-proxy-examples)
- [Disable the API](#disable-the-api)
- [Configuration reference](#configuration-reference)
- [Using the API](#using-the-api)
- [Endpoints](#endpoints)
- [Live status](#live-status)
- [Pagination](#pagination)
- [Errors](#errors)
- [Rate limits and lockout](#rate-limits-and-lockout)
- [Build your own app](#build-your-own-app)
- [Database indexes and maintenance](#database-indexes-and-maintenance)
- [Development and testing](#development-and-testing)

## Security model

The API is designed so that a stolen API token or password, or a bug in the
API, still cannot change or destroy your data. Each layer works on its own:

| Layer | What it does |
| --- | --- |
| Disabled by default | `ENABLE_API=false` in `.env`. Nothing listens and the database login stays disabled until you opt in. |
| Named API tokens | Each app gets its own token from `avsm-api token create`, separate from the ingest `BEARER_TOKEN`: a control processor token cannot read data and an API token cannot write data. Tokens are random (`avsm_` plus 43 characters), shown once, and stored only as SHA-256 digests. Revoking one stops that app within 30 seconds (its open live streams within a minute) and leaves the others working. Tokens are never logged. |
| Dashboard accounts | People sign in with a username and password you create with `avsm-api user add`. Passwords are at least 12 characters and stored only as argon2id hashes. A session is a random cookie (`__Host-avsm_session`: `Secure`, `HttpOnly`, `SameSite=Strict`) stored only as a SHA-256 digest; it ends after `SESSION_IDLE_TIMEOUT` without use, `SESSION_MAX_AGE` after sign-in, at sign-out, or within 30 seconds of the user being disabled (open live streams within a minute). Sign-in accepts only same-origin `POST` requests with a JSON body. |
| Separate database roles | The API reads events as `metrics_reader`, never as the database owner. Users, sessions, and token digests live in the `avsm_auth` schema, reached through the `avsm_auth` role, which cannot read events. The one-shot `api-db-provision` container creates both roles with `NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS`, a connection limit of 10, and no role memberships. Their passwords (`API_DB_PASSWORD`, `API_AUTH_DB_PASSWORD`) are set by PostgreSQL's own `format('%L')` quoting, with statement logging disabled for that transaction. |
| Column-level grants | `metrics_reader` may `SELECT` only `id, clientname, event_timestamp, metric, action, event_id, received_at` from `metric_events`, plus `heartbeat_purge_status` and `client_status` (each room's last-seen times and latest heartbeat status, without addresses). For rooms on ingest contract v2 it may read `v2_runs`, `v2_contact` (batches per room per hour) and every column of `v2_records` except `source_ip`. It cannot read `source_ip` or `sort_key`, and holds no `INSERT`, `UPDATE`, `DELETE`, or `TRUNCATE` privilege. It cannot create tables or schemas, temporary tables, or large objects: provisioning revokes PostgreSQL's default `TEMPORARY` database privilege and `EXECUTE` on `lo_create`, `lo_creat`, `lo_from_bytea`, and `lo_put` from `PUBLIC` (only the database owner, a superuser, keeps them). |
| Read-only by default | The role's sessions default to `default_transaction_read_only = on` with `statement_timeout = 30s`, `idle_in_transaction_session_timeout = 60s`, and `lock_timeout = 5s`. These are defaults a session could change, so the grants above are what actually prevent writes. Every API query also runs in an explicit `READ ONLY` transaction, fully parameterized, with a 20-second request deadline and at most 5 database connections. |
| Startup self-check | Before listening, the API checks both database sessions. It **refuses to start** if the `metrics_reader` session is not read-only by default, if the role is a superuser or can create roles/databases, bypass row-level security, replicate, or `SET ROLE` to another role, if it holds any table- or column-level `INSERT` or `UPDATE` privilege or `DELETE`/`TRUNCATE` on the tables it reads, if it can create objects in `public`, schemas or temporary tables in the database, or large objects, if it can read `source_ip` or `sort_key`, or if it can change or cannot read `client_status`, `v2_runs`, `v2_records` or `v2_contact`. It also refuses if the `avsm_auth` role has any of those attributes or any privilege on `metric_events`, `client_status`, `v2_runs`, `v2_records` or `v2_contact`. There is no override. |
| Network allow-lists | `API_ALLOWED_NET` limits which client IP addresses may use API tokens, and `DASHBOARD_ALLOWED_NET` which may open the dashboard or the Visualizer and sign in (CIDR lists; when empty, both follow `API_ALLOWED_NET`). `X-Forwarded-For` is used only from the reverse proxies listed in `TRUSTED_PROXY_NET` (see [Reverse proxy examples](#reverse-proxy-examples)). |
| Rate limiting | Requests with a valid token or session: about 10 per second (bursts of 40) and at most 3 at a time, per token or user and client address. Requests without valid credentials and sign-in attempts: about 10 per second per client address. Ten failed sign-ins or tokens within 5 minutes block further failing attempts from that address for 15 minutes, and 5 failed sign-ins for one username within 15 minutes block that username for 15 minutes. Valid credentials are never blocked by the address lockout, so wrong tokens sent through a shared reverse proxy cannot lock out everyone else. |
| Browser hardening | No CORS by default; only exact origins listed in `API_CORS_ORIGINS` are allowed (never `*`), and never for sign-in. Every response the API writes carries `Cache-Control: no-store`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Content-Security-Policy: default-src 'none'; frame-ancestors 'none'`, and `X-Frame-Options: DENY`. Data endpoints accept only `GET`, `HEAD`, and `OPTIONS`; only the sign-in endpoints accept `POST`. The web apps' files are served with `Cache-Control: no-cache`, an ETag, and a policy that keeps every request on the server: `Content-Security-Policy: default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self'; connect-src 'self'; worker-src 'self' blob:; manifest-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'none'`. |
| Encryption in transit | The API serves HTTPS itself (TLS 1.2 or newer, HTTP/2), with a generated test certificate (`TLS_MODE=self-signed`, the default) or your campus CA's certificate (`provided`). The generated certificate authority can only sign the names in `TLS_HOSTNAMES`. `Strict-Transport-Security` is sent only with a provided certificate. `TLS_MODE=off` serves plain HTTP for a TLS reverse proxy; use it only on a trusted network, because the token travels in every request. See [Certificates](#certificates). |
| Disabling revokes access | Setting `ENABLE_API=false` and restarting runs `api-db-disable`, which sets `metrics_reader` and `avsm_auth` to `NOLOGIN` and ends their open sessions. |
| No secrets in output | Error responses never repeat request values or database errors. Logs never contain tokens, passwords, or session cookies. |

Requests are checked in this order:

1. Client address allow-list (`/health` is exempt): `API_ALLOWED_NET` for
   requests with a token, `DASHBOARD_ALLOWED_NET` for the web apps, sign-in
   and session cookies, either for everything else.
2. Sign-in requests (`/auth/`) go to [Users and API tokens](#users-and-api-tokens).
3. HTTP method. Anything other than `GET` or `HEAD` on an `/api/` path, and
   every request to `/health`, `/openapi.yaml`, a path outside `/api/`, or a
   CORS preflight, is charged to the client address's rate limit and answered
   without authentication.
4. Authentication of `GET`/`HEAD` requests to `/api/` paths, by the
   `Authorization: Bearer` token or, without one, the session cookie.
   - Missing, malformed, or wrong credentials: the failed-sign-in lockout,
     then the client address's rate limit, then `401` or `403`.
   - Valid credentials: the rate limit for that token or user and address,
     `404` for an unknown `/api/` path, then the cap of 3 requests in
     progress.
5. Query parameters, and only then the database query.

## Enable the API

These steps assume the self-hosted stack from [`../README.md`](../README.md) is
already running.

1. **Create two database passwords** on the server.

   ```bash
   openssl rand -hex 24   # use as API_DB_PASSWORD (48 characters)
   openssl rand -hex 24   # use as API_AUTH_DB_PASSWORD
   ```

   On Windows (PowerShell 7+), run this twice:

   ```powershell
   [Convert]::ToHexString([Security.Cryptography.RandomNumberGenerator]::GetBytes(24)).ToLower()
   ```

   Each must be 16 to 128 characters of letters, digits, `.`, `_`, `~`, or
   `-` (it is placed inside a database URL), and all three database
   passwords (these two and `POSTGRES_PASSWORD`) must differ.

2. **Edit `.env`** in your install directory:

   ```dotenv
   ENABLE_API=true
   API_DB_PASSWORD=<first password>
   API_AUTH_DB_PASSWORD=<second password>
   API_HOST=0.0.0.0        # 127.0.0.1 for a reverse proxy on the same host
   API_PORT=8443
   ENABLE_DASHBOARD=false  # true serves the Monitoring Dashboard at /
   API_ALLOWED_NET=        # e.g. 10.50.0.0/16 (see below)
   DASHBOARD_ALLOWED_NET=  # e.g. 10.60.0.0/16; empty uses API_ALLOWED_NET
   API_CORS_ORIGINS=       # only for web apps hosted on another site
   TLS_MODE=self-signed    # or provided, or off (see Certificates)
   TLS_HOSTNAMES=avsm.example.edu,10.20.0.15
   ```

   Put each value on its own line: Compose does not strip comments after a
   value. The services refuse to start while the `.env.example` values are
   still in place.

   `TLS_HOSTNAMES` lists every host name and IP address people and apps use
   to reach the server, separated by commas. The certificate is valid only
   for those names.

   **Hosting a web app on another site?** The dashboard and the Metrics
   Visualizer served by this server need no CORS setting. A web app served
   from anywhere else can read the API only when its exact origin (scheme,
   host, and port, such as `https://viz.example.edu` or
   `http://localhost:8080`) is listed in `API_CORS_ORIGINS`. Without it the
   web app reports a network error. Desktop apps do not need it.

3. **Apply the change.** Always include `--remove-orphans` so switching the
   feature off later also removes the API container.

   ```bash
   docker compose up -d --remove-orphans
   ```

   Compose first waits for the ingest service to be healthy (it creates the
   tables), then runs the one-shot `api-db-provision` container, then
   starts `avsm-api`. On a large database the first provisioning run can
   take several minutes while it builds three indexes without blocking ingestion.
   `API_PROVISION_TIMEOUT` (default `15m`) bounds it; the updater waits
   that long plus three minutes.

4. **Check it.**

   ```bash
   docker compose ps avsm-api
   docker compose logs api-db-provision avsm-api
   curl -fsS --insecure https://127.0.0.1:8443/ca.crt -o avsm-ca.crt
   curl -fsS --cacert avsm-ca.crt --resolve avsm.example.edu:8443:127.0.0.1 https://avsm.example.edu:8443/health
   ```

   The provisioning log ends with `api provisioning complete`, and the API
   log shows `passed the read-only self-check`, `passed the sign-in data
   self-check` and, with a self-signed certificate, the certificate
   authority's SHA-256 fingerprint. The last command prints `{"ok":true}`.
   With a provided certificate, skip the download and leave out `--cacert`.

5. **Create accounts and tokens.** Add a user for each person and a token for
   each app (see [Users and API tokens](#users-and-api-tokens)):

   ```bash
   docker compose exec avsm-api /app/avsm-api user add alice
   docker compose exec avsm-api /app/avsm-api token create --name "Metrics Visualizer"
   ```

6. **Install the certificate authority** on every device that will use the
   API (self-signed mode only). See [Certificates](#certificates).

7. **Open the apps.** The Metrics Visualizer is at
   `https://<server>:8443/visualizer/`; sign in with an account from step 5.
   With `ENABLE_DASHBOARD=true`, the Monitoring Dashboard is at
   `https://<server>:8443/` and accepts the same accounts.

8. **Open the firewall** for trusted admin, help desk and reporting
   workstations to the API port only. Control processors never need access to it. To publish
   the API through a reverse proxy instead, see
   [Reverse proxy examples](#reverse-proxy-examples).

## Users and API tokens

Manage people and apps with the `avsm-api` command inside the running API
container. It connects as `avsm_auth`, so it needs no extra passwords.

| Command | What it does |
| --- | --- |
| `user add <username>` | Adds a dashboard user and prompts twice for their password. |
| `user passwd <username>` | Sets a new password and signs the user out everywhere. |
| `user disable <username>` | Blocks sign-in and ends the user's sessions. |
| `user enable <username>` | Allows sign-in again. |
| `user list` | Lists users, whether they are enabled, and when they last signed in. |
| `token create --name "<app>"` | Creates an API token and prints it once. |
| `token revoke "<app>"` | Deletes the token. |
| `token list` | Lists token names, when they were created, and when they were last used. |

Run each one with `docker compose exec avsm-api /app/avsm-api <command>`,
for example:

```bash
docker compose exec avsm-api /app/avsm-api user add alice
docker compose exec avsm-api /app/avsm-api token create --name "Room scheduler"
```

- **Usernames** are 1 to 64 characters from `a-z 0-9 . _ - @` and are not
  case-sensitive (`Alice` signs in as `alice`).
- **Passwords** must be at least 12 characters (at most 256) and not the
  username. A passphrase of several words works well. To set one from a
  script, pipe it in with `--password-stdin` and run `docker compose exec -T`.
- **Tokens** are printed once and stored only as a hash: copy it to the app
  straight away. Give each app or person its own token, so you can revoke
  one without touching the others. Names are unique, not case-sensitive.
- **Changes take effect within 30 seconds** on a running server: a revoked
  token, a disabled user, or a password set with `user passwd` (which ends
  the user's sessions).

Sign-in is for the Monitoring Dashboard and the Metrics Visualizer, which use
these endpoints for you:

| Method and path | Body | Result |
| --- | --- | --- |
| `POST /auth/login` | `{"username": "...", "password": "..."}` | `200` with the session cookie and `{"username", "expires_at", "idle_timeout_seconds"}`, or `401 invalid_credentials` |
| `GET /auth/session` | none | `200` with the same fields while signed in, otherwise `401` |
| `POST /auth/logout` | `{}` | `204`; ends the session and clears the cookie |
| `POST /auth/password` | `{"current_password": "...", "new_password": "..."}` | `204`; ends the user's other sessions. `403 invalid_credentials` for a wrong current password |

- A session ends after `SESSION_IDLE_TIMEOUT` (default `12h`) without a
  request, `SESSION_MAX_AGE` (default `7d`) after sign-in, at sign-out, or
  when the user is disabled.
- Sign-in needs HTTPS: browsers keep the `Secure` session cookie only from
  an `https://` address. Use `TLS_MODE=self-signed` or `provided`, or a
  reverse proxy that serves HTTPS.
- `POST` requests must send `Content-Type: application/json`, and browsers
  must send them from a page served by this server.
- A wrong username, a wrong password, and a disabled account all get the same
  `401 invalid_credentials` answer. The API log (`docker compose logs
  avsm-api`) records each sign-in and each failed attempt with the username,
  the reason and the client address. A name that is not a valid username is
  not logged, because it may be a mistyped password.
- If the dashboard returns to sign-in right after a correct password, the
  browser did not keep the session cookie. The sign-in page then says so, and
  the log warns when the page was loaded over plain HTTP. Open the page with
  an `https://` address, and check that a reverse proxy passes the
  `Set-Cookie` and `Cookie` headers unchanged.

## Certificates

The API serves HTTPS on `API_PORT` (default `8443`). Choose a mode with
`TLS_MODE` in `.env`, then apply it with `docker compose up -d
--remove-orphans`. `GET /api/v1/info` reports the mode and when the
certificate expires.

### Self-signed (default, for testing)

On first start the API creates a private certificate authority (CA) and a
server certificate for the names in `TLS_HOSTNAMES`, and keeps them in the
`api_tls` Docker volume. The server certificate is valid for 397 days and
renews itself 30 days before it expires; devices that trust the CA keep
working. Browsers and apps warn about the certificate until you install the
CA on each device:

1. Download it from `https://<server>:8443/ca.crt`. The browser warns first,
   because the CA is not installed yet.
2. Check that its SHA-256 fingerprint matches the one in the API log
   (`docker compose logs avsm-api | grep fingerprint`). On the device run
   `openssl x509 -in avsm-ca.crt -noout -fingerprint -sha256`, or open the
   file and compare the SHA-256 fingerprint shown. Install it only if they
   match.
3. Install it as a trusted root:
   - **Windows:** `certutil -addstore -user Root avsm-ca.crt` for your
     account, or, as an administrator, `certutil -addstore Root avsm-ca.crt`
     for every user.
   - **macOS:** open it in Keychain Access, add it to the **System**
     keychain, and set **When using this certificate** to **Always Trust**.
   - **iPhone and iPad:** open the file, install the profile in **Settings**,
     then turn it on under **General > About > Certificate Trust Settings**.
   - **Android:** **Settings > Security > Encryption & credentials > Install
     a certificate > CA certificate**.
   - **Firefox** keeps its own list: **Settings > Privacy & Security >
     Certificates > View Certificates > Authorities > Import**.

The CA can only sign the names in `TLS_HOSTNAMES` (X.509 name
constraints), so a device that trusts it does not trust it for any other
site, even if its private key were stolen. If you later add a name the CA
does not cover, the API creates a new CA and logs that it did: install the
new `ca.crt` on every device again. Removing a name keeps the CA. Keep the
`api_tls` volume; `docker compose down -v` deletes it and with it the CA.

For a production service, use a certificate from your campus CA instead.

### Provided (campus CA)

1. Request a server certificate for the names people use, such as
   `avsm.example.edu`.
2. In the install directory, put the certificate followed by your CA's
   intermediate certificates (the full chain) in `tls/tls.crt` and the
   private key in `tls/tls.key`, both PEM. The API runs as UID 65532, which
   must be able to read them:

   ```bash
   mkdir -p tls
   cp avsm.example.edu.fullchain.pem tls/tls.crt
   cp avsm.example.edu.key tls/tls.key
   sudo chown -R 65532:65532 tls
   sudo chmod 700 tls && sudo chmod 600 tls/tls.key
   ```

3. Set `TLS_MODE=provided` and list the names in `TLS_HOSTNAMES`. The API
   refuses to start if the key does not match the certificate, if the
   certificate has expired, or if it does not cover a listed name.

To renew, replace both files. The API loads them within a minute, without a
restart, and keeps the current certificate if the new files are unusable.
It logs a daily warning from 30 days before expiry. With a provided
certificate the API also sends `Strict-Transport-Security`.

### Off (behind a TLS reverse proxy)

`TLS_MODE=off` serves plain HTTP on the same port, for a reverse proxy that
terminates TLS. Keep `API_HOST=127.0.0.1` when the proxy runs on the same
server. See [Reverse proxy examples](#reverse-proxy-examples).

## Reverse proxy examples

> List the proxy in `TRUSTED_PROXY_NET`. The API then takes the client
> address from `X-Forwarded-For`, so `API_ALLOWED_NET`,
> `DASHBOARD_ALLOWED_NET`, rate limits, and the failed sign-in lockout apply
> to the real client. Without it every request seems to come from the proxy:
> one wrong token locks out everyone behind it.
>
> - The API reads `X-Forwarded-For` from right to left and uses the first
>   address that is not in `TRUSTED_PROXY_NET`. Configure the proxy to
>   append the client address, not to pass along what the client sent.
> - A proxy on **another host** appears with its own address, for example
>   `TRUSTED_PROXY_NET=10.20.0.15/32`.
> - A proxy on **the same host** that connects to `127.0.0.1:8443` does not
>   appear as `127.0.0.1`: Docker forwards the connection from the gateway of
>   the API's network, an address such as `172.19.0.1`. List the gateway of
>   each of the API's networks with
>   `docker inspect --format '{{range $name, $net := .NetworkSettings.Networks}}{{println $name $net.Gateway}}{{end}}' "$(docker compose ps -q avsm-api)"`
>   and use the gateway of the network whose name ends in `_api_net` (as
>   `/32`), or read it from the API log line `rejected request from address
>   outside ...: <address>`. The gateway can change if the network is
>   recreated, so the firewall and `API_HOST=127.0.0.1` remain the main
>   protection.
>
> Health probes (`/health`) are always allowed so Docker and load balancers can
> check the service.

These are minimal starting points for a TLS reverse proxy **on the same
host** as the Compose stack, forwarding to the API at `127.0.0.1:8443`
(`API_HOST=127.0.0.1` and `TLS_MODE=off`). Replace the host name and
certificate paths with your own. They are not exercised by this repository's
tests, so check the result with the `curl` commands at the end.

Whatever proxy you use:

- **Keep tokens and cookies out of logs.** Tokens travel in the
  `Authorization` header and sessions in the `Cookie` header. Default
  access-log formats of nginx, Caddy, and IIS record neither; do not add them
  to a custom log format, and do not log request headers in a debugging mode
  on a production proxy. Query strings (room and input names) are logged,
  which is normally acceptable.
- **Do not cache API responses.** Every response carries
  `Cache-Control: no-store`. Do not enable `proxy_cache`, Caddy cache
  plugins, or IIS output caching for the API.
- **Pass long query strings** (at least 8 KiB) and leave the `Authorization`,
  `Cookie`, `Origin`, and `Host` headers untouched. Apps that filter by many rooms send long URLs: the
  Metrics Visualizer keeps each query string under about 6 KiB. nginx's
  default (an 8 KiB request line) is enough. IIS request filtering allows
  only 2,048 bytes of query string by default and answers longer ones with
  `404.15`, which apps cannot tell apart from a missing page; raise
  `maxQueryString` to `8192` for the API's site.
- **Pass the client address.** Set `X-Forwarded-For` at the proxy (the
  examples below do) and list the proxy in `TRUSTED_PROXY_NET`.
- **Do not buffer or compress the live stream.** `/api/v1/stream` stays open
  and sends small messages. A proxy that buffers or compresses
  `text/event-stream` holds them back. nginx stops buffering by itself
  because the API sends `X-Accel-Buffering: no`, and Caddy flushes event
  streams immediately. For IIS, see step 2 below. The read timeout must be
  longer than 15 seconds, the interval of the stream's keep-alive comments;
  the examples below already are.
- **Sign-in needs its own host name.** The session cookie is always for the
  whole host (`Path=/`), so serve sign-in on a host name of its own, such as
  `https://avsm.example.edu/`, with no path prefix. Apps that use only API
  tokens may use a prefix such as `https://avsm.example.edu/analytics/`:
  strip it at the proxy, and give apps the address with the prefix (the
  Metrics Visualizer accepts `https://avsm.example.edu/analytics`).
- **Web apps on other sites.** If a web app hosted on another site calls the
  API, list its origin in `API_CORS_ORIGINS`. The API answers CORS
  itself, so the proxy must pass `OPTIONS` requests and the `Origin` header
  through unchanged and must not add its own CORS headers. The dashboard
  and the Visualizer served by the API need no CORS.

### nginx

```nginx
# In the http { } block: about 10 requests per second per client address.
limit_req_zone $binary_remote_addr zone=avsm_api:10m rate=10r/s;

server {
    listen 443 ssl;
    server_name avsm.example.edu;

    ssl_certificate     /etc/ssl/certs/avsm.example.edu.fullchain.pem;
    ssl_certificate_key /etc/ssl/private/avsm.example.edu.key;
    ssl_protocols       TLSv1.2 TLSv1.3;
    add_header Strict-Transport-Security "max-age=31536000" always;

    # Long query strings for apps that filter by many rooms.
    large_client_header_buffers 4 16k;

    location / {
        # Optional address filtering, for example the reporting VLAN:
        # allow 10.50.0.0/16;
        # deny  all;
        limit_req zone=avsm_api burst=20 nodelay;

        proxy_pass http://127.0.0.1:8443;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_http_version 1.1;
        proxy_read_timeout 60s;
    }
}
```

`proxy_set_header X-Forwarded-For $remote_addr` replaces anything the client
sent, so the API sees exactly one address.

To serve the API under `/analytics/` instead, use this location (the
trailing `/` on `proxy_pass` strips the prefix):

```nginx
    location /analytics/ {
        limit_req zone=avsm_api burst=20 nodelay;
        proxy_pass http://127.0.0.1:8443/;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_http_version 1.1;
        proxy_read_timeout 60s;
    }
```

### Caddy

```caddyfile
avsm.example.edu {
    # Caddy obtains a certificate automatically when the name is public.
    # On an internal network use your own certificate instead:
    # tls /etc/ssl/certs/avsm.example.edu.fullchain.pem /etc/ssl/private/avsm.example.edu.key
    reverse_proxy 127.0.0.1:8443
}
```

With a path prefix, `handle_path` strips it:

```caddyfile
avsm.example.edu {
    handle_path /analytics/* {
        reverse_proxy 127.0.0.1:8443
    }
}
```

Caddy sets `X-Forwarded-For` itself. It redacts the `Authorization` and
`Cookie` headers in its access logs unless the `log_credentials` global
option is turned on; leave it off.

### IIS (Application Request Routing)

IIS normally runs on a separate Windows server. Set `API_HOST=0.0.0.0` on
the metrics server, set `TRUSTED_PROXY_NET` to the IIS server's address (for
example `10.20.0.15/32`), and allow only that address to port 8443 in the
firewall. For the hop from IIS to the API, either:

- keep `TLS_MODE=self-signed` with the metrics server's name in
  `TLS_HOSTNAMES`, install `ca.crt` in the IIS server's **Local Computer >
  Trusted Root Certification Authorities** store, and use `https://` in the
  rule below, or
- use `TLS_MODE=off` and `http://` when both servers are on a trusted
  network segment.

1. Install the **URL Rewrite** and **Application Request Routing** modules.
2. In IIS Manager, select the server, open **Application Request Routing
   Cache > Server Proxy Settings**, tick **Enable proxy** and **Preserve
   client IP in the following header** (`X-Forwarded-For`), and leave disk
   caching off for the API. Set **Response buffer threshold (KB)** to `0`
   so the live stream is passed through as it arrives. Then keep the
   original host name, which the sign-in check compares with the browser's
   `Origin`:

   ```bat
   %windir%\system32\inetsrv\appcmd.exe set config -section:system.webServer/proxy -preserveHostHeader:true /commit:apphost
   ```
3. Create an HTTPS site for `avsm.example.edu` with your certificate, and put
   this `web.config` in its root (replace `metrics.example.edu` with the
   metrics server's name):

   ```xml
   <?xml version="1.0" encoding="UTF-8"?>
   <configuration>
     <system.webServer>
       <rewrite>
         <rules>
           <rule name="AVSM API" stopProcessing="true">
             <match url="(.*)" />
             <action type="Rewrite" url="https://metrics.example.edu:8443/{R:1}" appendQueryString="true" />
           </rule>
         </rules>
       </rewrite>
       <security>
         <requestFiltering>
           <requestLimits maxQueryString="8192" />
         </requestFiltering>
       </security>
     </system.webServer>
   </configuration>
   ```

   For a prefix, create an application (for example `/analytics`) and put
   the same `web.config` in it; the rule then sees the path without the
   prefix.
4. Leave **dynamic compression** off for this site (or at least for
   `text/event-stream`), because compressing the live stream holds its
   messages back.
5. Optionally use **Dynamic IP Restrictions** and **IP Address and Domain
   Restrictions** in IIS as well. Do not add `Authorization` or `Cookie` as a
   custom field in IIS logging.

### Check the proxy

From a workstation that should have access:

```bash
curl -fsS https://avsm.example.edu/health
curl -fsS -H "Authorization: Bearer $TOKEN" https://avsm.example.edu/api/v1/info
```

The first prints `{"ok":true}` and the second the server
information. A `401` or `403` on the second means the token is wrong; a
`404.15` (IIS) or `414` means the proxy refuses long query strings; a network
error from a web app hosted on another site usually means its origin is
missing from `API_CORS_ORIGINS`. If sign-in answers `403` with "must come from a page
served by this server", the proxy changed the `Host` header. If the API log shows the proxy's address
in `rejected request` lines, check `TRUSTED_PROXY_NET`.

### Rotating a token

Create a new token for the app, move the app to it, then revoke the old one:

```bash
docker compose exec avsm-api /app/avsm-api token create --name "Room scheduler 2027"
docker compose exec avsm-api /app/avsm-api token revoke "Room scheduler"
```

No restart is needed. Use `token list` to see when each token was last used.

### Rotating the database passwords

Change `API_DB_PASSWORD` or `API_AUTH_DB_PASSWORD` and run
`docker compose up -d --remove-orphans`. The provisioning container sets the
new passwords before the API restarts. Users, sessions, and tokens are kept.

## Disable the API

```dotenv
ENABLE_API=false
```

```bash
docker compose up -d --remove-orphans
```

The API container is removed, and the one-shot `api-db-disable`
container sets `metrics_reader` and `avsm_auth` to `NOLOGIN` and ends their
open database sessions. Data collection is unaffected. Users and tokens stay
in the database, and turning the feature back on re-enables the logins.

- Do not disable the API while `api-db-provision` is still running
  (`docker compose ps api-db-provision`). Stopping it in the middle of an
  index build leaves an invalid index behind until provisioning runs again.
- If you apply the change with `update.sh` while `METRICS_INGEST_IMAGE` is
  pinned to an image digest (`@sha256:`) or a `sha-<commit>` tag, the updater
  installs the new `.env` but stops before restarting containers, so the API
  keeps running with its old settings. Run `docker compose stop avsm-api`
  to revoke access at once, then `docker compose up -d --remove-orphans`.
- The three supporting indexes stay in place (see
  [Database indexes and maintenance](#database-indexes-and-maintenance) to
  remove them).

## Configuration reference

With the bundled Compose files you only edit `.env`. The overlay passes
`API_ALLOWED_NET`, `DASHBOARD_ALLOWED_NET`, `TRUSTED_PROXY_NET`,
`API_CORS_ORIGINS`, `SESSION_IDLE_TIMEOUT`, `SESSION_MAX_AGE`, `TLS_MODE`,
`TLS_HOSTNAMES`, and the `MONITOR_*` and `STATUS_LOOKBACK_DAYS` settings from `.env`, builds `API_DATABASE_URL` from
`API_DB_PASSWORD` and `API_AUTH_DATABASE_URL` from `API_AUTH_DB_PASSWORD`,
and sets `ADDR=:8443`. It keeps generated certificates in
the `api_tls` volume and mounts the install directory's `tls/` folder at
`/tls` for a provided certificate.

**Compose settings in `.env`** (besides the ones passed to the API)

| Variable | Default | Description |
| --- | --- | --- |
| `ENABLE_API` | `false` | `true` selects `docker-compose.api-true.yml`; `false` selects `docker-compose.api-false.yml`, which runs `api-db-disable`. |
| `API_DB_PASSWORD` | none | Password of `metrics_reader`; required when enabled (rules in [Enable the API](#enable-the-api)). |
| `API_AUTH_DB_PASSWORD` | none | Password of `avsm_auth`; required when enabled (same rules). |
| `API_HOST`, `API_PORT` | `127.0.0.1`, `8443` | Host address and port where Docker publishes the API. `127.0.0.1` allows connections from this server only. |
| `TLS_MODE` | `self-signed` | `self-signed`, `provided` (`tls/tls.crt` and `tls/tls.key`), or `off`. See [Certificates](#certificates). |
| `TLS_HOSTNAMES` | none | Host names and IP addresses clients use, separated by commas (at most 32). Required for `self-signed`; with `provided` the certificate must cover them. |
| `API_PROVISION_TIMEOUT` | `15m` | Upper bound for the provisioning job (see below). |
| `API_IMAGE`, `API_PULL_POLICY` | `ghcr.io/mefranklin6/av-system-metrics/avsm-api:main`, `always` | Image for both `api-db-provision` and `avsm-api`. |
| `API_CPUS`, `API_MEMORY_LIMIT`, `API_PIDS_LIMIT` | `0.50`, `256m`, `100` | Resource limits for both containers. |

The full list below is for people who run the binary or image directly.

**API server** (`avsm-api`)

| Variable | Required | Description |
| --- | --- | --- |
| `API_DATABASE_URL` | yes | PostgreSQL URL for `metrics_reader`, e.g. `postgres://metrics_reader:<pw>@postgres:5432/metrics?sslmode=disable&connect_timeout=5`. |
| `API_AUTH_DATABASE_URL` | yes | PostgreSQL URL for `avsm_auth`, used for users, sessions, and tokens. Also used by the `user` and `token` commands. |
| `ADDR` | no | Listen address. Default `:8443`. |
| `TLS_MODE` | no | `self-signed`, `provided`, or `off`. Default `off` for direct runs (the Compose files default to `self-signed`). |
| `TLS_HOSTNAMES` | for `self-signed` | Comma-separated host names and IP addresses for the certificate. No wildcards. |
| `TLS_DIR` | no | `self-signed` only: writable directory for the generated CA and certificate. Default `/var/lib/avsm-api/tls`. |
| `API_ALLOWED_NET` | no | Comma-separated CIDR allow-list (at most 256 entries) for requests with an API token, e.g. `10.20.0.0/16,192.0.2.10/32`. Empty allows any address that can reach the port. |
| `ENABLE_DASHBOARD` | no | `true` serves the Monitoring Dashboard at `/`; `false` (the default) does not. The API, live status and the Visualizer work either way. |
| `DASHBOARD_ALLOWED_NET` | no | CIDR allow-list for the web apps (dashboard and Visualizer), sign-in and session cookies, in the same format. Empty uses `API_ALLOWED_NET`. |
| `TRUSTED_PROXY_NET` | no | CIDR list of reverse proxies whose `X-Forwarded-For` header is used. Empty ignores the header. |
| `SESSION_IDLE_TIMEOUT` | no | Sign-in session ends after this long without a request: `5m` to `30d`, written as minutes, hours, or days (`30m`, `12h`, `7d`). Default `12h`. |
| `SESSION_MAX_AGE` | no | Sign-in session ends this long after sign-in, at least the idle timeout: `1h` to `90d`. Default `7d`. |
| `MONITOR_OFFLINE_MIN` | no | A room is offline after three heartbeat intervals without a message, and never sooner than this: `1m` to `1d`. Default `3m`. |
| `MONITOR_FLAP_WINDOW` | no | Period in which repeated connection changes are counted: `5m` to `1d`. Default `30m`. |
| `MONITOR_FLAP_MIN_CHANGES` | no | Changes between Connected and Disconnected within the window that open a `device_repeated_changes` item: `2` to `100`. Default `4`. |
| `STATUS_LOOKBACK_DAYS` | no | Rooms that have not reported for this many days leave live status: `1` to `365`. Default `30`. |
| `API_CORS_ORIGINS` | no | Comma-separated exact origins (at most 32) allowed to call the API from a browser, e.g. `https://viz.example.edu`. Needed only for web apps hosted on another site; the dashboard and Visualizer served by the API do not need it. Empty disables CORS. Wildcards and `null` are rejected. |
| `TLS_CERT_FILE`, `TLS_KEY_FILE` | no | `provided` only: PEM certificate chain and private key readable by the API. Default `/tls/tls.crt` and `/tls/tls.key`. Refused in the other modes. |
| `GOMEMLIMIT` | no | Go heap limit. When unset, the API sets it to 80% of the container's memory limit. |
| `HEALTHCHECK_URL` | no | Override the URL used by `avsm-api healthcheck`. |

**Provisioning** (`avsm-api provision`)

| Variable | Required | Description |
| --- | --- | --- |
| `PROVISION_DATABASE_URL` | yes | Admin (database owner) URL, e.g. `postgres://metrics_user:<POSTGRES_PASSWORD>@postgres:5432/metrics?sslmode=disable`. |
| `API_DB_PASSWORD` | yes | Password to set for `metrics_reader` (rules above). |
| `API_AUTH_DB_PASSWORD` | yes | Password to set for `avsm_auth` (rules above). |
| `API_PROVISION_TIMEOUT` | no | Upper bound for the role changes and index builds. Default `15m`. In `.env`, use whole hours, minutes, or seconds (such as `15m` or `1h30m`); the updater waits this long plus three minutes. |

Provisioning is idempotent: every run re-applies the role attributes,
passwords, session defaults, and grants of both roles, removes any role
memberships, creates the `avsm_auth` schema and its tables if they are
missing, and creates (or repairs) the indexes. Users, sessions, and tokens
are kept. It also revokes PostgreSQL defaults from `PUBLIC` in the
`metrics` database: `TEMPORARY` (creating temporary tables), `EXECUTE` on the
large-object creation functions (`lo_create`, `lo_creat`, `lo_from_bytea`,
`lo_put`), and `CREATE` on schema `public` (already the default since
PostgreSQL 15). Any other non-superuser role you created yourself, for example
for a reporting tool, loses them too; grant them back to that role explicitly
if it needs them.

## Using the API

All examples below use an API token (see
[Users and API tokens](#users-and-api-tokens)) and read it from an
environment variable so it does not end up in your shell history:

```bash
export AVSM_API_TOKEN='<token>'
export AVSM_API_URL='https://avsm.example.edu:8443'
```

```powershell
$env:AVSM_API_TOKEN = Read-Host -Prompt 'API token' -MaskInput   # PowerShell 7
$env:AVSM_API_URL   = 'https://avsm.example.edu:8443'
$headers = @{ Authorization = "Bearer $env:AVSM_API_TOKEN" }
```

With a self-signed certificate, install its CA first (see
[Certificates](#certificates)), or pass `--cacert avsm-ca.crt` to curl.

On Windows PowerShell 5.1 use `Read-Host -AsSecureString` or paste the token,
and run `[Net.ServicePointManager]::SecurityProtocol = 'Tls12'` once per
session before calling an HTTPS address.

### Conventions

- Authentication: `Authorization: Bearer <token>` on every `/api/v1`
  request. Browser apps served by this server may use the sign-in session
  cookie instead.
- Responses are JSON (`application/json; charset=utf-8`).
- Timestamps in responses are UTC with six fractional digits:
  `2026-11-11T00:22:09.709041Z`.
- `from` and `to` are RFC 3339 timestamps **with** a time zone offset
  (`2026-09-01T00:00:00Z` or `2026-09-01T00:00:00-07:00`). The range is
  half-open, `[from, to)`. Defaults: `to` = now, `from` = 30 days before `to`.
  The range may span at most 400 days. URL-encode `+` as `%2B`
  (`curl --data-urlencode` and `[uri]::EscapeDataString` do this for you).
- `client` filters are exact and case-sensitive (`HOLT_155` and `Holt_155` are
  different rooms) and can be repeated up to 200 times (1 to 128 characters
  each; repeated names are ignored). Keep each encoded query string well under
  8 KiB: split longer room lists across several requests and merge the results
  (see [Errors](#errors) for `414` and `431`).
- Single-value parameters (`from`, `to`, `limit`, `cursor`, `bucket`,
  `include_heartbeats`, `last_event_id`) may appear only once.
- Unknown query parameters are rejected, so typos are caught instead of being
  silently ignored.
- Heartbeat rows (`action` = `Heartbeat`) are excluded unless
  `include_heartbeats=true`. The ingest service deletes heartbeats older than
  `HEARTBEAT_RETENTION_DAYS` (default 30).
- The history endpoints never hide any client. `AVSM-System` holds server
  update and maintenance traces; leave it out of room statistics in your app.

## Endpoints

| Method and path | Auth | Purpose |
| --- | --- | --- |
| `GET /health` | none | Database reachability (`{"ok":true}` or 503 `{"ok":false}`) |
| `GET /openapi.yaml` | none | This API's OpenAPI 3.1 description |
| `GET /ca.crt` | none | The generated certificate authority to install on devices (`TLS_MODE=self-signed` only) |
| `GET /` | none | The [Monitoring Dashboard](../../monitoring_dashboard_app/monitoring_dashboard_app/README.md) web app (and its files), which then signs in; only with `ENABLE_DASHBOARD=true` |
| `GET /visualizer/` | none | The web build of the [Metrics Visualizer](../../visualizer_app/metrics_visualizer/README.md) (and its files); `/visualizer` redirects here |
| `GET /api/v1/info` | token | Server time, data coverage, heartbeat purge status, TLS mode and certificate expiry |
| `GET /api/v1/clients` | token | Rooms seen in a range with counts and last-seen times |
| `GET /api/v1/events` | token | Raw events, paginated |
| `GET /api/v1/summary` | token | Counts grouped by room, metric, and action |
| `GET /api/v1/heartbeats` | token | Heartbeats per room per hour or day (online coverage) |
| `GET /api/v1/records` | token | Records from rooms on ingest contract v2, paginated |
| `GET /api/v1/runs` | token | Program runs of rooms on ingest contract v2, with their manifests |
| `GET /api/v1/status/clients` | token | [Live status](#live-status) of every room |
| `GET /api/v1/status/clients/{clientname}` | token | One room's devices, attention items, and recent events or records |
| `GET /api/v1/status/attention` | token | Open attention items |
| `GET /api/v1/stream` | token | [Live stream](#live-stream) of status changes (Server-Sent Events) |

### `GET /health`

```bash
curl -fsS "$AVSM_API_URL/health"
```

```powershell
Invoke-RestMethod "$env:AVSM_API_URL/health"
```

### `GET /api/v1/info`

No query parameters.

```bash
curl -fsS -H "Authorization: Bearer $AVSM_API_TOKEN" "$AVSM_API_URL/api/v1/info"
```

```powershell
Invoke-RestMethod "$env:AVSM_API_URL/api/v1/info" -Headers $headers
```

```json
{
  "api_version": "1",
  "server_time": "2026-11-11T00:22:09.709041Z",
  "activity_range": {"first_event": "2026-02-03T14:00:01.000000Z", "last_event": "2026-11-11T00:20:55.103221Z"},
  "heartbeat_purge": {"enabled_status": "succeeded", "retention_days": 30,
                      "cutoff": "2026-10-11T03:00:00.000000Z", "finished_at": "2026-11-10T03:00:12.512000Z"},
  "tls": {"mode": "self-signed", "expires_at": "2027-12-13T00:22:09.000000Z"},
  "monitor": {"state": "live", "since": "2026-11-10T08:00:02.120000Z", "rooms": 412}
}
```

`activity_range` covers non-heartbeat events. `heartbeat_purge` describes the
ingest service's latest heartbeat cleanup (`running`, `succeeded`, or
`failed`); every field is `null` if none has run. Use `retention_days` and
`cutoff` to know how far back heartbeat-based online statistics are complete.
`tls` gives `TLS_MODE` (`self-signed`, `provided`, or `off`) and when the
certificate the server presents expires (`null` when `off`). `monitor` tells
whether [live status](#live-status) is `starting`, `live`, or `reconnecting`
to the database, since when, and how many rooms it covers.

### `GET /api/v1/clients`

Parameters: `from`, `to`.

```bash
curl -fsS -G -H "Authorization: Bearer $AVSM_API_TOKEN" "$AVSM_API_URL/api/v1/clients" \
  --data-urlencode 'from=2026-10-01T00:00:00-07:00' --data-urlencode 'to=2026-11-01T00:00:00-07:00'
```

```powershell
$from = [uri]::EscapeDataString('2026-10-01T00:00:00-07:00')
$to   = [uri]::EscapeDataString('2026-11-01T00:00:00-07:00')
(Invoke-RestMethod "$env:AVSM_API_URL/api/v1/clients?from=$from&to=$to" -Headers $headers).clients |
  Format-Table clientname, event_count, heartbeat_count, last_event, last_heartbeat
```

```json
{"from": "2026-10-01T07:00:00.000000Z", "to": "2026-11-01T07:00:00.000000Z",
 "clients": [{"clientname": "BSS_245", "event_count": 1840, "heartbeat_count": 8640,
              "first_event": "2026-10-01T14:01:22.120000Z", "last_event": "2026-10-31T22:15:09.004000Z",
              "last_heartbeat": "2026-11-01T06:59:40.000000Z",
              "record_count": 0, "first_record": null, "last_record": null}]}
```

One entry per room with any event or v2 record in the range, sorted by name
(binary order). `event_count`, `first_event`, and `last_event` ignore
heartbeats; a room that only sent heartbeats has `event_count` 0 and `null`
event times. `record_count`, `first_record`, and `last_record` count the
state, event and measure records of rooms on ingest contract v2.

### `GET /api/v1/events`

Parameters: `from`, `to`, `client` (repeatable), `metric` (repeatable, max 50),
`action` (repeatable, max 50), `include_heartbeats` (`true`/`false`, default
`false`), `limit` (1 to 5000, default 1000), `cursor`.

```bash
# Every input selection and power event in two rooms during September
curl -fsS -G -H "Authorization: Bearer $AVSM_API_TOKEN" "$AVSM_API_URL/api/v1/events" \
  --data-urlencode 'from=2026-09-01T00:00:00Z' --data-urlencode 'to=2026-10-01T00:00:00Z' \
  -d client=BSS_245 -d client=HOLT_155 -d action=Started -d action=Stopped -d limit=5000
```

```powershell
$q = 'from={0}&to={1}&client=BSS_245&client=HOLT_155&action=Started&action=Stopped&limit=5000' -f `
  [uri]::EscapeDataString('2026-09-01T00:00:00Z'), [uri]::EscapeDataString('2026-10-01T00:00:00Z')
$page = Invoke-RestMethod "$env:AVSM_API_URL/api/v1/events?$q" -Headers $headers
$page.events | Select-Object -First 5
$page.next_cursor
```

```json
{"from": "2026-09-01T00:00:00.000000Z", "to": "2026-10-01T00:00:00.000000Z",
 "events": [{"id": 2993012, "clientname": "Holt_171", "event_timestamp": "2026-09-10T23:47:27.225600Z",
             "metric": "System - User", "action": "Stopped",
             "event_id": "f5ba6c9f-571c-472c-8d6a-6002f03d8209", "received_at": "2026-09-10T23:47:37.295791Z"}],
 "next_cursor": "AQAGX_SzbZMA9bpsn1ccRyyNamAC8D2CCQ"}
```

Events are ordered by `event_timestamp`, then `event_id`. See
[Pagination](#pagination) to read every page.

### `GET /api/v1/records`

Rooms on ingest contract v2 ([Ingest_Contract_v2.md](../../Ingest_Contract_v2.md))
send records instead of events. Parameters: `from`, `to`, `client`
(repeatable), `type` (`manifest`, `state`, `event` or `measure`; repeatable),
`subject` (repeatable, max 50), `key` (repeatable, max 50), `limit` (1 to
5000, default 1000), `cursor`.

```bash
# Every source selection in one room during November
curl -fsS -G -H "Authorization: Bearer $AVSM_API_TOKEN" "$AVSM_API_URL/api/v1/records" \
  --data-urlencode 'from=2026-11-01T00:00:00Z' --data-urlencode 'to=2026-12-01T00:00:00Z' \
  -d client=GCP_101 -d type=state -d key=source -d limit=5000
```

```powershell
$q = 'from={0}&to={1}&client=GCP_101&type=state&key=source&limit=5000' -f `
  [uri]::EscapeDataString('2026-11-01T00:00:00Z'), [uri]::EscapeDataString('2026-12-01T00:00:00Z')
$page = Invoke-RestMethod "$env:AVSM_API_URL/api/v1/records?$q" -Headers $headers
$page.records | Select-Object at, label, value_label, cause
```

```json
{"from": "2026-11-01T00:00:00.000000Z", "to": "2026-12-01T00:00:00.000000Z",
 "records": [{"id": 51234, "clientname": "GCP_101", "run": "6f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f", "seq": 418,
              "at": "2026-11-10T14:02:11.250000Z", "received_at": "2026-11-10T14:02:11.300000Z",
              "type": "state", "subject": "main-display", "label": "Main Display", "key": "source",
              "value": "pc", "value_label": "Lectern PC", "cause": "user", "clock_skew_ms": 40,
              "record": {"seq": 418, "at": "2026-11-10T14:02:11.250Z", "type": "state", "subject": "main-display",
                         "attr": "source", "value": "pc", "cause": "user"}}],
 "next_cursor": null}
```

Records are ordered by `at` (the room's clock), then `id`, and page like
events (see [Pagination](#pagination)). `key` is a state's attribute, an
event's name or a measure's name. `label` names the subject, and
`value_label` the source a `source` state selects, as the run's manifest
declares them. `record` is the record as the room sent it.

### `GET /api/v1/runs`

Parameters: `from`, `to`, `client` (repeatable).

```bash
curl -fsS -G -H "Authorization: Bearer $AVSM_API_TOKEN" "$AVSM_API_URL/api/v1/runs" -d client=GCP_101
```

```powershell
(Invoke-RestMethod "$env:AVSM_API_URL/api/v1/runs?client=GCP_101" -Headers $headers).runs |
  Select-Object run, started_at, last_seen_at, agent
```

```json
{"from": "2026-10-12T00:00:00.000000Z", "to": "2026-11-11T00:22:09.709041Z", "truncated": false,
 "runs": [{"clientname": "GCP_101", "run": "6f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f",
           "first_seen_at": "2026-11-10T07:59:58.910000Z", "last_seen_at": "2026-11-10T23:59:40.002000Z",
           "started_at": "2026-11-10T07:59:58.100000Z", "agent": "avsm-gcp/0.4.0", "max_seq": 1840,
           "program": {"name": "Lecture Hall"}, "room": null,
           "subjects": [{"id": "main-display", "kind": "output", "label": "Main Display", "main": true},
                        {"id": "pc", "kind": "source", "label": "Lectern PC"}],
           "status_at": "2026-11-10T23:59:40.002000Z", "clock_skew_ms": 40}]}
```

A run is one start of a control program. The list has every run active in
the range, sorted by room and start, with the run's current manifest in
`subjects`. At most 5,000 runs; `truncated: true` means more exist, so narrow
the range or the room list.

### `GET /api/v1/summary`

Parameters: `from`, `to`, `client` (repeatable), `include_heartbeats`.

```bash
curl -fsS -G -H "Authorization: Bearer $AVSM_API_TOKEN" "$AVSM_API_URL/api/v1/summary" \
  --data-urlencode 'from=2026-08-24T00:00:00Z' --data-urlencode 'to=2026-12-12T00:00:00Z'
```

```powershell
$s = Invoke-RestMethod "$env:AVSM_API_URL/api/v1/summary" -Headers $headers
# Most-selected video inputs campus-wide over the last 30 days
$inputs = 'pc','hdmi','usb','VGA','wireless','doc_cam','dvd','blu_ray'
$s.rows | Where-Object { $_.action -eq 'Started' -and $_.metric -in $inputs } |
  Group-Object metric | ForEach-Object { [pscustomobject]@{ input = $_.Name; selections = ($_.Group | Measure-Object count -Sum).Sum } } |
  Sort-Object selections -Descending
```

```json
{"from": "2026-08-24T00:00:00.000000Z", "to": "2026-12-12T00:00:00.000000Z", "truncated": false,
 "rows": [{"clientname": "BSS_245", "metric": "hdmi", "action": "Started", "count": 41,
           "first_event": "2026-08-25T15:02:11.000000Z", "last_event": "2026-12-10T19:44:03.120000Z"}]}
```

One row per (room, metric, action), ordered by those columns. At most 50,000
rows; `truncated: true` means more exist. The rows you received are complete
counts, but later rows are missing: repeat the request for groups of rooms
(names from `/api/v1/clients`) or for shorter ranges, and add up matching rows
across time pieces.

### `GET /api/v1/heartbeats`

Parameters: `from`, `to`, `client` (repeatable), `bucket` (`hour` default, or
`day`). With `bucket=hour` the range may span at most 92 days.

```bash
curl -fsS -G -H "Authorization: Bearer $AVSM_API_TOKEN" "$AVSM_API_URL/api/v1/heartbeats" \
  --data-urlencode 'from=2026-11-01T00:00:00Z' -d client=BSS_245 -d bucket=hour
```

```powershell
$hb = Invoke-RestMethod "$env:AVSM_API_URL/api/v1/heartbeats?client=BSS_245&bucket=day" -Headers $headers
$hb.series | ForEach-Object { [pscustomobject]@{ room = $_.clientname; days_online = $_.buckets.Count } }
```

```json
{"from": "2026-11-01T00:00:00.000000Z", "to": "2026-11-11T00:22:09.709041Z", "bucket": "hour", "truncated": false,
 "series": [{"clientname": "BSS_245", "buckets": [{"start": "2026-11-01T00:00:00.000000Z", "count": 12},
                                                  {"start": "2026-11-01T01:00:00.000000Z", "count": 12}]}]}
```

Buckets are UTC hours or days. Only buckets with at least one heartbeat are
returned: a missing hour means the processor did not report (offline, powered
down, or unreachable). Rooms on ingest contract v2 send no heartbeats: their
buckets count the batches the server accepted from them in each hour of
receipt, since every batch is contact from the room. `count` is the number of stored heartbeat rows. The
ingest service stores at most one per room every `HEARTBEAT_STORE_INTERVAL`
(5 minutes by default), so use `count` as a sign of presence, not as the
number of heartbeats the processor sent. Hourly coverage divided by the hours in the range gives
an "online %" per room, within the heartbeat retention window.

At most 200,000 buckets are returned per request (for example 500 rooms for
about 16 days of hours). `truncated: true` means the response is incomplete:
the last room's series may be missing buckets and later rooms are missing
entirely. Do not report it as full coverage. Keep the series before the last
one (they are complete), then fetch the rest in smaller pieces: fewer rooms per
request (split the `client` list, using names from `/api/v1/clients`), shorter
ranges, or `bucket=day`. Repeat until no piece is truncated and merge the
series.

## Live status

The API server keeps the current state of every room in memory. It performs
the following:

1. At startup, it loads each room's last-seen times and latest heartbeat
   status, plus the latest `Connected`/`Disconnected` and `Started`/`Stopped`
   report of every room and metric from the last `STATUS_LOOKBACK_DAYS`. For
   rooms on ingest contract v2 it loads the current run's manifest and
   status, and the latest `power`, `comms` and `source` state of each subject.
2. It listens for the ingest service's change notifications and applies each
   accepted message within about a second.
3. Every 5 seconds it checks which rooms have stopped reporting.
4. When its database connection drops, it reconnects and loads everything
   again. Rooms keep their last presence while it reconnects.

The status endpoints answer `503 unavailable` with `Retry-After: 5` until the
first load finishes. `AVSM-System` is left out. Each room's `contract` says
whether it reported last with contract `1` (events and heartbeats) or `2`
(runs and records). A room on contract 2 starts from nothing when its program
starts a new run, and a room that changes contract starts again from the new
contract's reports.

### What it reports

| Item | Rule |
| --- | --- |
| Room presence | `online`, or `offline` when nothing has arrived for three heartbeat intervals (and at least `MONITOR_OFFLINE_MIN`). The interval is the one the room declares in its heartbeat status, else the median of its recent heartbeat gaps, else 5 minutes. A room that has never sent a heartbeat is `no_heartbeats`, never offline. |
| Devices | Any metric that reports `Connected` or `Disconnected`, or that the room's heartbeat status lists. Connection and power are the latest reports by event time, so a late, buffered event never moves a state backwards. A newer heartbeat status corrects a missed event. |
| System power | `Started`/`Stopped` on `System Power` or `System`, optionally followed by ` - <reason>` (see [Implementation_Guide.md](../../Implementation_Guide.md)). `Started`/`Stopped` on other metrics count as power only for devices, because programs also use them for mutes and sources. |
| Main display source (`main_source`) | `Started` on `Source - <name>`, `Source: <name>`, `Source Select: <name>`, `Input - <name>` or `Input: <name>` (the Metrics Visualizer's default source prefixes). It lasts until another source starts, it stops, or system power changes. |
| Contract 2 rooms | `power` on `room` is system power. A subject with a `comms` state, or declared as a `device` with a `power` state, is a device (`online` is `Connected`, `offline` is `Disconnected`; `on` and `warming` are `Started`, `off` and `cooling` are `Stopped`). The main display source is the label of the source on the main output. Devices are named by their labels, and the room's status counts as a heartbeat. |

### Attention items

An attention item is something the data shows that someone may want to look
at. Each one has a stable `id`, structured `facts`, and a one-sentence
`summary` that states what happened without suggesting a cause or an action:

| `kind` | Opens when | Example `summary` |
| --- | --- | --- |
| `room_offline` | The room is offline. | SCI-101 has not reported for more than 15 minutes. It reports every 5 minutes. |
| `device_disconnected` | A device's latest connection report is `Disconnected`. | Projector 1 in SCI-101 is Disconnected. |
| `device_repeated_changes` | A device changed between Connected and Disconnected at least `MONITOR_FLAP_MIN_CHANGES` times within `MONITOR_FLAP_WINDOW`. | Projector 1 in SCI-101 changed between Connected and Disconnected 6 times in the last 30 minutes. The latest report is Disconnected. |
| `room_repeatedly_offline` | The room went offline and came back 3 times within 2 hours. | SCI-101 stopped reporting and then reported again 3 times in the last 2 hours. |

An item closes as soon as its condition ends. Summaries leave out clock times
and durations so they never go stale; apps show the times from `facts` in the
reader's time zone. After a restart, items open again with a new `opened_at`.

### Examples

```bash
curl -fsS -H "Authorization: Bearer $AVSM_API_TOKEN" "$AVSM_API_URL/api/v1/status/attention"
curl -fsS -H "Authorization: Bearer $AVSM_API_TOKEN" "$AVSM_API_URL/api/v1/status/clients/SCI-101"
```

```powershell
(Invoke-RestMethod "$env:AVSM_API_URL/api/v1/status/attention" -Headers $headers).attention |
  Select-Object clientname, kind, summary
Invoke-RestMethod "$env:AVSM_API_URL/api/v1/status/clients/$([uri]::EscapeDataString('SCI-101'))" -Headers $headers
```

A room's detail lists its devices, its open attention items, and its newest
100 events from the last 24 hours (heartbeats excluded), or for a contract 2
room its newest 100 records (`recent_records`, manifests excluded). URL-encode the room
name; a room that has not reported within `STATUS_LOOKBACK_DAYS` returns
`404`.

### Live stream

`GET /api/v1/stream` sends every change to live status as it happens, as
[Server-Sent Events](https://html.spec.whatwg.org/multipage/server-sent-events.html).
Each message has an `id`, an `event` type, and one line of JSON `data`:

| `event` | Sent when |
| --- | --- |
| `event` | The server accepts a non-heartbeat event. |
| `record` | The server accepts a state, event or measure record from a contract 2 room. |
| `device` | A device's connection or power state changes. |
| `client` | A room's presence, device counts, system power, main display source, or attention count changes. |
| `attention` | An attention item opens, changes, or closes (`op`). |
| `monitor` | Live status starts reconnecting to the database, or is live again. |
| `reset` | The stream cannot continue where the app left off. |

To follow live status without missing a change, an app performs the
following:

1. Loads a snapshot (`/api/v1/status/clients`, a room's detail, or
   `/api/v1/status/attention`) and keeps its `stream_position`.
2. Opens the stream with `last_event_id=<stream_position>`. The stream
   starts with every change made after the snapshot.
3. Applies each message. On `reset`, it loads the snapshot again and keeps
   reading the same stream.
4. After a dropped connection, reconnects with the last `id` it received.
   A browser's `EventSource` does this by itself after 5 seconds.

```bash
curl -fsSN -H "Authorization: Bearer $AVSM_API_TOKEN" "$AVSM_API_URL/api/v1/stream?client=SCI-101"
```

```powershell
# PowerShell 7. Invoke-RestMethod waits for the whole response, so read the stream with HttpClient.
$http = [System.Net.Http.HttpClient]::new()
$http.Timeout = [System.Threading.Timeout]::InfiniteTimeSpan
$http.DefaultRequestHeaders.Authorization = [System.Net.Http.Headers.AuthenticationHeaderValue]::new('Bearer', $env:AVSM_API_TOKEN)
$reader = [System.IO.StreamReader]::new($http.GetStreamAsync("$env:AVSM_API_URL/api/v1/stream").GetAwaiter().GetResult())
while ($null -ne ($line = $reader.ReadLine())) {
  if ($line.StartsWith('event: ')) { $type = $line.Substring(7) }
  if ($line.StartsWith('data: ')) { "$type $($line.Substring(6))" }
}
```

- Repeat `client=<name>` to receive only some rooms. `monitor` and `reset`
  messages are always sent.
- Individual heartbeats are not sent; a room's presence change is.
- The server sends a `: keep-alive` comment every 15 seconds, so 30 seconds
  without anything means the connection is gone.
- The server keeps the newest 10,000 messages for resuming. An older
  position, or one from before the API restarted, starts with a `reset`.
- At most 5 streams may be open per token or user and client address, and
  200 on the server. Streams do not count toward the 3 requests in progress.
- A stream ends when the API stops, and within a minute of its token being
  revoked, its user being disabled, or its session ending. Reconnecting then
  gets the `401` or `403` that says why.
- Behind a reverse proxy, the proxy must pass the stream through without
  buffering it (see [Reverse proxy examples](#reverse-proxy-examples)).

## Pagination

`/api/v1/events` returns at most `limit` events and a `next_cursor`. Repeat the
**same request** with `cursor=<next_cursor>` until `next_cursor` is `null`. The
cursor is an opaque token: pass it back unchanged. Omit `cursor` for the first
page (an empty `cursor=` is rejected). Pages are keyed on the last event's time
and ID, so a pass never returns an event twice.

Events are ordered by the time the device recorded them (`event_timestamp`),
not the time they reached the server. Control processors buffer events while
the server is unreachable (for example during an outage or a maintenance
window) and upload them later with their original times. An event that
arrives during a pass with a time earlier than the cursor is not returned by
that pass. Treat the most recent data as provisional: re-fetch at least the
last 48 hours (longer after an outage) before you store a range as final.

```bash
cursor=''
while :; do
  args=(-G --data-urlencode 'from=2026-09-01T00:00:00Z' --data-urlencode 'to=2026-10-01T00:00:00Z' -d limit=5000)
  [[ -n "$cursor" ]] && args+=(--data-urlencode "cursor=$cursor")
  page="$(curl -fsS -H "Authorization: Bearer $AVSM_API_TOKEN" "${args[@]}" "$AVSM_API_URL/api/v1/events")"
  jq -c '.events[]' <<<"$page" >> events.jsonl
  cursor="$(jq -r '.next_cursor // empty' <<<"$page")"
  [[ -n "$cursor" ]] || break
done
```

```powershell
$base  = "$env:AVSM_API_URL/api/v1/events?limit=5000&from={0}&to={1}" -f `
  [uri]::EscapeDataString('2026-09-01T00:00:00Z'), [uri]::EscapeDataString('2026-10-01T00:00:00Z')
$all = [System.Collections.Generic.List[object]]::new()
$cursor = $null
do {
  $uri = if ($cursor) { "$base&cursor=$cursor" } else { $base }
  $page = Invoke-RestMethod $uri -Headers $headers
  foreach ($e in $page.events) { $all.Add($e) }
  $cursor = $page.next_cursor
} while ($cursor)
# PowerShell 7 turns the timestamps into dates and Export-Csv would write them
# in your regional format (losing the microseconds), so write them back as UTC
# text exactly as the API sent them. Windows PowerShell 5.1 keeps them as text.
$utc = { param($v) if ($v -is [datetime]) { $v.ToUniversalTime().ToString("yyyy-MM-dd'T'HH:mm:ss.ffffff'Z'", [cultureinfo]::InvariantCulture) } else { $v } }
$all | Select-Object id, clientname,
    @{ n = 'event_timestamp'; e = { & $utc $_.event_timestamp } }, metric, action, event_id,
    @{ n = 'received_at'; e = { & $utc $_.received_at } } |
  Export-Csv -NoTypeInformation -Encoding utf8 -Path .\events-2026-09.csv
"Saved $($all.Count) events"
```

The CSV written above can be loaded into the Metrics Visualizer. (A plain
`$all | Export-Csv` is not safe in PowerShell 7: depending on your regional
settings the dates are written day-first or in a format the Visualizer cannot
read.)

## Errors

Every error response is an RFC 9457 problem document
(`Content-Type: application/problem+json`) and never repeats your input. Read
`code` to decide what to do; `detail` explains it for people:

```json
{"type": "about:blank", "title": "Bad Request", "status": 400, "code": "bad_request",
 "detail": "Parameter 'from' must be earlier than 'to' (the range is [from, to))."}
```

| HTTP | `code` | Meaning and fix |
| --- | --- | --- |
| 400 | `bad_request` | A parameter is unknown, repeated, malformed, or out of range. The message names the parameter and the rule. For `/auth/` requests: the body is not one JSON object sent with `Content-Type: application/json`, or the new password does not meet the rules. |
| 401 | `unauthorized` | `Authorization` header missing or malformed (comes with `WWW-Authenticate: Bearer realm="avsm-api"`), or the sign-in session has ended. |
| 401 | `invalid_credentials` | `POST /auth/login`: the username or password is wrong, or the account is disabled. |
| 403 | `forbidden` | Token not valid, client address outside `API_ALLOWED_NET` or `DASHBOARD_ALLOWED_NET`, browser origin not in `API_CORS_ORIGINS`, or a sign-in request from another site. |
| 403 | `invalid_credentials` | `POST /auth/password`: the current password is wrong. |
| 404 | `not_found` | No such endpoint, or no live status for that room. |
| 405 | `method_not_allowed` | `/api/` paths accept only `GET`, `HEAD`, and `OPTIONS`; each `/auth/` path accepts the method in [Users and API tokens](#users-and-api-tokens). See the `Allow` header. |
| 503 | `unavailable` | Also: the sign-in database is unreachable, or live status is still starting (`Retry-After: 5`). |
| 414 | none (not JSON) | URI Too Long, from a reverse proxy: the query string is longer than the proxy allows. Split the `client` list across several requests. |
| 429 | `too_many_requests` | Rate limit, too many requests in progress at once, too many live streams, or failed-sign-in lockout. See [Rate limits and lockout](#rate-limits-and-lockout) for which is which and how to retry. |
| 431 | none (not JSON) | Request Header Fields Too Large, from the API (request line plus headers over about 16 KiB) or a reverse proxy. Split the `client` list across several requests. |
| 500 | `internal` | Unexpected server error. Details are only in the server log (`docker compose logs avsm-api`). |
| 503 | `unavailable` | Database unreachable, or the query exceeded its time limit. Narrow the range, filter by room, or retry later. |

`414` and `431` are produced by the HTTP server or a proxy before the request
reaches the API, so their body is plain text (or a proxy's HTML page) rather
than the JSON shape above, and they carry no CORS headers: a browser app sees
them only as a network error. The same applies to a proxy's own errors, such
as `502` and `504`. Check `Content-Type` before parsing an error body, and
avoid these errors up front by keeping each encoded query string well under
8 KiB (at most 200 `client` values per request). The Metrics Visualizer budgets
about 6 KiB of encoded query and 200 room names per request, and on a `414` or
`431` it repeats the request with the room list split in half.

## Rate limits and lockout

Five different limits answer `429 too_many_requests`. Every `429` carries a
`Retry-After` header in whole seconds.

| Limit | Applies to | `Retry-After` | What to do |
| --- | --- | --- | --- |
| Rate limit | Requests with a valid token or session: about 10 per second with bursts up to 40, per token or user and client address. Requests without valid credentials (missing, malformed, or wrong), `/auth/` requests, `/health`, `/openapi.yaml`, and CORS preflights: a separate budget of the same size per client address. | Usually `1` | Wait, then retry the same request. |
| Requests in progress | At most 3 requests at once per token or user and client address. Open live streams do not count. | Always `1` | Wait, then retry. Better: send one request at a time. |
| Live streams | At most 5 open `/api/v1/stream` connections per token or user and client address, and 200 on the server. | Always `5` | Close streams you no longer need. One stream per app (or browser tab) is enough: filter it with `client` instead of opening one per room. |
| Failed-sign-in lockout | 10 failed sign-ins (`401` or `403` for the token) within 5 minutes, counting wrong usernames and passwords, block further **failing** requests from that address for 15 minutes; the block is logged once. Requests with a valid token or session are never blocked by it. | Up to `900` | Stop. This `429` means the token you send is missing or wrong; fix it before trying again. |
| Username lockout | 5 failed sign-ins for one username within 15 minutes block sign-in with that username from every address for 15 minutes, even with the right password; the block is logged once. Sessions that are already open keep working. | Up to `900` | Wait until the time in `Retry-After` has passed, then sign in once with the right password. Restarting the API also ends it. |

- People who share one token through the same reverse proxy share its budget,
  so give each person or app its own token.
- IPv6 clients are grouped by /64.
- Recommended retry behaviour: on a `429` with `Retry-After` of 60 seconds or
  less, wait that long and retry the same request, at most a few times. Treat
  a longer `Retry-After` as the lockout and stop. Retry `503` later with a
  growing delay. Do not retry `400`, `401`, `403`, `404`, `405`, `414`, or
  `431` unchanged. The Metrics Visualizer retries a `429` up to 3 times when
  `Retry-After` is 60 seconds or less and reports longer waits instead.
- PowerShell 7's `Invoke-RestMethod -MaximumRetryCount` retries every `4xx`
  and `5xx` response, including a wrong token and the lockout, so in scripts
  check the status code and `Retry-After` yourself instead.

## Build your own app

1. **Ask for a token.** Ask your server administrator to create a token for
   your app with `avsm-api token create` (one per app makes it easy to
   revoke). Keep it out of source control and out of URLs.
2. **Start with `/api/v1/info`** to learn the data coverage and the heartbeat
   retention, then `/api/v1/clients` to list rooms.
3. **Prefer `/api/v1/summary` for counts** (input popularity, button usage,
   off-reasons). It is one small request instead of thousands of events.
4. **Use `/api/v1/events` for timelines and durations** (system on time, device
   on hours, input time on screen, connection history). Pair `Started` with the
   next `Stopped` of the same `metric` in the same room. Video inputs are never
   `Stopped`: an input stays on screen until another input starts, the system
   powers off, or the processor reboots (`Initialize`).
5. **Use `/api/v1/heartbeats` for availability** (rooms offline, online %).
   It covers rooms on ingest contract v2 too. For their usage, read
   `/api/v1/records` and `/api/v1/runs` instead of events: states replace
   `Started`/`Stopped` pairs.
6. **Use the live status endpoints and the stream for what is happening
   now.** Load a snapshot, then follow `/api/v1/stream` from its
   `stream_position` (see [Live stream](#live-stream)).
7. **Respect limits.** Page with `limit=5000`, send one request at a time,
   split long ranges (at most 400 days, or 92 days for hourly heartbeats),
   split long room lists (at most 200 names and well under 8 KiB of encoded
   query per request), follow the retry rules in
   [Rate limits and lockout](#rate-limits-and-lockout), and when `truncated` is
   `true` split the request by rooms or time and fetch again. Cache older
   results you have already fetched, but re-fetch the last 48 hours or more
   (see [Pagination](#pagination)) because devices upload buffered events late.
8. **Generate a client** if you like: point
   [OpenAPI Generator](https://openapi-generator.tech/) or your language's
   tooling at `/openapi.yaml`.
9. **From a browser**, add
   your app's exact origin to `API_CORS_ORIGINS`; otherwise the browser
   blocks every response. Never put a token into a public web page: use a
   sign-in proxy or keep the app on trusted staff machines.

Minimal Python example (standard library only):

```python
import json, os, time, urllib.error, urllib.parse, urllib.request

BASE = os.environ["AVSM_API_URL"]
HEADERS = {"Authorization": f"Bearer {os.environ['AVSM_API_TOKEN']}"}

def get(path, **params):
    query = urllib.parse.urlencode(params, doseq=True)
    req = urllib.request.Request(f"{BASE}{path}?{query}", headers=HEADERS)
    for attempt in range(4):
        try:
            with urllib.request.urlopen(req, timeout=30) as resp:
                return json.load(resp)
        except urllib.error.HTTPError as err:
            # Wait out short rate limits; a long Retry-After is the failed
            # sign-in lockout, so give up and check the token.
            retry_after = err.headers.get("Retry-After", "")
            wait = int(retry_after) if retry_after.isdigit() else 0
            if err.code != 429 or not 0 < wait <= 60 or attempt == 3:
                raise
            time.sleep(wait)

def all_events(**params):
    cursor = None
    while True:
        page = get("/api/v1/events", limit=5000, **params, **({"cursor": cursor} if cursor else {}))
        yield from page["events"]
        cursor = page["next_cursor"]
        if cursor is None:
            return

power_ons = sum(1 for e in all_events(metric="System - User", action="Started"))
print("System power-ons in the last 30 days:", power_ons)
```

## Database indexes and maintenance

Provisioning adds five indexes, built with
`CREATE INDEX CONCURRENTLY` so ingestion keeps running:

- `idx_metric_events_activity_ts` on `(event_timestamp, event_id)` for
  non-heartbeat rows (time-ordered event queries and pagination).
- `idx_metric_events_heartbeat_client_ts` on `(clientname, event_timestamp)`
  for heartbeat rows (online coverage).
- `idx_metric_events_state_client_metric_ts` on
  `(clientname, metric, event_timestamp DESC)` for `Connected`,
  `Disconnected`, `Started`, and `Stopped` rows (the live status load).
- `idx_v2_records_at` on `v2_records (at, id)` (time-ordered record queries
  and pagination).
- `idx_v2_records_comms_at` on `v2_records (at)` for `comms` states (the live
  status load).

If a build is interrupted (for example by `API_PROVISION_TIMEOUT` or a
restart), PostgreSQL leaves an invalid index behind; the next provisioning run
detects it, drops it concurrently, and rebuilds it. The indexes are ordinary
indexes, so `maintenance.sh` (`VACUUM FULL` of `metric_events`) rebuilds and
keeps the first three. `v2_records` is never purged, so it needs no
compaction. They are created by this optional feature only; the ingest schema
does not depend on them, and disabling the API leaves them in place (they only
cost a little disk space and insert time). To remove them after disabling the
API for good (ingestion keeps running):

```bash
docker compose exec postgres psql -U metrics_user -d metrics -c 'DROP INDEX CONCURRENTLY IF EXISTS idx_metric_events_activity_ts;'
docker compose exec postgres psql -U metrics_user -d metrics -c 'DROP INDEX CONCURRENTLY IF EXISTS idx_metric_events_heartbeat_client_ts;'
docker compose exec postgres psql -U metrics_user -d metrics -c 'DROP INDEX CONCURRENTLY IF EXISTS idx_metric_events_state_client_metric_ts;'
docker compose exec postgres psql -U metrics_user -d metrics -c 'DROP INDEX CONCURRENTLY IF EXISTS idx_v2_records_at;'
docker compose exec postgres psql -U metrics_user -d metrics -c 'DROP INDEX CONCURRENTLY IF EXISTS idx_v2_records_comms_at;'
```

Enabling the API again rebuilds them.

## Development and testing

```bash
cd Self_Hosted/api
gofmt -l .        # must print nothing
go vet ./...
go test ./...     # unit tests, no database needed (CI also runs them with -race)
go build -o avsm-api .
```

Database-backed tests (`db_integration_test.go`) run when
`API_TEST_DATABASE_URL` points at an **admin** connection to a disposable
database. They apply `../schema.sql`, provision both roles, and prove
`metrics_reader` cannot `INSERT`, `UPDATE`, `DELETE`, `TRUNCATE`, create
tables or temporary tables, create large objects, `SET ROLE`, or read
`source_ip`/`sort_key` or the `avsm_auth` schema, and that `avsm_auth`
reaches only its own schema. Then they exercise every query, the pagination,
the live status load and change listener, the sign-in data, and sign-in over
HTTP end to end.

`api_integration_test.sh` runs everything in throwaway containers on an
internal Docker network (CI runs it on every change):

```bash
bash Self_Hosted/api/api_integration_test.sh
```

It performs the following:

1. Builds the image with the dashboard's and the Visualizer's web builds
   (`API_IT_WEB_DIR` and `API_IT_VISUALIZER_DIR`, or one-file stand-ins) and
   provisions twice.
2. Checks that the server refuses to start with the superuser role.
3. Creates users and tokens with the CLI, then probes the running API with a
   token and a sign-in session, including cross-site sign-in, revoking a
   token and disabling a user while the server runs, and serving both web
   apps.
4. Restarts the server with allow-lists and a trusted proxy and checks them
   with real container addresses, including the username lockout.
5. Runs the database-backed Go tests.
6. Verifies that the disable statement revokes both logins.

`../compose_integration_test.sh` runs the real Compose files the way operators
do: default install, enable, the generated and a provided certificate
(including a reload after replacing it), sign-in settings from `.env`,
disable, and restarting ingestion by container ID. CI runs it before
publishing either image.

Code layout: `main.go` (subcommands, HTTP server), `config.go` (environment
validation), `server.go` (security pipeline, CORS, errors), `authn.go`
(tokens, sessions, allow-lists, lockouts), `auth_handlers.go` (`/auth/`
endpoints), `authstore.go` (sign-in SQL and its self-check), `credentials.go`
(password hashing, token and session generation), `cli.go` (`user` and
`token` commands), `handlers.go` (endpoints and parameter validation),
`monitor.go` (live status rules), `monitor_text.go` (attention summaries),
`monitor_pg.go` (live status queries and change listener),
`status_handlers.go` (live status endpoints), `stream.go` (live stream),
`webapp.go` (serves the web builds from `/app/web`, or `WEB_DIR`: each
folder with an `index.html` is one app),
`store.go` (read-only SQL and the startup self-check), `provision.go` (roles,
grants, indexes), `tlsconf.go`, `ratelimit.go`, `cursor.go`, and
`openapi.yaml` (embedded into the binary).
Keep `openapi.yaml`, this README, and the handlers in sync when you change the
API; `TestOpenAPIDocumentsEveryRoute` catches missing routes.

The image takes the dashboard from a `dashboard` build context and the
Visualizer from a `visualizer` build context; without them it serves the API
only:

```bash
(cd monitoring_dashboard_app/monitoring_dashboard_app && flutter build web --release --no-web-resources-cdn)
(cd visualizer_app/metrics_visualizer && flutter build web --release --no-web-resources-cdn --base-href /visualizer/)
docker build \
  --build-context dashboard=monitoring_dashboard_app/monitoring_dashboard_app/build/web \
  --build-context visualizer=visualizer_app/metrics_visualizer/build/web \
  -t avsm-api Self_Hosted/api
```
