# QSC Q-SYS Lua Metrics Client

Q-SYS Lua client module for reporting what happens in a room from a Q-SYS Core or Q-SYS Designer control script to AV-System-Metrics, using [ingest contract v2](/Ingest_Contract_v2.md).

This Q-SYS-oriented implementation uses Q-SYS `HttpClient.Upload`, `Timer.CallAfter`, and `rapidjson` for nonblocking batched HTTP sends. It has the same methods and behavior as the [Extron ECS client](/Clients/Extron%20ECS/README.md).

## IMPORTANT

**The Q-SYS module and this readme are AI-written. The original developer of AV-System-Metrics (mefranklin6) does not have Q-SYS hardware to validate, so this system may or may not work in your environment.**

The module has passed its offline checks and sent data to the self-hosted server through a stand-in for `HttpClient`. Testing, feedback, fixes, and improvements by people who know Q-SYS are encouraged.

## Requirements

- `metrics_client.lua` added to your Q-SYS design as a Lua Module named `metrics_client`.
- A Q-SYS Control Script or Text Controller that can `require("metrics_client")`.
- A self-hosted AV-System-Metrics server, as documented in the [Self-Hosted README](/Self_Hosted/README.md). Contract v2 is sent to `/v2/ingest`.
- A bearer token that matches the server configuration.
- Outbound HTTP or HTTPS access from the Q-SYS Core to the server.

Programs that send to the AWS Serverless backend need the v1 module, which is kept at the [`clients-v1-final`](https://github.com/mefranklin6/AV-System-Metrics/tree/clients-v1-final/Clients/QSC_AI_Generated) tag.

## Basic Usage

```lua
local Metrics = require("metrics_client")

metrics = Metrics.new({
    logger = function(message, level)
        print(string.format("%s: %s", string.upper(level or "info"), tostring(message)))
    end,
    processor_name = "BOARDROOM",
    uri = "https://metrics.example.edu/v2/ingest",
    bearer_token = "the-token-from-the-server",
    program_name = "Boardroom",
})
```

Keep a reference to the metrics client for the life of the script. The examples use the global `metrics` variable for that reason.

## Control Example

```lua
Controls.PowerOn.EventHandler = function(control)
    if control.Boolean then
        metrics:power("room", "on", "user")
    end
end

Controls.SourceHDMI1.EventHandler = function(control)
    if control.Boolean then
        metrics:source("HDMI 1", nil, "user")   -- nil output: the main display
    end
end

Controls.Mic1Mute.EventHandler = function(control)
    metrics:mute("Microphone 1", control.Boolean, "user")
end

Controls.HelpButton.EventHandler = function()
    metrics:press("Help")
end
```

Names are what people see; the client derives the IDs (`Microphone 1` becomes `microphone-1`). See the [Implementation Guide](/Implementation_Guide.md) for what to report.

## Methods

Lua has no keyword arguments, so optional arguments are positional; pass `nil` to skip one. Every method returns `true` or `false`: an invalid call logs an error and never raises. PascalCase aliases (`Power`, `Source`, `Flush`, ...) are also available.

- `metrics:power(name, value, cause, via)` - the room's (`"room"`) or a device's power: `"off"`, `"warming"`, `"on"` or `"cooling"`.
- `metrics:connection(name, connected)` - whether the program can communicate with a device or panel.
- `metrics:source(source, output, cause, via)` - the source an output shows; `nil` or `"none"` for no source. `nil` output is the main display.
- `metrics:mute(name, on, cause, via)` and `metrics:level(name, value, db, cause, via)` - an audio channel's mute and level (0 to 100).
- `metrics:page(page, panel)`, `metrics:occupancy(occupied, sensor)`, `metrics:sharing(source, active)`, `metrics:fault(device, code)`.
- `metrics:press(control)`, `metrics:hold(control)`, `metrics:release(control)`.
- `metrics:measure(device, name, value)` - a device reading, such as `"Lamp Hours"`.
- `metrics:state(name, attr, value, cause, via)` and `metrics:event(name, event, value)` - anything else, as `x-` extensions.
- `metrics:declare(name, kind, type_or_role, main)` - lists a subject before it is used.
- `metrics:flush()` sends queued records now; `metrics:status_tick()` sends a status now.

`metrics.delivery_status` is `"OK"`, `"Retrying"` or `"Dropping"`, and `metrics.last_error` holds the last problem. The [Extron client's Methods list](/Clients/Extron%20ECS/README.md#methods) describes each call in more detail.

## Optional Settings

Pass these in the table given to `Metrics.new`. Unknown keys, including the v1 settings `heartbeat_interval` and `send_status`, raise an error, so a mistyped setting is noticed.

- `program_name`, `program_version`, `program_config` - describe the control program in the manifest.
- `room_label` (the processor name by default) and `building`.
- `name_types` - types and roles the name does not suggest, as `"Podium=pc; Ask Desk=help"` or a table.
- `batch_size` (25, up to 50), `flush_interval` (5 seconds), `status_interval` (60 seconds, 10 to 3600), `max_cache_size` (500) and `request_timeout` (10 seconds).

## Notes

- The status snapshot is sent by itself every `status_interval` seconds; the script needs no heartbeat timer.
- Timestamps are UTC with milliseconds, from `os.time()` and `Timer.Now()`.
- The run ID is a UUID v4 built from the start time and `math.random`, because Q-SYS Lua has no secure random source. Runs of one client never share an ID, since a script cannot start twice in the same second.
- Failed sends are retried with backoff, and rate-limited ones after the server's `Retry-After`; the records keep their place ahead of newer ones. A batch the server refuses is dropped and logged. Rejected records and server warnings are logged.

## Offline Checks

`test_metrics_client.lua` runs the client against mock `Timer` and `HttpClient` objects, so no Q-SYS hardware is needed. It needs Lua 5.3 and `rapidjson`. With Docker:

```sh
docker run --rm -v "$PWD:/src:ro" -w /src alpine:3.22 sh -c 'apk add --no-cache lua5.3 lua5.3-rapidjson >/dev/null && lua5.3 test_metrics_client.lua'
```
