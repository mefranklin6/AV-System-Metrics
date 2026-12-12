# Local demo with made-up data

Runs a throwaway AV System Metrics stack on your computer and fills it with
made-up rooms, so you can try the Monitoring Dashboard and the Metrics
Visualizer without a server or real data. It needs Docker, Bash (Git Bash on
Windows) and Python 3.

```bash
bash monitoring_dashboard_app/local_demo/demo.sh up     # start, then send data until Ctrl+C
bash monitoring_dashboard_app/local_demo/demo.sh data   # send live data again to the running stack
bash monitoring_dashboard_app/local_demo/demo.sh down   # remove everything
```

Then open:

- **Monitoring Dashboard:** <http://localhost:18081/>
- **Metrics Visualizer:** <http://localhost:18081/visualizer/>, then **Data
  source > Connect to the Analytics API**

Sign in as `demo` with the password `demo password 1`. `up` also prints an
API token for trying the API with `curl` or your own app.

## What you see

`up` first adds 7 days of history for 12 rooms in 5 buildings, then keeps
sending live data. Every room reports every 20 seconds, and a room counts as
offline after 1 minute without a report, so the dashboard changes quickly:

| Room | What happens |
| --- | --- |
| `DEMO-SCI-101` | Projector 1 changes between Connected and Disconnected every 30 seconds (repeated changes). |
| `DEMO-HOLT-155` | Stops reporting after 2 minutes, so it shows offline. |
| `DEMO-OCNL-237` | Microphone 1 is Disconnected. |
| `DEMO-BUTTE-310` | Never sends heartbeats, so its online state is unknown. |
| The others | Used normally: power on and off, sources, button presses, volume. |

## Images

By default the demo runs the `monitoring_dashboard` branch images from GHCR.
To run your own builds, set the image names:

```bash
INGEST_IMAGE=metrics-ingest:dev API_IMAGE=avsm-api:dev bash monitoring_dashboard_app/local_demo/demo.sh up
```

## Sending the data to another server

`simulate.py` uses only the Python standard library and works with any
ingest service. Every room name starts with `--prefix` (default `DEMO-`):

```bash
python monitoring_dashboard_app/local_demo/simulate.py --ingest http://<server>:8080/metrics --token <BEARER_TOKEN>
```

On a real server the rooms stay in reports until you delete them:

```bash
docker compose exec -T postgres psql -U metrics_user -d metrics -c "DELETE FROM metric_events WHERE clientname LIKE 'DEMO-%'; DELETE FROM client_status WHERE clientname LIKE 'DEMO-%';"
docker compose restart avsm-api
```

The demo listens on `127.0.0.1` only, and its passwords are fixed and
public. Never use it for production.
