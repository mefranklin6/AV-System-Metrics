# Client Module Developer Guide

Use this guide when writing a client module for another AV control platform, scripting environment, or programming language.

The included [Extron ECS Python client](/Clients/Extron%20ECS/metrics_client.py) is the reference implementation. The server-side contract comes from [AWS_Serverless/lambda_function.py](/AWS_Serverless/lambda_function.py) and [Self_Hosted/main.go](/Self_Hosted/main.go).

This guide covers sending metrics. For which events a control program should log and how to name them, see the [Implementation Guide](/Implementation_Guide.md). To build an app that reads the stored data back, use the optional, read-only [API server](/Self_Hosted/api/README.md) of the self-hosted system instead; it has its own token and its own documentation.

## Network Contract

All metrics are sent as authenticated JSON over HTTP.

- AWS Serverless: `POST` to the Lambda Function URL, or to the optional API Gateway HTTP API `/metrics` route.
- Self-hosted: `POST /metrics`.
- Required header: `Authorization: Bearer <token>`.
- Required header: `Content-Type: application/json`.
- Success response: HTTP `201` with `{"ok": true, "count": <number>}`. The self-hosted service may add a `warnings` array (see [Heartbeat Status Snapshot](#heartbeat-status-snapshot)); clients can log it and must not treat it as a failure.

Current service limits:

- Maximum request body size: 10 KB.
- Maximum messages per request: 25.
- Maximum length for `clientname`, `metric`, and `action`: 128 characters each.
- `timestamp` must be an ISO 8601 string. UTC is recommended; the self-hosted service stores it as a PostgreSQL `TIMESTAMPTZ`.
- Empty message lists are rejected.

## Payload Shapes

The ingestion backends accept three JSON layouts. A client module can implement whichever layout fits the platform, but the wrapped list is recommended for batching.

Single message:

```json
{
  "clientname": "SCI-101",
  "timestamp": "2026-06-23T16:20:00Z",
  "metric": "Display 1 Power",
  "action": "Started"
}
```

List of messages:

```json
[
  {
    "clientname": "SCI-101",
    "timestamp": "2026-06-23T16:20:00Z",
    "metric": "System Power",
    "action": "Started"
  },
  {
    "clientname": "SCI-101",
    "timestamp": "2026-06-23T16:21:05Z",
    "metric": "Source Select: HDMI 1",
    "action": "Trace"
  }
]
```

Wrapped list:

```json
{
  "messages": [
    {
      "clientname": "SCI-101",
      "timestamp": "2026-06-23T16:22:12Z",
      "metric": "Microphone 1 Mute",
      "action": "Stopped"
    }
  ]
}
```

## Required Message Fields

| Field | Type | Required | Limit | Notes |
| :--- | :--- | :--- | :--- | :--- |
| `clientname` | string | yes | 128 chars | Unique sender identifier, such as a processor, room, device, or workstation. |
| `timestamp` | string | yes | ISO 8601 | UTC is recommended. The self-hosted service stores it as `TIMESTAMPTZ`. |
| `metric` | string | yes | 128 chars | The thing being measured or tracked. |
| `action` | string | yes | 128 chars | The event or state change. Standard client actions are `Started`, `Stopped`, and `Trace`. |

## Heartbeat Status Snapshot

A `Heartbeat` message may carry an optional `status` object: the client's last-known state of each device. The self-hosted service uses it for live monitoring, so a room's state is correct even if a `Connected` or `Disconnected` event was lost. It is not stored as an event and does not appear in history. It is self-hosted only for now; the AWS Serverless backend ignores it.

```json
{
  "clientname": "SCI-101",
  "timestamp": "2026-12-11T14:05:00Z",
  "metric": "Ok",
  "action": "Heartbeat",
  "status": {
    "v": 1,
    "interval_s": 60,
    "client": "extron-python/2.2.0",
    "program_start": "2026-12-11T08:00:00Z",
    "devices": {
      "System Power": {"power": "Started"},
      "Projector 1": {"connection": "Connected", "power": "Started"}
    }
  }
}
```

| Field | Required | Rules |
| :--- | :--- | :--- |
| `v` | yes | Always `1`. |
| `interval_s` | no | How often the client sends heartbeats, in seconds, from 10 to 3600. Used to decide when a room is offline. |
| `client` | no | Client module name and version, up to 64 characters. |
| `program_start` | no | ISO 8601 time the control program started. |
| `devices` | no | Object keyed by the same `metric` names the client logs, up to 64 entries. Each entry has `connection` (`Connected` or `Disconnected`, from the last `connected()`/`disconnected()` call), `power` (`Started` or `Stopped`, from the last `start()`/`stop()` call), or both. |

- The whole `status` object must be at most 4 KB of JSON. Unknown fields are ignored.
- `status` is only accepted on `Heartbeat` messages.
- An invalid `status` never rejects the batch. The message is stored without it and the `201` response lists why:

  ```json
  {"ok": true, "count": 2, "warnings": [{"index": 1, "warning": "status ignored: status.v must be 1"}]}
  ```

- Build the snapshot from calls the program already makes, so control programs need no extra code. Do not include traces or custom actions.
- List a name once it has a connection state. Programs also use `Started` and `Stopped` for sources and mutes, so a name with only a power state is not a device.
- Report system power (`System Power`, `System`, optionally followed by ` - <reason>`, in any case) as one `System Power` entry holding the latest state.
- If adding the snapshot would push a request past 10 KB, send the heartbeat in the next request.

## Client Methods

To match the supported client API, expose these public methods. Use the naming conventions of your target platform if exact names are not practical, but keep a direct mapping to these actions.

- `heartbeat()` - queues a message with `action` set to `Heartbeat` and `metric` set to `Ok` for uptime monitoring. It should take no arguments unless the platform's timer callback contract requires them.
- `start(metric_name)` - queues a message with `action` set to `Started`.
- `stop(metric_name)` - queues a message with `action` set to `Stopped`.
- `trace(metric_name)` - queues a message with `action` set to `Trace`.
- `connected(metric_name)` - queues a message with `action` set to `Connected`.
- `disconnected(metric_name)` - queues a message with `action` set to `Disconnected`.
- `custom(action, metric_name)` - queues a message using the provided action.
- `clear_status()` - forgets every device's last-known state, for programs that rebuild their device list. It queues nothing.
- `flush()` - sends queued messages immediately.

Conceptual template:

```text
class Metrics:
    constructor(client_name, endpoint_uri, bearer_token, options)

    heartbeat()
    start(metric_name)
    stop(metric_name)
    trace(metric_name)
    connected(metric_name)
    disconnected(metric_name)
    custom(action, metric_name)
    clear_status()
    flush()
```

The module should also accept these settings during construction or initialization:

- Client name, written to the `clientname` field.
- Endpoint URI.
- Bearer token.
- Optional logger or logging callback.
- Optional batch size, no more than 25.
- Optional flush interval.
- Optional maximum local cache size for retry/backlog protection.
- Optional switch to leave the status snapshot off heartbeats (on by default).
- Optional heartbeat interval in seconds, sent as `interval_s` in the snapshot.

## Expected Client Behavior

A production client module should avoid blocking AV control logic while sending telemetry.

- Generate timestamps at the moment the event is recorded.
- Expose `heartbeat` as a public method that can be scheduled on a recurring timer. For rooms watched in live monitoring, a 60-second heartbeat is recommended; the self-hosted service stores at most one heartbeat row per room every `HEARTBEAT_STORE_INTERVAL` (5 minutes by default), so frequent heartbeats do not grow the database. Accept timer callback arguments only when required by the target platform, as in the Extron `extronlib.system.Timer` callback.
- Prefer UTC timestamps, such as `2026-06-23T16:20:00Z` or `2026-06-23T16:20:00+00:00`.
- Queue metrics locally instead of blocking control-system logic on every event.
- Flush immediately when the queue reaches the configured batch size.
- Use a timer-based fallback flush so low-volume events are eventually sent.
- Send batches as `{"messages": [...]}` when batching is supported by the platform.
- Keep batches at or below 25 messages. The reference client defaults to 20.
- End a batch early if one more message would pass the 10 KB body limit.
- Validate successful responses by requiring `ok` to be `true` and `count` to match the number of messages sent.
- Retry transient failures, including network failures, HTTP `429`, and HTTP `5xx` responses.
- Treat HTTP `400`, `401`, `403`, `405`, and `413` responses as configuration or payload errors rather than endlessly retrying them.
- Requeue failed transient batches ahead of newer metrics to preserve order.
- Log any `warnings` in a `201` response, and treat the batch as sent.
- Cap the local cache so a long outage cannot exhaust memory.
- Log send failures clearly enough for field troubleshooting.

## Reference Client Notes

The included Python client records messages with these action mappings:

- `heartbeat()` sends `{"metric": "Ok", "action": "Heartbeat"}`.
- `start("Display")` sends `{"metric": "Display", "action": "Started"}`.
- `stop("Display")` sends `{"metric": "Display", "action": "Stopped"}`.
- `trace("Button Press")` sends `{"metric": "Button Press", "action": "Trace"}`.
- `connected("Microphone 1")` sends `{"metric": "Microphone 1", "action": "Connected"}`.
- `disconnected("Microphone 1")` sends `{"metric": "Microphone 1", "action": "Disconnected"}`.
- `custom("Muted", "Microphone 1")` sends `{"metric": "Microphone 1", "action": "Muted"}`.

The clients do not distinguish between hosting types. Supply the complete ingest URI for the selected deployment.

For self-hosted deployments, point the URI at the `/metrics` endpoint, for example:

```text
http://<host>:8080/metrics
```

For AWS Serverless deployments, point the URI at the Lambda Function URL or the optional API Gateway HTTP API `/metrics` invoke URI.
