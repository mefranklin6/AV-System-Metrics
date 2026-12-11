"""
Extron Processor Module for sending batched metric data.

You can also run this module on a workstation for testing.

Requirements: A server or serverless system for ingestion.
Find the ingest system code and documentation here: https://github.com/mefranklin6/AV-System-Metrics

Usage Example:

from metrics_client import Metrics

metrics = Metrics(
    logger=logger, # such as your instance of ProgramLog
    processor_name="my_processor",
    uri="https://myrandomlambdainstance.lambda-url.us-west-1.on.aws/",
    bearer_token="myrandombearertoken",
)

metrics.trace("Hello World!")
"""

from datetime import datetime, timezone
import json
import time
import urllib.error
import urllib.request

try:
    from extronlib.system import Wait  # type: ignore
except ImportError:  # Not running on Extron processor
    # Mock extronlib classes here so we can run on a workstation for testing

    from functools import wraps
    import threading

    class Wait:
        def __init__(self, delay_time: float = 0):
            self.delay_time = delay_time

        def __call__(self, func):
            @wraps(func)
            def wrapper(*args, **kwargs):
                return func(*args, **kwargs)

            timer = threading.Timer(self.delay_time, wrapper)
            timer.daemon = True
            timer.start()

            return wrapper


def _utc_now() -> str:
    return datetime.now(timezone.utc).isoformat()  # noqa: UP017


class MockLogger:
    def __call__(self, message, level="info"):
        print("{}: {}".format(level.upper(), message))


# Ingest limits (see Clients/Developer Guide/README.md).
MAX_BODY_BYTES = 10240
MAX_FIELD_CHARS = 128
MAX_STATUS_BYTES = 4096
MAX_STATUS_DEVICES = 64
# Names remembered for the status snapshot. Larger than the device limit
# because sources and mutes also use start() and stop().
MAX_STATUS_NAMES = 256
SYSTEM_POWER = "System Power"


def _to_json(value) -> str:
    # Compact and ASCII-only, so len() is the byte count the server sees.
    return json.dumps(value, separators=(",", ":"))


def _is_system_power(name: str) -> bool:
    # The system power names of Implementation_Guide.md, as the server matches them.
    name = name.strip().lower()
    return name in ("system power", "system") or name.startswith(("system power - ", "system - "))


class Metrics:
    __version__ = "2.2.0"

    def __init__(
        self,
        logger,
        processor_name: str,
        uri: str,
        bearer_token: str,
        batch_size: int = 20,
        flush_interval: int = 10,
        max_cache_size: int = 250,
        failure_drop_message_threshold: int = 100,
        failure_drop_time_threshold: int = 300,
        request_timeout: float = 10.0,
        send_heartbeat: bool = True,
        send_status: bool = True,
        heartbeat_interval=None,
    ) -> None:
        self.logger = logger
        self.processor_name = processor_name
        self.uri = uri
        self.bearer_token = bearer_token

        self.batch_size = batch_size
        self.flush_interval = flush_interval
        self.max_cache_size = max_cache_size
        self.failure_drop_message_threshold = failure_drop_message_threshold
        self.failure_drop_time_threshold = failure_drop_time_threshold
        self.request_timeout = request_timeout

        self.send_heartbeat = send_heartbeat
        self.send_status = send_status
        self.heartbeat_interval = heartbeat_interval

        # Last-known state of each device, from connected()/disconnected()
        # and start()/stop(). Heartbeats carry it as a status snapshot.
        self._device_status = {}
        self._status_limit_logged = False
        self._program_start = _utc_now()

        self._metric_cache = []
        self._flush_scheduled = False
        self._sending = False

        self._failed_message_count = 0
        self._first_failure_time = None

        self._validate_settings()
        self._log(
            "Metrics queue is memory-only; pending metrics are lost on restart or power loss. "
            "Flush interval: {}s; request timeout: {}s; cache target: {}; "
            "oldest metrics may be dropped after {} failed message attempts or {}s of failures.".format(
                self.flush_interval,
                self.request_timeout,
                self.max_cache_size,
                self.failure_drop_message_threshold,
                self.failure_drop_time_threshold,
            ),
            "info",
        )

    def _log(self, message, level="info") -> None:
        # A logging failure must not interrupt queueing or delivery.
        try:
            self.logger(str(message), level)
        except Exception:
            pass

    def _validate_settings(self) -> None:
        if not self.bearer_token:
            raise ValueError("Bearer token can not be empty")

        if self.batch_size < 1:
            raise ValueError("batch_size must be at least 1")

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

        self._log("Metrics Settings validated successfully", "info")

    def _can_drop_oldest_metrics(self) -> bool:
        if self._failed_message_count >= self.failure_drop_message_threshold:
            return True

        if self._first_failure_time is not None:
            failure_duration = time.time() - self._first_failure_time

            if failure_duration >= self.failure_drop_time_threshold:
                return True

        return False

    def _trim_cache_if_allowed(self) -> None:
        if len(self._metric_cache) <= self.max_cache_size:
            return

        if not self._can_drop_oldest_metrics():
            self._log(
                "Metric cache size is {}, max is {}, but dropping is not allowed yet.".format(
                    len(self._metric_cache),
                    self.max_cache_size,
                ),
                "warning",
            )
            return

        drop_count = len(self._metric_cache) - self.max_cache_size

        self._log(
            "Dropping {} oldest cached metrics after send failures. "
            "Failed message attempts: {}; failure duration: {:.1f}s; retained: {} metrics.".format(
                drop_count,
                self._failed_message_count,
                (time.time() - self._first_failure_time)
                if self._first_failure_time is not None else 0,
                self.max_cache_size,
            ),
            "warning",
        )

        self._metric_cache = self._metric_cache[drop_count:]

    def _cache_metric(self, action: str, metric: str, status=None) -> None:
        message = {
            "clientname": self.processor_name,
            "timestamp": _utc_now(),
            "metric": metric,
            "action": action,
        }
        if status is not None:
            message["status"] = status
        self._metric_cache.append(message)

        self._trim_cache_if_allowed()

        if len(self._metric_cache) >= self.batch_size:
            self.flush()
        else:
            self._schedule_flush()

    def _schedule_flush(self) -> None:
        if self._flush_scheduled:
            return

        self._flush_scheduled = True

        @Wait(self.flush_interval)
        def _delayed_flush():
            self._flush_scheduled = False
            self.flush()

    def flush(self) -> None:
        if self._sending:
            self._schedule_flush()
            return

        if not self._metric_cache:
            return

        count = self._batch_count()
        batch = self._metric_cache[:count]
        self._metric_cache = self._metric_cache[count:]
        self._sending = True

        try:
            self._send_batch(batch)
        except Exception as e:
            self._log(
                "Could not start metrics send: {}. Requeueing {} metrics for retry.".format(
                    e, len(batch)
                ),
                "error",
            )
            self._sending = False
            self._metric_cache = batch + self._metric_cache
            self._schedule_flush()

    def _batch_count(self) -> int:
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

    def _send_batch(self, messages) -> None:
        def _send_batch_inner(messages):
            data = _to_json({"messages": messages}).encode("utf-8")

            req = urllib.request.Request(
                self.uri,
                data=data,
                headers={
                    "Content-Type": "application/json",
                    "Authorization": "Bearer {}".format(self.bearer_token),
                },
                method="POST",
            )

            try:
                with urllib.request.urlopen(
                    req,
                    timeout=self.request_timeout,
                ) as response:
                    response_body = response.read().decode("utf-8", "replace")
                    # self.logger(
                    #     "Server response status: {}".format(response.status),
                    #     "info",
                    # )
                    # if response_body:
                    #     self.logger(response_body, "info")

                    ack_ok, ack_error = self._validate_server_ack(
                        response_body,
                        len(messages),
                    )

                    if ack_ok:
                        self._log_server_warnings(response_body)
                        if self._first_failure_time is not None:
                            self._log(
                                "Metrics delivery recovered after {:.1f}s and {} failed message attempts. "
                                "Acknowledged {} metrics; {} metrics remain queued.".format(
                                    time.time() - self._first_failure_time,
                                    self._failed_message_count,
                                    len(messages),
                                    len(self._metric_cache),
                                ),
                                "info",
                            )
                        self._failed_message_count = 0
                        self._first_failure_time = None
                    else:
                        self._log(
                            "Server acknowledgement validation failed: {}. Will retry {} metrics.".format(
                                ack_error,
                                len(messages),
                            ),
                            "error",
                        )
                        self._record_send_failure(messages)

            except urllib.error.HTTPError as e:
                if e.code == 429:
                    self._log(
                        "Server rate limited request (429). Will retry {} metrics.".format(
                            len(messages)
                        ),
                        "warning",
                    )
                    self._record_send_failure(messages)

                elif 400 <= e.code < 500:
                    self._log(
                        "Permanent client error {}. Dropping {} metrics.".format(
                            e.code,
                            len(messages),
                        ),
                        "error",
                    )

                    try:
                        self._log(e.read(), "error")
                    except Exception:
                        pass

                else:
                    self._log(
                        "Server error {}. Will retry {} metrics.".format(
                            e.code,
                            len(messages),
                        ),
                        "error",
                    )
                    self._record_send_failure(messages)

            except urllib.error.URLError as e:
                self._log("Metrics network request failed: {}".format(e), "error")
                self._record_send_failure(messages)

            except Exception as e:
                self._log("Metrics send failed: {}".format(e), "error")
                self._record_send_failure(messages)

            finally:
                self._sending = False

                if self._metric_cache:
                    self._schedule_flush()

        @Wait(0)
        def _multi_thread_metric_send():
            _send_batch_inner(messages)

    def _validate_server_ack(self, response_body, expected_count):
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

    def _log_server_warnings(self, response_body) -> None:
        # The self-hosted service lists status snapshots it ignored. The
        # messages themselves were accepted, so this is not a failure.
        try:
            warnings = json.loads(response_body).get("warnings")
        except Exception:
            return
        if isinstance(warnings, list):
            for warning in warnings[:5]:
                self._log("Server warning: {}".format(warning), "warning")

    def _record_send_failure(self, messages) -> None:
        if self._first_failure_time is None:
            self._first_failure_time = time.time()

        self._failed_message_count += len(messages)

        # Requeue failed messages at the front so they are retried before newer metrics.
        self._metric_cache = messages + self._metric_cache

        self._trim_cache_if_allowed()

        self._log(
            "Requeued {} metrics ahead of newer events; {} metrics queued after trimming. "
            "Retry flush scheduled in {}s (new events may trigger an earlier attempt). "
            "Failed message attempts: {}; failure duration: {:.1f}s.".format(
                len(messages),
                len(self._metric_cache),
                self.flush_interval,
                self._failed_message_count,
                time.time() - self._first_failure_time,
            ),
            "warning",
        )

    def heartbeat(self, _timer=None, _count=None) -> None:
        """Record a 'Heartbeat' event of the system.

        This is to monitor uptime, so use this as a timer callback,
        or add it to __SendHeartBeat if you use the GVE module..
        """
        if self.send_heartbeat:
            self._cache_metric(
                "Heartbeat", "Ok", self._status_snapshot() if self.send_status else None
            )

    def clear_status(self) -> None:
        """Forget every device's last-known state, for example after the
        program rebuilds its device list. The next heartbeat reports none."""
        self._device_status = {}
        self._status_limit_logged = False

    def _remember(self, metric_name, field: str, state: str) -> None:
        if not isinstance(metric_name, str) or not 0 < len(metric_name) <= MAX_FIELD_CHARS:
            return
        if field == "power" and _is_system_power(metric_name):
            # "System Power - User" and "System Power - Schedule" are one state.
            metric_name = SYSTEM_POWER
        device = self._device_status.get(metric_name)
        if device is None:
            if len(self._device_status) >= MAX_STATUS_NAMES:
                self._log_status_limit()
                return
            device = self._device_status[metric_name] = {}
        device[field] = state

    def _log_status_limit(self) -> None:
        if not self._status_limit_logged:
            self._status_limit_logged = True
            self._log(
                "Heartbeat status lists at most {} devices and {} bytes; "
                "later devices are left out. Their events are still sent.".format(
                    MAX_STATUS_DEVICES, MAX_STATUS_BYTES
                ),
                "warning",
            )

    def _status_snapshot(self) -> dict:
        status = {
            "v": 1,
            "client": "extron-python/{}".format(self.__version__),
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
                self._log_status_limit()
                break
            status["devices"][name] = dict(device)
            size += entry
        return status

    def start(self, metric_name: str) -> None:
        """Record a 'Started' event for a metric.

        args:
            metric_name (str): The name of the metric to record.
        """
        self._remember(metric_name, "power", "Started")
        self._cache_metric("Started", metric_name)

    def stop(self, metric_name: str) -> None:
        """Record a 'Stopped' event for a metric.

        args:
            metric_name (str): The name of the metric to record.
        """
        self._remember(metric_name, "power", "Stopped")
        self._cache_metric("Stopped", metric_name)

    def trace(self, metric_name: str) -> None:
        """Record a non-timebound event, such as a button press.

        args:
            metric_name (str): The name of the metric to record.
        """
        self._cache_metric("Trace", metric_name)

    def connected(self, metric_name: str) -> None:
        """Record a 'Connected' event for a metric.

        args:
            metric_name (str): The name of the metric to record.
        """
        self._remember(metric_name, "connection", "Connected")
        self._cache_metric("Connected", metric_name)

    def disconnected(self, metric_name: str) -> None:
        """Record a 'Disconnected' event for a metric.

        args:
            metric_name (str): The name of the metric to record.
        """
        self._remember(metric_name, "connection", "Disconnected")
        self._cache_metric("Disconnected", metric_name)

    def custom(self, action: str, metric_name: str) -> None:
        """Record a custom action.

        args:
            action (str): The custom action to record.
            metric_name (str): The name of the metric to record.
        """
        self._cache_metric(action, metric_name)


if __name__ == "__main__":
    # Simple test that runs on a workstation
    uri = "<your_uri>"
    bearer = "<your_bearer_token>"

    logger = MockLogger()

    test = Metrics(
        logger,
        "test_pc",
        uri,
        bearer,
        flush_interval=10,
    )
    print("Testing Metrics...")
    print(
        "This will take {} seconds due to flush interval...".format(
            test.flush_interval + 5
        )
    )

    test.trace("Hello World!")
    test.start("TestStart")
    test.stop("TestStop")
    test.custom("CustomAction", "TestCustom")

    # Keep workstation script alive long enough for delayed flush.
    time.sleep(test.flush_interval + 5)
    print("Test complete.")
