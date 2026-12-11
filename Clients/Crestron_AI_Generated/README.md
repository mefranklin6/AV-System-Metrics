# Crestron C# Metrics Client

C# client module for sending AV metric events from a Crestron program to AV-System-Metrics.

This is an initial Crestron-oriented implementation. It uses `HttpWebRequest`, background sends, timer-based flushing, and no external JSON package.

## IMPORTANT
**The Crestron module and this readme is AI written. The origional developer of AV-System-Metrics (mefranklin6) does not have access to Crestron equipment and has not taken Crestron training, so this sytem may or may not work**

Testing, feedback, fixes, and improvements by people who know Crestron are encouraged!

## Requirements

- `MetricsClient.cs` copied into your Crestron C# project.
- An AV-System-Metrics ingest endpoint setup using a supported server or serverless configuration, as documented in the [AV-System-Metrics README](../README.md)
- A bearer token that matches the server configuration.
- A logger callback such as `Action<string, string>`.

## Basic Usage

```csharp
using AVSystemMetrics.Crestron;

private Metrics metrics;

public void InitializeSystem()
{
    metrics = new Metrics(
        LogMetricClient,
        "boardroom-cp4",
        "https://example.lambda-url.us-west-1.on.aws/",
        "change-me-long-random-token");

    metrics.Trace("System Initialized");
}

private void LogMetricClient(string message, string level)
{
    // Replace with your normal Crestron logging call.
}
```

Example metric calls:

```csharp
metrics.Heartbeat(); // Call from a recurring timer for uptime monitoring.
metrics.Trace("Touchpanel Button Press");
metrics.Start("Display Power");
metrics.Stop("Display Power");
metrics.Custom("Muted", "Microphone 1");
```

For self-hosted deployments, include `/metrics` in the URI:

```csharp
metrics = new Metrics(
    LogMetricClient,
    "boardroom-cp4",
    "http://192.0.2.10:8080/metrics",
    "change-me-long-random-token");
```

## Methods

- `Heartbeat()` - records metric `Ok` with action `Heartbeat`, with a [status snapshot](#heartbeat-status). Call it from a recurring timer to monitor system uptime.
- `Trace(metricName)` - records a point-in-time event with action `Trace`.
- `Start(metricName)` - records a time bound metric start with action `Started`.
- `Stop(metricName)` - records a time bound metric stop with action `Stopped`.
- `Connected(metricName)` - records that a device's communication is up, with action `Connected`.
- `Disconnected(metricName)` - records that a device's communication is down, with action `Disconnected`.
- `Custom(action, metricName)` - records a custom action.
- `ClearStatus()` - forgets every device's last-known state, for programs that rebuild their device list. Events are not affected.
- `Flush()` - sends queued metrics immediately. You normally do not need to call this manually because the client automatically flushes on `flushIntervalSeconds` or when the queue reaches `batchSize`.

## Optional Settings

```csharp
metrics = new Metrics(
    LogMetricClient,
    "boardroom-cp4",
    "https://example.lambda-url.us-west-1.on.aws/",
    "change-me-long-random-token",
    20,
    10,
    250,
    100,
    300);
```

The client batches metrics as `{"messages": [...]}`. The current ingest services accept up to 25 messages per request, so `batchSize` must be between 1 and 25. A batch ends early if one more metric would pass the server's 10 KB request limit.

Two properties control the heartbeat status:

```csharp
metrics.SendStatus = true;              // the default
metrics.HeartbeatIntervalSeconds = 60;  // 10 to 3600, or 0 (the default) to leave it out
```

- `SendStatus` - when `true`, heartbeats carry the [status snapshot](#heartbeat-status).
- `HeartbeatIntervalSeconds` - how often your program calls `Heartbeat()`. The self-hosted server uses it to decide when a room is offline. With `0`, the server works the interval out from the heartbeats it receives.

## Heartbeat Status

Each heartbeat carries the last-known state of every device, so the self-hosted server's live monitoring stays correct even if a `Connected` or `Disconnected` event was lost. The client builds it from calls your program already makes:

- `Connected()` and `Disconnected()` set a device's connection state.
- `Start()` and `Stop()` set its power state.
- A name is listed once it has a connection state, so sources and mutes that only use `Start()` and `Stop()` are left out.
- `System Power` and `System Power - <reason>` are listed as one `System Power` entry.
- Traces and custom actions are left out.

It lists up to 64 devices and 4 KB; later devices are left out of the snapshot, with one warning in the log, and their events are still sent. The AWS Serverless backend ignores the snapshot.

For rooms the help desk monitors, call `Heartbeat()` every 60 seconds and set `HeartbeatIntervalSeconds = 60`. The server stores at most one heartbeat event per room every 5 minutes (`HEARTBEAT_STORE_INTERVAL`), so a shorter interval does not grow the database.

## Notes

If your Crestron environment has limited HTTPS/TLS support, use the self-hosted endpoint on a trusted network or place the service behind infrastructure that your processor can reach reliably.
