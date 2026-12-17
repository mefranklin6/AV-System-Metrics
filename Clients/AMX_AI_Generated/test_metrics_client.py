"""Offline checks of the contract v2 client; no hardware or server needed."""

import json
import unittest
import urllib.error
from unittest.mock import MagicMock, patch

import metrics_client
from metrics_client import Metrics, make_id, guess_type, label_problem, validate_ack


def ack(accepted, duplicates=0, rejected=None, warnings=None):
    body = {"ok": True, "accepted": accepted, "duplicates": duplicates, "rejected": rejected or []}
    if warnings is not None:
        body["warnings"] = warnings
    return json.dumps(body).encode()


class ClientTest(unittest.TestCase):
    """Runs timer callbacks only when the test says so; sends run at once."""

    def setUp(self):
        self.logs = []
        self.scheduled = []
        self.timers = []
        self.bodies = []
        test = self

        class FakeTimer:
            def __init__(self, interval, function):
                self.interval, self.function = interval, function
                self.cancelled = False
                self.daemon = False

            def start(self):
                test.scheduled.append((self.interval, self.function))
                test.timers.append(self)

            def cancel(self):
                self.cancelled = True

        class FakeThread:
            def __init__(self, target, args=()):
                self.target, self.args = target, args
                self.daemon = False

            def start(self):
                self.target(*self.args)

        for name, fake in (("Timer", FakeTimer), ("Thread", FakeThread)):
            p = patch.object(metrics_client.threading, name, fake)
            p.start()
            self.addCleanup(p.stop)
        self.answers = []
        p = patch.object(metrics_client.urllib.request, "urlopen", side_effect=self._urlopen)
        p.start()
        self.addCleanup(p.stop)

    def _urlopen(self, req, timeout):
        self.bodies.append(json.loads(req.data.decode()))
        self.requests = getattr(self, "requests", []) + [req]
        answer = self.answers.pop(0) if self.answers else None
        if isinstance(answer, Exception):
            raise answer
        if answer is None:
            answer = ack(len(self.bodies[-1]["records"]))
        response = MagicMock()
        response.__enter__.return_value.read.return_value = answer
        return response

    def client(self, **options):
        options.setdefault("program_name", "Standard Classroom")
        m = Metrics(lambda message, level: self.logs.append((message, level)),
                    "SCI-101", "https://metrics.example.edu/v2/ingest", "test-token", **options)
        self.addCleanup(m.close)
        return m

    def logged(self, text, level):
        return any(text in message and severity == level for message, severity in self.logs)

    def records(self):
        return [r for body in self.bodies for r in body["records"]]

    def states(self):
        return [(r["subject"], r["attr"], r["value"]) for r in self.records() if r["type"] == "state"]


class HelperTests(unittest.TestCase):
    def test_ids_from_names(self):
        self.assertEqual(make_id("Projector 1"), "projector-1")
        self.assertEqual(make_id("  Lectern PC "), "lectern-pc")
        self.assertEqual(make_id("Doc_Cam / USB-C"), "doc-cam-usb-c")
        self.assertEqual(make_id("Room"), "")
        self.assertEqual(make_id("!!!"), "")
        self.assertEqual(len(make_id("a" * 80)), 64)
        self.assertEqual(make_id("a" * 63 + " b"), "a" * 63)

    def test_labels(self):
        self.assertEqual(label_problem("Projector 1"), "")
        self.assertIn("empty", label_problem(""))
        self.assertIn("64", label_problem("x" * 65))
        self.assertIn("control", label_problem("a\tb"))

    def test_type_guesses_use_whole_words(self):
        self.assertEqual(guess_type("Projector 1", "device"), "projector")
        self.assertEqual(guess_type("Lectern Mic 2", "device"), "microphone")
        self.assertEqual(guess_type("Lectern PC", "source"), "pc")
        self.assertEqual(guess_type("Doc Cam", "source"), "doc-cam")
        self.assertEqual(guess_type("Doctor", "source"), "")
        self.assertEqual(guess_type("Help", "control"), "help")
        self.assertEqual(guess_type("Volume Up", "control"), "repeat")
        self.assertEqual(guess_type("Projector", "control"), "")

    def test_ack_counts_must_add_up(self):
        self.assertTrue(validate_ack(ack(2, 1, [{"seq": 3}]), 4)[0])
        self.assertFalse(validate_ack(ack(2), 3)[0])
        self.assertFalse(validate_ack(b'{"ok": true, "count": 2}', 2)[0])
        self.assertFalse(validate_ack(b"", 0)[0])
        self.assertFalse(validate_ack(b'{"ok": true, "accepted": true}', 1)[0])

    def test_name_types(self):
        self.assertEqual(metrics_client.parse_name_types("Podium=pc; Ask Desk = help"),
                         {"podium": "pc", "ask desk": "help"})
        self.assertEqual(metrics_client.parse_name_types({"Wall": "Display"}), {"wall": "display"})
        with self.assertRaises(ValueError):
            metrics_client.parse_name_types("Podium=toaster")
        with self.assertRaises(ValueError):
            metrics_client.parse_name_types("Podium")


class SettingsTests(ClientTest):
    def test_settings_are_checked(self):
        for options, client, token in [
            ({}, "SCI 101", "t"), ({}, "AVSM-X", "t"), ({}, "SCI-101", ""),
            ({}, "SCI-101", metrics_client.PLACEHOLDER_TOKEN), ({"batch_size": 51}, "SCI-101", "t"),
            ({"status_interval": 5}, "SCI-101", "t"), ({"status_interval": 60.5}, "SCI-101", "t"),
            ({"max_cache_size": 10}, "SCI-101", "t"), ({"program_name": ""}, "SCI-101", "t"),
        ]:
            with self.subTest(options=options, client=client):
                with self.assertRaises(ValueError):
                    Metrics(print, client, "https://x/v2/ingest", token, **options)
        with self.assertRaises(ValueError):
            Metrics(print, "SCI-101", "ftp://x", "t")

    def test_each_client_start_is_a_new_run(self):
        a, b = self.client(), self.client()
        self.assertNotEqual(a.run, b.run)
        self.assertEqual(len(a.run), 36)


class ManifestTests(ClientTest):
    def test_first_batch_has_the_manifest_with_declared_subjects_and_a_status(self):
        m = self.client(program_version="4.2.0", building="SCI")
        m.declare("Projector 1", "device")
        m.declare("Lectern PC", "source")
        m.declare("Help", "control")
        m.declare("Ceiling Sensor", "sensor")
        m.flush()
        body = self.bodies[0]
        self.assertEqual((body["v"], body["client"], body["run"]), ("2.0", "SCI-101", m.run))
        self.assertTrue(body["agent"].startswith("amx-python/3."))
        self.assertTrue(body["sent_at"].endswith("Z"))
        manifest = body["records"][0]
        self.assertEqual((manifest["seq"], manifest["type"]), (1, "manifest"))
        self.assertEqual(manifest["program"], {"name": "Standard Classroom", "version": "4.2.0"})
        self.assertEqual(manifest["room"], {"label": "SCI-101", "building": "SCI"})
        self.assertEqual(manifest["subjects"], [
            {"id": "main-display", "kind": "output", "label": "Main Display", "main": True},
            {"id": "projector-1", "kind": "device", "label": "Projector 1", "type": "projector"},
            {"id": "lectern-pc", "kind": "source", "label": "Lectern PC", "type": "pc"},
            {"id": "help", "kind": "control", "label": "Help", "role": "help"},
            {"id": "ceiling-sensor", "kind": "sensor", "label": "Ceiling Sensor", "type": "occupancy"},
        ])
        self.assertEqual(body["status"], {"interval_s": 60, "dropped": 0, "queued": 0, "states": {}})

    def test_names_used_later_are_declared_in_a_partial_manifest_first(self):
        m = self.client()
        m.flush()
        m.power("Projector 1", "on", cause="user")
        m.source("HDMI 1", cause="user")
        m.flush()
        records = self.bodies[1]["records"]
        # Each name is declared just before its first record.
        self.assertEqual([r["type"] for r in records], ["manifest", "state", "manifest", "state"])
        self.assertTrue(records[0]["partial"])
        self.assertEqual([[s["id"] for s in r["subjects"]] for r in records if r["type"] == "manifest"],
                         [["projector-1"], ["hdmi-1"]])
        self.assertEqual([r["seq"] for r in records], [2, 3, 4, 5])

    def test_names_used_together_share_one_partial_manifest(self):
        m = self.client()
        m.flush()
        m.declare("Projector 1", "device")
        m.declare("HDMI 1", "source")
        m.flush()
        records = self.bodies[1]["records"]
        self.assertEqual(len(records), 1)
        self.assertEqual([s["id"] for s in records[0]["subjects"]], ["projector-1", "hdmi-1"])

    def test_declared_types_and_name_types_beat_guesses(self):
        m = self.client(name_types="Podium=pc; Ask Desk=help")
        m.declare("Wall Projector", "device", "display")
        m.declare("Cart", "device", "lift")
        m.source("Podium")
        m.press("Ask Desk")
        m.flush()
        subjects = {s["id"]: s for s in self.bodies[0]["records"][0]["subjects"]}
        self.assertEqual(subjects["wall-projector"]["type"], "display")
        self.assertEqual(subjects["cart"]["type"], "x-lift")
        self.assertEqual(subjects["podium"]["type"], "pc")
        self.assertEqual(subjects["ask-desk"]["role"], "help")

    def test_unknown_names_get_type_other_and_controls_no_role(self):
        m = self.client()
        m.power("Thing", "on")
        m.press("Start")
        m.flush()
        subjects = {s["id"]: s for s in self.bodies[0]["records"][0]["subjects"]}
        self.assertEqual(subjects["thing"]["type"], "other")
        self.assertNotIn("role", subjects["start"])

    def test_same_id_names_get_a_number(self):
        m = self.client()
        m.power("Projector 1", "on")
        m.power("Projector-1", "on")
        m.flush()
        self.assertEqual([s["id"] for s in self.bodies[0]["records"][0]["subjects"]][1:],
                         ["projector-1", "projector-1-2"])
        self.assertTrue(self.logged("same ID", "warning"))

    def test_a_declared_main_output_replaces_main_display(self):
        m = self.client()
        m.declare("Front Screen", "output", main=True)
        m.source("Lectern PC")
        m.flush()
        records = self.bodies[0]["records"]
        outputs = [s for s in records[0]["subjects"] if s["kind"] == "output"]
        self.assertEqual(outputs, [{"id": "front-screen", "kind": "output", "label": "Front Screen", "main": True}])
        self.assertEqual(records[1]["subject"], "front-screen")

    def test_a_main_output_declared_after_the_first_send_updates_the_manifest(self):
        m = self.client()
        m.flush()
        m.declare("Front Screen", "output", main=True)
        m.flush()
        partial = self.bodies[1]["records"][0]
        self.assertTrue(partial["partial"])
        # Each ID once: the server rejects a manifest that lists one twice.
        self.assertEqual([(s["id"], s.get("main")) for s in partial["subjects"]],
                         [("front-screen", True), ("main-display", None)])


class StateTests(ClientTest):
    def test_the_calls_send_the_contract_records(self):
        m = self.client()
        m.power("room", "warming", cause="user", via="Lectern Panel")
        m.power("Projector 1", True, cause="program")
        m.connection("Projector 1", False)
        m.source("Lectern PC", cause="program")
        m.source("Doc Cam", output="Side Display", cause="user")
        m.source(None)
        m.mute("Program Audio", True, cause="user")
        m.level("Program Audio", 40.0, db=-20.0)
        m.page("Home")
        m.page("Camera Controls", panel="Rear Panel")
        m.occupancy(True)
        m.occupancy("vacant", sensor="Ceiling Sensor")
        m.sharing("Solstice", True)
        m.fault("Projector 1", "Lamp")
        m.fault("Projector 1", None)
        m.state("Lift", "Position", "down")
        m.flush()
        self.assertEqual(self.states(), [
            ("room", "power", "warming"),
            ("projector-1", "power", "on"),
            ("projector-1", "comms", "offline"),
            ("main-display", "source", "lectern-pc"),
            ("side-display", "source", "doc-cam"),
            ("main-display", "source", "none"),
            ("program-audio", "mute", True),
            ("program-audio", "level", 40),
            ("touch-panel", "page", "home"),
            ("rear-panel", "page", "camera-controls"),
            ("room", "occupancy", "occupied"),
            ("ceiling-sensor", "occupancy", "vacant"),
            ("solstice", "sharing", True),
            ("projector-1", "fault", "Lamp"),
            ("projector-1", "fault", "none"),
            ("lift", "x-position", "down"),
        ])
        records = [r for r in self.records() if r["type"] == "state"]
        self.assertEqual((records[0]["cause"], records[0]["via"]), ("user", "lectern-panel"))
        self.assertEqual(records[7]["db"], -20)
        self.assertNotIn("cause", records[2])
        subjects = {s["id"]: s for s in self.bodies[0]["records"][0]["subjects"]}
        self.assertEqual(subjects["lectern-panel"]["kind"], "panel")
        self.assertEqual(subjects["solstice"]["type"], "wireless")
        self.assertEqual(subjects["lift"]["kind"], "device")

    def test_a_repeated_state_is_not_sent_again(self):
        m = self.client()
        m.power("room", "on")
        m.power("room", "on", cause="user")
        m.mute("Mic", False)
        m.mute("Mic", 0 == 1)
        m.power("room", "off")
        m.flush()
        self.assertEqual(self.states(), [("room", "power", "on"), ("mic", "mute", False), ("room", "power", "off")])

    def test_only_the_newest_queued_level_is_sent(self):
        m = self.client()
        for v in (10, 20, 30):
            m.level("Program Audio", v)
        m.flush()
        self.assertEqual(self.states(), [("program-audio", "level", 30)])

    def test_mute_goes_to_a_device_with_that_name(self):
        m = self.client()
        m.power("Lectern Mic", "on")
        m.mute("Lectern Mic", True)
        m.flush()
        self.assertEqual(self.states()[-1], ("lectern-mic", "mute", True))

    def test_connection_goes_to_a_panel_with_that_name(self):
        m = self.client()
        m.declare("Lectern Panel", "panel")
        m.connection("Lectern Panel", True)
        m.flush()
        self.assertEqual(self.states(), [("lectern-panel", "comms", "online")])

    def test_invalid_calls_are_logged_and_not_sent(self):
        m = self.client()
        calls = [
            lambda: m.power("room", "standby"),
            lambda: m.power("", "on"),
            lambda: m.power("!!!", "on"),
            lambda: m.connection("Projector", "yes"),
            lambda: m.level("Program", 101),
            lambda: m.level("Program", float("nan")),
            lambda: m.mute("Program", "on"),
            lambda: m.page("!!!"),
            lambda: m.occupancy("maybe"),
            lambda: m.fault("Projector", "x" * 65),
            lambda: m.state("Lift", "power", "on"),
            lambda: m.state("Lift", "Position", {"a": 1}),
            lambda: m.event("Lift", "", None),
            lambda: m.measure("Projector", "Lamp Hours", "many"),
            lambda: m.declare("Thing", "robot"),
            lambda: m.declare("Help", "control", "toaster"),
            lambda: m.declare("Room", "device"),
        ]
        for call in calls:
            self.assertFalse(call())
        m.flush()
        self.assertEqual(self.states(), [])
        self.assertEqual(sum(1 for _, level in self.logs if level == "error"), len(calls))

    def test_an_unknown_cause_is_logged_and_left_out(self):
        m = self.client()
        self.assertTrue(m.power("room", "on", cause="usr"))
        m.power("Projector", "on", cause="program", via="Panel")
        m.flush()
        records = [r for r in self.records() if r["type"] == "state"]
        self.assertNotIn("cause", records[0])
        self.assertNotIn("via", records[1])
        self.assertTrue(self.logged("cause 'usr'", "error"))
        self.assertTrue(self.logged("via is only sent with cause user", "warning"))


class EventAndMeasureTests(ClientTest):
    def test_control_events(self):
        m = self.client()
        m.press("Help")
        m.hold("Volume Up")
        m.release("Volume Up")
        m.event("room", "Fire Alarm", True)
        m.flush()
        events = [(r["subject"], r["event"], r.get("value")) for r in self.records() if r["type"] == "event"]
        self.assertEqual(events, [("help", "pressed", None), ("volume-up", "held", None),
                                  ("volume-up", "released", None), ("room", "x-fire-alarm", True)])

    def test_measures_repeat_at_most_hourly_unless_changed(self):
        m = self.client()
        m.measure("Projector 1", "Lamp Hours", 1200.0)
        m.measure("Projector 1", "lamp_hours", 1200)
        m.measure("Projector 1", "lamp_hours", 1201)
        m.measure("Projector 1", "Fan Speed", 3)
        m.flush()
        measures = [(r["subject"], r["name"], r["value"]) for r in self.records() if r["type"] == "measure"]
        self.assertEqual(measures, [("projector-1", "lamp_hours", 1200), ("projector-1", "lamp_hours", 1201),
                                    ("projector-1", "x-fan-speed", 3)])


class DeliveryTests(ClientTest):
    def test_a_full_batch_is_sent_at_once_and_others_after_the_flush_interval(self):
        m = self.client(batch_size=3)
        for name in "ABC":
            m.declare(name, "control")
        m.flush()
        self.assertEqual(len(self.bodies), 1)
        m.press("A")
        self.assertEqual(len(self.bodies), 1)
        self.assertIn(5, [d for d, _ in self.scheduled])
        m.press("B")
        m.press("C")
        self.assertEqual(len(self.bodies), 2)
        self.assertEqual(len(self.bodies[1]["records"]), 3)

    def test_the_body_stays_under_the_limit(self):
        m = self.client(batch_size=50, max_cache_size=500)
        for i in range(250):
            m.declare("Device {0} {1}".format(i, "x" * 50), "device")
        m.flush()
        self.assertLess(len(json.dumps(self.bodies[0], separators=(",", ":"))), 64 * 1024)
        with patch.object(metrics_client, "BODY_BUDGET", 3000):
            with patch.object(m, "_flush"):
                for i in range(40):
                    m.state("Device {0} {1}".format(i, "x" * 50), "Note", "y" * 64)
            m.flush()
        self.assertLess(len(self.bodies[1]["records"]), 40)
        self.assertLess(len(json.dumps(self.bodies[1], separators=(",", ":"))), 3000 + 400)

    def test_the_status_timer_sends_a_status_with_no_records(self):
        m = self.client()
        m.flush()
        m.power("room", "on")
        m.flush()
        status = [cb for d, cb in self.scheduled if d == 60]
        status[0]()
        body = self.bodies[-1]
        self.assertEqual(body["records"], [])
        self.assertEqual(body["status"]["states"], {"room": {"power": "on"}})
        self.assertIn(60, [d for d, _ in self.scheduled[len(status):]])

    def test_failures_requeue_ahead_keeping_seq_and_at(self):
        m = self.client()
        m.press("Help")
        self.answers = [urllib.error.URLError("refused")]
        m.flush()
        first = self.bodies[0]["records"]
        self.assertEqual(m.delivery_status, "Retrying")
        self.assertTrue(self.logged("Requeued 2 records", "warning"))
        m.press("Help")
        m.flush()
        second = self.bodies[1]["records"]
        self.assertEqual(second[:2], first)
        self.assertEqual([r["seq"] for r in second], [1, 2, 3])
        self.assertIn("status", self.bodies[1])
        self.assertEqual(m.delivery_status, "OK")
        self.assertTrue(self.logged("Delivery recovered", "info"))

    def test_retryable_answers(self):
        for answer in (urllib.error.HTTPError("u", 503, "x", {}, None), TimeoutError("slow"), ack(5),
                       b'{"ok": true, "count": 2}'):
            with self.subTest(answer=answer):
                self.bodies.clear()
                m = self.client()
                self.answers = [answer]
                m.flush()
                self.assertEqual(len(m.queue), 1)
                self.assertEqual(m.queue[0]["seq"], 1)

    def test_rate_limits_wait_for_retry_after(self):
        m = self.client()
        self.answers = [urllib.error.HTTPError("u", 429, "x", {"Retry-After": "120"}, None)]
        m.flush()
        self.assertEqual(len(m.queue), 1)
        # The flush timer that was already waiting, and new records, wait too.
        pending = [cb for d, cb in self.scheduled if d == 5]
        self.scheduled.clear()
        pending[0]()
        m.press("Help")
        m.status_tick()
        self.assertEqual(len(self.bodies), 1)
        self.assertGreater(max(d for d, _ in self.scheduled), 110)
        # An explicit flush sends at once.
        m.flush()
        self.assertEqual(len(self.bodies), 2)

    def test_refused_batches_are_dropped_with_the_problem_logged(self):
        m = self.client()
        problem = json.dumps({"code": "invalid_envelope", "detail": "client is not a room name"}).encode()
        error = urllib.error.HTTPError("u", 400, "x", {}, None)
        error.read = lambda: problem
        self.answers = [error]
        m.flush()
        self.assertEqual(m.queue, [])
        self.assertTrue(self.logged("HTTP 400 invalid_envelope client is not a room name", "error"))
        self.assertIn("records dropped", m.last_error)

    def test_rejections_and_warnings_are_logged_not_retried(self):
        m = self.client()
        m.power("room", "on")
        self.answers = [ack(1, rejected=[{"index": 1, "seq": 2, "code": "invalid_value", "detail": "bad"}],
                            warnings=[{"code": "clock_skew", "detail": "312 s behind"}])]
        m.flush()
        self.assertEqual(m.queue, [])
        self.assertTrue(self.logged("rejected record seq 2: invalid_value bad", "error"))
        self.assertTrue(self.logged("Server warning: clock_skew 312 s behind", "warning"))
        self.assertEqual(m.delivery_status, "OK")

    def test_a_full_queue_drops_the_oldest_records_but_not_manifests(self):
        m = self.client(batch_size=2, max_cache_size=3)
        self.answers = [urllib.error.URLError("down")] * 10
        with patch.object(m, "_flush"):
            for i in range(5):
                m.press("Button {0}".format(i))
        self.assertEqual(m.queue[0]["type"], "manifest")
        self.assertEqual(len(m.queue), 3)
        self.assertGreater(m.dropped, 0)
        self.answers = []
        m.flush()
        self.assertEqual(self.bodies[-1]["status"]["dropped"], m.dropped)

    def test_the_request_has_the_token_and_json(self):
        m = self.client()
        m.flush()
        req = self.requests[0]
        self.assertEqual(req.get_header("Authorization"), "Bearer test-token")
        self.assertEqual(req.get_header("Content-type"), "application/json")
        self.assertEqual(req.get_method(), "POST")

    def test_a_failing_logger_does_not_stop_delivery(self):
        def broken(message, level):
            raise RuntimeError("log full")
        m = Metrics(broken, "SCI-101", "https://x/v2/ingest", "t")
        m.power("room", "on")
        m.flush()
        self.assertEqual(len(self.bodies), 1)


class PlatformTests(ClientTest):
    def test_sends_and_timers_run_in_the_background(self):
        m = self.client()
        self.assertTrue(all(t.daemon for t in self.timers))
        self.assertEqual(sorted(t.interval for t in self.timers), [5, 60])
        threads = []
        real = metrics_client.threading.Thread

        def spy(target, args=()):
            thread = real(target, args)
            threads.append(thread)
            return thread
        with patch.object(metrics_client.threading, "Thread", spy):
            m.flush()
        self.assertEqual(len(threads), 1)
        self.assertTrue(threads[0].daemon)

    def test_a_logger_with_one_argument_gets_the_level_in_the_text(self):
        lines = []
        m = Metrics(lambda message: lines.append(message), "SCI-101", "https://x/v2/ingest", "t")
        self.addCleanup(m.close)
        m.power("room", "standby")
        self.assertIn("ERROR: Not sent: power must be off, warming, on or cooling", lines)

    def test_no_logger_prints(self):
        with patch("builtins.print") as printed:
            m = Metrics(None, "SCI-101", "https://x/v2/ingest", "t")
        self.addCleanup(m.close)
        self.assertIsInstance(m.logger, metrics_client.MockLogger)
        self.assertTrue(printed.call_args[0][0].startswith("INFO: Sending to https://x/v2/ingest as SCI-101"))

    def test_close_stops_timers_and_sends(self):
        m = self.client()
        m.power("room", "on")
        m.close()
        self.assertTrue(all(t.cancelled for t in self.timers))
        count = len(self.scheduled)
        m.flush()
        m.status_tick()
        for _, callback in list(self.scheduled):
            callback()
        self.assertEqual(self.bodies, [])
        self.assertEqual(len(self.scheduled), count)

    def test_a_rescheduled_flush_cancels_the_waiting_timer(self):
        m = self.client()
        self.answers = [urllib.error.HTTPError("u", 429, "x", {"Retry-After": "30"}, None)]
        m.flush()
        waiting = [t for t in self.timers if t.interval == 5][0]
        m.status_tick()
        self.assertTrue(waiting.cancelled)
        waiting.function()  # fired anyway, too late to cancel: does nothing
        self.assertEqual(len(self.bodies), 1)

    def test_run_ids_without_the_uuid_module(self):
        with patch.object(metrics_client, "uuid", None):
            a, b = self.client(), self.client()
        for run in (a.run, b.run):
            self.assertRegex(run, r"^[0-9a-f]{32}$")
        self.assertNotEqual(a.run, b.run)
        a.flush()
        self.assertEqual(self.bodies[0]["run"], a.run)


if __name__ == "__main__":
    unittest.main()
