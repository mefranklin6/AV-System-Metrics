# Rollout checklist: API server, Monitoring Dashboard and Metrics Visualizer

This is the ordered checklist for releasing the optional API server, the
Monitoring Dashboard and the Metrics Visualizer it hosts, and for turning
them on at a site. Steps 1 to 3 are done once by the repository maintainer.
Steps 4 to 11 are done by each site's server administrator.

Everything under `Self_Hosted/` that is merged to `main` reaches production
installs on their next update, and so do changes to the two Flutter apps and
`packages/avsm_client`, which are built into the `avsm-api` image. With the
API off (`ENABLE_API=false`, the default), an update changes the following:

1. The ingest service keeps each room's live status in the new
   `client_status` table and announces each accepted message to the API
   with `pg_notify`. Installs that never enable the API are unaffected.
2. Heartbeat rows are stored at most once per room every
   `HEARTBEAT_STORE_INTERVAL` (default `5m`). Every heartbeat is still
   accepted. Set it to `0` to store every heartbeat.
3. Compose runs the one-shot `api-db-disable` job, which changes nothing on
   an install that never enabled the API.

## Maintainer (once)

1. **Merge to `main`.** Make sure the pull request checks passed: the
   Self-Hosted GHCR workflow (Go tests, shell tests, the API and Compose
   integration tests, and the dashboard and Visualizer web builds), the
   Monitoring Dashboard App and Visualizer App workflows (`flutter analyze`,
   `flutter test`, Windows build), and the Clients workflow.
2. **Let CI publish the `avsm-api` image.** The push to `main` runs
   `.github/workflows/self-hosted-ghcr.yml`, which publishes
   `ghcr.io/mefranklin6/av-system-metrics/avsm-api` with the tags `main`,
   `latest`, and `sha-<commit>`.
3. **Make the new package public and link it to the repository.** A new
   container package under a personal account is private, so operators'
   `docker compose pull` of `avsm-api` fails until this is done. On
   GitHub open **Your profile > Packages > avsm-api > Package
   settings**:
   - under **Danger Zone**, choose **Change visibility > Public**;
   - under **Manage Actions access** (or **Connect repository**), link it to
     `AV-System-Metrics`.

   The first run of the publish job ends with the error "cannot be pulled
   without credentials. Make the GHCR package public and link it to this
   repository" because the package is still private. After making it public,
   re-run the failed job; it must pass before you announce the release.
   Check from any machine that is not signed in to GHCR:

   ```sh
   docker logout ghcr.io
   docker pull ghcr.io/mefranklin6/av-system-metrics/avsm-api:main
   ```

   Optional: push a tag `visualizer-v<version>` to publish a ready-to-run
   Windows build of the Metrics Visualizer as a GitHub Release
   (`.github/workflows/visualizer-app-release.yml`).

## Site administrator

4. **Update the server** with a freshly downloaded updater, as in
   [Updating the System](../README.md#updating-the-system):

   ```sh
   AVSM_REF=main
   curl -fsSL "https://raw.githubusercontent.com/mefranklin6/AV-System-Metrics/${AVSM_REF}/Self_Hosted/update.sh" -o update.latest.sh
   bash update.latest.sh --ref "$AVSM_REF" && rm -f update.latest.sh
   ```

   The updater adds the new `API_*` settings to `.env` with the API
   turned off.
5. **Generate secrets**: `API_DB_PASSWORD` and `API_AUTH_DB_PASSWORD`
   (`openssl rand -hex 24` each, different from each other).
6. **Enable the API** in `.env` (`ENABLE_API=true`, both database
   passwords, `TLS_MODE` and `TLS_HOSTNAMES`, `ENABLE_DASHBOARD=true` for
   the Monitoring Dashboard, and the allow-lists
   `API_ALLOWED_NET` and `DASHBOARD_ALLOWED_NET`), then apply it
   with the updater or
   `docker compose up -d --remove-orphans`. See
   [Enabling](../README.md#enabling).
7. **Check the API on the server** with the `curl` commands in
   [Enable the API](README.md#enable-the-api), and confirm the logs show
   `api provisioning complete`, `passed the read-only self-check`, and
   `passed the sign-in data self-check`.
8. **Set up certificates and the firewall.** With a self-signed certificate,
   install its certificate authority on each device after checking the
   fingerprint; with a campus certificate, place it in `tls/` (see
   [Certificates](README.md#certificates)). Allow only trusted reporting
   workstations, help desk computers, or your reverse proxy, to reach the
   API. Control processors never need it.
9. **Create accounts and tokens**: create one user per person with
   `docker compose exec avsm-api /app/avsm-api user add <name>`, and one
   token per app with
   `docker compose exec avsm-api /app/avsm-api token create --name "<name>"`.
   Give each person the server's HTTPS address and their own password or
   token, through a channel suitable for passwords.
10. **Open the apps**: the Monitoring Dashboard (with
    `ENABLE_DASHBOARD=true`) is at `https://<server>:8443/` and the
    Metrics Visualizer at
    `https://<server>:8443/visualizer/`; both sign in with the user
    accounts. In the Visualizer's desktop app, choose **Data source >
    Connect to the Analytics API**, enter the address, sign in or enter a
    token, then **Test connection** and **Load data**.
11. **Verify end to end**: the dashboard lists the rooms that report and the
    Visualizer shows the expected rooms and period; the proxy's access log,
    if any, shows the requests without the `Authorization` header or the
    session cookie; a wrong password or token gets `401` or `403`; and the
    API is not reachable from a network that should not have access.
12. **Optional, for live status**: update the control processors to a
    client version that sends the heartbeat status snapshot (Extron 2.2.0,
    AMX 1.1.0, Crestron 1.1.0, Q-SYS 2.2.0) and set a 60-second heartbeat for
    rooms the help desk monitors. See the
    [Implementation Guide](../../Implementation_Guide.md).

To revoke an app's access, run
`docker compose exec avsm-api /app/avsm-api token revoke "<name>"`; for a
person, `user disable <name>`. Both take effect within 30 seconds. To turn the API off, see
[Disabling](../README.md#disabling).
