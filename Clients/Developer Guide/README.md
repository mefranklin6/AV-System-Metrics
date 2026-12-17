# Client Module Developer Guide

Use this guide when writing a client module for another AV control platform, scripting environment, or programming language.

The included [Extron ECS Python client](/Clients/Extron%20ECS/metrics_client.py) is the reference implementation. The contract it implements is [Ingest Contract v2](/Ingest_Contract_v2.md), with its JSON Schema in [Ingest_Contract_v2.schema.json](/Ingest_Contract_v2.schema.json). The server side is [Self_Hosted/ingest_v2.go](/Self_Hosted/ingest_v2.go).

This guide covers sending data. For what a control program should report, see the [Implementation Guide](/Implementation_Guide.md). To build an app that reads the stored data back, use the optional, read-only [API server](/Self_Hosted/api/README.md) of the self-hosted system instead; it has its own token and its own documentation.

Contract v2 needs the self-hosted server. The AWS Serverless backend accepts only contract v1 for now. The v1 client modules and the v1 version of this guide are kept at the [`clients-v1-final`](https://github.com/mefranklin6/AV-System-Metrics/tree/clients-v1-final/Clients) tag.

## Network Contract

- `POST /v2/ingest` on the self-hosted server, for example `https://metrics.example.edu/v2/ingest`.
- Required header: `Authorization: Bearer <token>`.
- Required header: `Content-Type: application/json`.
- One request is one batch from one room and one program run: an envelope with up to 50 records and an optional status snapshot.
- Success is HTTP `200` with `accepted`, `duplicates`, `rejected` and `warnings`. Some records may be rejected while the rest are stored.

Limits:

- Request body: 64 KB. End a batch early rather than pass it.
- Records per batch: 50.
- Manifest: 32 KB of JSON and 256 subjects.
- Status snapshot: 8 KB of JSON.
- IDs: 1 to 64 characters from `a-z`, `0-9`, `_`, `.`, `-`. Labels: 64 printable characters.

The contract has the full rules for every field, the vocabularies and the response codes.

## Records

A client sends four kinds of records. Each has `seq` (1, 2, 3, ... in each run), `at` (RFC 3339 UTC, for example `2026-12-15T13:58:02.310Z`) and `type`:

| Type | Example |
| :--- | :--- |
| `manifest` | What the room contains: `{"id": "projector-1", "kind": "device", "type": "projector", "label": "Projector 1"}` |
| `state` | `{"subject": "room", "attr": "power", "value": "warming", "cause": "user"}` |
| `event` | `{"subject": "help", "event": "pressed"}` |
| `measure` | `{"subject": "projector-1", "name": "lamp_hours", "value": 1234}` |

A request body:

```json
{
  "v": "2.0",
  "client": "SCI-101",
  "run": "3f2b8c1e-5d4a-4e7b-9c61-0a8f2d7e4b19",
  "sent_at": "2026-12-15T13:58:05.120Z",
  "agent": "extron-python/3.0.0",
  "records": [
    {"seq": 4, "at": "2026-12-15T13:58:02.310Z", "type": "state",
     "subject": "room", "attr": "power", "value": "warming", "cause": "user", "via": "lectern-panel"}
  ],
  "status": {
    "interval_s": 60,
    "dropped": 0,
    "queued": 0,
    "states": {"room": {"power": "warming"}}
  }
}
```

## Client Methods

Programmers pass names, not IDs. Use the naming conventions of your platform (`PascalCase` for C#, `snake_case` for Python and Lua), but keep a direct mapping to these calls:

```text
class Metrics:
    constructor(client_name, endpoint_uri, bearer_token, options)

    declare(name, kind, type_or_role?, main?)     # optional; kind: device, output, source, audio, panel, control, sensor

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

    press(control)  hold(control)  release(control)
    event(name, event, value?)                    # x- events
    measure(device, name, value)

    flush()
```

- `cause` is one of `user`, `schedule`, `inactivity`, `remote`, `restore`, `program` and `device`. Leave it out when unknown.
- `via` names the panel or control a person used. It is sent only with `cause` `user`.
- Invalid calls log an error and send nothing. They never raise into the control program.
- There is no `heartbeat()`. The client sends a status snapshot on its own timer, and every accepted batch counts as contact from the room.

The module should also accept these settings during construction:

- Client name, written to `client`. 1 to 64 characters from `A-Z`, `a-z`, `0-9`, `.`, `_`, `-`; names starting with `AVSM-` are reserved.
- Endpoint URI and bearer token.
- Program name, and optionally its version and configuration text, for the manifest.
- Room label (the client name by default) and building.
- Name types, as `Name=type` pairs (`Podium=pc; Ask Desk=help`).
- Batch size (up to 50), flush interval (5 seconds by default), status interval (10 to 3600 seconds, 60 by default) and queue cap.
- Logger and request timeout.

## Names and IDs

Every name becomes an ID with the contract's rule, so the same name gives the same ID in every room and on every platform:

1. Lower-case the name.
2. Replace every run of characters other than `a-z` and `0-9` with one `-`.
3. Remove `-` from both ends and cut the result to 64 characters.
4. If the result is empty, the name cannot be used. If it is `room`, the name means the room itself.

`Projector 1` becomes `projector-1` and `Lectern PC` becomes `lectern-pc`. If two names give the same ID in one room, the second gets `-2`, the third `-3`, and the client logs it.

A name is declared in the manifest the first time it is used, unless the program declared it already:

- `power`, `connection` and `fault` declare a device; `source` a source (and an output when one is named); `mute` and `level` an audio channel; `press`, `hold` and `release` a control; `page` a panel; `occupancy` a sensor.
- Names declared before the first send go into the run's first manifest. Later names go into a partial manifest (`"partial": true`) queued just before the name's first record.
- The first manifest declares an output labelled `Main Display` with `main: true`, unless the program declares another output as main.
- `mute` and `connection` use a device or panel with that name when one is declared, so a muted microphone or an offline touch panel is reported on the right subject.

## Types and Roles

A new device or source gets a type, and a new control a role, from whole words of its name. The lists are checked in order and the first match wins. A phrase matches whole words, so `Doc Cam` matches `Doc Cam 1` but not `Doctor`. A device or source with no match is `other`; a control with no match has no role. The name types option, or `declare`, overrides the guess.

| Device type | Words |
| :--- | :--- |
| `microphone` | mic, mics, microphone, microphones, lavalier, lav |
| `screen` | screen, projection screen |
| `shade` | shade, shades, blind, blinds |
| `lighting` | light, lights, lighting |
| `projector` | projector, proj |
| `display` | display, monitor, tv, lcd, led wall, flat panel, video wall |
| `camera` | camera, cam, ptz |
| `speaker` | speaker, speakers |
| `dsp` | dsp, audio processor |
| `switcher` | switcher, switch, matrix, scaler |
| `codec` | codec, vtc |
| `wireless-presentation` | wireless, solstice, airmedia, clickshare, sharelink |

| Source type | Words |
| :--- | :--- |
| `doc-cam` | doc cam, doccam, document camera, visualizer |
| `laptop` | laptop, guest |
| `pc` | pc, computer, desktop, mac, workstation |
| `wireless` | wireless, solstice, airmedia, clickshare, sharelink, airplay, miracast |
| `usb-c` | usb c, usbc |
| `hdmi` | hdmi |
| `streaming` | stream, streaming, apple tv, roku, chromecast |
| `tv` | tv, cable, iptv |
| `disc` | disc, dvd, blu ray, bluray |
| `codec` | codec, vtc, zoom, teams |
| `camera` | camera, cam, ptz |

| Control role | Words |
| :--- | :--- |
| `help` | help |
| `navigation` | nav, navigation, page, menu, tab, back, home |
| `repeat` | up, down, volume, vol, zoom, pan, tilt, focus, left, right, in, out, slider, sldr, fader |

The role words are the same as the Visualizer's help, navigation and repeatable control patterns, so a control is judged the same way whether it reports a role or not.

## Expected Client Behavior

A production client module must not block AV control logic while it sends data.

- Create a new run ID when the program starts. A UUID v4 is recommended.
- Queue records with the time they happened, and number them (`seq`) when they go into a batch. A retried record keeps its `seq` and `at`.
- Send a batch when it reaches the batch size, after the flush interval, and whenever a status is due. End a batch early rather than pass 64 KB.
- Send the status snapshot at least every `interval_s` seconds, with no records if nothing else is queued. `states` holds the latest value of every state sent in this run; `dropped` counts records discarded because the queue was full; `queued` counts records waiting.
- Skip a state that repeats the last value sent for its subject and attribute, so programs can report every poll result.
- Keep only the newest queued `level` for each subject.
- Send at most one `measure` per subject and name per hour, unless the value changed.
- Check the `200` answer: `accepted` + `duplicates` + the number of `rejected` must equal the records sent. Otherwise treat it as a transient failure.
- Log rejected records and warnings. Never retry a rejected record, and never treat a warning as a failure.
- Retry network errors and HTTP `5xx` with backoff, and HTTP `429` after its `Retry-After`. Put failed records back ahead of newer ones.
- Drop the batch and log the problem's `code` and `detail` for HTTP `400`, `401`, `403`, `405`, `413` and `415`.
- Cap the queue. When it is full, discard the oldest records other than manifests and count them in `status.dropped`.
- Check names, values and causes before queuing, so programming errors show up in the program's own log.

## Reference Client Notes

The calls of the included Python client send these records:

- `power("room", "warming", cause="user")` sends state `room` `power` `warming`, cause `user`.
- `power("Projector 1", "on")` declares device `projector-1` (type `projector`) and sends state `projector-1` `power` `on`.
- `connection("Projector 1", False)` sends state `projector-1` `comms` `offline`.
- `source("Lectern PC", cause="program")` declares source `lectern-pc` (type `pc`) and sends state `main-display` `source` `lectern-pc`.
- `mute("Program Audio", True)` and `level("Program Audio", 40, db=-20)` send states `program-audio` `mute` `true` and `level` `40` with `db` `-20`.
- `press("Help")` declares control `help` (role `help`) and sends event `help` `pressed`.
- `state("Lift", "Position", "down")` sends state `lift` `x-position` `down`.
- `measure("Projector 1", "Lamp Hours", 1234)` sends measure `projector-1` `lamp_hours` `1234`.
