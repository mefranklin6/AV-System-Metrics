# Crestron C# Metrics Client

C# client module for reporting what happens in a room from a Crestron program to AV-System-Metrics, using [ingest contract v2](/Ingest_Contract_v2.md).

This Crestron-oriented implementation uses `HttpWebRequest`, background sends, timer-based flushing, and no external JSON package. It has the same methods and behavior as the [Extron ECS client](/Clients/Extron%20ECS/README.md).

## IMPORTANT
**The Crestron module and this readme is AI written. The origional developer of AV-System-Metrics (mefranklin6) does not have access to Crestron equipment and has not taken Crestron training, so this sytem may or may not work**

The module has passed its offline checks and has been tested on a workstation against the self-hosted server. Testing, feedback, fixes, and improvements by people who know Crestron are encouraged!

## Requirements

- `MetricsClient.cs` copied into your Crestron C# project.
- A self-hosted AV-System-Metrics server, as documented in the [Self-Hosted README](/Self_Hosted/README.md). Contract v2 is sent to `/v2/ingest`.
- A bearer token that matches the server configuration.
- A logger callback such as `Action<string, string>`.

Programs that send to the AWS Serverless backend need the v1 module, which is kept at the [`clients-v1-final`](https://github.com/mefranklin6/AV-System-Metrics/tree/clients-v1-final/Clients/Crestron_AI_Generated) tag.

## Basic Usage

```csharp
using AVSystemMetrics.Crestron;

private Metrics metrics;

public void InitializeSystem()
{
    metrics = new Metrics(
        LogMetricClient,
        "BOARDROOM",
        "https://metrics.example.edu/v2/ingest",
        "the-token-from-the-server",
        new MetricsOptions { ProgramName = "Boardroom" });
}

private void LogMetricClient(string message, string level)
{
    // Replace with your normal Crestron logging call.
}
```

Example calls:

```csharp
metrics.Power("room", "warming", "user");        // power-on sequence started
metrics.Power("room", "on");                     // power-on sequence finished
metrics.Source("Lectern PC", null, "program");   // default source on the main display
metrics.Power("Display 1", true);
metrics.Connection("Display 1", true);
metrics.Mute("Program Audio", true, "user");
metrics.Press("Help");
```

Names are what people see; the client derives the IDs (`Display 1` becomes `display-1`). See the [Implementation Guide](/Implementation_Guide.md) for what to report.

## Methods

Optional arguments are overloads, in the order shown; pass `null` to skip one (`Source("HDMI 1", null, "user")`). Every method returns `true` or `false`: an invalid call logs an error and never throws.

- `Power(name, value, cause, via)` - the room's (`"room"`) or a device's power: `"off"`, `"warming"`, `"on"` or `"cooling"`, or `true`/`false`.
- `Connection(name, connected)` - whether the program can communicate with a device or panel.
- `Source(source, output, cause, via)` - the source an output shows; `null` or `"none"` for no source. A `null` output is the main display.
- `Mute(name, on, cause, via)` and `Level(name, value, db, cause, via)` - an audio channel's mute and level (0 to 100).
- `Page(page, panel)`, `Occupancy(occupied, sensor)`, `Sharing(source, active)`, `Fault(device, code)`.
- `Press(control)`, `Hold(control)`, `Release(control)`.
- `Measure(device, name, value)` - a device reading, such as `"Lamp Hours"`.
- `State(name, attr, value, cause, via)` and `Event(name, eventName, value)` - anything else, as `x-` extensions.
- `Declare(name, kind, typeOrRole, main)` - lists a subject before it is used.
- `Flush()` sends queued records now; `StatusTick()` sends a status now. `Dispose()` stops the timers; later calls return `false`.

`DeliveryStatus` is `"OK"`, `"Retrying"` or `"Dropping"`, and `LastError` holds the last problem. The [Extron client's Methods list](/Clients/Extron%20ECS/README.md#methods) describes each call in more detail.

## Optional Settings

Pass a `MetricsOptions` object; the defaults are shown:

```csharp
new MetricsOptions
{
    ProgramName = "Control program",
    ProgramVersion = null,
    ProgramConfig = null,
    RoomLabel = null,            // the processor name
    Building = null,
    NameTypes = null,            // such as "Podium=pc; Ask Desk=help"
    BatchSize = 25,              // up to 50
    FlushIntervalSeconds = 5,
    StatusIntervalSeconds = 60,  // 10 to 3600
    MaxCacheSize = 500,
    RequestTimeoutSeconds = 10,
}
```

Invalid settings throw `ArgumentException` from the constructor. The [Extron client's Optional Settings](/Clients/Extron%20ECS/README.md#optional-settings) describes each one.

## Notes

- The status snapshot is sent by itself every `StatusIntervalSeconds`; the program needs no heartbeat timer.
- Failed sends are retried with backoff, and rate-limited ones after the server's `Retry-After`; the records keep their place ahead of newer ones. A batch the server refuses is dropped and logged. Rejected records and server warnings are logged.
- If your Crestron environment has limited HTTPS/TLS support, use the self-hosted endpoint on a trusted network or place the service behind infrastructure that your processor can reach reliably.
