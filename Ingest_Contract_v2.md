# AV System Metrics Ingest Contract, Version 2

This contract defines what a control program sends, how the server answers, and what the stored data means. It is written for:

- people who write client modules for control platforms,
- people who maintain the ingest backends,
- AV programmers who will call the client modules.

The key words MUST, SHOULD and MAY are used as in RFC 2119.

**Backends.** The self-hosted server implements this contract at `POST /v2/ingest`. The AWS serverless backend implements only version 1 for now.

**Minimum platform.** Every client duty in this contract must be possible on an Extron Pro processor running a Global Configurator Plus driver. That runtime is Python 3.5 with many standard modules unavailable, and there is no source of random numbers proven to work in it. The settings are typed once into device fields, and the program's logic is made of GCP rows, not code. So the contract never requires a client to generate random numbers, compute hashes, or receive a complete room description from the program at start-up.

## Contents

- [Model](#model)
- [Transport](#transport)
- [Batch envelope](#batch-envelope)
- [Records](#records)
- [Manifest](#manifest)
- [Vocabularies](#vocabularies)
- [Status and liveness](#status-and-liveness)
- [Responses](#responses)
- [Client behavior](#client-behavior)
- [Client API](#client-api)
- [What the data means](#what-the-data-means)
- [Example: one room, one session](#example-one-room-one-session)
- [Migrating from v1](#migrating-from-v1)
- [Open questions](#open-questions)

## Model

A control program reports one room. It sends four kinds of records:

| Type | What it says | Example |
| :--- | :--- | :--- |
| `manifest` | What the room contains: devices, outputs, sources, audio channels, panels, controls and sensors, each with a stable ID and a label | Projector `proj1`, labelled "Projector 1", model EB-L1100U |
| `state` | A subject's attribute now has a value. The value holds until the next state for the same subject and attribute | `proj1` `power` = `warming` |
| `event` | Something happened at one moment | `btn_help` was `pressed` |
| `measure` | A numeric reading | `proj1` `lamp_hours` = 1234 |

Each program run has an ID, and every record in a run has a sequence number. Together with the client name they identify the record exactly, so the server can ignore duplicate retries and find records that never arrived.

The client also attaches a status snapshot (the current value of every state) at a fixed interval. The server uses it to tell whether the room is online and to keep the live status correct. The snapshot is not stored as history.

Principles:

1. **Facts, not interpretations.** Records describe what the program did or saw. Conclusions belong to the people reading the data.
2. **Meaning lives in fields, not in names.** IDs and labels are names only. The server never reads meaning out of a label.
3. **No personal data.** IDs, labels and values describe equipment and the room, never people. Nothing typed by a user is sent.

## Transport

- `POST /v2/ingest`
- `Authorization: Bearer <token>`. The server compares tokens in constant time. A server MAY bind a token to one client name or a name pattern. It answers `403` when the batch's `client` does not match the token.
- `Content-Type: application/json`, UTF-8.
- A server MAY restrict senders to a list of network ranges.

The request body is described by the JSON Schema [Ingest_Contract_v2.schema.json](Ingest_Contract_v2.schema.json) (draft 2020-12). Clients can use it in tests. The server also checks rules a schema cannot express: the byte limits, unique subject IDs, `seq` order within a batch, subjects declared in the manifest, and attributes used on the right kind of subject.

Limits:

| Limit | Value |
| :--- | :--- |
| Request body | 64 KB |
| Records per batch | 50 |
| Manifest record | 32 KB of JSON, 256 subjects |
| Status snapshot | 8 KB of JSON |
| IDs (subjects, sources, pages) | 1 to 64 characters from `a-z`, `0-9`, `_`, `.`, `-`, starting with a letter or digit |
| Labels, codes, `x-` string values | 64 characters, printable, no control characters |

## Batch envelope

Every request is one JSON object. A batch comes from one client and one run.

```json
{
  "v": "2.0",
  "client": "SCI-101",
  "run": "3f2b8c1e-5d4a-4e7b-9c61-0a8f2d7e4b19",
  "sent_at": "2026-12-15T13:58:05.120Z",
  "agent": "extron-python/3.0.0",
  "records": [],
  "status": {}
}
```

| Field | Required | Rules |
| :--- | :--- | :--- |
| `v` | yes | Contract version, `"2.<minor>"`. The server accepts any `2.x`. A record that uses vocabulary from a later minor version than the server knows is rejected on its own (see [Responses](#responses)). |
| `client` | yes | Room name, 1 to 64 characters from `A-Z`, `a-z`, `0-9`, `.`, `_`, `-`. The server compares and stores names in upper case, so `Sci-101` and `SCI-101` are the same room. Names starting with `AVSM-` are reserved for the server. |
| `run` | yes | ID of this program run: a UUID, or 32 lowercase hex digits. A new run starts every time the program starts, and a run ID is never used twice by the same client. Random bits are recommended. A client without a random source MAY build the ID from the program's start time in microseconds plus other values that vary between starts, because a run only has to be unique for its client. |
| `sent_at` | yes | The client's clock when it sent this request, in RFC 3339 UTC. Set it again on every attempt, including retries, so the server measures the clock skew of this request. |
| `agent` | no | Client module name and version, up to 64 characters. |
| `records` | yes | 0 to 50 records in increasing `seq` order. It may be empty only when `status` is present. |
| `status` | no | Status snapshot; see [Status and liveness](#status-and-liveness). |

The server ignores unknown envelope fields.

## Records

Every record has these fields:

| Field | Required | Rules |
| :--- | :--- | :--- |
| `seq` | yes | Integer from 1 to 2^53 - 1. Starts at 1 in each run and goes up by 1 for each record. It is never reused within a run. |
| `at` | yes | When it happened, in RFC 3339 UTC (`Z`). Millisecond precision is recommended. |
| `type` | yes | `manifest`, `state`, `event` or `measure`. |

The server ignores record fields it does not know, so a later minor version can add optional fields without older servers rejecting them.

### state

```json
{"seq": 4, "at": "2026-12-15T13:58:02.310Z", "type": "state",
 "subject": "room", "attr": "power", "value": "warming", "cause": "user", "via": "tp1"}
```

| Field | Required | Rules |
| :--- | :--- | :--- |
| `subject` | yes | `room` or a subject ID from the manifest. |
| `attr` | yes | An attribute from [Attributes](#attributes), or `x-<id>`. |
| `value` | yes | A value allowed for the attribute. |
| `cause` | no | What triggered the change; see [Causes](#causes). Leaving it out means unknown. |
| `via` | no | ID of the panel or control the change was made from, when `cause` is `user`. |
| `db` | no | Only with `attr` `level`: the device's own level in dB, as a number. |

### event

```json
{"seq": 12, "at": "2026-12-15T14:30:12.004Z", "type": "event",
 "subject": "btn_help", "event": "pressed"}
```

| Field | Required | Rules |
| :--- | :--- | :--- |
| `subject` | yes | `room` or a subject ID from the manifest. |
| `event` | yes | An event from [Events](#events), or `x-<id>`. |
| `value` | no | For `x-` events only: a string (64 characters at most), number or boolean. |

### measure

```json
{"seq": 3, "at": "2026-12-15T08:00:01.900Z", "type": "measure",
 "subject": "proj1", "name": "lamp_hours", "value": 1234}
```

| Field | Required | Rules |
| :--- | :--- | :--- |
| `subject` | yes | A subject ID from the manifest. |
| `name` | yes | A measure from [Measures](#measures), or `x-<id>`. |
| `value` | yes | A finite number. |

### manifest

See [Manifest](#manifest).

## Manifest

The manifest says what the room contains. The client sends it as record `seq` 1 of every run, and again whenever the program's room configuration changes. Each manifest replaces the previous one for the client from its `at` onwards. The server keeps every version.

A program does not have to know every subject at start-up. A manifest with `"partial": true` adds subjects to the run's current manifest, or updates them, without removing the others; it does not need `program` or `room`. A client that learns subjects as the program uses them sends a partial manifest that declares each new subject, earlier in the run than the subject's first record (usually earlier in the same batch). Subjects declared up front are still better, because only they can be reported as expected but never heard from.

```json
{
  "seq": 1, "at": "2026-12-15T08:00:00.412Z", "type": "manifest",
  "program": {"name": "Standard Classroom", "version": "4.2.0", "config": "sha256:9c1e..."},
  "room": {"label": "Science 101", "building": "SCI"},
  "subjects": [
    {"id": "proj1", "kind": "device", "type": "projector", "label": "Projector 1",
     "make": "Epson", "model": "EB-L1100U", "rated_hours": 20000},
    {"id": "screen1", "kind": "output", "label": "Main screen", "main": true, "device": "proj1"},
    {"id": "lectern-pc", "kind": "source", "type": "pc", "label": "Lectern PC"},
    {"id": "hdmi1", "kind": "source", "type": "hdmi", "label": "HDMI 1"},
    {"id": "program", "kind": "audio", "label": "Program Audio"},
    {"id": "tp1", "kind": "panel", "label": "Lectern touch panel"},
    {"id": "btn_help", "kind": "control", "label": "Help", "panel": "tp1", "role": "help"},
    {"id": "btn_vol_up", "kind": "control", "label": "Volume Up", "panel": "tp1", "role": "repeat"},
    {"id": "occ1", "kind": "sensor", "type": "occupancy", "label": "Ceiling sensor"}
  ]
}
```

| Field | Required | Rules |
| :--- | :--- | :--- |
| `partial` | no | `true` to add to or update the current manifest; see above. |
| `program.name` | yes, unless `partial` | The control program's name, 64 characters at most. |
| `program.version` | no | The program's version, when the platform or programmer provides one. |
| `program.config` | no | Any text, up to 64 characters, that changes when the program's room configuration changes, such as a digest or a date, so two rooms running the same program can be told apart. |
| `room.label` | yes, unless `partial` | Room name as people say it. |
| `room.building` | no | Building code used for grouping. |
| `subjects` | yes | Up to 256 entries with unique IDs; it may be empty. `room` is implicit and cannot be declared. |

Subject fields:

| Field | Applies to | Rules |
| :--- | :--- | :--- |
| `id` | all | Stable ID. Keep it the same across program versions and in every room that has the same kind of thing. |
| `kind` | all | `device`, `output`, `source`, `audio`, `panel`, `control` or `sensor`. |
| `label` | all | Name shown to people. Changing a label does not split the subject's history. |
| `type` | `device`, `source`, `sensor` | From [Device types](#device-types), [Source types](#source-types) or `occupancy`; or `x-<id>`. |
| `make`, `model` | `device` | Optional. |
| `rated_hours` | `device` | Optional rated life of the lamp, laser or panel, used for forecasts. |
| `output` fields | `output` | `main`: `true` for the room's main output (at most one). `device`: ID of the device that shows this output. |
| `panel`, `role` | `control` | `panel`: ID of the panel the control is on. `role`: `help`, `navigation` or `repeat` (meant to be pressed repeatedly, such as volume or camera moves). Leave `role` out for other controls. |

A record whose subject is not in the run's current manifest is stored, and the response carries an `undeclared_subject` warning.

### IDs from names

Client modules and the GCP driver take names from programmers and derive the ID from the name with this rule, so the same name gives the same ID in every room and on every platform:

1. Lower-case the name.
2. Replace every run of characters other than `a-z` and `0-9` with one `-`.
3. Remove `-` from both ends and cut the result to 64 characters.
4. If the result is empty, the name cannot be used. If it is `room`, the name means the room itself.

`Projector 1` becomes `projector-1` and `Lectern PC` becomes `lectern-pc`. If two different names give the same ID in one room, the second gets `-2`, the third `-3`, and the client logs it.

## Vocabularies

Values not listed here MUST use the `x-` prefix (`x-lift`, `x-blackout`). The server stores `x-` records but gives them no meaning. A new standard value needs a new minor version of this contract.

### Attributes

| `attr` | Subjects | Values |
| :--- | :--- | :--- |
| `power` | `room`, `device` | `off`, `warming`, `on`, `cooling`. For `room`, `warming` is the power-on sequence and `on` means it has finished; `cooling` is the power-off sequence. |
| `comms` | `device`, `panel` | `online`, `offline`: whether the program can communicate with it. |
| `source` | `output` | A `source` subject ID, or `none`. |
| `mute` | `audio`, `device` | `true`, `false`. |
| `level` | `audio` | Number from 0 to 100, with optional `db`. |
| `page` | `panel` | ID of the page or popup now shown. Page IDs follow the ID rules and are not declared in the manifest. |
| `occupancy` | `room`, `sensor` | `occupied`, `vacant`. |
| `sharing` | `source` | `true`, `false`: a wireless presentation source is receiving a share. |
| `fault` | `device` | `none`, or the code the device reports (64 characters at most). |

### Events

| `event` | Subjects | Meaning |
| :--- | :--- | :--- |
| `pressed` | `control` | The control was pressed. This is the only control event that counts as a use. |
| `held` | `control` | The control was held past the program's hold time. |
| `released` | `control` | The control was released. Optional; most programs do not need it. |

A program start is not an event: a new `run` with its manifest marks it.

### Measures

| `name` | Unit |
| :--- | :--- |
| `lamp_hours`, `laser_hours`, `filter_hours`, `power_hours` | hours, from the device's own counter |
| `temperature_c` | degrees Celsius |

### Causes

| `cause` | Meaning |
| :--- | :--- |
| `user` | A person in the room, through a panel, keypad or device button. |
| `schedule` | A timed event in the program. |
| `inactivity` | The program's inactivity or occupancy timeout. |
| `remote` | A request from outside the room, such as a help desk or management system. |
| `restore` | The program restored a state after a restart or power loss. |
| `program` | The program's own logic, such as a default source at power-on or the initial state after start-up. |
| `device` | The device changed by itself or reported a change the program did not request. |

### Device types

`projector`, `display`, `camera`, `microphone`, `speaker`, `dsp`, `switcher`, `codec`, `wireless-presentation`, `lighting`, `screen`, `shade`, `other`.

### Source types

`pc`, `laptop`, `hdmi`, `usb-c`, `doc-cam`, `wireless`, `camera`, `codec`, `streaming`, `tv`, `disc`, `other`.

## Status and liveness

```json
"status": {
  "interval_s": 60,
  "dropped": 0,
  "states": {
    "room":  {"power": "on", "occupancy": "occupied"},
    "proj1": {"power": "on", "comms": "online", "fault": "none"},
    "screen1": {"source": "hdmi1"},
    "program": {"mute": false, "level": 40}
  }
}
```

| Field | Required | Rules |
| :--- | :--- | :--- |
| `interval_s` | yes | How often the client sends a status, from 10 to 3600 seconds. |
| `dropped` | yes | Records discarded in this run because the client's queue was full. |
| `queued` | no | Records waiting to be sent when this status was built. Clients whose queue is lost on restart (as on control processors) send it, so the server can tell how many records at most a restart lost. |
| `states` | yes | Latest value of every state the client has sent in this run, keyed by subject and attribute. |

- The client MUST send a batch carrying `status` at least every `interval_s` seconds. If nothing else is queued, it sends a batch with no records.
- Any accepted batch counts as contact from the room. A server SHOULD consider a room offline after three intervals with no contact.
- For availability history, the self-hosted server counts accepted batches per room per UTC hour of receipt. It keeps no other record of status-only batches.
- The server uses `states` to correct its live view when a state record was lost. It does not store them as history.
- An invalid snapshot never rejects the batch. The server ignores it and returns a `status_ignored` warning.

## Responses

Errors use RFC 9457 `application/problem+json` with a `code` member.

| Status | When | Client action |
| :--- | :--- | :--- |
| `200` | The batch was processed. Some records may have been rejected (see below). | Remove the batch from the queue. |
| `400` | The envelope is invalid: `invalid_json`, `invalid_envelope`, `unsupported_version`, `too_many_records`, `empty_batch`. | Drop the batch and log the error. |
| `401` | Missing or wrong token: `unauthorized`. | Drop the batch and log the error. |
| `403` | Sender's address is not allowed (`network_not_allowed`), or the token is not valid for this client (`client_not_allowed`). | Drop the batch and log the error. |
| `405`, `415` | Wrong method or content type. | Drop the batch and log the error. |
| `413` | Body over 64 KB: `body_too_large`. | Drop the batch and log the error. |
| `429` | Rate limited. | Retry after `Retry-After`. |
| `5xx`, network error | Transient. | Retry with backoff. |

A `200` response:

```json
{
  "ok": true,
  "accepted": 22,
  "duplicates": 1,
  "rejected": [
    {"index": 7, "seq": 61, "code": "invalid_value", "detail": "power must be off, warming, on or cooling"}
  ],
  "warnings": [
    {"index": 9, "seq": 63, "code": "undeclared_subject", "detail": "subject 'proj2' is not in the manifest"},
    {"code": "clock_skew", "detail": "client clock is 312 s behind the server"}
  ]
}
```

- `accepted` + `duplicates` + the number of `rejected` entries MUST equal the number of records sent. If not, the client logs it and treats the response as a transient failure.
- A duplicate is a record whose `client`, `run` and `seq` are already stored. The server does not compare the contents.
- A rejected record is not stored and must not be retried. Record error codes: `missing_field`, `invalid_type`, `too_long`, `invalid_id`, `invalid_time`, `unknown_attribute`, `invalid_value`, `unknown_event`, `unknown_measure`, `unknown_cause`, `subject_not_allowed` (an attribute used on the wrong kind of subject), `manifest_too_large`.
- Warnings never mean failure. Codes: `undeclared_subject`, `status_ignored`, `clock_skew` (when `sent_at` differs from the server's clock by more than 120 seconds).

## Client behavior

A client module MUST:

1. Create a new `run` ID when the program starts, and number records from `seq` 1. A client MAY number records when they are put into a batch rather than when they are queued; records discarded before that leave no gap and are counted only in `status.dropped`.
2. Send the manifest as the first record of the run, with every subject the program declared up front (possibly none). Declare any other subject in a partial manifest before its first record.
3. Never block control logic: queue records and send them from a timer or a background task.
4. Send a batch when the batch size (at most 50) is reached or the batch would reach 64 KB, after a flush interval (default 5 seconds), and whenever a status is due.
5. Skip a state whose value is the same as the last value sent for that subject and attribute in this run. Programs can then report every poll result without adding noise.
6. Replace a queued `level` record with a newer one for the same subject while the first is still queued.
7. Send at most one `measure` per subject and name per hour, unless the value changed.
8. Retry transient failures with backoff, put failed records back ahead of newer ones, and keep each record's `seq` and `at` unchanged on retry. Failed records may be sent again in a different grouping.
9. Cap the queue. When it is full, discard the oldest records other than manifests and count them in `status.dropped`.
10. Check the response counts, and log rejections and warnings.
11. Check IDs, attributes and values against this contract before queuing, so programming errors show up in the program's own log.
12. Derive IDs from names with the [IDs from names](#ids-from-names) rule wherever programmers type names.

A program SHOULD report each state once it knows it after start-up, with `cause` `program`. Not every platform can: a GCP program reports a state only when a monitor sees it change. Until a state is reported it is unknown, not off.

## Client API

Method names follow each platform's conventions, but every client offers the same set. Programmers pass names, not IDs: the client derives each ID with the [IDs from names](#ids-from-names) rule and keeps the name as the label.

```text
Metrics(client, endpoint, token, options)

declare(name, kind, type_or_role?, main?)     # optional; kind: device, output, source, audio, panel, control, sensor

# States
power(name, value, cause?, via?)              # "room" or a device: off | warming | on | cooling
connection(name, connected)                   # true -> comms online, false -> offline
source(source_or_none, output?, cause?, via?) # output left out: the main output
mute(name, on, cause?, via?)                  # an audio channel, or a device with that name
level(name, value, db?, cause?, via?)         # 0 to 100
page(page, panel?)                            # panel left out: "Touch Panel"
occupancy(occupied, sensor?)                  # sensor left out: the room
sharing(source, active)
fault(device, code_or_none)
state(name, attr, value, cause?, via?)        # x- attributes, for anything else

# Events and measures
press(control)  hold(control)  release(control)
event(name, event, value?)                    # x- events
measure(device, name, value)

flush()
```

- The name `room`, in any case, means the room itself.
- **Declaring.** Names declared before the first send go into the run's first manifest; later ones go into a partial manifest. A name used without being declared is declared on first use: `power` and `fault` declare a device, `source` a source (and an output when one is named), `mute` and `level` an audio channel, `press` a control, `page` a panel and `occupancy` a sensor.
- **Types and roles.** A client guesses a new subject's type, or a control's role, from whole words in its name, with the word lists in the [Client Module Developer Guide](Clients/Developer%20Guide/README.md): `Projector 1` is a projector, `Lectern PC` a `pc`, `Help` a `help` control. `declare` or the Name Types option sets them when the guess is wrong.
- **Main output.** The first run's manifest declares an output labelled `Main Display` with `main: true`, unless the program declares another output as main.

Options:
- program name, version and config, and room label (the client name by default) and building, for the manifest;
- Name Types, as `Name=type` pairs (`Podium=pc; Ask Desk=help`);
- batch size (up to 50), flush interval, status interval (`interval_s`) and queue cap;
- logger and `agent` text.

On GCP the calls are rows of the driver, with the same names:

| Call | GCP row | Qualifiers | Value |
| :--- | :--- | :--- | :--- |
| `power("room", ...)` | Room Power | Cause | Off, Warming, On, Cooling |
| `power(device, ...)` | Device Power | Device, Cause | Off, Warming, On, Cooling |
| `connection` | Connection Status | Device | Connected, Disconnected |
| `source` | Source | Output (blank for the main display), Cause | Source name, or None |
| `mute`, `level` | Mute, Level | Channel, Cause | On/Off; 0 to 100 |
| `press` | Button Pressed | | Control name |
| `page`, `occupancy`, `sharing`, `fault` | Page, Occupancy, Sharing, Fault | Panel (blank for Touch Panel); Sensor (blank for the room); Source; Device | Page name; Occupied/Vacant; On/Off; code or None |
| `measure` | Measure | Device, Name | Number |
| `state`, `event` with `x-` names | Custom State, Custom Event | Subject, Attribute; Subject | Text |
| Options | Device settings | Client Name (also the room label), Program Name, Name Types | |

GCP passes a list item's original text to a driver even after the programmer renames it, so the driver's name fields are text, and programs keep names consistent with local variables (see the [GCP Implementation Guide](Clients/Extron%20GCP/README.md)).

## What the data means

These rules are the contract between control programs and anything that reads the data: analytics, live monitoring and third-party apps.

1. **Duration.** A state holds from its `at` until the next state for the same subject and attribute in the same run. When a new run starts, every state from the previous run ends and is unknown until it is reported again.
2. **Room use.** The room is in use while `room.power` is `warming` or `on`. The time from `warming` to `on` is start-up time, and the time from `cooling` to `off` is shut-down time. A power-on is a change from `off`, `cooling` or unknown to `warming` or `on`. Its cause is the `cause` of that record.
3. **Source on screen.** An output's source is on screen while it is not `none` and the room is in use. A selection with `cause` `user` is a person's choice; one with `program` is automatic.
4. **Device use.** A device is in use while its `power` is `warming` or `on`, regardless of `room.power`.
5. **Controls.** Each `pressed` event is one use. Roles come from the manifest: `help` controls are counted and listed, without any assumption about what they do in the program; `navigation` and `repeat` change how press patterns are judged.
6. **Lost records.** A gap in `seq` within a run means records that never reached the server. `status.dropped` says how many of them the client discarded.
7. **Time.** `at` is the client's clock. The server stores the request's clock skew alongside it, so readers can judge or correct times from processors with bad clocks.

## Example: one room, one session

Room `SCI-101` starts its program at 08:00 and is used from 13:58 to 15:15. Records are shown one per line. A real client groups them into batches.

| seq | at (UTC) | type | subject | attr / event / name | value | cause | via |
| ---: | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| 1 | 08:00:00.412 | manifest | | | (as above) | | |
| 2 | 08:00:01.050 | state | room | power | off | program | |
| 3 | 08:00:01.900 | state | proj1 | comms | online | program | |
| 4 | 08:00:01.910 | state | proj1 | power | off | program | |
| 5 | 08:00:01.950 | measure | proj1 | lamp_hours | 1234 | | |
| 6 | 13:58:02.310 | state | room | power | warming | user | tp1 |
| 7 | 13:58:03.020 | state | screen1 | source | lectern-pc | program | |
| 8 | 13:58:04.400 | state | proj1 | power | warming | | |
| 9 | 13:58:40.100 | state | proj1 | power | on | | |
| 10 | 13:58:40.200 | state | room | power | on | | |
| 11 | 14:03:11.700 | state | screen1 | source | hdmi1 | user | tp1 |
| 12 | 14:20:45.000 | state | program | mute | true | user | tp1 |
| 13 | 14:21:30.000 | state | program | mute | false | user | tp1 |
| 14 | 14:30:12.004 | event | btn_help | pressed | | | |
| 15 | 14:55:00.000 | state | program | level | 40 | user | tp1 |
| 16 | 15:15:09.500 | state | room | power | cooling | user | tp1 |
| 17 | 15:15:10.300 | state | proj1 | power | cooling | | |
| 18 | 15:15:50.000 | state | proj1 | power | off | | |
| 19 | 15:15:50.100 | state | room | power | off | | |

Status-only batches arrive every 60 seconds throughout.

What a reader can derive:

- One room session from 13:58:02 to 15:15:09 (1 h 17 m). It was started and ended by a person, from `tp1`. Start-up took 38 s and shut-down 41 s.
- Lectern PC was selected automatically and on screen for 5 min. HDMI 1 was a person's choice and on screen for 1 h 12 m.
- Projector use of 1 h 17 m, and a lamp counter of 1234 hours against a rated 20000.
- One mute of 45 s and one help-labelled press at 14:30.

## Migrating from v1

### Plan

1. **Run both versions.** The self-hosted server keeps `POST /metrics` (v1) for rooms that have not moved, and accepts `POST /v2/ingest`. v1 rows stay in `metric_events` as history; v2 records go into their own tables. The API server and the Monitoring Dashboard read both and show which version each room last sent. The Visualizer reads both: v1 through its Event recognition rules, v2 as is. The AWS serverless backend stays v1 until it implements this contract.
2. **Ship v2 client modules.** They replace the v1 modules and offer only the v2 API. A v1 call cannot be mapped inside the client, because what `start("Projector 1")` means depends on the deployment's recognition rules. The last v1 modules stay available at the `clients-v1-final` tag.
3. **Move programs room by room** when they are next deployed. One program sends one version. The client name stays the same, so a room's history continues.
4. **Convert history (optional)** once a deployment's Event recognition settings are final. A converter applies the tables below with those settings and builds a manifest per client from the names it finds. It writes v2 records marked as converted, with the original metric and action kept beside them. Run IDs are derived from the client name and run start time (UUID v5), so running the converter again changes nothing.
5. **Retire v1** once no room has sent to `/metrics` for 30 days. After that, the recognition rules are needed only by the converter.

### Envelope and identity

| v1 | v2 |
| :--- | :--- |
| `clientname` | `client`, in upper case |
| `timestamp` | `at`, converted to UTC |
| (none) | `run`: the converter starts a new run at each program-start event, and one run for the events before the first one |
| (none) | `seq`: within a run, in `timestamp` order, ties broken by `sort_key` |
| `sort_key` | Not carried. A v2 record is identified by `client`, `run` and `seq`. |
| `Ok` / `Heartbeat` | A status-only batch. Not converted, since v1 heartbeats are thinned and purged anyway. |
| Heartbeat `status.devices` | `status.states`: `connection` becomes `comms` (`Connected` is `online`), `power` becomes `power` (`Started` is `on`), and `System Power` becomes `room`. |

### Event mapping

Converted IDs come from the v1 names by the [IDs from names](#ids-from-names) rule. Labels are the original names. "Lossy" means the original text is kept only beside the converted record.

| v1 metric / action | v2 record | Notes |
| :--- | :--- | :--- |
| System power name / `Started` | state `room` `power` `warming` if the client logs startup-complete traces, otherwise `on` | |
| System power name / `Stopped` | state `room` `power` `cooling` if the client logs shutdown-complete traces, otherwise `off` | |
| `... - <reason>` on a system power name | `cause`: User and Manual give `user`; Schedule and Scheduled give `schedule`; Inactivity, Idle and Timeout give `inactivity`; Remote gives `remote`; Restore and Recovery give `restore` | Other reasons: no `cause`; lossy. |
| Startup-complete name / `Trace` | state `room` `power` `on` | |
| Shutdown-complete name / `Trace` | state `room` `power` `off` | |
| Program-start name / `Started` or `Trace` | A new run; no record | `Stopped` with a program-start name is dropped. |
| Source prefix or source name / `Started` or `Trace` | state `main` `source` `<source id>` | The manifest gets output `main` (`main: true`) and a `source` subject, its type taken from the name (`hdmi`, `doc_cam`, `pc`, `wireless`), otherwise `other`. `cause` is `program` when v1 would treat the selection as automatic (within 15 s of power-on, or before the startup-complete trace), otherwise `user`, which matches how v1 data was read. |
| Source / `Stopped` | state `main` `source` `none` | |
| Device pattern / `Started`, `Stopped` | state `<device id>` `power` `on`, `off` | The manifest type comes from the name's type text, after Device type overrides: Projector and Laser Projector give `projector`, Display, TV and Monitor give `display`, Camera gives `camera`, Mic and Microphone give `microphone`, others give `other`. |
| Any metric / `Connected`, `Disconnected` | state `<id>` `comms` `online`, `offline` | Declared as a device, typed as in the row above. |
| `<Channel> Mute` or `<Channel> Muted` / `Started`, `Stopped`; `<Channel>` / `Muted`, `Unmuted` | state `<channel id>` `mute` `true`, `false` | Declared as `audio`. |
| `<Channel> Volume` / `Level <n> ...` | state `<channel id>` `level` `<n>`, with `db` from `(Device <dB>)` when present | |
| Any metric / `Share` | event `x-share` on a `wireless` source subject | v1 does not record when a share ends, so there is no `sharing` state to convert to. |
| `<Control> Pressed`, `Held`, `Released` / `Trace` | event `pressed`, `held`, `released` on `<control id>` | Declared as a control with `role` `help`, `navigation` or `repeat` when the Help, Navigation or Repeatable control pattern matches it. |
| `<Control> Tapped`, `Repeated` / `Trace` | event `x-tapped`, `x-repeated` | v1 did not count these as presses, so press counts stay the same. |
| Help-pattern metric not in control form, any action | event `pressed` on a control with `role` `help` | Each v1 help-labelled event stays one help use. Lossy. |
| Other metric / `Started`, `Stopped` | state `<id>` `x-active` `true`, `false` | Not declared, so it carries the `undeclared_subject` warning. Lossy. |
| Other metric / `Trace` | event `x-trace` on `room`, `value` the metric's first 64 characters | Lossy. |
| Other metric / other action | event `x-<action id>` on `room`, `value` the metric's first 64 characters | Lossy. |

### Client calls

For programmers moving a program to a v2 client module.

| v1 call | v2 call |
| :--- | :--- |
| `start("Program Start")` | Nothing: the client starts a run and sends the manifest. Then report each state once with `cause` `program`. |
| `start("System Power - User")` | `power("room", "warming", cause="user")`, then `power("room", "on")` when the sequence finishes |
| `stop("System Power - Schedule")` | `power("room", "cooling", cause="schedule")`, then `power("room", "off")` |
| `trace("System Startup Complete")` | `power("room", "on")` |
| `start("Source - HDMI 1")` | `source("HDMI 1", cause="user")` |
| `start("Projector 1")` / `stop("Projector 1")` | `power("Projector 1", ...)` with `warming`, `on`, `cooling` or `off` from the projector's feedback |
| `connected("Projector 1")` / `disconnected(...)` | `connection("Projector 1", true)` / `connection("Projector 1", false)` |
| `trace("Help Pressed")` | `press("Help")` |
| `start("Program Audio Mute")` / `stop(...)` | `mute("Program Audio", true)` / `mute("Program Audio", false)` |
| `custom("Level 40", "Program Audio Volume")` | `level("Program Audio", 40)` |
| `custom("Share", "Wireless")` | `sharing("Wireless", true)`, and `sharing("Wireless", false)` when it ends |
| `heartbeat()` on a timer | Nothing: the client sends its status on its own timer. |
| `clear_status()` | Nothing: a new run starts with no states. |
| Other `trace()` or `custom()` | `event(name, "x-...")` or `state(name, "x-...", value)` |

## Open questions

1. **Start-up states on GCP.** The GCP driver has run on an Extron Pro processor and delivered every row type tested. A device connection monitor fired at start-up there. It is not yet known whether every kind of monitor does, which decides whether all initial states get reported.
2. **Serverless storage.** Duplicate detection needs a unique key on (`client`, `run`, `seq`), while queries need time order. A DynamoDB design probably needs a second index for one of them. Settled when the AWS backend implements this contract, along with whether 64 KB bodies suit it.
3. **Converted source causes.** The converter gives non-automatic v1 selections `cause` `user`, so that converted reports match what v1 showed. Leaving `cause` out would be more exact, because v1 cannot tell a person apart from a remote or scheduled change.
4. **Vocabulary governance.** Who approves new standard values, and how quickly older servers must learn a new minor version.
