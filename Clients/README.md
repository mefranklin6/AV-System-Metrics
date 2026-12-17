# Client Implementation Guide

Use the client module that matches your AV platform, import it into your existing program, and add calls around the logic you already have.

See each platform folder for setup instructions and example code. For what to report, see the [Implementation Guide](/Implementation_Guide.md). Extron Global Configurator Plus projects use the [GCP driver](/Clients/Extron%20GCP/README.md) instead of a module.

The modules send [ingest contract v2](/Ingest_Contract_v2.md), which needs the self-hosted server. Programs that send to the AWS Serverless backend use the v1 modules at the [`clients-v1-final`](https://github.com/mefranklin6/AV-System-Metrics/tree/clients-v1-final/Clients) tag.

## Basic Flow

1. Import or include the metrics client module in your control program.
2. Create a metrics client with your client name, the server's `/v2/ingest` address, the bearer token and your program's name.
3. Add calls wherever your existing program changes state or detects an event.

## Public Interface

Clients expose these methods:

- `power(name, value, cause)` - the room's (`"room"`) or a device's power: `off`, `warming`, `on` or `cooling`.
- `connection(name, connected)` - whether the program can communicate with a device or panel.
- `source(source, output, cause)` - the source an output shows, or none. Leave the output out for the main display.
- `mute(name, on)` and `level(name, value, db)` - an audio channel's mute and level (0 to 100).
- `page(page, panel)`, `occupancy(occupied, sensor)`, `sharing(source, active)` and `fault(device, code)`.
- `press(control)`, `hold(control)` and `release(control)` - uses of a button or other control.
- `measure(device, name, value)` - a device reading, such as `Lamp Hours`.
- `state(name, attr, value)` and `event(name, event, value)` - anything else, sent as `x-` extensions.
- `declare(name, kind, type_or_role, main)` - optional; lists a subject before it is used.
- `flush()` - sends queued records immediately.

`cause` is optional on every state: `user`, `schedule`, `inactivity`, `remote`, `restore`, `program` or `device`. The exact case and naming of the methods follow the language they were written in (such as `PascalCase` for C#, `snake_case` for Python). The [Developer Guide](/Clients/Developer%20Guide/README.md) has the full list of arguments.

## What to Track

- Report room power with its cause when the system turns on or off: `warming` when the power-on sequence starts, `on` when it finishes, then `cooling` and `off`.
- Report the source on the main display every time it changes, with `cause="program"` for a default source the program picks at power-on.
- Add `power` calls when turning devices on or off, and `connection` calls to device monitors that would otherwise alert you.
- Add `press` calls to button handlers. Name help buttons with the word "Help" so they are counted as help-labelled controls.
- The status snapshot is sent by itself every minute; the program does not need a heartbeat timer.
