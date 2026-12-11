# QSC Q-SYS Lua Metrics Client

Q-SYS Lua client module for sending AV metric events from a Q-SYS Core or Q-SYS Designer control script to AV-System-Metrics.

This is an initial Q-SYS-oriented implementation. It uses Q-SYS `HttpClient.Upload`, `Timer.CallAfter`, and `rapidjson` for nonblocking batched HTTP sends.

## IMPORTANT

**The Q-SYS module and this readme are AI-written. The original developer of AV-System-Metrics (mefranklin6) does not have Q-SYS hardware to validate, so this system may or may not work in your environment.**

Testing, feedback, fixes, and improvements by people who know Q-SYS are encouraged.

## Requirements

- `metrics_client.lua` added to your Q-SYS design as a Lua Module named `metrics_client`.
- A Q-SYS Control Script or Text Controller that can `require("metrics_client")`.
- An AV-System-Metrics ingest endpoint setup using a supported server or serverless configuration, as documented in the [AV-System-Metrics README](../README.md):
- A bearer token that matches the server configuration.
- Outbound HTTP or HTTPS access from the Q-SYS Core to the ingest endpoint.

## Basic Usage

```lua
local Metrics = require("metrics_client")

metrics = Metrics.new({
    logger = function(message, level)
        print(string.format("%s: %s", string.upper(level or "info"), tostring(message)))
    end,
    processor_name = "boardroom-qsys-core",
    uri = "https://example.lambda-url.us-west-1.on.aws/",
    bearer_token = "change-me-long-random-token"
})

metrics:trace("System Initialized")
```

The settings object accepts `processor_name` or `client_name` for the value written to the `clientname` metric field. Positional construction is also supported: `Metrics.new(logger, processor_name, uri, bearer_token)`.

Example metric calls:

```lua
metrics:heartbeat() -- Call from a recurring timer for uptime monitoring.
metrics:trace("Touchpanel Button Press")
metrics:start("Display Power")
metrics:stop("Display Power")
metrics:custom("Muted", "Microphone 1")
```

For self-hosted deployments, include `/metrics` in the URI:

```lua
metrics = Metrics.new({
    processor_name = "boardroom-qsys-core",
    uri = "http://192.0.2.10:8080/metrics",
    bearer_token = "change-me-long-random-token"
})
```

## Control Example

```lua
Controls.PowerOn.EventHandler = function(control)
    if control.Boolean then
        metrics:start("System")
    end
end

Controls.SourceHDMI1.EventHandler = function(control)
    if control.Boolean then
        metrics:trace("Source Select: HDMI 1")
    end
end

Controls.Mic1Mute.EventHandler = function(control)
    metrics:custom(control.Boolean and "Muted" or "Unmuted", "Microphone 1")
end
```

Keep a reference to the metrics client for the life of the script. The examples use the global `metrics` variable for that reason.

## Methods

- `heartbeat()` - records metric `Ok` with action `Heartbeat`. Call it from a recurring timer to monitor system uptime.
- `trace(metric_name)` - records a point-in-time event with action `Trace`.
- `start(metric_name)` - records a time-bound metric start with action `Started`.
- `stop(metric_name)` - records a time-bound metric stop with action `Stopped`.
- `connected(metric_name)` - records that a device's communication is up, with action `Connected`.
- `disconnected(metric_name)` - records that a device's communication is down, with action `Disconnected`.
- `custom(action, metric_name)` - records a custom action.
- `clear_status()` - forgets every device's last-known state, for programs that rebuild their device list. Events are not affected.
- `flush()` - sends queued metrics immediately. You normally do not need to call this manually because the client automatically flushes on `flush_interval` or when the queue reaches `batch_size`.

PascalCase aliases are also available for Q-SYS scripts that prefer them: `Heartbeat`, `Trace`, `Start`, `Stop`, `Connected`, `Disconnected`, `Custom`, `ClearStatus`, and `Flush`.

## Optional Settings

```lua
metrics = Metrics.new({
    processor_name = "boardroom-qsys-core",
    uri = "https://example.lambda-url.us-west-1.on.aws/",
    bearer_token = "change-me-long-random-token",
    batch_size = 20,
    flush_interval = 10,
    max_cache_size = 250,
    failure_drop_message_threshold = 100,
    failure_drop_time_threshold = 300,
    request_timeout = 10,
    send_status = true,
    heartbeat_interval = nil
})
```

- `send_status` - when `true`, heartbeats carry the [status snapshot](#heartbeat-status).
- `heartbeat_interval` - how often your script calls `heartbeat()`, in seconds (10 to 3600). The self-hosted server uses it to decide when a room is offline. `nil` leaves it out, and the server works the interval out from the heartbeats it receives.

These two settings are available only with the settings table, not with positional construction. camelCase names (`sendStatus`, `heartbeatInterval`) are also accepted.

The client batches metrics as `{"messages": [...]}`. The current ingest services accept up to 25 messages per request, so `batch_size` must be between 1 and 25. A batch ends early if one more metric would pass the server's 10 KB request limit.

## Heartbeat Status

Each heartbeat carries the last-known state of every device, so the self-hosted server's live monitoring stays correct even if a `Connected` or `Disconnected` event was lost. The client builds it from calls your script already makes:

- `connected()` and `disconnected()` set a device's connection state.
- `start()` and `stop()` set its power state.
- A name is listed once it has a connection state, so sources and mutes that only use `start()` and `stop()` are left out.
- `System Power` and `System Power - <reason>` are listed as one `System Power` entry.
- Traces and custom actions are left out.

It lists up to 64 devices and 4 KB; later devices are left out of the snapshot, with one warning in the log, and their events are still sent. The AWS Serverless backend ignores the snapshot.

For rooms the help desk monitors, call `heartbeat()` every 60 seconds and set `heartbeat_interval = 60`:

```lua
metrics = Metrics.new({
    processor_name = "boardroom-qsys-core",
    uri = "http://192.0.2.10:8080/metrics",
    bearer_token = "change-me-long-random-token",
    heartbeat_interval = 60
})

heartbeat_timer = Timer.New()
heartbeat_timer.EventHandler = function()
    metrics:heartbeat()
end
heartbeat_timer:Start(60)
```

The server stores at most one heartbeat event per room every 5 minutes (`HEARTBEAT_STORE_INTERVAL`), so a shorter interval does not grow the database.

## Notes

- Timestamps are generated when each metric is queued and are formatted as UTC ISO 8601 strings when `os.date("!...")` is available.
- Transient failures, HTTP `429`, and HTTP `5xx` responses are retried by requeueing the failed batch ahead of newer metrics.
- HTTP `4xx` responses other than `429` are treated as configuration or payload errors and are dropped after logging.
- `warnings` in a server response, such as a status snapshot the server could not use, are logged; the batch still counts as sent.
- If HTTPS/TLS support or firewall policy prevents the Q-SYS Core from reaching the AWS Lambda URL, use the self-hosted endpoint on a trusted network or place the service behind infrastructure the Core can reach reliably.

## Offline Checks

`test_metrics_client.lua` runs the client against mock `Timer` and `HttpClient` objects, so no Q-SYS hardware is needed. It needs Lua 5.3 and `rapidjson`. With Docker:

```sh
docker run --rm -v "$PWD:/src:ro" -w /src alpine:3.22 sh -c 'apk add --no-cache lua5.3 lua5.3-rapidjson >/dev/null && lua5.3 test_metrics_client.lua'
```
