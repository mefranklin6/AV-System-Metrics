"""
AV System Metrics client for AMX MUSE Python (ingest contract v2).

Reports what happens in a room (room and device power, the source on
screen, connections, mutes, levels, control presses and device readings) to
an AV System Metrics server. It uses only the Python standard library
(urllib, threading, json, datetime), so it also runs as plain Python 3 on a
workstation for testing.

Requirements: a self-hosted AV System Metrics server, which accepts contract
v2 at /v2/ingest. Code and documentation:
https://github.com/mefranklin6/AV-System-Metrics

Usage example:

from metrics_client import Metrics

metrics = Metrics(
    logger=logger,  # a callable taking (message, level), or None to print
    processor_name="SCI-101",
    uri="https://metrics.example.edu/v2/ingest",
    bearer_token="the-token-from-the-server",
    program_name="Standard Classroom",
)

metrics.power("room", "warming", cause="user", via="Lectern Panel")
metrics.source("Lectern PC", cause="program")
metrics.power("Projector 1", "on")
metrics.press("Help")
"""

from datetime import datetime, timezone
import json
import math
import threading
import time
from typing import Any, Callable, Optional
import urllib.error
import urllib.request

try:
    import uuid
except ImportError:  # pragma: no cover - depends on the runtime
    uuid = None


__version__ = "3.0.0"

AGENT = "amx-python/" + __version__
CONTRACT_VERSION = "2.0"

# Limits of Ingest_Contract_v2.md.
ID_MAX = 64
LABEL_MAX = 64
MAX_BATCH_SIZE = 50
BODY_BUDGET = 60000  # bytes; the server's limit is 64 KB
MAX_MANIFEST_SUBJECTS = 256
MAX_STATUS_BYTES = 8192
MEASURE_REPEAT_SECONDS = 3600.0
MAX_BACKOFF_SECONDS = 300.0
PLACEHOLDER_TOKEN = "change-me-long-random-token"

MAIN_OUTPUT_LABEL = "Main Display"
DEFAULT_PANEL_LABEL = "Touch Panel"

KINDS = ("device", "output", "source", "audio", "panel", "control", "sensor")
DEVICE_TYPES = ("projector", "display", "camera", "microphone", "speaker", "dsp", "switcher", "codec",
                "wireless-presentation", "lighting", "screen", "shade", "other")
SOURCE_TYPES = ("pc", "laptop", "hdmi", "usb-c", "doc-cam", "wireless", "camera", "codec", "streaming",
                "tv", "disc", "other")
SENSOR_TYPES = ("occupancy",)
ROLES = ("help", "navigation", "repeat")
POWER_VALUES = ("off", "warming", "on", "cooling")
CAUSES = ("user", "schedule", "inactivity", "remote", "restore", "program", "device")
MEASURES = ("lamp_hours", "laser_hours", "filter_hours", "power_hours", "temperature_c")
# Attributes with their own method; state() takes x- attributes.
STANDARD_ATTRIBUTES = ("power", "comms", "source", "mute", "level", "page", "occupancy", "sharing", "fault")

# Words that suggest a type or role, checked in order; the first match wins.
# A phrase matches whole words of the name ("Doc Cam" matches "Doc Cam 1",
# not "Doctor"). The Developer Guide lists the same words.
DEVICE_GUESSES = (
    ("microphone", ("mic", "mics", "microphone", "microphones", "lavalier", "lav")),
    ("screen", ("screen", "projection screen")),
    ("shade", ("shade", "shades", "blind", "blinds")),
    ("lighting", ("light", "lights", "lighting")),
    ("projector", ("projector", "proj")),
    ("display", ("display", "monitor", "tv", "lcd", "led wall", "flat panel", "video wall")),
    ("camera", ("camera", "cam", "ptz")),
    ("speaker", ("speaker", "speakers")),
    ("dsp", ("dsp", "audio processor")),
    ("switcher", ("switcher", "switch", "matrix", "scaler")),
    ("codec", ("codec", "vtc")),
    ("wireless-presentation", ("wireless", "solstice", "airmedia", "clickshare", "sharelink")),
)
SOURCE_GUESSES = (
    ("doc-cam", ("doc cam", "doccam", "document camera", "visualizer")),
    ("laptop", ("laptop", "guest")),
    ("pc", ("pc", "computer", "desktop", "mac", "workstation")),
    ("wireless", ("wireless", "solstice", "airmedia", "clickshare", "sharelink", "airplay", "miracast")),
    ("usb-c", ("usb c", "usbc")),
    ("hdmi", ("hdmi",)),
    ("streaming", ("stream", "streaming", "apple tv", "roku", "chromecast")),
    ("tv", ("tv", "cable", "iptv")),
    ("disc", ("disc", "dvd", "blu ray", "bluray")),
    ("codec", ("codec", "vtc", "zoom", "teams")),
    ("camera", ("camera", "cam", "ptz")),
)
ROLE_GUESSES = (
    ("help", ("help",)),
    ("navigation", ("nav", "navigation", "page", "menu", "tab", "back", "home")),
    ("repeat", ("up", "down", "volume", "vol", "zoom", "pan", "tilt", "focus", "left", "right", "in", "out",
                "slider", "sldr", "fader")),
)

STATUS_OK = "OK"
STATUS_RETRYING = "Retrying"
STATUS_DROPPING = "Dropping"


# ------------------------------------------------------------------ helpers

def make_id(name) -> str:
    """The contract's rule for turning a name into an ID: "Projector 1" ->
    "projector-1". Returns "" when the name gives no usable ID, and for the
    name "room", which means the room itself."""
    out = []
    dash = False
    for c in str(name).lower():
        if ("a" <= c <= "z") or ("0" <= c <= "9"):
            out.append(c)
            dash = False
        elif not dash:
            out.append("-")
            dash = True
    text = "".join(out).strip("-")[:ID_MAX].strip("-")
    if text == "room":
        return ""
    return text


def label_problem(text) -> str:
    """Why text cannot be a label, or ""."""
    if not isinstance(text, str) or not text:
        return "is empty"
    if len(text) > LABEL_MAX:
        return "is longer than {0} characters".format(LABEL_MAX)
    for c in text:
        if ord(c) < 32 or ord(c) == 127:
            return "contains a control character"
    return ""


def utc_stamp(now=None) -> str:
    """RFC 3339 UTC with milliseconds and a Z, e.g. 2026-12-15T13:58:02.310Z."""
    now = now or datetime.now(timezone.utc)
    return now.strftime("%Y-%m-%dT%H:%M:%S") + ".{0:03d}Z".format(now.microsecond // 1000)


def _words(name) -> str:
    out = []
    for c in str(name).lower():
        out.append(c if (("a" <= c <= "z") or ("0" <= c <= "9")) else " ")
    return " " + " ".join("".join(out).split()) + " "


def guess_type(name, kind) -> str:
    """The type (device, source) or role (control) a name suggests, or ""."""
    table = {"device": DEVICE_GUESSES, "source": SOURCE_GUESSES, "control": ROLE_GUESSES}.get(kind, ())
    words = _words(name)
    for value, phrases in table:
        for phrase in phrases:
            if " " + phrase + " " in words:
                return value
    return ""


def _x_name(text) -> str:
    """An x- name for an extension attribute or event; "" if unusable."""
    t = make_id(text)
    if not t:
        return ""
    return t if t.startswith("x-") else ("x-" + t)[:ID_MAX].strip("-")


def _dumps(obj) -> str:
    # Compact and ASCII-only, so len() is the byte count the server sees.
    return json.dumps(obj, separators=(",", ":"), sort_keys=True)


def _is_number(value) -> bool:
    return isinstance(value, (int, float)) and not isinstance(value, bool) and math.isfinite(value)


def _tidy_number(value):
    """2.0 -> 2, so whole numbers are sent without a fraction."""
    if isinstance(value, float) and value == int(value) and abs(value) < 2 ** 53:
        return int(value)
    return value


def validate_ack(body, expected):
    """Check a 200 answer. Returns (ok, problem, ack); the counts must add
    up to the records sent."""
    if not body:
        return False, "empty response body", None
    try:
        ack = json.loads(body)
    except ValueError as e:
        return False, "invalid JSON response: {0}".format(e), None
    if not isinstance(ack, dict) or ack.get("ok") is not True:
        return False, "response ok was not true", None
    total = 0
    for key in ("accepted", "duplicates"):
        n = ack.get(key, 0)
        if isinstance(n, bool) or not isinstance(n, int) or n < 0:
            return False, "response {0} was not a count".format(key), None
        total += n
    rejected = ack.get("rejected") or []
    if not isinstance(rejected, list):
        return False, "response rejected was not a list", None
    total += len(rejected)
    if total != expected:
        return False, "response counts add up to {0}, sent {1}".format(total, expected), None
    return True, "", ack


def problem_text(body) -> str:
    """The code and detail of an RFC 9457 problem, or the start of the body."""
    try:
        p = json.loads(body)
        if isinstance(p, dict):
            return "{0} {1}".format(p.get("code", ""), p.get("detail", "")).strip()[:200]
    except ValueError:
        pass
    return str(body)[:200]


def _retry_after(error) -> float:
    try:
        return max(0.0, min(float(error.headers.get("Retry-After")), MAX_BACKOFF_SECONDS))
    except Exception:
        return 0.0


def parse_name_types(value) -> dict:
    """{"Podium": "pc"} or "Podium=pc; Ask Desk=help" -> {"podium": "pc", ...}."""
    if isinstance(value, dict):
        pairs = list(value.items())
    else:
        pairs = []
        for part in str(value or "").split(";"):
            if part.strip():
                name, _, kind = part.partition("=")
                pairs.append((name, kind))
    out = {}
    for name, kind in pairs:
        name, word = str(name).strip(), make_id(kind)
        if not name or not word:
            raise ValueError("name_types entry {0!r} is not Name=type".format("{0}={1}".format(name, kind)[:40]))
        if word not in DEVICE_TYPES and word not in SOURCE_TYPES and word not in ROLES:
            raise ValueError("name_types: {0!r} is not a device type, source type or control role".format(kind))
        out[name.lower()] = word
    return out


def _merge_subjects(subjects, entries) -> None:
    """Add copies of entries to a manifest's subject list, replacing any
    entry with the same ID in place."""
    where = dict((s["id"], i) for i, s in enumerate(subjects))
    for e in entries:
        if e["id"] in where:
            subjects[where[e["id"]]] = dict(e)
        else:
            where[e["id"]] = len(subjects)
            subjects.append(dict(e))


_run_counter = [0]


def new_run_id() -> str:
    """A new run ID: a random UUID, or, where the uuid module is missing, 32
    hex digits from the start time in microseconds and values that differ
    between starts (a run only has to be unique for its client)."""
    if uuid is not None:
        return str(uuid.uuid4())
    _run_counter[0] += 1
    micros = int(time.time() * 1000000)
    spread = (id(object()) * 2654435761 + int(time.monotonic() * 1000000) + _run_counter[0]) & (2 ** 64 - 1)
    return "{0:016x}{1:016x}".format(micros & (2 ** 64 - 1), spread)


class MockLogger:
    def __call__(self, message: Any, level: str = "info") -> None:
        print("{}: {}".format(level.upper(), message))


# ----------------------------------------------------------------- subjects

class Registry:
    """Subjects of this run, by ID and by kind and name. One name can name
    two kinds of thing (a camera that is also a source), so names are looked
    up per kind."""

    def __init__(self):
        self.entries = {}
        self.order = []
        self.by_name = {}

    def find(self, name, kind=None):
        """ID for a name of this kind, or of any kind when kind is None."""
        key = str(name).lower()
        if kind is not None:
            return self.by_name.get((kind, key))
        for sid in self.order:
            if self.entries[sid]["label"].lower() == key:
                return sid
        return None

    def declare(self, name, kind, fields=None):
        """Returns (id, new entry or None, note). A known name keeps its ID."""
        problem = label_problem(name)
        if problem:
            return None, None, "name {0!r} {1}".format(str(name)[:40], problem)
        existing = self.find(name, kind)
        if existing is not None:
            return existing, None, ""
        if len(self.order) >= MAX_MANIFEST_SUBJECTS:
            return None, None, "more than {0} subjects".format(MAX_MANIFEST_SUBJECTS)
        base = make_id(name)
        if not base:
            return None, None, "name {0!r} gives no usable ID".format(str(name)[:40])
        sid = base
        n = 2
        while sid in self.entries:
            suffix = "-{0}".format(n)
            sid = base[:ID_MAX - len(suffix)] + suffix
            n += 1
        entry = {"id": sid, "kind": kind, "label": name}
        if fields:
            entry.update(fields)
        self.entries[sid] = entry
        self.order.append(sid)
        self.by_name[(kind, name.lower())] = sid
        note = "" if sid == base else "name {0!r} has the same ID as another name; using {1}".format(name, sid)
        return sid, entry, note

    def subjects(self):
        return [dict(self.entries[s]) for s in self.order]


# ------------------------------------------------------------------- client

class Metrics:
    """Queues records and sends them in batches under ingest contract v2.

    Every call returns True when a record was queued (or nothing needed
    sending, such as a state that repeats the last value) and False when the
    call was invalid; the reason is logged as an error. Calls never raise
    and never wait for the network: sends run on a background thread and
    timers are threading.Timer daemons. close() stops them.
    """

    __version__ = __version__

    def __init__(
        self,
        logger: Optional[Callable[..., None]],
        processor_name: str,
        uri: str,
        bearer_token: str,
        program_name: str = "Control program",
        program_version=None,
        program_config=None,
        room_label=None,
        building=None,
        name_types=None,
        batch_size: int = 25,
        flush_interval: float = 5,
        status_interval: int = 60,
        max_cache_size: int = 500,
        request_timeout: float = 10.0,
        agent: str = AGENT,
    ) -> None:
        self.logger = logger or MockLogger()
        self.processor_name = processor_name
        self.uri = uri
        self.bearer_token = bearer_token
        self.batch_size = batch_size
        self.flush_interval = flush_interval
        self.status_interval = status_interval
        self.max_cache_size = max_cache_size
        self.request_timeout = request_timeout
        self.agent = agent
        self.name_types = parse_name_types(name_types)
        self._validate_settings(program_name, room_label)

        self.run = new_run_id()
        self._lock = threading.RLock()
        self.registry = Registry()
        self.queue = []          # records; those already sent once keep their "seq"
        self.next_seq = 1
        self.states = {}         # subject -> {attr: value}, for repeats and the status
        self._measures = {}      # (subject, name) -> (value, time)
        self.dropped = 0
        self._status_due = True
        self._flush_scheduled = False
        self._flush_timer = None
        self._flush_generation = 0  # a timer whose generation is old does nothing
        self._status_timer = None
        self._closed = False
        self._sending = False
        self.failures = 0
        self._first_failure_time = None
        self._dropped_while_failing = False
        self._not_before = 0.0  # time.time() before which automatic sends wait
        self.last_error = ""
        self._status_size_logged = False

        sid, _, _ = self.registry.declare(MAIN_OUTPUT_LABEL, "output", {"main": True})
        self.main_output = sid
        manifest = {"type": "manifest", "at": utc_stamp(), "program": {"name": program_name},
                    "room": {"label": room_label or processor_name}, "subjects": self.registry.subjects()}
        if program_version:
            manifest["program"]["version"] = str(program_version)
        if program_config:
            manifest["program"]["config"] = str(program_config)
        if building:
            manifest["room"]["building"] = str(building)
        # The run's first manifest waits in the queue until the first send,
        # so subjects declared before then join it.
        self._manifest = manifest
        self.queue.append(manifest)

        self._log(
            "Sending to {0} as {1}, run {2}. Records wait in memory and are lost on restart; "
            "status every {3}s, flush every {4}s.".format(uri, processor_name, self.run, status_interval,
                                                          flush_interval), "info")
        self._schedule_flush()
        self._schedule_status()

    # ------------------------------------------------------------ settings

    def _validate_settings(self, program_name, room_label) -> None:
        client = self.processor_name
        if not isinstance(client, str) or not 1 <= len(client) <= 64 or any(
                not (c.isalnum() and ord(c) < 128) and c not in "._-" for c in client):
            raise ValueError("processor_name must be 1 to 64 letters, digits, dots, dashes or underscores")
        if client.upper().startswith("AVSM-"):
            raise ValueError("processor names starting with AVSM- are reserved for the server")
        if not str(self.uri).lower().startswith(("https://", "http://")):
            raise ValueError("uri must start with https:// or http://")
        if not self.bearer_token:
            raise ValueError("bearer_token can not be empty")
        if self.bearer_token == PLACEHOLDER_TOKEN:
            raise ValueError("bearer_token is still the example token; use the token from the server")
        if label_problem(program_name):
            raise ValueError("program_name " + label_problem(program_name))
        if room_label is not None and label_problem(room_label):
            raise ValueError("room_label " + label_problem(room_label))
        if isinstance(self.batch_size, bool) or not isinstance(self.batch_size, int) or \
                not 1 <= self.batch_size <= MAX_BATCH_SIZE:
            raise ValueError("batch_size must be 1 to {0}".format(MAX_BATCH_SIZE))
        if not _is_number(self.flush_interval) or not 0 < self.flush_interval <= 3600:
            raise ValueError("flush_interval must be more than 0 and at most 3600 seconds")
        if isinstance(self.status_interval, bool) or not isinstance(self.status_interval, int) or \
                not 10 <= self.status_interval <= 3600:
            raise ValueError("status_interval must be a whole number of seconds from 10 to 3600")
        if isinstance(self.max_cache_size, bool) or not isinstance(self.max_cache_size, int) or \
                self.max_cache_size < self.batch_size:
            raise ValueError("max_cache_size must be a whole number of at least batch_size")
        if not _is_number(self.request_timeout) or self.request_timeout <= 0:
            raise ValueError("request_timeout must be greater than 0")

    def _log(self, message, level="info") -> None:
        # A logger may take (message, level) or just a message. A logging
        # failure must not interrupt queueing or delivery.
        try:
            self.logger(str(message), level)
        except TypeError:
            try:
                self.logger("{0}: {1}".format(level.upper(), message))
            except Exception:
                pass
        except Exception:
            pass

    def _invalid(self, why) -> bool:
        self._log("Not sent: " + why, "error")
        return False

    # ------------------------------------------------------------ subjects

    def _type_fields(self, name, kind, fallback=""):
        """The type or role for a new subject: from name_types if it suits
        this kind, else guessed from the name, else fallback."""
        allowed = {"device": DEVICE_TYPES, "source": SOURCE_TYPES, "control": ROLES}.get(kind)
        if allowed is None:
            return None
        chosen = self.name_types.get(name.lower(), "")
        if chosen not in allowed:
            chosen = guess_type(name, kind) or fallback
        if kind == "control":
            return {"role": chosen} if chosen else None
        return {"type": chosen or "other"}

    def _add_subjects(self, entries) -> None:
        """Put new subjects in the run's first manifest while it waits, or
        in a partial manifest. A subject already in the waiting manifest is
        replaced, because the server rejects a manifest that lists an ID
        twice."""
        with self._lock:
            if "seq" not in self._manifest:
                _merge_subjects(self._manifest["subjects"], entries)
                return
            for queued in reversed(self.queue):
                if queued.get("type") == "manifest" and queued.get("partial") and "seq" not in queued:
                    _merge_subjects(queued["subjects"], entries)
                    return
                break
            self.queue.append({"type": "manifest", "at": utc_stamp(), "partial": True,
                               "subjects": [dict(e) for e in entries]})
        self._queued()

    def _subject(self, name, kind, fields=None, fallback=""):
        """ID for a name, declaring it when new; None after logging why not.
        A new device, source or control without a type or role in fields
        gets one from name_types or the name, else fallback."""
        if not isinstance(name, str):
            self._invalid("a {0} name must be text".format(kind))
            return None
        name = name.strip()
        fields = dict(fields or {})
        if "type" not in fields and "role" not in fields:
            typed = self._type_fields(name, kind, fallback)
            if typed:
                fields.update(typed)
        with self._lock:
            sid, entry, note = self.registry.declare(name, kind, fields)
        if sid is None:
            self._invalid(note)
            return None
        if note:
            self._log(note, "warning")
        if entry is not None:
            self._add_subjects([entry])
        return sid

    def declare(self, name, kind, type_or_role=None, main=False) -> bool:
        """Declare a subject so it is in the manifest before it is used.
        kind: device, output, source, audio, panel, control or sensor.
        type_or_role: a device or source type, "occupancy" for a sensor, or
        help, navigation or repeat for a control; other text is sent as an
        x- type. main=True makes an output the room's main output."""
        if kind not in KINDS:
            return self._invalid("kind must be one of " + ", ".join(KINDS))
        if not isinstance(name, str) or not name.strip():
            return self._invalid("a {0} name must be text".format(kind))
        if name.strip().lower() == "room":
            return self._invalid("the room is always declared")
        fields = {}
        if type_or_role is not None:
            word = make_id(type_or_role)
            if not word:
                return self._invalid("type {0!r} gives no usable ID".format(str(type_or_role)[:40]))
            if kind == "control":
                if word not in ROLES:
                    return self._invalid("a control role must be help, navigation or repeat")
                fields["role"] = word
            elif kind in ("device", "source", "sensor"):
                allowed = {"device": DEVICE_TYPES, "source": SOURCE_TYPES, "sensor": SENSOR_TYPES}[kind]
                fields["type"] = word if word in allowed or word.startswith("x-") else \
                    ("x-" + word)[:ID_MAX].strip("-")
            else:
                return self._invalid("only devices, sources, sensors and controls have a type or role")
        if main and kind != "output":
            return self._invalid("only an output can be the main output")
        name = name.strip()
        with self._lock:
            known = self.registry.find(name, kind)
        if known is not None:
            if main and known != self.main_output:
                self._set_main(known)
            return True
        if kind == "sensor" and not fields:
            fields = {"type": "occupancy"}
        sid = self._subject(name, kind, fields)
        if sid is None:
            return False
        if main:
            self._set_main(sid)
        return True

    def _set_main(self, sid) -> None:
        """Make sid the main output; the previous one stops being main."""
        with self._lock:
            old = self.main_output
            self.main_output = sid
            changed = []
            for s, main in ((old, False), (sid, True)):
                entry = self.registry.entries.get(s)
                if entry is None:
                    continue
                if main:
                    entry["main"] = True
                else:
                    entry.pop("main", None)
                changed.append(entry)
            first = "seq" not in self._manifest
            if first:
                # Not sent yet: the default Main Display goes if it is unused.
                entry = self.registry.entries.get(old)
                if entry is not None and entry["label"] == MAIN_OUTPUT_LABEL and old not in self.states:
                    del self.registry.entries[old]
                    self.registry.order.remove(old)
                    self.registry.by_name.pop(("output", MAIN_OUTPUT_LABEL.lower()), None)
                self._manifest["subjects"] = self.registry.subjects()
        if not first:
            self._add_subjects(changed)

    def _via(self, via, cause):
        """The ID for a via name, or None."""
        if via is None:
            return None
        if cause != "user":
            self._log("via is only sent with cause user; ignored", "warning")
            return None
        if not isinstance(via, str) or not via.strip():
            self._log("via must be a panel or control name; ignored", "warning")
            return None
        with self._lock:
            found = self.registry.find(via.strip())
        return found or self._subject(via, "panel")

    @staticmethod
    def _cause(cause):
        """(cause, problem)."""
        if cause is None:
            return None, ""
        c = str(cause).strip().lower()
        if c in CAUSES:
            return c, ""
        return None, "cause {0!r} is not one of {1}".format(str(cause)[:40], ", ".join(CAUSES))

    # ------------------------------------------------------------- states

    def _state(self, subject, attr, value, cause=None, via=None, db=None) -> bool:
        cause, problem = self._cause(cause)
        if problem:
            # The state is still worth sending; the cause is left out.
            self._log(problem + "; sent without a cause", "error")
        via_id = self._via(via, cause)
        with self._lock:
            known = self.states.setdefault(subject, {})
            if attr in known and known[attr] == value and type(known[attr]) is type(value):
                return True
            known[attr] = value
            record = {"type": "state", "at": utc_stamp(), "subject": subject, "attr": attr, "value": value}
            if cause:
                record["cause"] = cause
            if via_id:
                record["via"] = via_id
            if db is not None:
                record["db"] = db
            if attr == "level":
                # Only the newest level per subject waits in the queue.
                self.queue = [r for r in self.queue if "seq" in r or not (
                    r.get("type") == "state" and r.get("attr") == "level" and r.get("subject") == subject)]
            self.queue.append(record)
        self._queued()
        return True

    def power(self, name, value, cause=None, via=None) -> bool:
        """The room's or a device's power: off, warming, on or cooling
        (True and False mean on and off). name "room" is the room."""
        if isinstance(value, bool):
            value = "on" if value else "off"
        v = str(value).strip().lower()
        if v not in POWER_VALUES:
            return self._invalid("power must be off, warming, on or cooling")
        if isinstance(name, str) and name.strip().lower() == "room":
            return self._state("room", "power", v, cause, via)
        sid = self._subject(name, "device")
        return sid is not None and self._state(sid, "power", v, cause, via)

    def connection(self, name, connected) -> bool:
        """Whether the program can communicate with a device or panel."""
        if not isinstance(connected, bool):
            return self._invalid("connected must be True or False")
        with self._lock:
            sid = self.registry.find(name, "panel") if isinstance(name, str) else None
        sid = sid or self._subject(name, "device")
        return sid is not None and self._state(sid, "comms", "online" if connected else "offline")

    def source(self, source, output=None, cause=None, via=None) -> bool:
        """The source an output shows; None or "none" for no source. output
        left out is the main output."""
        if output is None:
            out = self.main_output
        else:
            out = self._subject(output, "output")
            if out is None:
                return False
        if source is None or (isinstance(source, str) and source.strip().lower() == "none"):
            value = "none"
        else:
            value = self._subject(source, "source")
            if value is None:
                return False
        return self._state(out, "source", value, cause, via)

    def mute(self, name, on, cause=None, via=None) -> bool:
        """An audio channel's mute, or a device's (a microphone)."""
        if not isinstance(on, bool):
            return self._invalid("mute must be True or False")
        with self._lock:
            sid = self.registry.find(name, "device") if isinstance(name, str) else None
        sid = sid or self._subject(name, "audio")
        return sid is not None and self._state(sid, "mute", on, cause, via)

    def level(self, name, value, db=None, cause=None, via=None) -> bool:
        """An audio channel's level from 0 to 100, with the device's own
        level in dB when known."""
        if not _is_number(value) or not 0 <= value <= 100:
            return self._invalid("level must be a number from 0 to 100")
        if db is not None and not _is_number(db):
            return self._invalid("db must be a number")
        sid = self._subject(name, "audio")
        if sid is None:
            return False
        value = _tidy_number(round(value, 1))
        return self._state(sid, "level", value, cause, via, None if db is None else _tidy_number(db))

    def page(self, page, panel=None) -> bool:
        """The page or popup a panel shows. panel left out is "Touch Panel"."""
        pid = make_id(page) if isinstance(page, str) else ""
        if not pid:
            return self._invalid("page name gives no usable ID")
        sid = self._subject(DEFAULT_PANEL_LABEL if panel is None else panel, "panel")
        return sid is not None and self._state(sid, "page", pid)

    def occupancy(self, occupied, sensor=None) -> bool:
        """True or "occupied", False or "vacant". sensor left out is the room."""
        if isinstance(occupied, bool):
            v = "occupied" if occupied else "vacant"
        else:
            v = str(occupied).strip().lower()
        if v not in ("occupied", "vacant"):
            return self._invalid("occupancy must be occupied or vacant")
        if sensor is None or (isinstance(sensor, str) and sensor.strip().lower() == "room"):
            return self._state("room", "occupancy", v)
        sid = self._subject(sensor, "sensor", {"type": "occupancy"})
        return sid is not None and self._state(sid, "occupancy", v)

    def sharing(self, source, active) -> bool:
        """Whether a wireless presentation source is receiving a share."""
        if not isinstance(active, bool):
            return self._invalid("sharing must be True or False")
        sid = self._subject(source, "source", fallback="wireless")
        return sid is not None and self._state(sid, "sharing", active)

    def fault(self, device, code=None) -> bool:
        """The fault code a device reports; None or "none" when it has none."""
        if code is None or (isinstance(code, str) and code.strip().lower() == "none"):
            code = "none"
        elif not isinstance(code, str) or label_problem(code.strip()):
            return self._invalid("a fault code must be text of 1 to 64 characters")
        sid = self._subject(device, "device")
        return sid is not None and self._state(sid, "fault", code.strip())

    def state(self, name, attr, value, cause=None, via=None) -> bool:
        """Any other state, as an x- attribute ("Lift" -> x-lift). value is
        text of up to 64 characters, a number or True/False."""
        if isinstance(attr, str) and make_id(attr) in STANDARD_ATTRIBUTES:
            return self._invalid("use {0}() for the {0} attribute".format(make_id(attr)))
        x = _x_name(attr) if isinstance(attr, str) else ""
        if not x:
            return self._invalid("attribute name gives no usable ID")
        if isinstance(value, str):
            if label_problem(value):
                return self._invalid("a state value " + label_problem(value))
        elif not isinstance(value, bool) and not _is_number(value):
            return self._invalid("a state value must be text, a number or True/False")
        sid = self._any_subject(name)
        return sid is not None and self._state(sid, x, _tidy_number(value), cause, via)

    def _any_subject(self, name):
        if name is None or (isinstance(name, str) and name.strip().lower() == "room"):
            return "room"
        with self._lock:
            found = self.registry.find(name.strip()) if isinstance(name, str) else None
        return found or self._subject(name, "device")

    # ---------------------------------------------------- events, measures

    def _event(self, subject, event, value=None) -> bool:
        record = {"type": "event", "at": utc_stamp(), "subject": subject, "event": event}
        if value is not None:
            record["value"] = value
        with self._lock:
            self.queue.append(record)
        self._queued()
        return True

    def _control_event(self, control, event) -> bool:
        sid = self._subject(control, "control")
        return sid is not None and self._event(sid, event)

    def press(self, control) -> bool:
        """A control was pressed: one use of it."""
        return self._control_event(control, "pressed")

    def hold(self, control) -> bool:
        """A control was held past the program's hold time."""
        return self._control_event(control, "held")

    def release(self, control) -> bool:
        """A control was released. Most programs do not need it."""
        return self._control_event(control, "released")

    def event(self, name, event, value=None) -> bool:
        """Any other event, as an x- event ("Lift Stuck" -> x-lift-stuck),
        with an optional text (up to 64 characters), number or True/False."""
        x = _x_name(event) if isinstance(event, str) else ""
        if not x:
            return self._invalid("event name gives no usable ID")
        if value is not None:
            if isinstance(value, str):
                if label_problem(value):
                    return self._invalid("an event value " + label_problem(value))
            elif not isinstance(value, bool) and not _is_number(value):
                return self._invalid("an event value must be text, a number or True/False")
        sid = self._any_subject(name)
        return sid is not None and self._event(sid, x, _tidy_number(value))

    def measure(self, device, name, value) -> bool:
        """A device's reading: lamp_hours, laser_hours, filter_hours,
        power_hours, temperature_c, or any other name as an x- measure. The
        same value is sent at most once an hour."""
        if not isinstance(name, str):
            return self._invalid("a measure name must be text")
        key = "_".join(name.strip().lower().replace("-", " ").split())
        measure = key if key in MEASURES else _x_name(name)
        if not measure:
            return self._invalid("measure name gives no usable ID")
        if not _is_number(value):
            return self._invalid("a measure value must be a finite number")
        sid = self._subject(device, "device")
        if sid is None:
            return False
        value = _tidy_number(value)
        with self._lock:
            last = self._measures.get((sid, measure))
            if last is not None and last[0] == value and time.time() - last[1] < MEASURE_REPEAT_SECONDS:
                return True
            self._measures[(sid, measure)] = (value, time.time())
            self.queue.append({"type": "measure", "at": utc_stamp(), "subject": sid, "name": measure,
                               "value": value})
        self._queued()
        return True

    # -------------------------------------------------------------- queue

    @property
    def delivery_status(self) -> str:
        """OK, Retrying (sends are failing) or Dropping (records were
        discarded while sends were failing)."""
        if self._first_failure_time is None:
            return STATUS_OK
        return STATUS_DROPPING if self._dropped_while_failing else STATUS_RETRYING

    def _queued(self) -> None:
        with self._lock:
            self._trim()
            full = len(self.queue) >= self.batch_size
        if full:
            self._flush(False)
        else:
            self._schedule_flush()

    def _trim(self) -> None:
        """Discard the oldest records other than manifests above
        max_cache_size. Call with the lock held."""
        excess = len(self.queue) - self.max_cache_size
        if excess <= 0:
            return
        kept = []
        for r in self.queue:
            if excess > 0 and r.get("type") != "manifest":
                excess -= 1
                self.dropped += 1
                continue
            kept.append(r)
        self.queue = kept
        if self._first_failure_time is not None:
            self._dropped_while_failing = True
        self._log("Queue full: discarded the oldest records; {0} discarded in this run.".format(self.dropped),
                  "warning")

    @staticmethod
    def _start_timer(delay, callback):
        timer = threading.Timer(delay, callback)
        timer.daemon = True
        timer.start()
        return timer

    def _schedule_flush(self, delay=None, replace=False) -> None:
        """Flush after delay (flush_interval by default). A flush already
        waiting is kept, unless replace is True."""
        old = None
        with self._lock:
            if self._closed or (self._flush_scheduled and not replace):
                return
            old = self._flush_timer
            self._flush_generation += 1
            generation = self._flush_generation
            self._flush_scheduled = True

            def delayed():
                with self._lock:
                    if generation != self._flush_generation:
                        return  # replaced or closed
                    self._flush_scheduled = False
                    self._flush_timer = None
                self._flush(False)

            try:
                self._flush_timer = self._start_timer(
                    self.flush_interval if delay is None else max(delay, 0.01), delayed)
            except Exception as e:
                self._flush_scheduled = False
                self._flush_timer = None
                self._log("Could not schedule a flush: {0}".format(e), "error")
        if old is not None:
            old.cancel()

    def _schedule_status(self) -> None:
        def tick():
            try:
                self.status_tick()
            finally:
                self._schedule_status()

        with self._lock:
            if self._closed:
                return
            try:
                self._status_timer = self._start_timer(self.status_interval, tick)
            except Exception as e:
                self._status_timer = None
                self._log("Could not schedule the status: {0}".format(e), "error")

    def close(self) -> None:
        """Stop the flush and status timers. Nothing more is sent; a send
        already running is allowed to finish."""
        with self._lock:
            self._closed = True
            self._flush_generation += 1
            self._flush_scheduled = False
            timers = (self._flush_timer, self._status_timer)
            self._flush_timer = self._status_timer = None
        for timer in timers:
            if timer is not None:
                timer.cancel()

    def status_tick(self) -> None:
        """The status timer: the next batch carries a status, even with no
        records. Runs by itself every status_interval seconds."""
        with self._lock:
            self._status_due = True
        self._flush(False)

    def status_snapshot(self) -> dict:
        with self._lock:
            status = {"interval_s": self.status_interval, "dropped": self.dropped, "queued": len(self.queue),
                      "states": dict((s, dict(a)) for s, a in self.states.items() if a)}
        if len(_dumps(status)) > MAX_STATUS_BYTES and not self._status_size_logged:
            self._status_size_logged = True
            self._log("The status is larger than {0} bytes, so the server will ignore it. Its records are "
                      "still sent.".format(MAX_STATUS_BYTES), "warning")
        return status

    def _take_batch(self):
        """Move the next records into a batch and number them. Call with the
        lock held."""
        records = []
        size = 400
        while self.queue and len(records) < self.batch_size:
            r = self.queue[0]
            n = len(_dumps(r)) + 30
            if records and size + n > BODY_BUDGET:
                break
            if "seq" not in r:
                r["seq"] = self.next_seq
                self.next_seq += 1
            records.append(self.queue.pop(0))
            size += n
        return records

    def flush(self) -> None:
        """Send the next batch now, even while waiting to retry. Sends also
        happen by themselves after flush_interval, when batch_size records
        are waiting and when a status is due."""
        self._flush(True)

    def _flush(self, now) -> None:
        """Send the next batch. Unless now is True, wait while a failed send
        backs off or the server asked to wait (429 Retry-After)."""
        with self._lock:
            if self._closed:
                return
            if self._sending:
                self._schedule_flush()
                return
            wait = self._not_before - time.time()
            if not now and wait > 0:
                self._schedule_flush(wait, replace=True)
                return
            records = self._take_batch()
            with_status = self._status_due
            if not records and not with_status:
                return
            self._sending = True
            self._status_due = False

        try:
            sender = threading.Thread(target=self._send, args=(records, with_status))
            sender.daemon = True
            sender.start()
        except Exception as e:
            self._log("Could not start a send: {0}. Requeueing {1} records.".format(e, len(records)), "error")
            with self._lock:
                self._sending = False
                self.queue[:0] = records
                self._status_due = self._status_due or with_status
            self._schedule_flush()

    def _send(self, records, with_status) -> None:
        retry_in = None
        try:
            retry_in = self._deliver(records, with_status)
        finally:
            with self._lock:
                self._sending = False
                more = bool(self.queue)
            if retry_in is not None:
                with self._lock:
                    self._not_before = time.time() + retry_in
                self._schedule_flush(retry_in)
            elif more:
                self._schedule_flush()

    def build_body(self, records, with_status) -> bytes:
        body = {"v": CONTRACT_VERSION, "client": self.processor_name, "run": self.run, "sent_at": utc_stamp(),
                "agent": self.agent, "records": records}
        if with_status:
            body["status"] = self.status_snapshot()
        return _dumps(body).encode("utf-8")

    def _deliver(self, records, with_status):
        """Send one batch. Returns a retry delay in seconds, or None."""
        req = urllib.request.Request(self.uri, data=self.build_body(records, with_status), method="POST",
                                     headers={"Content-Type": "application/json",
                                              "Authorization": "Bearer " + self.bearer_token})
        try:
            with urllib.request.urlopen(req, timeout=self.request_timeout) as response:
                text = response.read().decode("utf-8", "replace")
            ok, problem, ack = validate_ack(text, len(records))
            if ok:
                self._delivered(records)
                self._report(ack)
                return None
            self._log("Server acknowledgement was not valid: {0}. Will retry {1} records.".format(
                problem, len(records)), "error")
            self.last_error = ("Bad acknowledgement: " + problem)[:256]
            return self._failed(records, with_status)
        except urllib.error.HTTPError as e:
            code, detail = e.code, ""
            try:
                detail = problem_text(e.read().decode("utf-8", "replace"))
            except Exception:
                pass
            try:
                e.close()
            except Exception:
                pass
            if code == 429:
                self._log("Server rate limited the request (429). Will retry {0} records.".format(len(records)),
                          "warning")
                self.last_error = "HTTP 429 rate limited"
                return max(self._failed(records, with_status), _retry_after(e))
            if 400 <= code < 500:
                self._log("Server refused the batch: HTTP {0} {1}. Dropping {2} records.".format(
                    code, detail, len(records)), "error")
                self.last_error = "HTTP {0} {1}; {2} records dropped".format(code, detail, len(records))[:256]
                return None
            self._log("Server error {0}. Will retry {1} records.".format(code, len(records)), "error")
            self.last_error = "HTTP {0}".format(code)
            return self._failed(records, with_status)
        except urllib.error.URLError as e:
            self._log("Network request failed: {0}. Will retry {1} records.".format(e.reason, len(records)),
                      "error")
            self.last_error = "Network: {0}".format(e.reason)[:256]
            return self._failed(records, with_status)
        except Exception as e:
            self._log("Send failed: {0!r}. Will retry {1} records.".format(e, len(records)), "error")
            self.last_error = "Send failed: {0!r}".format(e)[:256]
            return self._failed(records, with_status)

    def _report(self, ack) -> None:
        """Log rejected records and warnings from a 200 answer. Warnings are
        never failures."""
        for item in ack.get("rejected") or []:
            self._log("Server rejected record seq {0}: {1} {2}".format(
                item.get("seq"), item.get("code"), item.get("detail", "")), "error")
        for item in ack.get("warnings") or []:
            if not isinstance(item, dict):
                continue
            self._log("Server warning{0}: {1} {2}".format(
                " for seq {0}".format(item["seq"]) if "seq" in item else "", item.get("code"),
                item.get("detail", "")), "warning")
        if ack.get("rejected"):
            self.last_error = "{0} records rejected; first: {1}".format(
                len(ack["rejected"]), ack["rejected"][0].get("code"))[:256]

    def _delivered(self, records) -> None:
        with self._lock:
            self._not_before = 0.0
            if self._first_failure_time is not None:
                self._log("Delivery recovered after {0:.1f}s and {1} failed attempts.".format(
                    time.time() - self._first_failure_time, self.failures), "info")
            self.failures = 0
            self._first_failure_time = None
            self._dropped_while_failing = False
            self.last_error = ""
        self._log("Delivered {0} records; {1} queued.".format(len(records), len(self.queue)), "debug")

    def _failed(self, records, with_status) -> float:
        """Put a failed batch back in front, keeping its numbers. Returns the
        backoff delay."""
        with self._lock:
            if self._first_failure_time is None:
                self._first_failure_time = time.time()
            self.failures += 1
            self.queue[:0] = records
            self._status_due = self._status_due or with_status
            self._trim()
            delay = min(self.flush_interval * (2 ** min(self.failures - 1, 10)), MAX_BACKOFF_SECONDS)
        self._log("Requeued {0} records; {1} queued; retry in {2:.0f}s.".format(
            len(records), len(self.queue), delay), "warning")
        return delay


if __name__ == "__main__":
    # A short run against a real server from a workstation.
    uri = "<your_uri>"  # https://<server>/v2/ingest
    bearer = "<your_bearer_token>"

    test = Metrics(MockLogger(), "TEST-PC", uri, bearer, program_name="Workstation test", flush_interval=2)
    test.power("room", "on", cause="user")
    test.source("Lectern PC", cause="user")
    test.power("Projector 1", "on")
    test.press("Help")
    test.status_tick()
    print("Waiting for the batch to be sent...")
    time.sleep(5)
    print("Done. Delivery status: {0}; last error: {1}".format(test.delivery_status, test.last_error or "none"))
    test.close()
