# AMX MUSE Python Metrics Client

Python client module for reporting what happens in a room from an AMX MUSE project to AV-System-Metrics, using [ingest contract v2](/Ingest_Contract_v2.md).

This AMX-oriented implementation uses only the Python standard library: `urllib`, `threading`, `json`, and `datetime`. It has the same methods and behavior as the [Extron ECS client](/Clients/Extron%20ECS/README.md): local queueing, background sends, timer-based flushing, retries with backoff, and a status snapshot sent on its own timer.

## IMPORTANT

**The AMX MUSE module and this README are AI written. The original developer of AV-System-Metrics (mefranklin6) does not have AMX hardware or AMX training so this system may or may not work without platform-specific adjustment.**

Having said that, the module has been tested on a workstation against the self-hosted server.

Testing, feedback, fixes, and improvements by people who know AMX MUSE are encouraged.

## Requirements

- `metrics_client.py` copied into your AMX MUSE Python project.
- A self-hosted AV-System-Metrics server, as documented in the [Self-Hosted README](/Self_Hosted/README.md). Contract v2 is sent to `/v2/ingest`.
- A bearer token that matches the server configuration.
- A logger callable that accepts `(message, level)`, or `None` to use the included console logger.

Programs that send to the AWS Serverless backend need the v1 module, which is kept at the [`clients-v1-final`](https://github.com/mefranklin6/AV-System-Metrics/tree/clients-v1-final/Clients/AMX_AI_Generated) tag.

## Basic Usage

```python
from metrics_client import Metrics


def log_metric_client(message, level="info"):
    # Replace this with your normal AMX MUSE logging call if available.
    print("[{}] {}".format(level.upper(), message))


metrics = Metrics(
    logger=log_metric_client,
    processor_name="BOARDROOM",
    uri="https://metrics.example.edu/v2/ingest",
    bearer_token="the-token-from-the-server",
    program_name="Boardroom",
)
```

Example calls from your MUSE callbacks or control logic:

```python
metrics.power("room", "warming", cause="user")   # power-on sequence started
metrics.power("room", "on")                      # power-on sequence finished
metrics.source("Lectern PC", cause="program")    # default source on the main display
metrics.power("Display 1", "on")
metrics.connection("Display 1", True)
metrics.mute("Program Audio", True, cause="user")
metrics.press("Help")
```

Names are what people see; the client derives the IDs (`Display 1` becomes `display-1`). See the [Implementation Guide](/Implementation_Guide.md) for what to report.

## Methods

The methods, their arguments and return values are the same as the Extron client's; see its [Methods](/Clients/Extron%20ECS/README.md#methods) list. In short: `power`, `connection`, `source`, `mute`, `level`, `page`, `occupancy`, `sharing`, `fault`, `press`, `hold`, `release`, `measure`, `state`, `event`, `declare`, `flush` and `status_tick`. Every method returns `True` or `False` and never raises.

This module also has `close()`, which stops the flush and status timers and further sends; a send already running finishes.

`delivery_status` is `OK`, `Retrying` or `Dropping`, and `last_error` holds the last problem.

## Optional Settings

The settings and their defaults are the same as the Extron client's; see its [Optional Settings](/Clients/Extron%20ECS/README.md#optional-settings): `program_name`, `program_version`, `program_config`, `room_label`, `building`, `name_types`, `batch_size` (up to 50), `flush_interval` (5 s), `status_interval` (60 s), `max_cache_size` (500) and `request_timeout` (10 s).

## Workstation Test

Edit the `uri` and `bearer` values at the bottom of `metrics_client.py`, then run:

```sh
python metrics_client.py
```

The script sends a few test records and a status, and prints the delivery status.

## Notes

If the AMX MUSE Python runtime has HTTPS/TLS or outbound internet restrictions, use the self-hosted endpoint on a trusted network or place the service behind infrastructure that the controller can reach reliably.
