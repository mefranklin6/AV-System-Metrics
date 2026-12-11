# AMX MUSE Python Metrics Client

Python client module for sending AV metric events from an AMX MUSE project to AV-System-Metrics.

This initial AMX-oriented implementation uses only the Python standard library: `urllib`, `threading`, `json`, and `datetime`. It mirrors the Extron ECS client behavior with local queueing, background sends, timer-based flushing, transient retry handling, and the same public metrics API.

## IMPORTANT

**The AMX MUSE module and this README are AI written. The original developer of AV-System-Metrics (mefranklin6) does not have AMX hardware or AMX training so this system may or may not work without platform-specific adjustment.**

Having said that, the workstation test at the bottom has been tested and is functional.

Testing, feedback, fixes, and improvements by people who know AMX MUSE are encouraged.

## Requirements

- `metrics_client.py` copied into your AMX MUSE Python project.
- An AV-System-Metrics ingest endpoint setup using a supported server or serverless configuration, as documented in the [AV-System-Metrics README](../README.md):
- A bearer token that matches the server configuration.
- A logger callable that accepts `(message, level)`, or `None` to use the included console logger.

## Basic Usage

```python
from metrics_client import Metrics


def log_metric_client(message, level="info"):
    # Replace this with your normal AMX MUSE logging call if available.
    print("[{}] {}".format(level.upper(), message))


metrics = Metrics(
    logger=log_metric_client,
    processor_name="boardroom-muse",
    uri="https://example.lambda-url.us-west-1.on.aws/",
    bearer_token="change-me-long-random-token",
)

metrics.trace("System Initialized")
```

Example metric calls from your MUSE callbacks or control logic:

```python
metrics.heartbeat()  # Call from a recurring timer for uptime monitoring.
metrics.trace("Touchpanel Button Press")
metrics.start("Display Power")
metrics.stop("Display Power")
metrics.custom("Muted", "Microphone 1")
```

For self-hosted deployments, include `/metrics` in the URI:

```python
metrics = Metrics(
    logger=log_metric_client,
    processor_name="boardroom-muse",
    uri="http://192.0.2.10:8080/metrics",
    bearer_token="change-me-long-random-token",
)
```

## Methods

- `heartbeat()` - records metric `Ok` with action `Heartbeat`, with a [status snapshot](#heartbeat-status). Call it from a recurring timer to monitor system uptime.
- `trace(metric_name)` - records a point-in-time event with action `Trace`.
- `start(metric_name)` - records a time bound metric start with action `Started`.
- `stop(metric_name)` - records a time bound metric stop with action `Stopped`.
- `connected(metric_name)` - records that a device's communication is up, with action `Connected`.
- `disconnected(metric_name)` - records that a device's communication is down, with action `Disconnected`.
- `custom(action, metric_name)` - records a custom action.
- `clear_status()` - forgets every device's last-known state, for programs that rebuild their device list. Events are not affected.
- `flush()` - starts a background send for queued metrics. You normally do not need to call this manually because the client automatically flushes on `flush_interval` or when the queue reaches `batch_size`.
- `close()` - cancels future timer flushes. Already-running background sends are allowed to finish.

## Optional Settings

```python
metrics = Metrics(
    logger=log_metric_client,
    processor_name="boardroom-muse",
    uri="https://example.lambda-url.us-west-1.on.aws/",
    bearer_token="change-me-long-random-token",
    batch_size=20,
    flush_interval=10,
    max_cache_size=250,
    failure_drop_message_threshold=100,
    failure_drop_time_threshold=300,
    request_timeout=10.0,
    send_status=True,
    heartbeat_interval=None,
)
```

- `send_status` - when `True`, heartbeats carry the [status snapshot](#heartbeat-status).
- `heartbeat_interval` - how often your program calls `heartbeat()`, in seconds (10 to 3600). The self-hosted server uses it to decide when a room is offline. `None` leaves it out, and the server works the interval out from the heartbeats it receives.

The client batches metrics as `{"messages": [...]}`. The current ingest services accept up to 25 messages per request, so `batch_size` must be between 1 and 25. A batch ends early if one more metric would pass the server's 10 KB request limit.

Metric `clientname`, `metric`, and `action` fields must be non-empty strings of 128 characters or fewer to match the backend validation rules.

## Heartbeat Status

Each heartbeat carries the last-known state of every device, so the self-hosted server's live monitoring stays correct even if a `Connected` or `Disconnected` event was lost. The client builds it from calls your program already makes:

- `connected()` and `disconnected()` set a device's connection state.
- `start()` and `stop()` set its power state.
- A name is listed once it has a connection state, so sources and mutes that only use `start()` and `stop()` are left out.
- `System Power` and `System Power - <reason>` are listed as one `System Power` entry.
- Traces and custom actions are left out.

It lists up to 64 devices and 4 KB; later devices are left out of the snapshot, with one warning in the log, and their events are still sent. The AWS Serverless backend ignores the snapshot.

For rooms the help desk monitors, call `heartbeat()` every 60 seconds and pass `heartbeat_interval=60`. The server stores at most one heartbeat event per room every 5 minutes (`HEARTBEAT_STORE_INTERVAL`), so a shorter interval does not grow the database.

## Workstation Test

Edit the `uri` and `bearer` values at the bottom of `metrics_client.py`, then run:

```sh
python metrics_client.py
```

The script queues a few test metrics and waits long enough for the flush timer to run.

## Notes

If the AMX MUSE Python runtime has HTTPS/TLS or outbound internet restrictions, use the self-hosted endpoint on a trusted network or place the service behind infrastructure that the controller can reach reliably.
