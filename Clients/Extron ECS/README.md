# Extron ECS Metrics Client

Extron ECS Python client module for reporting what happens in a room to AV-System-Metrics, using [ingest contract v2](/Ingest_Contract_v2.md).

The same module can also run on a workstation for basic testing.

## Requirements

- `metrics_client.py` copied into your Extron ControlScript project.
- A self-hosted AV-System-Metrics server, as documented in the [Self-Hosted README](/Self_Hosted/README.md). Contract v2 is sent to `/v2/ingest`.
- A bearer token that matches the server configuration.
- A logger callable, such as an Extron `ProgramLog`-style function.

Programs that send to the AWS Serverless backend need the v1 module, which is kept at the [`clients-v1-final`](https://github.com/mefranklin6/AV-System-Metrics/tree/clients-v1-final/Clients/Extron%20ECS) tag.

## Basic Usage

```python
# Import and instantiate the module
from metrics_client import Metrics

metrics = Metrics(
    logger=logger,
    processor_name="SCI-101",
    uri="https://metrics.example.edu/v2/ingest",
    bearer_token="the-token-from-the-server",
    program_name="Standard Classroom",
)

# Optional: list what the room contains, so the server knows it from the start
metrics.declare("Projector 1", "device")
metrics.declare("Lectern PC", "source")

# System power, with what triggered it
def power_on(cause="user"):
    metrics.power("room", "warming", cause=cause)
    # <Code to turn on the projector here>
    metrics.power("Projector 1", "on", cause="program")
    metrics.source("Lectern PC", cause="program")  # the default source

def startup_finished():
    metrics.power("room", "on")

# Source selection from a touch panel
def select_source(name):
    # <Code to route the source here>
    metrics.source(name, cause="user", via="Lectern Panel")

# Button presses
@event(all_buttons, "Pressed")
def button_pressed(button, state):
    metrics.press(button.Name)

# Device monitoring
def projector_comms(connected):
    metrics.connection("Projector 1", connected)
```

Names are what people see; the client derives the IDs (`Projector 1` becomes `projector-1`). See the [Implementation Guide](/Implementation_Guide.md) for what to report.

## Methods

Every method returns `True` when the record was queued, or nothing needed sending, and `False` when the call was invalid. The reason is logged as an error. No method raises or waits for the network.

- `power(name, value, cause=None, via=None)` - the room's (`"room"`) or a device's power: `"off"`, `"warming"`, `"on"` or `"cooling"`. `True` and `False` mean on and off.
- `connection(name, connected)` - `True` or `False`: whether the program can communicate with a device or panel.
- `source(source, output=None, cause=None, via=None)` - the source an output shows; `None` for no source. Leave `output` out for the main display.
- `mute(name, on, cause=None, via=None)` - an audio channel's mute, or a microphone's when a device has that name.
- `level(name, value, db=None, cause=None, via=None)` - an audio channel's level from 0 to 100, with the device's own level in dB when known.
- `page(page, panel=None)` - the page or popup a panel shows. Leave `panel` out for `Touch Panel`.
- `occupancy(occupied, sensor=None)` - `True` or `False`. Leave `sensor` out for the room.
- `sharing(source, active)` - whether a wireless presentation source is receiving a share.
- `fault(device, code=None)` - the fault code a device reports; `None` when it has none.
- `press(control)`, `hold(control)`, `release(control)` - uses of a button or other control.
- `measure(device, name, value)` - a device reading: `Lamp Hours`, `Laser Hours`, `Filter Hours`, `Power Hours` or `Temperature C`. Other names are sent as `x-` measures. The same value is sent at most once an hour.
- `state(name, attr, value, cause=None, via=None)` and `event(name, event, value=None)` - anything else, as `x-` extensions (`state("Lift", "Position", "down")` sends `x-position`).
- `declare(name, kind, type_or_role=None, main=False)` - lists a subject before it is used. `kind` is `device`, `output`, `source`, `audio`, `panel`, `control` or `sensor`. `main=True` makes an output the main display.
- `flush()` - sends queued records now. You don't need to call it under normal operation.
- `status_tick()` - sends a status now. The client calls it by itself every `status_interval` seconds.

`cause` is `"user"`, `"schedule"`, `"inactivity"`, `"remote"`, `"restore"`, `"program"` or `"device"`. Leave it out when unknown. `via` names the panel or control a person used and is sent only with `cause="user"`.

`delivery_status` is `OK`, `Retrying` (sends are failing) or `Dropping` (records were discarded while sends were failing), and `last_error` holds the last problem, for a technician page.

## Optional Settings

```python
metrics = Metrics(
    logger=logger,
    processor_name="SCI-101",
    uri="https://metrics.example.edu/v2/ingest",
    bearer_token="the-token-from-the-server",
    program_name="Control program",
    program_version=None,
    program_config=None,
    room_label=None,
    building=None,
    name_types=None,
    batch_size=25,
    flush_interval=5,
    status_interval=60,
    max_cache_size=500,
    request_timeout=10.0,
)
```

All values shown above are the defaults:

- `program_name`, `program_version`, `program_config` - describe the control program in the manifest. `program_config` is any text that changes when the room's configuration changes, such as a date.
- `room_label` - the room's name as people say it. The processor name by default.
- `building` - building code for grouping.
- `name_types` - types and roles the name does not suggest, as `"Podium=pc; Ask Desk=help"` or a dict. The [Developer Guide](/Clients/Developer%20Guide/README.md#types-and-roles) lists the words the client recognizes.
- `batch_size` - records sent in one request, 1 to 50.
- `flush_interval` - seconds to wait before sending a partly filled batch.
- `status_interval` - seconds between status snapshots, 10 to 3600. The server considers a room offline after three intervals with no contact.
- `max_cache_size` - records kept while the server cannot be reached. When it is full, the oldest are discarded and counted in the status.
- `request_timeout` - HTTP request timeout in seconds.

## Delivery

The client sends a batch when `batch_size` records are waiting, after `flush_interval`, and with every status. A batch ends early rather than pass the server's 64 KB limit. Records wait in memory, so pending records are lost if the processor restarts.

A failed send is retried with backoff, and a rate-limited one after the server's `Retry-After`; the records keep their place ahead of newer ones. A batch the server refuses (for example a wrong token) is dropped and logged. Records the server rejects one by one, and server warnings, are logged.

A state that repeats the last value is not sent again, so a device monitor can report every poll result.

## Workstation Test

Edit the `uri` and `bearer` values at the bottom of `metrics_client.py`, then run:

```sh
python metrics_client.py
```

The script sends a few test records and a status, and prints the delivery status.
