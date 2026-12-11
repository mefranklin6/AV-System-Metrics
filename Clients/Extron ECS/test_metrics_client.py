"""Offline checks of delivery behavior and diagnostic logs; no hardware required."""

import io
import json
import unittest
import urllib.error
from unittest.mock import MagicMock, patch

import metrics_client


class FailureLoggingTests(unittest.TestCase):
    def setUp(self):
        self.logs = []
        self.client = metrics_client.Metrics(
            lambda message, level: self.logs.append((message, level)),
            "test-processor", "https://example.invalid/metrics", "test-token",
            batch_size=2, max_cache_size=3,
            failure_drop_message_threshold=4,
        )
        self.scheduled = []

        def fake_wait(delay):
            def decorate(callback):
                if delay == 0:
                    callback()
                else:
                    self.scheduled.append((delay, callback))
                return callback
            return decorate

        self.wait_patch = patch.object(metrics_client, "Wait", fake_wait)
        self.wait_patch.start()
        self.addCleanup(self.wait_patch.stop)

    def has_log(self, text, level):
        return any(text in message and severity == level
                   for message, severity in self.logs)

    def send(self, failure=None, body=b'{"ok": true, "count": 2}'):
        response = MagicMock()
        response.__enter__.return_value.read.return_value = body
        with patch.object(metrics_client.urllib.request, "urlopen",
                          side_effect=failure, return_value=response):
            self.client.flush()

    def queue(self, count=2):
        # Prevent automatic batch flush while arranging the input.
        with patch.object(self.client, "flush"):
            for index in range(count):
                self.client.trace("event-{}".format(index))

    def test_network_failure_and_recovery(self):
        self.assertTrue(self.has_log("memory-only", "info"))
        self.queue()
        original = list(self.client._metric_cache)
        self.send(urllib.error.URLError("connection refused"))
        self.assertEqual(original, self.client._metric_cache)
        self.assertTrue(self.has_log("network request failed", "error"))
        self.assertTrue(self.has_log("Requeued 2 metrics ahead of newer events", "warning"))
        self.assertTrue(self.has_log("scheduled in 10s", "warning"))
        self.assertEqual(10, self.scheduled[0][0])

        self.send()
        self.assertEqual([], self.client._metric_cache)
        self.assertTrue(self.has_log("delivery recovered", "info"))
        self.assertTrue(self.has_log("Acknowledged 2 metrics; 0 metrics remain", "info"))
        self.assertEqual(0, self.client._failed_message_count)
        self.assertIsNone(self.client._first_failure_time)
        self.queue()
        self.send()
        self.assertEqual(1, sum("delivery recovered" in message for message, _ in self.logs))

    def test_retryable_failures_keep_batch(self):
        for failure, body in [
            (TimeoutError("timed out"), b""),
            (urllib.error.HTTPError("url", 429, "limited", {}, None), b""),
            (urllib.error.HTTPError("url", 503, "unavailable", {}, None), b""),
            (None, b'{"ok": true, "count": 1}'),
        ]:
            with self.subTest(failure=failure, body=body):
                self.client._metric_cache = []
                self.queue()
                original = list(self.client._metric_cache)
                self.logs.clear()
                self.send(failure, body)
                self.assertEqual(original, self.client._metric_cache)
                self.assertTrue(self.has_log("Requeued 2 metrics", "warning"))
                self.assertFalse(self.has_log("delivery recovered", "info"))

    def test_permanent_error_logs_drop_without_retry(self):
        self.queue()
        self.send(urllib.error.HTTPError(
            "url", 401, "unauthorized", {}, io.BytesIO(b"invalid token")
        ))
        self.assertEqual([], self.client._metric_cache)
        self.assertTrue(self.has_log("Permanent client error 401. Dropping 2 metrics", "error"))
        self.assertFalse(self.has_log("Requeued", "warning"))

    def test_trimming_logs_message_and_time_thresholds(self):
        for elapsed, attempts in [(1, 4), (301, 2)]:
            with self.subTest(elapsed=elapsed, attempts=attempts):
                self.client._metric_cache = []
                self.client._failed_message_count = 0
                self.client._first_failure_time = None
                self.logs.clear()
                self.queue(4)
                self.assertTrue(self.has_log("dropping is not allowed yet", "warning"))
                oldest = self.client._metric_cache[:2]
                self.client._metric_cache = self.client._metric_cache[2:]
                self.client._failed_message_count = attempts - 2
                self.client._first_failure_time = 1000
                with patch.object(metrics_client.time, "time", return_value=1000 + elapsed):
                    self.client._record_send_failure(oldest)
                self.assertEqual(3, len(self.client._metric_cache))
                self.assertTrue(self.has_log("Dropping 1 oldest cached metrics", "warning"))
                self.assertTrue(self.has_log("retained: 3 metrics", "warning"))

    def test_broken_logger_does_not_interrupt_retry_or_recovery(self):
        def broken_logger(*args):
            raise RuntimeError("logger unavailable")

        self.client.logger = broken_logger
        self.queue()
        self.send(TimeoutError("timed out"))
        self.assertEqual(2, len(self.client._metric_cache))
        self.assertFalse(self.client._sending)
        self.send()
        self.assertEqual([], self.client._metric_cache)
        self.assertIsNone(self.client._first_failure_time)


    def test_warnings_are_logged_not_failures(self):
        self.queue()
        self.send(body=json.dumps({"ok": True, "count": 2, "warnings": [
            {"index": 1, "warning": "status ignored: status.v must be 1"}]}).encode())
        self.assertEqual([], self.client._metric_cache)
        self.assertTrue(self.has_log("status ignored: status.v must be 1", "warning"))
        self.assertFalse(self.has_log("Requeued", "warning"))

class StatusSnapshotTests(unittest.TestCase):
    def setUp(self):
        self.logs = []
        self.client = metrics_client.Metrics(
            lambda message, level: self.logs.append((message, level)),
            "SCI-101", "https://example.invalid/metrics", "test-token",
            heartbeat_interval=60,
        )
        flush = patch.object(self.client, "flush")
        flush.start()
        self.addCleanup(flush.stop)

    def last_status(self):
        message = self.client._metric_cache[-1]
        self.assertEqual(("Heartbeat", "Ok"), (message["action"], message["metric"]))
        return message.get("status")

    def test_heartbeat_reports_last_known_states(self):
        self.client.start("System Power - User")
        self.client.start("Display 1")
        self.client.connected("Projector 1")
        self.client.start("Projector 1")
        self.client.disconnected("Projector 1")
        self.client.trace("Projector 1")
        self.client.custom("Connected", "Camera 1")
        self.client.start("Source - HDMI 1")
        self.client.start("Program Audio Mute")
        self.client.connected("Display 1")
        self.client.stop(" system - Inactivity")
        self.client.heartbeat()
        status = self.last_status()
        self.assertEqual(1, status["v"])
        self.assertEqual(60, status["interval_s"])
        self.assertEqual("extron-python/2.2.0", status["client"])
        self.assertEqual(self.client._program_start, status["program_start"])
        self.assertEqual({
            "System Power": {"power": "Stopped"},
            "Display 1": {"connection": "Connected", "power": "Started"},
            "Projector 1": {"connection": "Disconnected", "power": "Started"},
        }, status["devices"])

    def test_snapshot_is_a_copy(self):
        self.client.connected("Projector 1")
        self.client.heartbeat()
        self.client.disconnected("Projector 1")
        self.assertEqual({"connection": "Connected"},
                         self.client._metric_cache[1]["status"]["devices"]["Projector 1"])

    def test_options_and_clear_status(self):
        self.client.connected("Projector 1")
        self.client.clear_status()
        self.client.heartbeat()
        self.assertEqual({}, self.last_status()["devices"])

        self.client.send_status = False
        self.client.heartbeat()
        self.assertIsNone(self.last_status())

        self.client.heartbeat_interval = None
        self.client.send_status = True
        self.client.heartbeat()
        self.assertNotIn("interval_s", self.last_status())

        self.client.send_heartbeat = False
        count = len(self.client._metric_cache)
        self.client.heartbeat()
        self.assertEqual(count, len(self.client._metric_cache))

    def test_heartbeat_interval_is_validated(self):
        for value in (9, 3601, 60.5, True, "60"):
            with self.subTest(value=value):
                with self.assertRaises(ValueError):
                    metrics_client.Metrics(lambda *a: None, "x", "u", "t", heartbeat_interval=value)

    def test_device_and_size_limits(self):
        for index in range(100):
            self.client.start("Source - {}".format(index))
        for index in range(70):
            self.client.connected("Device {}".format(index))
        self.client.connected("x" * 129)
        self.client.heartbeat()
        devices = self.last_status()["devices"]
        self.assertEqual(64, len(devices))
        self.assertNotIn("Device 64", devices)
        self.assertEqual(1, sum("at most 64 devices" in m for m, _ in self.logs))

        self.client.clear_status()
        for index in range(40):
            self.client.connected("{:03d}".format(index) + "n" * 125)
        self.client.heartbeat()
        status = self.last_status()
        self.assertLessEqual(len(metrics_client._to_json(status)), metrics_client.MAX_STATUS_BYTES)
        self.assertLess(len(status["devices"]), 40)
        self.assertIn("000" + "n" * 125, status["devices"])


class BatchSizeTests(unittest.TestCase):
    def setUp(self):
        self.client = metrics_client.Metrics(
            lambda *args: None, "SCI-101", "https://example.invalid/metrics", "test-token",
            batch_size=25,
        )
        self.sent = []
        patcher = patch.object(self.client, "_send_batch", self.sent.append)
        patcher.start()
        self.addCleanup(patcher.stop)

    def body_size(self, messages):
        return len(metrics_client._to_json({"messages": messages}).encode("utf-8"))

    def test_batches_end_before_the_body_limit(self):
        with patch.object(self.client, "flush"):
            for index in range(25):
                # Non-ASCII is sent as \uXXXX escapes, so 128 characters can be 768 bytes.
                self.client.custom("Pressed", "{:02d}".format(index) + "\u00e9" * 126)
        self.client.flush()
        first = self.sent[0]
        self.assertLess(len(first), 25)
        self.assertLessEqual(self.body_size(first), metrics_client.MAX_BODY_BYTES)
        self.assertGreater(self.body_size(first + [self.client._metric_cache[0]]),
                           metrics_client.MAX_BODY_BYTES)
        self.assertEqual(25, len(first) + len(self.client._metric_cache))

    def test_small_messages_fill_the_batch(self):
        with patch.object(self.client, "flush"):
            for index in range(30):
                self.client.trace("event-{}".format(index))
        self.client.flush()
        self.assertEqual(25, len(self.sent[0]))

    def test_a_full_status_heartbeat_fits_with_events(self):
        for index in range(64):
            self.client.connected("{:02d}".format(index) + "d" * 126)
        self.client._metric_cache = []
        with patch.object(self.client, "flush"):
            for index in range(10):
                self.client.custom("a" * 128, "m" * 128)
            self.client.heartbeat()
        self.client.flush()
        self.assertLessEqual(self.body_size(self.sent[0]), metrics_client.MAX_BODY_BYTES)


if __name__ == "__main__":
    unittest.main()
