#!/usr/bin/env python3
"""Sends made-up room data to an AV System Metrics ingest service.

It first backfills a few days of history (power, sources, controls, volume
and heartbeats), then runs live: every room sends heartbeats with a status
snapshot, and a few rooms play out the situations the Monitoring Dashboard
reports:

- SCI-101:   Projector 1 keeps changing between Connected and Disconnected.
- HOLT-155:  stops reporting after two minutes, so it shows offline.
- OCNL-237:  Microphone 1 is Disconnected and stays that way.
- BUTTE-310: never sends heartbeats (no heartbeats, shown as unknown).
- The other rooms are used normally: power, sources, button presses.

Only the Python 3 standard library is needed. Every room name starts with
the --prefix (default "DEMO-"), so the data is easy to delete afterwards.

    python simulate.py --ingest http://127.0.0.1:18080/metrics --token <BEARER_TOKEN>
"""

import argparse
import json
import random
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timedelta, timezone

BUILDINGS = {
    "SCI": ["101", "115", "204"],
    "HOLT": ["155", "170"],
    "OCNL": ["122", "237"],
    "BUTTE": ["211", "310"],
    "MERID": ["100", "140", "305"],
}
SOURCES = ["Lectern PC", "HDMI 1", "Wireless", "Document Camera"]
CONTROLS = ["Btn_Volume_Up", "Btn_Volume_Down", "Btn_Mute", "Btn_Display_Blank", "Btn_Camera_Preset_1"]

FLAPPING, GOES_OFFLINE, DISCONNECTED, NO_HEARTBEATS = "SCI-101", "HOLT-155", "OCNL-237", "BUTTE-310"
CLIENT = "local-demo/1.0"


def iso(moment):
    return moment.astimezone(timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")


class Ingest:
    """Posts batches of at most 25 messages, retrying network errors, 429 and 5xx."""

    def __init__(self, url, token):
        self.url, self.token = url, token

    def send(self, messages):
        for start in range(0, len(messages), 25):
            self._post(messages[start:start + 25])

    def _post(self, batch):
        body = json.dumps({"messages": batch}).encode()
        for attempt in range(6):
            request = urllib.request.Request(self.url, data=body, method="POST", headers={
                "Authorization": "Bearer " + self.token, "Content-Type": "application/json"})
            try:
                with urllib.request.urlopen(request, timeout=15) as response:
                    result = json.loads(response.read() or b"{}")
                    if result.get("count") != len(batch):
                        sys.exit("ingest accepted {} of {} messages: {}".format(result.get("count"), len(batch), result))
                    for warning in result.get("warnings", []):
                        print("ingest warning:", warning)
                    return
            except urllib.error.HTTPError as error:
                if error.code != 429 and error.code < 500:
                    sys.exit("ingest refused the batch: HTTP {} {}".format(error.code, error.read().decode(errors="replace")[:300]))
            except (urllib.error.URLError, OSError) as error:
                if attempt == 5:
                    sys.exit("cannot reach {}: {}".format(self.url, error))
            time.sleep(2 ** attempt)
        sys.exit("ingest kept failing; giving up")


class Room:
    def __init__(self, name, devices):
        self.name = name
        self.devices = devices                      # device -> "Connected" / "Disconnected"
        self.power = {d: "Stopped" for d in devices if d.startswith(("Projector", "Display"))}
        self.system_on = False
        self.program_start = datetime.now(timezone.utc) - timedelta(days=random.randint(1, 20))

    def msg(self, when, metric, action):
        return {"clientname": self.name, "timestamp": iso(when), "metric": metric, "action": action}

    def heartbeat(self, when, interval):
        devices = {d: {"connection": state} for d, state in self.devices.items()}
        for device, power in self.power.items():
            devices[device]["power"] = power
        devices["System Power"] = {"power": "Started" if self.system_on else "Stopped"}
        message = self.msg(when, "Ok", "Heartbeat")
        message["status"] = {"v": 1, "interval_s": interval, "client": CLIENT,
                             "program_start": iso(self.program_start), "devices": devices}
        return message

    def power_on(self, when):
        self.system_on = True
        out = [self.msg(when, "System Power - User", "Started")]
        for device in self.power:
            self.power[device] = "Started"
            out.append(self.msg(when + timedelta(seconds=2), device, "Started"))
        out.append(self.msg(when + timedelta(seconds=20), "Source - " + random.choice(SOURCES), "Started"))
        return out

    def power_off(self, when, reason="User"):
        self.system_on = False
        out = [self.msg(when, "System Power - " + reason, "Stopped")]
        for device in self.power:
            self.power[device] = "Stopped"
            out.append(self.msg(when + timedelta(seconds=2), device, "Stopped"))
        return out

    def use(self, when):
        """One thing a person in a room that is on might do."""
        roll = random.random()
        if roll < 0.25:
            return [self.msg(when, "Source - " + random.choice(SOURCES), "Started")]
        if roll < 0.4:
            level = random.randint(20, 80)
            return [self.msg(when, "Program Audio Volume", "Level {} (Device {:.1f})".format(level, -60 + level * 0.6))]
        return [self.msg(when, random.choice(CONTROLS) + " Pressed", "Trace")]


def make_rooms(prefix):
    rooms = []
    for building, numbers in BUILDINGS.items():
        for number in numbers:
            name = "{}{}-{}".format(prefix, building, number)
            devices = {"Projector 1" if building != "MERID" else "Display 1": "Connected",
                       "Microphone 1": "Connected", "Switcher": "Connected"}
            if number.endswith("0"):
                devices["Camera 1"] = "Connected"
            rooms.append(Room(name, devices))
    return rooms


def backfill(ingest, rooms, days, prefix):
    """Class-hours usage over the last `days` days, with a heartbeat every 15 minutes."""
    now = datetime.now(timezone.utc)
    first_day = (now - timedelta(days=days)).replace(hour=0, minute=0, second=0, microsecond=0)
    total = 0
    for room in rooms:
        messages, day = [], first_day
        while day < now - timedelta(hours=1):
            if day.weekday() < 5 or random.random() < 0.2:
                for start_hour in sorted(random.sample(range(13, 26), random.randint(1, 4))):  # 13:00Z to 02:00Z
                    on = day + timedelta(hours=start_hour, minutes=random.randint(0, 20))
                    off = on + timedelta(minutes=random.randint(40, 170))
                    if off >= now - timedelta(minutes=30):
                        continue
                    messages += room.power_on(on)
                    for _ in range(random.randint(2, 12)):
                        messages += room.use(on + (off - on) * random.random())
                    messages += room.power_off(off, random.choice(["User", "User", "Schedule", "Inactivity"]))
            if room.name != prefix + NO_HEARTBEATS:
                beat = day
                while beat < min(day + timedelta(days=1), now - timedelta(minutes=5)):
                    messages.append(room.msg(beat, "Ok", "Heartbeat"))
                    beat += timedelta(minutes=15)
            day += timedelta(days=1)
        messages.sort(key=lambda m: m["timestamp"])
        ingest.send(messages)
        total += len(messages)
        print("  {}: {} events".format(room.name, len(messages)))
    print("Backfilled {} events over {} days.".format(total, days))


def run_live(ingest, rooms, interval, prefix):
    by_name = {room.name: room for room in rooms}
    flapping = by_name[prefix + FLAPPING]
    goes_offline = by_name[prefix + GOES_OFFLINE]
    disconnected = by_name[prefix + DISCONNECTED]
    silent = prefix + NO_HEARTBEATS
    started = time.monotonic()

    now = datetime.now(timezone.utc)
    opening = [room.msg(now, "Program Start", "Started") for room in rooms]
    for room in rooms:
        opening += [room.msg(now, device, "Connected") for device in room.devices]
        if random.random() < 0.5:
            opening += room.power_on(now)
    disconnected.devices["Microphone 1"] = "Disconnected"
    opening.append(disconnected.msg(now + timedelta(seconds=5), "Microphone 1", "Disconnected"))
    ingest.send(opening)
    print("Live: heartbeats every {} s. Press Ctrl+C to stop.".format(interval))
    print("  {} flaps, {} goes offline after 2 minutes, {} has a disconnected microphone, {} never sends heartbeats.".format(
        flapping.name, goes_offline.name, disconnected.name, silent))

    next_beat = 0.0
    tick = 0
    while True:
        elapsed = time.monotonic() - started
        now = datetime.now(timezone.utc)
        batch = []
        if tick % 3 == 0:  # about every 30 s
            state = "Disconnected" if flapping.devices["Projector 1"] == "Connected" else "Connected"
            flapping.devices["Projector 1"] = state
            batch.append(flapping.msg(now, "Projector 1", state))
        for room in random.sample(rooms, 2):
            if room is goes_offline and elapsed > 120:
                continue
            if room.system_on:
                batch += room.power_off(now) if random.random() < 0.05 else room.use(now)
            elif random.random() < 0.15:
                batch += room.power_on(now)
        if elapsed >= next_beat:
            for room in rooms:
                if room.name == silent or (room is goes_offline and elapsed > 120):
                    continue
                batch.append(room.heartbeat(now, interval))
            next_beat = elapsed + interval
        if batch:
            ingest.send(batch)
        tick += 1
        time.sleep(10)


def main():
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--ingest", default="http://127.0.0.1:18080/metrics", help="ingest URL, including /metrics")
    parser.add_argument("--token", required=True, help="the ingest BEARER_TOKEN")
    parser.add_argument("--prefix", default="DEMO-", help="room name prefix (default DEMO-)")
    parser.add_argument("--history-days", type=int, default=7, help="days of history to backfill first; 0 for none")
    parser.add_argument("--heartbeat", type=int, default=20, help="live heartbeat interval in seconds (10 to 3600)")
    parser.add_argument("--seed", type=int, help="random seed, for repeatable data")
    args = parser.parse_args()
    if not 10 <= args.heartbeat <= 3600:
        parser.error("--heartbeat must be from 10 to 3600")
    random.seed(args.seed)

    ingest = Ingest(args.ingest, args.token)
    rooms = make_rooms(args.prefix)
    if args.history_days > 0:
        print("Backfilling {} days of history for {} rooms...".format(args.history_days, len(rooms)))
        backfill(ingest, rooms, args.history_days, args.prefix)
        for room in rooms:  # history ends with every room off
            room.system_on = False
            room.power = {device: "Stopped" for device in room.power}
    try:
        run_live(ingest, rooms, args.heartbeat, args.prefix)
    except KeyboardInterrupt:
        print("\nStopped.")


if __name__ == "__main__":
    main()
