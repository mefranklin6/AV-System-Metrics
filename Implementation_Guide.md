# Implementation Guide: What to Report

This guide is for AV programmers adding AV System Metrics to a control program on any platform: Extron, Crestron, AMX, Q-SYS, or anything else that can send HTTP. It describes **what to report and how to name it** so that the data can be compared across rooms, buildings and control platforms, and so that the [Metrics Visualizer](visualizer_app/metrics_visualizer/README.md) and the [Monitoring Dashboard](monitoring_dashboard_app/monitoring_dashboard_app/README.md) can use it without knowing anything about your program.

Programs report with [ingest contract v2](Ingest_Contract_v2.md). How to *send* (the HTTP contract, batching, retries and the client methods) is covered in the [Client Module Developer Guide](Clients/Developer%20Guide/README.md). Every client exposes the same methods, so this guide uses them by name: `power()`, `source()`, `connection()`, `press()` and so on. Extron Global Configurator Plus programs use the same calls as rows of the [GCP driver](Clients/Extron%20GCP/README.md).

Programs written for contract v1 (`start()`, `stop()`, `trace()`) keep working in the Visualizer; see [v1 history](#v1-history).

## Contents

- [Principles](#principles)
- [Client names](#client-names)
- [What to report](#what-to-report)
- [What the Visualizer derives](#what-the-visualizer-derives)
- [Choosing names](#choosing-names)
- [Checking your implementation](#checking-your-implementation)
- [Example: one room, one session](#example-one-room-one-session)
- [v1 history](#v1-history)

## Principles

1. **Report facts, not interpretations.** Report what the control program did or saw: "the room is warming up", "HDMI 1 is on the main display", "the Camera Preset 2 button was pressed". Do not report conclusions such as "user confused". The analyst draws conclusions, and the same event can mean different things in different rooms.
2. **Report states, and say what caused them.** Power, the source on screen, connections and mutes are states: report each new value, and the client sends it only when it changed. Give the `cause` when the program knows it (`user`, `schedule`, `inactivity`, `remote`, `restore`, `program`, `device`); leave it out when it does not.
3. **Report every poll if that is easier.** A state that repeats the last value is not sent again, so a device monitor can call `power()` or `connection()` on every poll result.
4. **Use the names people see.** Pass names such as `Projector 1` and `Lectern PC`. The client derives IDs from them and keeps the name as the label.
5. **Be consistent across your fleet.** One name for one kind of thing in every room. Consistency matters more than which name you pick.
6. **Never report personal data.** No user names, ID numbers, meeting titles or free text typed by users. Names and values are visible to anyone with access to the data.

## Client names

The client name identifies the room or system that sent the data. Use one client name per room or independently operated system, and keep it stable over the life of the room.

- Recommended form: `<Building>-<Room>`, such as `SCI-101` or `HOLT-171`. The Visualizer groups rooms by building using the letters before the first `-`, `_` or space. If your names use another scheme, change **Building pattern** in the Visualizer settings, or set the client's building option.
- 1 to 64 characters from `A-Z`, `a-z`, `0-9`, `.`, `_` and `-`. The server stores names in upper case, so `Sci-101` and `SCI-101` are the same room.
- Divisible rooms: use one client name per independently operated part (`BALL-A`, `BALL-B`).
- Names starting with `AVSM-` are reserved. The self-hosted server uses `AVSM-System` to record its own update and maintenance events.

## What to report

| What happened | Call |
| :--- | :--- |
| Room power-on sequence started / finished | `power("room", "warming", cause)` / `power("room", "on")` |
| Room power-off sequence started / finished | `power("room", "cooling", cause)` / `power("room", "off")` |
| Source routed to the main display | `source("<Source>", cause=...)`; `source(None)` when nothing is shown |
| Source routed to another output | `source("<Source>", output="<Output>")` |
| Device powered on / off | `power("<Device> <n>", "on")` / `power(..., "off")`; `warming` and `cooling` when the device reports them |
| Device communication up / down | `connection("<Device> <n>", True)` / `connection(..., False)` |
| Touch-panel or keypad control pressed | `press("<Control>")` |
| Audio muted / unmuted | `mute("<Channel>", True)` / `mute("<Channel>", False)` |
| Volume set | `level("<Channel>", 0-100, db=...)` |
| Wireless presentation share started / ended | `sharing("<Source>", True)` / `sharing(..., False)` |
| Panel page shown | `page("<Page>", panel=...)` |
| Room occupied / vacant | `occupancy(True)` / `occupancy(False)` |
| Device fault reported / cleared | `fault("<Device>", "<code>")` / `fault("<Device>", None)` |
| Device reading | `measure("<Device>", "Lamp Hours", value)` |
| Anything else | `state("<Name>", "<Attribute>", value)` or `event("<Name>", "<Event>")`, sent as `x-` extensions |

The program does not report its own start or a heartbeat. Each program start begins a new run, and the client sends a status snapshot on its own timer.

### Room power

- `warming` means the power-on sequence has started; `on` means it has finished. `cooling` and `off` are the same for power-off. The room is in use from `warming` until `cooling`, which is when its state changed from the user's point of view.
- Programs without a sequence can report `on` and `off` only.
- **Cause.** Report what triggered the change: `user` (a person in the room), `schedule`, `inactivity` (an inactivity or occupancy timeout), `remote` (a help desk or management system), or `restore` (the program turned the room back on after a restart or power loss). The Visualizer shows power-ons and power-offs by cause.
- `via` names the panel or keypad a person used, when `cause` is `user`.
- A repeated `on` while the room is already on (for example a "reset" that keeps the system on) does not start a second session.
- After a processor restart every state is unknown until reported again. Report room power once the program knows it, with `cause="program"`.

### Sources

- Report the source when it is **routed to the room's main output**, not when a button is pressed on a preview page. Leaving the output out means the main display (`Main Display`, unless the program declares another output as main).
- Use the name a person in the room would recognize: `HDMI 1`, `Lectern PC`, `Document Camera`, `Wireless`. Use the same name for the same kind of source in every room so campus-wide comparisons work.
- A source counts as on screen until another source is selected, `source(None)`, or the room powers off.
- **Default sources.** If the program selects a source by itself, such as a default source at power-on, report it with `cause="program"`. The Visualizer does not count it as a person's choice, but its time on screen counts. A selection without a cause is judged by timing: within 15 seconds of power-on, or before startup finishes if that is within 2 minutes, it counts as automatic.
- Multi-display rooms: report every output's source with `output=`. The Visualizer and the Monitoring Dashboard use the main output's source; the other outputs are stored for other apps.
- The source type (`pc`, `hdmi`, `doc-cam`, ...) is guessed from the name. Declare it, or set the client's name types option, when the name does not say it.

### Devices

- Name devices by type plus a number within the room: `Projector 1`, `Display 2`, `Camera 1`. The client guesses the device type from the name, for grouping and for the rated-life defaults in forecasting. Declare the type when the name does not say it: `declare("Wall 1", "device", "display")`.
- Report the device's actual power state from feedback when you have it, not just the command that was sent: `warming`, `on`, `cooling`, `off`. Warming counts as on and cooling as off, so device hours are comparable across programs.
- Device use is independent of room power, so a device that stays on after the room is off shows up as a long device session.
- Report `connection()` from the device monitor. Live monitoring lists a device once it has reported its connection or its power.
- Readings such as lamp hours go in `measure()`. The client sends the same value at most once an hour.

### Controls

- `press("<Control>")` for each press. Use the control's on-panel label or a stable name from your program; the Visualizer shows it verbatim and does not try to interpret it.
- Only `press` counts as a use. `hold()` and `release()` are kept for the timeline; most programs do not need them.
- **Roles.** A control's role changes how its presses are judged. The client guesses it from the name:
  - `help`: the name contains the word "help". Help-labelled controls are counted and listed with when and how often they were used. The Visualizer does not assume what the control does in your program (open a page, call someone, send an alert).
  - `navigation`: page flips, menus, tabs, back and home (`Nav`, `Page`, `Menu`, `Tab`, `Back`, `Home`).
  - `repeat`: controls meant to be pressed repeatedly (`Up`, `Down`, `Volume`, `Zoom`, `Pan`, `Tilt`, `Focus`, sliders and faders). They need more presses before repeated presses are reported.
- Declare the role when the name does not say it: `declare("Ask Desk", "control", "help")`. Avoid "help" in names that are not help controls, or declare them with no role.

### Status

The client sends a status snapshot every minute by default: the latest value of every state it has sent. You do not need to add any code for it.

- The server counts every accepted request as contact from the room. The Monitoring Dashboard shows a room offline after three status intervals with no contact (or the server's minimum, if that is longer), and the Visualizer shows when each room was reachable.
- The snapshot keeps live status correct if a record was lost. It is not stored as history.

## What the Visualizer derives

| Visualizer view | Built from |
| :--- | :--- |
| System usage: on-hours, sessions, on/off times by hour and weekday, power-off causes | Room power |
| Sources: share of selections and of on-screen time, campus-wide and per room | The main display's source, bounded by room power |
| Devices: on-hours per device, rated-life forecasts | Device power |
| Connectivity: share of hours with contact, gaps, connect/disconnect history | Contact, device connections |
| Patterns worth reviewing (Issues view) | All of the above: repeated power cycling, repeated presses of one control, rapid navigation presses, rapid source changes, devices that change connection state repeatedly, long device sessions, contact gaps, help-labelled controls |
| Room timeline | Every record it analyzes, each labelled with the category it was recognized as |

Pages, occupancy, faults, readings and `x-` extensions are stored and appear in the Monitoring Dashboard's live feed, but the Visualizer does not analyze them yet.

## Choosing names

- Keep names short and readable; the limit is 64 characters, with no control characters.
- Names that differ only in punctuation or case give the same ID: `Projector 1`, `projector-1` and `PROJECTOR_1` are one device. The client numbers a second, different name with the same ID (`projector-1-2`) and logs it.
- Do not put changing values in names (`Projector 1 Lamp 1234 h`). Put readings in `measure()` and states in `state()`.
- Renaming a label keeps the history together as long as the ID stays the same. A new name with a new ID starts a new series; if you must, do it in all rooms at once and note the date.
- The name `room` means the room itself.

## Checking your implementation

1. Point a test room at your server and use it normally for a few minutes: power on, change sources, press a few buttons, power off.
2. Check the client's log: invalid calls, rejected records and server warnings are logged there.
3. Watch the room in the Monitoring Dashboard while you use it.
4. Export the room's data (see the Visualizer's **Data source** page for the export command) or load it through the API server. In the Visualizer, check that the **Room timeline** shows each record under the expected category.

## Example: one room, one session

What a minimal, well-formed session from room `SCI-101` looks like:

| Time (UTC) | Call |
| :--- | :--- |
| 08:00:00 | The program starts: a new run, with Projector 1, Lectern PC, HDMI 1, Program Audio and Help declared |
| 08:00:00 | `power("room", "off", cause="program")` |
| 08:00:02 | `connection("Projector 1", True)` |
| 13:58:02 | `power("room", "warming", cause="user")` |
| 13:58:03 | `source("Lectern PC", cause="program")` |
| 13:58:04 | `power("Projector 1", "warming", cause="program")` |
| 13:58:40 | `power("room", "on")` |
| 14:03:11 | `source("HDMI 1", cause="user")` |
| 14:20:45 | `mute("Program Audio", True, cause="user")` |
| 14:21:30 | `mute("Program Audio", False, cause="user")` |
| 14:30:12 | `press("Help")` |
| 14:55:00 | `level("Program Audio", 40, cause="user")` |
| 15:15:09 | `power("room", "cooling", cause="user")` |
| 15:15:10 | `power("Projector 1", "cooling", cause="program")` |
| 15:15:50 | `power("room", "off")` |

From this the Visualizer reports:

- One system session of 1 h 17 m, started and ended by a user.
- An automatic default source (`Lectern PC`), followed by one selection (`HDMI 1`) on screen for 1 h 12 m.
- 1 h 17 m of projector use.
- One mute of 45 s.
- One help-labelled event at 14:30.

## v1 history

Data sent with contract v1 stays in the database (`metric_events`), and the Visualizer reads it next to v2 data, so a room's history continues when its program moves to v2. v1 events have only a metric and an action, so the Visualizer recognizes them by name. The defaults accept these forms; matching ignores capitalization and surrounding spaces:

| What happened | v1 event |
| :--- | :--- |
| Room system powered on / off | `System Power` `Started` / `Stopped`; also `System`, `System Power - <reason>`, `System - <reason>` |
| Source routed to the main display | `Source - <name>` `Started`; also `Source: <name>`, `Source Select: <name>`, `Input - <name>`, `Input: <name>` with `Started` or `Trace`, and bare names from the **Source names** list such as `hdmi` |
| Device powered on / off | `<Device> <n>` `Started` / `Stopped`; also `<Device>_<n>`, `<Device> <n> Power`, `<Device> Power` |
| Device communication | any metric with `Connected` / `Disconnected` |
| Program started | `Program Start` `Trace`; also `Initialize`, `Program Started`, `Processor Boot` with `Trace` or `Started` |
| Startup / shutdown finished | `System Startup Complete` / `System Shutdown Complete` `Trace`; also `... Sequence Complete` |
| Control used | `<Control> Pressed` `Trace`; also `Released`, `Tapped`, `Held`, `Repeated` |
| Audio muted / unmuted | `<Channel> Mute` `Started` / `Stopped`; also `<Channel> Muted`, and the actions `Muted` / `Unmuted` |
| Volume set | action `Level <0-100>`, optionally followed by text such as `(Device -18.8)` |
| Wireless share | action `Share` |
| Processor alive | `Ok` `Heartbeat` |

A power reason after a dash (`System Power - Schedule`) is grouped like a v2 cause; synonyms such as `Scheduled`, `Idle`, `Timeout` and `Recovery` are recognized. A help-labelled v1 event is any event whose metric contains the word `help`. The defaults also accept the names of the Extron ControlScript template this project started with (`System - User`, `Initialize`, `Projector_1`, `doc_cam`, `Btn_Nav_Display Pressed`); that template is one implementation among many.

If a v1 program logged other names, open **Settings > Event recognition** in the Visualizer and adjust:

| Setting | Matches |
| :--- | :--- |
| System power names | Metrics treated as system power |
| Source prefixes and Source names | Metrics treated as source selections |
| Device pattern | Metrics treated as device power, and how the device type is read |
| Program start names | Metrics that mark a processor or program start |
| Power reason synonyms | Which logged reasons are grouped as User, Schedule, Inactivity, Remote or Restore |
| Startup and shutdown complete names | The optional sequence-complete traces |
| Navigation pattern | Controls counted as navigation |
| Repeatable control pattern | Controls that need more presses before repeated presses are reported |
| Help pattern | Metrics counted as help-labelled events |
| Building pattern | How a client name is split into building and room |
| Device type overrides | Per-room fixes for devices whose name does not say what they are |

The navigation, repeatable control and help patterns also apply to v2 controls that have no role. The v1 client modules, and the v1 version of this guide, are kept at the [`clients-v1-final`](https://github.com/mefranklin6/AV-System-Metrics/tree/clients-v1-final) tag.
