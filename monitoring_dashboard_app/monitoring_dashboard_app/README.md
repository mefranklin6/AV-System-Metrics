# AV Monitoring Dashboard

A live view of every AV room for the help desk: which rooms are online or
offline, which devices are disconnected, and which keep changing state. It
updates within seconds of a control processor reporting a change.

The dashboard is **read-only**. It shows what the data says, in plain facts
such as "Projector 1 in SCI-101 changed between Connected and Disconnected 6
times in the last 30 minutes". It never guesses a cause or suggests a fix.

It works with rooms on any platform (Extron, Crestron, AMX, Q-SYS or
others) that report to the self-hosted AV System Metrics server.

- [What it shows](#what-it-shows)
- [Open the dashboard](#open-the-dashboard)
- [Screens](#screens)
- [Live updates](#live-updates)
- [Desktop app](#desktop-app)
- [Accessibility](#accessibility)
- [Security](#security)
- [Development and testing](#development-and-testing)

## What it shows

| Screen | Shows |
| --- | --- |
| Home | Room presence, device counts, and open issues by type |
| Attention | Rooms that stopped reporting, devices that are disconnected, and rooms or devices that changed state repeatedly |
| Rooms | Every room by building, with its presence, device counts and attention items |
| Room detail | Each device's connection and power state and how long it has had it, the room's attention items and its recent events |
| Live feed | Every event as it arrives, newest first |
| Settings | Theme, text size, motion, announcements, your password and the server's status |

The server works out every state, so the dashboard, other people's
dashboards and apps that use the API all see the same answer. See
[Live status](../../Self_Hosted/api/README.md#live-status) in the API server
README for the rules.

## Open the dashboard

The [API server](../../Self_Hosted/api/README.md) hosts the dashboard. Once
the API is enabled and `.env` has `ENABLE_DASHBOARD=true`:

1. An administrator creates your account:

   ```sh
   docker compose exec avsm-api /app/avsm-api user add alice
   ```

2. Open `https://<server>:8443/` in a current browser (Chrome, Edge,
   Firefox or Safari, on a computer or a phone).
3. Sign in with your username and password.

With the server's self-signed certificate, install its certificate authority
on each device first (see
[Certificates](../../Self_Hosted/api/README.md#certificates)). On a phone,
use the browser's **Add to Home Screen** to open the dashboard like an app.

Your network must be inside the server's `DASHBOARD_ALLOWED_NET` (or
`API_ALLOWED_NET` when that is empty).

## Screens

### Home

Home opens after sign-in. A bar chart shows online and offline rooms and
rooms with unknown presence. The page also shows reported and disconnected devices and open
issues by type. Use **View rooms** or **View attention** to investigate.

### Attention

Lists every open attention item:

- **Room offline**: the room has not reported for longer than its usual
  interval allows.
- **Device disconnected**: the room's last report for that device was
  Disconnected.
- **Repeated changes**: a device, or the room itself, changed state many
  times within a short window.

Each row shows the room, device when available, issue type, and timing.
**Issue details** reveals the server's summary and supporting facts in your
local time. Filter by issue type or building, or search by room or device.
**Open** followed by the room name opens the room.

### Rooms

Rooms are grouped by building. The building is the first part of the room
name, up to a space, dash, underscore, dot or digit (`SCI-101` is in `SCI`).
Select a building heading to collapse or expand its rooms, or use **Expand all**
and **Collapse all** for the current results. Searches and
status filters open matching groups so the results are easy to find.
Each room shows system power next to its presence, and the source on its main
display when the room reports one.

- Show all rooms, only rooms with attention items, or only offline rooms.
- Order by "needs attention first" or by name.
- Search by room name.

### Room detail

Room detail opens as a dedicated page at every window size. **Back to
Attention**, **Back to Rooms**, or **Back to Live feed** returns to the
originating list with its filters and scroll position. Browser Back and
Forward also work within the signed-in session.

The detail starts with the room's presence, last report, system power, main
display source (when reported), and open issues. Devices follow with connection and power state (On or Off) and the time
each began, then up to 100 recent events. Expand **Room information** for
reporting intervals and client metadata.

### Live feed

Every event the server receives, except heartbeats, as it arrives. Filter by
room, device or action. Rooms that report with ingest contract v2 show each
record as the name it concerns and what it reported, such as
`Main Display · source: Lectern PC` or `Projector · comms: offline`.

## Live updates

The bar at the top of every screen shows whether the data is current:

| Status | Meaning |
| --- | --- |
| Live | Connected to the server. "Last server contact" shows when the server last confirmed the connection. |
| Connecting… / Reconnecting… | Waiting for the server. The screens keep the last data they received. |
| Paused | You paused updates. The screens stay as they were until you resume. |
| Not connected | Your session ended. Sign in again. |

It performs the following:

1. Loads a snapshot of every room and attention item.
2. Follows the server's live stream for changes.
3. After a dropped connection, resumes where it stopped, or reloads the
   snapshot if the server no longer has the changes it missed.
4. Reconnects if the server is silent for 30 seconds.

A room's state changes on the dashboard about 2 seconds after the server
receives it. How soon the server receives it depends on the control
program's client, which sends events every 10 seconds by default.

**Pause updates** freezes every screen, for example while reading a long
list. With **Announce changes** on (Settings), screen readers hear a short
summary such as "1 room went offline. 2 attention items opened.", at most
every 10 seconds, and nothing while updates are paused.

## Desktop app

The same app builds for Windows, macOS and Linux. On the desktop:

1. Enter the server address (`https://<server>:8443`).
2. With a self-signed certificate, choose **Trust the server's own
   certificate…**. The app shows the certificate authority's SHA-256
   fingerprint. Compare it with the one in the server log
   (`docker compose logs avsm-api`) and trust it only if they match.
3. Sign in with your account, or connect with an API token from
   `avsm-api token create`.

The desktop app keeps the session cookie in memory, so you sign in again
each time it starts.

## Accessibility

The dashboard targets WCAG 2.2 Level AA. See
[ACCESSIBILITY.md](ACCESSIBILITY.md) for the conformance report basis and
the manual test procedure.

- Screen readers: headings, labelled controls, and announcements for the
  connection status and batched changes.
- Light, dark and high-contrast themes.
- Text size from 100% to 200%, on top of the system text size.
- Reduce motion, from Settings or the operating system.
- Every state is shown with an icon and words, never colour alone.
- Pause live updates at any time.

## Security

- Sign-in uses the API server's accounts. The browser keeps the session in
  an `HttpOnly` cookie that scripts cannot read.
- The web app is served by the API server itself, so it needs no
  cross-origin access.
- The app stores only display settings, the server address, the last
  username and (on the desktop) a trusted certificate authority. It never
  stores passwords or tokens.

## Development and testing

The app uses the shared Dart client in
[packages/avsm_client](../../packages/avsm_client) for the API, sign-in and
the live stream.

```sh
flutter pub get
flutter analyze
flutter test                     # unit, widget and accessibility-guideline tests
flutter build web --release --no-web-resources-cdn
flutter build windows --release
```

A web build only works when the API server serves it, because sign-in needs
the same origin. To try it against a running server, run a desktop build
(`flutter run -d windows`) and enter the server address.

Layout:

- `lib/status`: pure Dart. Formats facts in local time and builds the room
  and attention lists.
- `lib/state`: `ChangeNotifier`s for settings, the session and live data.
- `lib/ui`: theme, shared widgets and screens. The theme, motion, contrast
  and focus-ring files are shared with the Metrics Visualizer; keep the
  copies in sync.
