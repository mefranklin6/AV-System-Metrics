"""
AMX MUSE Python module for sending batched AV-System-Metrics events.

Requirements: an AV-System-Metrics ingest endpoint and bearer token.
Find the ingest system code and documentation here:
https://github.com/mefranklin6/AV-System-Metrics

Usage Example:

from metrics_client import Metrics

metrics = Metrics(
    logger=logger,
    processor_name="boardroom-muse",
    uri="https://example.lambda-url.us-west-1.on.aws/",
    bearer_token="change-me-long-random-token",
)

metrics.trace("System Initialized")
"""

from datetime import datetime, timezone
import json
import threading
import time
from typing import Any, Callable, Dict, List, Optional, Tuple
import urllib.error
import urllib.request


MAX_BATCH_SIZE = 25
MAX_FIELD_LENGTH = 128
MAX_BODY_BYTES = 10240
MAX_STATUS_BYTES = 4096
MAX_STATUS_DEVICES = 64
# Names remembered for the status snapshot. Larger than the device limit
# because sources and mutes also use start() and stop().
MAX_STATUS_NAMES = 256
SYSTEM_POWER = "System Power"


def _to_json(value: Any) -> str:
    # Compact and ASCII-only, so len() is the byte count the server sees.
    return json.dumps(value, separators=(",", ":"))


class MockLogger:
    def __call__(self, message: Any, level: str = "info") -> None:
        print("{}: {}".format(level.upper(), message))


def _is_system_power(name: str) -> bool:
    # The system power names of Implementation_Guide.md, as the server matches them.
    name = name.strip().lower()
    return name in ("system power", "system") or name.startswith(("system power - ", "system - "))


class Metrics:
    """Client for queueing and sending AV-System-Metrics events from AMX MUSE."""

    __version__ = "1.1.0"

    def __init__(
        self,
        logger: Optional[Callable[..., None]],
        processor_name: str,
        uri: str,
        bearer_token: str,
        batch_size: int = 20,
        flush_interval: int = 10,
        max_cache_size: int = 250,
        failure_drop_message_threshold: int = 100,
        failure_drop_time_threshold: int = 300,
        request_timeout: float = 10.0,
        send_status: bool = True,
        heartbeat_interval: Optional[int] = None,
    ) -> None:
        self.logger = logger or MockLogger()
        self.processor_name = processor_name
        self.uri = uri
        self.bearer_token = bearer_token

        self.batch_size = batch_size
        self.flush_interval = flush_interval
        self.max_cache_size = max_cache_size
        self.failure_drop_message_threshold = failure_drop_message_threshold
        self.failure_drop_time_threshold = failure_drop_time_threshold
        self.request_timeout = request_timeout
        self.send_status = send_status
        self.heartbeat_interval = heartbeat_interval

        self._lock = threading.RLock()
        self._metric_cache: List[Dict[str, Any]] = []
        # Last-known state of each device, from connected()/disconnected()
        # and start()/stop(). Heartbeats carry it as a status snapshot.
        self._device_status: Dict[str, Dict[str, str]] = {}
        self._status_limit_logged = False
        self._program_start = self._now_iso_utc()
        self._flush_timer: Optional[threading.Timer] = None
        self._flush_scheduled = False
        self._sending = False
        self._closed = False

        self._failed_message_count = 0
        self._first_failure_time: Optional[float] = None

        self._validate_settings()
        self._log(
            "Metrics queue is memory-only; pending metrics are lost on restart or power loss. "
            "Flush interval: {}s; request timeout: {}s; cache target: {}; "
            "oldest metrics may be dropped after {} failed message attempts or {}s of failures.".format(
                self.flush_interval, self.request_timeout, self.max_cache_size,
                self.failure_drop_message_threshold, self.failure_drop_time_threshold,
            ), "info",
        )

    def _validate_settings(self) -> None:
        self._validate_field("processor_name", self.processor_name)

        if not self.uri:
            raise ValueError("uri can not be empty")

        if not self.bearer_token:
            raise ValueError("bearer_token can not be empty")

        if self.batch_size < 1 or self.batch_size > MAX_BATCH_SIZE:
            raise ValueError(
                "batch_size must be between 1 and {}".format(MAX_BATCH_SIZE)
            )

        if self.flush_interval <= 0:
            raise ValueError("flush_interval must be greater than 0")

        if self.max_cache_size < self.batch_size:
            raise ValueError(
                "max_cache_size must be greater than or equal to batch_size"
            )

        if self.failure_drop_message_threshold < 1:
            raise ValueError("failure_drop_message_threshold must be at least 1")

        if self.failure_drop_time_threshold <= 0:
            raise ValueError("failure_drop_time_threshold must be greater than 0")

        if self.request_timeout <= 0:
            raise ValueError("request_timeout must be greater than 0")

        if self.heartbeat_interval is not None and (
            isinstance(self.heartbeat_interval, bool)
            or not isinstance(self.heartbeat_interval, int)
            or not 10 <= self.heartbeat_interval <= 3600
        ):
            raise ValueError(
                "heartbeat_interval must be a whole number of seconds from 10 to 3600, or None"
            )

        self._log("Metrics settings validated successfully", "info")

    def _validate_field(self, field_name: str, value: Any) -> str:
        if value is None:
            raise ValueError("{} can not be empty".format(field_name))

        if not isinstance(value, str):
            raise ValueError("{} must be a string".format(field_name))

        if not value:
            raise ValueError("{} can not be empty".format(field_name))

        if len(value) > MAX_FIELD_LENGTH:
            raise ValueError(
                "{} must be {} characters or fewer".format(
                    field_name,
                    MAX_FIELD_LENGTH,
                )
            )

        return value

    def _log(self, message: Any, level: str = "info") -> None:
        try:
            self.logger(message, level)
        except TypeError:
            try:
                self.logger("{}: {}".format(level.upper(), message))
            except Exception:
                pass
        except Exception:
            pass

    def _now_iso_utc(self) -> str:
        return (
            datetime.now(timezone.utc)
            .isoformat(timespec="milliseconds")
            .replace(
                "+00:00",
                "Z",
            )
        )

    def _can_drop_oldest_metrics_locked(self) -> bool:
        if self._failed_message_count >= self.failure_drop_message_threshold:
            return True

        if self._first_failure_time is not None:
            failure_duration = time.time() - self._first_failure_time

            if failure_duration >= self.failure_drop_time_threshold:
                return True

        return False

    def _trim_cache_if_allowed_locked(self) -> None:
        if len(self._metric_cache) <= self.max_cache_size:
            return

        if not self._can_drop_oldest_metrics_locked():
            self._log(
                "Metric cache size is {}, max is {}, but dropping is not allowed yet.".format(
                    len(self._metric_cache),
                    self.max_cache_size,
                ),
                "warning",
            )
            return

        drop_count = len(self._metric_cache) - self.max_cache_size
        del self._metric_cache[:drop_count]

        self._log(
            "Dropping {} oldest cached metrics after send failures. "
            "Failed message attempts: {}; failure duration: {:.1f}s; retained: {} metrics.".format(
                drop_count,
                self._failed_message_count,
                (time.time() - self._first_failure_time)
                if self._first_failure_time is not None else 0,
                len(self._metric_cache),
            ),
            "warning",
        )

    def _cache_metric(
        self, action: str, metric: str, status_field: Optional[str] = None
    ) -> None:
        action = self._validate_field("action", action)
        metric = self._validate_field("metric_name", metric)

        should_flush = False

        with self._lock:
            if self._closed:
                return

            message: Dict[str, Any] = {
                "clientname": self.processor_name,
                "timestamp": self._now_iso_utc(),
                "metric": metric,
                "action": action,
            }
            if status_field is not None:
                self._remember_locked(metric, status_field, action)
            if action == "Heartbeat" and self.send_status:
                message["status"] = self._status_snapshot_locked()
            self._metric_cache.append(message)

            self._trim_cache_if_allowed_locked()

            if len(self._metric_cache) >= self.batch_size:
                should_flush = True
            else:
                self._schedule_flush_locked()

        if should_flush:
            self.flush()

    def _schedule_flush_locked(self) -> None:
        if self._flush_scheduled or self._closed:
            return

        self._flush_scheduled = True

        def _delayed_flush() -> None:
            with self._lock:
                self._flush_scheduled = False
                self._flush_timer = None

            self.flush()

        self._flush_timer = threading.Timer(self.flush_interval, _delayed_flush)
        self._flush_timer.daemon = True
        self._flush_timer.start()

    def flush(self) -> None:
        """Send queued metrics in the background."""
        with self._lock:
            if self._closed:
                return

            if self._sending:
                self._schedule_flush_locked()
                return

            if not self._metric_cache:
                return

            count = self._batch_count_locked()
            batch = self._metric_cache[:count]
            del self._metric_cache[:count]
            self._sending = True

        try:
            sender = threading.Thread(target=self._send_batch, args=(batch,))
            sender.daemon = True
            sender.start()
        except Exception as error:
            self._log(
                "Could not start metrics send: {}. Requeueing {} metrics for retry.".format(
                    error, len(batch)
                ), "error",
            )
            with self._lock:
                self._sending = False
                self._metric_cache = batch + self._metric_cache
                self._schedule_flush_locked()

    def _batch_count_locked(self) -> int:
        """How many queued metrics the next request takes: up to batch_size,
        ending the batch early rather than exceeding the server's body limit."""
        size = len('{"messages":[]}')
        count = 0
        for message in self._metric_cache[: self.batch_size]:
            size += len(_to_json(message)) + (1 if count else 0)
            if count and size > MAX_BODY_BYTES:
                break
            count += 1
        return count

    def _send_batch(self, messages: List[Dict[str, Any]]) -> None:
        try:
            payload = _to_json({"messages": messages}).encode("utf-8")

            request = urllib.request.Request(
                self.uri,
                data=payload,
                headers={
                    "Content-Type": "application/json",
                    "Authorization": "Bearer {}".format(self.bearer_token),
                },
                method="POST",
            )

            with urllib.request.urlopen(
                request,
                timeout=self.request_timeout,
            ) as response:
                status = getattr(response, "status", response.getcode())
                response_body = response.read().decode("utf-8", "replace")

                if 200 <= status < 300:
                    self._log("Server response status: {}".format(status), "info")
                    if response_body:
                        self._log(response_body, "info")

                    ack_ok, ack_error = self._validate_server_ack(
                        response_body,
                        len(messages),
                    )

                    if ack_ok:
                        self._log_server_warnings(response_body)
                        self._reset_failure_state(len(messages))
                    else:
                        self._log(
                            "Server acknowledgement validation failed: {}. Will retry {} metrics.".format(
                                ack_error,
                                len(messages),
                            ),
                            "error",
                        )
                        self._record_send_failure(messages)
                else:
                    self._handle_http_failure(status, messages, response_body)

        except urllib.error.HTTPError as error:
            self._handle_http_failure(
                error.code,
                messages,
                self._read_error_body(error),
            )

        except urllib.error.URLError as error:
            self._log("Metrics network request failed: {}".format(error), "error")
            self._record_send_failure(messages)

        except Exception as error:
            self._log("Metrics send failed: {}".format(error), "error")
            self._record_send_failure(messages)

        finally:
            with self._lock:
                self._sending = False
                if self._metric_cache and not self._closed:
                    self._schedule_flush_locked()

    def _handle_http_failure(
        self,
        status_code: int,
        messages: List[Dict[str, str]],
        response_body: str = "",
    ) -> None:
        if status_code == 429:
            self._log(
                "Server rate limited request (429). Will retry {} metrics.".format(
                    len(messages)
                ),
                "warning",
            )
            self._record_send_failure(messages)
            return

        if 400 <= status_code < 500:
            self._log(
                "Permanent client error {}. Dropping {} metrics.".format(
                    status_code,
                    len(messages),
                ),
                "error",
            )
            if response_body:
                self._log(response_body, "error")
            return

        if status_code >= 500:
            self._log(
                "Server error {}. Will retry {} metrics.".format(
                    status_code,
                    len(messages),
                ),
                "error",
            )
            self._record_send_failure(messages)
            return

        self._log(
            "Unexpected HTTP status {}. Dropping {} metrics.".format(
                status_code,
                len(messages),
            ),
            "error",
        )

    def _validate_server_ack(
        self,
        response_body: str,
        expected_count: int,
    ) -> Tuple[bool, str]:
        if not response_body:
            return False, "empty response body"

        try:
            ack = json.loads(response_body)
        except ValueError as error:
            return False, "invalid JSON response: {}".format(error)

        if not isinstance(ack, dict):
            return False, "response JSON was not an object"

        if ack.get("ok") is not True:
            return False, "response ok was not true"

        count = ack.get("count")
        if isinstance(count, bool) or not isinstance(count, int):
            return False, "response count was not an integer"

        if count != expected_count:
            return False, "response count {} did not match sent count {}".format(
                count,
                expected_count,
            )

        return True, ""

    def _log_server_warnings(self, response_body: str) -> None:
        # The self-hosted service lists status snapshots it ignored. The
        # messages themselves were accepted, so this is not a failure.
        try:
            warnings = json.loads(response_body).get("warnings")
        except Exception:
            return
        if isinstance(warnings, list):
            for warning in warnings[:5]:
                self._log("Server warning: {}".format(warning), "warning")

    def _remember_locked(self, metric: str, field: str, state: str) -> None:
        if field == "power" and _is_system_power(metric):
            # "System Power - User" and "System Power - Schedule" are one state.
            metric = SYSTEM_POWER
        device = self._device_status.get(metric)
        if device is None:
            if len(self._device_status) >= MAX_STATUS_NAMES:
                self._log_status_limit_locked()
                return
            device = self._device_status[metric] = {}
        device[field] = state

    def _log_status_limit_locked(self) -> None:
        if not self._status_limit_logged:
            self._status_limit_logged = True
            self._log(
                "Heartbeat status lists at most {} devices and {} bytes; "
                "later devices are left out. Their events are still sent.".format(
                    MAX_STATUS_DEVICES, MAX_STATUS_BYTES
                ),
                "warning",
            )

    def _status_snapshot_locked(self) -> Dict[str, Any]:
        status: Dict[str, Any] = {
            "v": 1,
            "client": "amx-python/{}".format(self.__version__),
            "program_start": self._program_start,
            "devices": {},
        }
        if self.heartbeat_interval is not None:
            status["interval_s"] = self.heartbeat_interval
        size = len(_to_json(status))
        for name, device in self._device_status.items():
            if "connection" not in device and name != SYSTEM_POWER:
                # Only start() and stop(): a source or a mute, not a device.
                continue
            entry = len(_to_json({name: device})) - 2 + (1 if status["devices"] else 0)
            if len(status["devices"]) >= MAX_STATUS_DEVICES or size + entry > MAX_STATUS_BYTES:
                self._log_status_limit_locked()
                break
            status["devices"][name] = dict(device)
            size += entry
        return status

    def _record_send_failure(self, messages: List[Dict[str, Any]]) -> None:
        with self._lock:
            if self._first_failure_time is None:
                self._first_failure_time = time.time()

            self._failed_message_count += len(messages)
            self._metric_cache = messages + self._metric_cache
            self._trim_cache_if_allowed_locked()
            self._log(
                "Requeued {} metrics ahead of newer events; {} metrics queued after trimming. "
                "Retry flush interval: {}s (new events may trigger an earlier attempt; "
                "retries stop when the client is closed). "
                "Failed message attempts: {}; failure duration: {:.1f}s.".format(
                    len(messages), len(self._metric_cache), self.flush_interval,
                    self._failed_message_count, time.time() - self._first_failure_time,
                ), "warning",
            )

    def _reset_failure_state(self, acknowledged_count: int) -> None:
        with self._lock:
            if self._first_failure_time is not None:
                self._log(
                    "Metrics delivery recovered after {:.1f}s and {} failed message attempts. "
                    "Acknowledged {} metrics; {} metrics remain queued.".format(
                        time.time() - self._first_failure_time, self._failed_message_count,
                        acknowledged_count, len(self._metric_cache),
                    ), "info",
                )
            self._failed_message_count = 0
            self._first_failure_time = None

    def _read_error_body(self, error: urllib.error.HTTPError) -> str:
        try:
            return error.read().decode("utf-8", "replace")
        except Exception:
            return ""

    def heartbeat(self) -> None:
        """Record a heartbeat used to monitor system uptime. With send_status,
        it carries the last-known state of every device."""
        self._cache_metric("Heartbeat", "Ok")

    def clear_status(self) -> None:
        """Forget every device's last-known state, for example after the
        program rebuilds its device list. The next heartbeat reports none."""
        with self._lock:
            self._device_status = {}
            self._status_limit_logged = False

    def start(self, metric_name: str) -> None:
        """Record a 'Started' event for a metric."""
        self._cache_metric("Started", metric_name, "power")

    def stop(self, metric_name: str) -> None:
        """Record a 'Stopped' event for a metric."""
        self._cache_metric("Stopped", metric_name, "power")

    def trace(self, metric_name: str) -> None:
        """Record a non-timebound event, such as a button press."""
        self._cache_metric("Trace", metric_name)

    def connected(self, metric_name: str) -> None:
        """Record a 'Connected' event for a metric."""
        self._cache_metric("Connected", metric_name, "connection")

    def disconnected(self, metric_name: str) -> None:
        """Record a 'Disconnected' event for a metric."""
        self._cache_metric("Disconnected", metric_name, "connection")

    def custom(self, action: str, metric_name: str) -> None:
        """Record a custom action."""
        self._cache_metric(action, metric_name)

    def close(self) -> None:
        """Stop future timer flushes. Already-running sends are allowed to finish."""
        with self._lock:
            self._closed = True
            timer = self._flush_timer
            self._flush_timer = None
            self._flush_scheduled = False

        if timer is not None:
            timer.cancel()


if __name__ == "__main__":
    # Simple workstation smoke test. Replace these values before using it.
    uri = "<your_uri>"
    bearer = "<your_bearer_token>"

    test = Metrics(
        logger=MockLogger(),
        processor_name="test_amx_muse",
        uri=uri,
        bearer_token=bearer,
        flush_interval=10,
    )

    print("Testing Metrics...")
    print(
        "This will take {} seconds due to flush interval...".format(
            test.flush_interval + 5
        )
    )

    test.trace("Hello World")
    test.start("TestStart")
    test.stop("TestStop")
    test.custom("CustomAction", "TestCustom")

    time.sleep(test.flush_interval + 5)
    print("Test complete.")
