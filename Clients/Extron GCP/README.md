# Extron GCP Implementation Guide

The AV System Metrics driver lets a Global Configurator Plus/Pro program report what happens in a room at a granular level, far beyond what Global Viewer Enterprise supports.

All you have to do is add the driver as normal, and add calls to the driver at certain points throughout your existing program.

## What you need

- An Extron Pro processor and GCP
- The driver file from this folder: `avsm_metrics_v2_v0_4_0.pkp`.
- From your AV System Metrics server administrator:
  - the server address (the **Endpoint URI**), such as `https://metrics.example.edu:8080/v2/ingest`
  - the bearer token (a long password for the server)
  - The desired heartbeat interval. Default is 20 seconds.

## Step 1: Add the driver

1. Install `avsm_metrics_v2_<sub_version>.pkp` the same way you install any downloaded Extron driver package.
2. Add a device to your project: manufacturer **AV System Metrics**, model **Metrics Ingest v2**, connected over Ethernet.
3. Fill in the device's connection and settings:

| Field | What to enter |
| :--- | :--- |
| IP address | The server's IP address, such as `192.168.1.1` |
| Port | The port in the Endpoint URI. If the address has no port, use `443` for `https://` and `80` for `http://`. |
| Password | The bearer token. |
| Endpoint URI | The full server address, including `/v2/ingest`. |
| Client Name | The room's name, such as `SCI-101`. Letters, numbers, dots, dashes and underscores only. |
| Program Name | Optional. The name of your program, such as `Standard Classroom`. |

Leave the other settings at their defaults.

The IP address and port matter even though the Endpoint URI already holds the address. GCP sends the driver's rows only while it can reach that address and port. If they are wrong, the trace shows `_Connect_ failed` and nothing is sent.

## Step 2: Choose your names

Every report names something: a source, a device, a button. The server treats each spelling as a different thing, so `Lectern PC` and `Lectern-PC` show up as two sources.

- Use the name a person in the room would recognize: `Lectern PC`, `HDMI 1`, `Wireless`, `Document Camera`.
- Name devices by type and number: `Projector 1`, `Display 2`, `Mic 1`.
- Use the same names in every room, so rooms can be compared.

See the [Implementation Guide](/Implementation_Guide.md) for more naming advice.

## Step 3: Make a local variable for each list of choices

Go to `Local Variables` -> `+` -> `Add List (enum)` for each list

Sources are chosen from a list, and you will refer to them in several places. A local variable holds the list in one place, so the names are typed once and spelled the same everywhere.

1. Add an enum **local variable** named `Input`.
2. Give it one value per source, such as: `None`, `Lectern PC`, `HDMI 1`, `Wireless`.
3. In each source button's actions, next to the switcher command, set `Input` to that button's source.
4. Where the program blanks the display or turns the system off, set `Input` to `None`.

For a room with more than one display, make one input variable per display, such as `Left Display Input` and `Right Display Input`.

Use the same approach for any other list of choices your program switches between, such as camera presets.

## Step 4: Send the source when the input changes

Add one **monitor** for each value of `Input`. Each monitor sends that value to the AV System Metrics driver:

![GCP monitor section](/images/gcp_monitor.png)

## Step 5: Add the other reports

Add these actions where your program already does the work. Use the rows that apply to your room and skip the rest.

| What happened | Where to add it | Row and values |
| :--- | :--- | :--- |
| System power on | The power-on button or schedule | **Room Power** `Warming` when it starts, `On` when it is done |
| System power off | The power-off button, schedule or inactivity timer | **Room Power** `Cooling` when it starts, `Off` when it is done |
| A device's power changed | A monitor on the device's own Power status | **Device Power**: Device `Projector 1`, Value `Warming`, `On`, `Cooling` or `Off` |
| A device connected or disconnected | A monitor on the device's own Connection Status | **Connection Status**: Device `Projector 1`, Value `Connected` or `Disconnected` |
| Audio muted or unmuted | The mute button | **Mute**: Channel `Program Audio`, Value `On` or `Off` |
| Volume changed | The volume level's monitor | **Level**: Channel `Program Audio`, Value 0 to 100 |
| A button was pressed | The button's actions | **Button Pressed**: Value `Help`, `Volume Up` and so on |
| Lamp hours changed | A monitor on the projector's lamp hours | **Measure**: Device `Projector 1`, Name `Lamp Hours` |

Set **Cause** when you know why something changed: `User` for a button, `Schedule` for a schedule, `Inactivity` for the inactivity timer. Leave it on `Unknown` otherwise.

## Step 6: Check that it works

1. Deploy the program.
2. Open the driver's status in GCP's trace or status view:
   - **Delivery Status** should be `OK`.
   - **Server Connection** should be `Connected`.
3. Press a source button, then check the room in the Monitoring Dashboard. The source appears within a few seconds.

To see each report in the trace, set **Diagnostics** to `Yes`, deploy and press a button that sends a row. Each report then appears as an `AVSM` line. Set it back to `No` when you are done.

## Troubleshooting

| What you see | What to do |
| :--- | :--- |
| `_Connect_ failed` in the trace, and nothing is sent | Check the device's IP address and port (Step 1). |
| The trace shows `Disconnected`, then `Connected`, every few seconds | Nothing. The server closes the idle connection and GCP reopens it. Reports still go through. This will be annoying if you use GVE to monitor, but this project can actually replace GVE. |
| **Server Connection** is `Disconnected` | Check the Endpoint URI and the token. **Last Error** says what the server answered. |
| **Delivery Status** is `Not Configured` | A setting is missing or wrong. **Last Error** says which one. |
| `Not sent: Source is empty` | A Source action has no value. Type `None` for no source. |
| The dashboard shows two names for one thing | The name is spelled two ways. Copy it from the local variable so it always matches. |
| General Troubleshooting | Switch driver diagnostics paramater to 'Yes', assign a button to the driver's `Flush`, then open Trace Window in Toolbelt and press the button assigned to flush. You'll see diagnostic information in the trace window.  |
