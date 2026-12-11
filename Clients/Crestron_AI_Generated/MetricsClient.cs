#pragma warning disable SYSLIB0014

using System;
using System.Collections.Generic;
using System.Globalization;
using System.IO;
using System.Net;
using System.Text;
using System.Threading;

namespace AVSystemMetrics.Crestron
{
    /// <summary>
    /// Client for sending batched AV-System-Metrics events from a Crestron C# program.
    /// </summary>
    public sealed class Metrics : IDisposable
    {
        /// <summary>Client version, sent in the heartbeat status snapshot.</summary>
        public const string Version = "1.1.0";

        private const int MaxBatchSize = 25;
        private const int MaxBodyBytes = 10240;
        private const int MaxFieldChars = 128;
        private const int MaxStatusBytes = 4096;
        private const int MaxStatusDevices = 64;

        // Names remembered for the status snapshot. Larger than the device limit
        // because sources and mutes also use Start and Stop.
        private const int MaxStatusNames = 256;
        private const string SystemPower = "System Power";

        private readonly object syncRoot = new object();
        private readonly Action<string, string> logger;
        private readonly string processorName;
        private readonly string uri;
        private readonly string bearerToken;
        private readonly int batchSize;
        private readonly int flushIntervalMs;
        private readonly int maxCacheSize;
        private readonly int failureDropMessageThreshold;
        private readonly int failureDropTimeThresholdSeconds;
        private readonly List<MetricMessage> metricCache;
        private readonly string programStart;

        // Last-known state of each device, from Connected()/Disconnected() and
        // Start()/Stop(), in the order first seen. Heartbeats carry it as a
        // status snapshot.
        private readonly List<string> deviceOrder = new List<string>();
        private readonly Dictionary<string, string[]> deviceStates = new Dictionary<string, string[]>();
        private bool statusLimitLogged;
        private bool sendStatus = true;
        private int heartbeatIntervalSeconds;

        private Timer flushTimer;
        private bool flushScheduled;
        private bool sending;
        private int failedMessageCount;
        private DateTime? firstFailureUtc;
        private bool disposed;

        public Metrics(
            Action<string, string> logger,
            string processorName,
            string uri,
            string bearerToken)
            : this(
                logger,
                processorName,
                uri,
                bearerToken,
                20,
                10,
                250,
                100,
                300)
        {
        }

        public Metrics(
            Action<string, string> logger,
            string processorName,
            string uri,
            string bearerToken,
            int batchSize,
            int flushIntervalSeconds,
            int maxCacheSize,
            int failureDropMessageThreshold,
            int failureDropTimeThresholdSeconds)
        {
            this.logger = logger ?? NoopLogger;
            this.processorName = processorName;
            this.uri = uri;
            this.bearerToken = bearerToken;
            this.batchSize = batchSize;
            this.flushIntervalMs = flushIntervalSeconds * 1000;
            this.maxCacheSize = maxCacheSize;
            this.failureDropMessageThreshold = failureDropMessageThreshold;
            this.failureDropTimeThresholdSeconds = failureDropTimeThresholdSeconds;
            this.metricCache = new List<MetricMessage>();
            this.programStart = UtcTimestamp();

            ValidateSettings(flushIntervalSeconds);
            Log("Metrics settings validated successfully", "info");
            Log("Metrics queue is memory-only; pending metrics are lost on restart or power loss. " +
                "Flush interval: " + flushIntervalSeconds + "s; request timeout: 10s; cache target: " + maxCacheSize +
                "; oldest metrics may be dropped after " + failureDropMessageThreshold +
                " failed message attempts or " + failureDropTimeThresholdSeconds + "s of failures.", "info");
        }

        /// <summary>
        /// When true (the default), heartbeats carry the last-known state of
        /// every device for the self-hosted server's live monitoring.
        /// </summary>
        public bool SendStatus
        {
            get { lock (syncRoot) { return sendStatus; } }
            set { lock (syncRoot) { sendStatus = value; } }
        }

        /// <summary>
        /// How often the program calls Heartbeat(), in seconds (10 to 3600), or
        /// 0 to leave it out. The self-hosted server uses it to decide when a
        /// room is offline.
        /// </summary>
        public int HeartbeatIntervalSeconds
        {
            get { lock (syncRoot) { return heartbeatIntervalSeconds; } }
            set
            {
                if (value != 0 && (value < 10 || value > 3600))
                {
                    throw new ArgumentException("HeartbeatIntervalSeconds must be from 10 to 3600, or 0");
                }

                lock (syncRoot) { heartbeatIntervalSeconds = value; }
            }
        }

        public void Start(string metricName)
        {
            CacheMetric("Started", metricName, 1);
        }

        public void Heartbeat()
        {
            CacheMetric("Heartbeat", "Ok");
        }

        /// <summary>
        /// Forgets every device's last-known state, for example after the
        /// program rebuilds its device list. Events are not affected.
        /// </summary>
        public void ClearStatus()
        {
            lock (syncRoot)
            {
                deviceOrder.Clear();
                deviceStates.Clear();
                statusLimitLogged = false;
            }
        }

        public void Stop(string metricName)
        {
            CacheMetric("Stopped", metricName, 1);
        }

        public void Trace(string metricName)
        {
            CacheMetric("Trace", metricName);
        }

        public void Connected(string metricName)
        {
            CacheMetric("Connected", metricName, 0);
        }

        public void Disconnected(string metricName)
        {
            CacheMetric("Disconnected", metricName, 0);
        }

        public void Custom(string action, string metricName)
        {
            CacheMetric(action, metricName);
        }

        public void Flush()
        {
            List<MetricMessage> batch;

            lock (syncRoot)
            {
                if (disposed)
                {
                    return;
                }

                if (sending)
                {
                    ScheduleFlushLocked();
                    return;
                }

                if (metricCache.Count == 0)
                {
                    return;
                }

                int count = BatchCountLocked();
                batch = metricCache.GetRange(0, count);
                metricCache.RemoveRange(0, count);
                sending = true;
            }

            ThreadPool.QueueUserWorkItem(delegate { SendBatch(batch); });
        }

        public void Dispose()
        {
            lock (syncRoot)
            {
                disposed = true;
                if (flushTimer != null)
                {
                    flushTimer.Dispose();
                    flushTimer = null;
                }
            }
        }

        private void ValidateSettings(int flushIntervalSeconds)
        {
            if (string.IsNullOrEmpty(processorName))
            {
                throw new ArgumentException("processorName can not be empty");
            }

            if (string.IsNullOrEmpty(uri))
            {
                throw new ArgumentException("uri can not be empty");
            }

            if (string.IsNullOrEmpty(bearerToken))
            {
                throw new ArgumentException("bearerToken can not be empty");
            }

            if (batchSize < 1 || batchSize > MaxBatchSize)
            {
                throw new ArgumentException("batchSize must be between 1 and 25");
            }

            if (flushIntervalSeconds <= 0)
            {
                throw new ArgumentException("flushIntervalSeconds must be greater than 0");
            }

            if (maxCacheSize < batchSize)
            {
                throw new ArgumentException("maxCacheSize must be greater than or equal to batchSize");
            }

            if (failureDropMessageThreshold < 1)
            {
                throw new ArgumentException("failureDropMessageThreshold must be at least 1");
            }

            if (failureDropTimeThresholdSeconds <= 0)
            {
                throw new ArgumentException("failureDropTimeThresholdSeconds must be greater than 0");
            }
        }

        private static string UtcTimestamp()
        {
            return DateTime.UtcNow.ToString("yyyy-MM-ddTHH:mm:ss.fffZ", CultureInfo.InvariantCulture);
        }

        private void CacheMetric(string action, string metricName)
        {
            CacheMetric(action, metricName, -1);
        }

        // statusField: 0 = connection, 1 = power, -1 = not a device state.
        private void CacheMetric(string action, string metricName, int statusField)
        {
            bool shouldFlush;

            lock (syncRoot)
            {
                if (disposed)
                {
                    return;
                }

                if (statusField >= 0)
                {
                    RememberLocked(metricName, statusField, action);
                }

                string status = action == "Heartbeat" && sendStatus ? StatusSnapshotLocked() : null;
                metricCache.Add(new MetricMessage(processorName, UtcTimestamp(), metricName, action, status));

                TrimCacheIfAllowedLocked();

                shouldFlush = metricCache.Count >= batchSize;
                if (!shouldFlush)
                {
                    ScheduleFlushLocked();
                }
            }

            if (shouldFlush)
            {
                Flush();
            }
        }

        private void ScheduleFlushLocked()
        {
            if (flushScheduled || disposed)
            {
                return;
            }

            flushScheduled = true;

            if (flushTimer != null)
            {
                flushTimer.Dispose();
            }

            flushTimer = new Timer(
                delegate
                {
                    lock (syncRoot)
                    {
                        flushScheduled = false;
                    }

                    Flush();
                },
                null,
                flushIntervalMs,
                Timeout.Infinite);
        }

        private void SendBatch(List<MetricMessage> messages)
        {
            try
            {
                byte[] data = Encoding.UTF8.GetBytes(BuildPayload(messages));
                HttpWebRequest request = (HttpWebRequest)WebRequest.Create(uri);
                request.Method = "POST";
                request.ContentType = "application/json";
                request.Headers["Authorization"] = "Bearer " + bearerToken;
                request.ContentLength = data.Length;
                request.Timeout = 10000;
                request.ReadWriteTimeout = 10000;

                using (Stream requestStream = request.GetRequestStream())
                {
                    requestStream.Write(data, 0, data.Length);
                }

                using (HttpWebResponse response = (HttpWebResponse)request.GetResponse())
                {
                    int statusCode = (int)response.StatusCode;
                    string responseBody = ReadResponseBody(response);
                    if (statusCode >= 200 && statusCode < 300)
                    {
                        Log("Server response status: " + statusCode, "info");
                        if (!string.IsNullOrEmpty(responseBody))
                        {
                            Log(responseBody, "info");
                        }

                        string acknowledgementError;
                        if (ValidateAcknowledgement(responseBody, messages.Count, out acknowledgementError))
                        {
                            // The self-hosted service lists status snapshots it ignored.
                            // The messages were accepted, so this is not a failure.
                            if (responseBody.IndexOf("\"warnings\"", StringComparison.Ordinal) >= 0)
                            {
                                Log("Server warnings: " + responseBody, "warning");
                            }

                            ResetFailureState(messages.Count);
                        }
                        else
                        {
                            Log(
                                "Server acknowledgement validation failed: " + acknowledgementError + ". Will retry " + messages.Count + " metrics.",
                                "error");
                            RecordSendFailure(messages);
                        }
                    }
                    else
                    {
                        HandleHttpFailure(statusCode, messages, responseBody);
                    }
                }
            }
            catch (WebException ex)
            {
                HttpWebResponse response = ex.Response as HttpWebResponse;
                if (response != null)
                {
                    using (response)
                    {
                        HandleHttpFailure((int)response.StatusCode, messages, ReadResponseBody(response));
                    }
                }
                else
                {
                    Log("Metrics network request failed: " + ex.Message, "error");
                    RecordSendFailure(messages);
                }
            }
            catch (Exception ex)
            {
                Log("Metrics send failed: " + ex.Message, "error");
                RecordSendFailure(messages);
            }
            finally
            {
                bool hasQueuedMetrics;

                lock (syncRoot)
                {
                    sending = false;
                    hasQueuedMetrics = metricCache.Count > 0 && !disposed;
                    if (hasQueuedMetrics)
                    {
                        ScheduleFlushLocked();
                    }
                }
            }
        }

        private void HandleHttpFailure(int statusCode, List<MetricMessage> messages, string responseBody)
        {
            if (statusCode == 429)
            {
                Log("Server rate limited request (429). Will retry " + messages.Count + " metrics.", "warning");
                RecordSendFailure(messages);
                return;
            }

            if (statusCode >= 400 && statusCode < 500)
            {
                Log("Permanent client error " + statusCode + ". Dropping " + messages.Count + " metrics.", "error");
                if (!string.IsNullOrEmpty(responseBody))
                {
                    Log(responseBody, "error");
                }

                return;
            }

            if (statusCode >= 500)
            {
                Log("Server error " + statusCode + ". Will retry " + messages.Count + " metrics.", "error");
                RecordSendFailure(messages);
                return;
            }

            Log("Unexpected HTTP status " + statusCode + ". Dropping " + messages.Count + " metrics.", "error");
        }

        private void RecordSendFailure(List<MetricMessage> messages)
        {
            lock (syncRoot)
            {
                if (!firstFailureUtc.HasValue)
                {
                    firstFailureUtc = DateTime.UtcNow;
                }

                failedMessageCount += messages.Count;
                metricCache.InsertRange(0, messages);
                TrimCacheIfAllowedLocked();
                Log("Requeued " + messages.Count + " metrics ahead of newer events; " + metricCache.Count +
                    " metrics queued after trimming. Retry flush interval: " + (flushIntervalMs / 1000.0) +
                    "s (new events may trigger an earlier attempt; retries stop when the client is disposed). " +
                    "Failed message attempts: " + failedMessageCount + "; failure duration: " +
                    (DateTime.UtcNow - firstFailureUtc.Value).TotalSeconds.ToString("F1", CultureInfo.InvariantCulture) + "s.",
                    "warning");
            }
        }

        private void ResetFailureState(int acknowledgedCount)
        {
            lock (syncRoot)
            {
                if (firstFailureUtc.HasValue)
                {
                    Log("Metrics delivery recovered after " +
                        (DateTime.UtcNow - firstFailureUtc.Value).TotalSeconds.ToString("F1", CultureInfo.InvariantCulture) +
                        "s and " + failedMessageCount + " failed message attempts. Acknowledged " + acknowledgedCount +
                        " metrics; " + metricCache.Count + " metrics remain queued.", "info");
                }
                failedMessageCount = 0;
                firstFailureUtc = null;
            }
        }

        private void TrimCacheIfAllowedLocked()
        {
            if (metricCache.Count <= maxCacheSize)
            {
                return;
            }

            if (!CanDropOldestMetricsLocked())
            {
                Log(
                    "Metric cache size is " + metricCache.Count + ", max is " + maxCacheSize + ", but dropping is not allowed yet.",
                    "warning");
                return;
            }

            int dropCount = metricCache.Count - maxCacheSize;
            metricCache.RemoveRange(0, dropCount);

            Log(
                "Dropping " + dropCount + " oldest cached metrics after send failures. Failed message attempts: " + failedMessageCount +
                "; failure duration: " + (firstFailureUtc.HasValue ?
                    (DateTime.UtcNow - firstFailureUtc.Value).TotalSeconds : 0).ToString("F1", CultureInfo.InvariantCulture) +
                "s; retained: " + metricCache.Count + " metrics.",
                "warning");
        }

        private bool CanDropOldestMetricsLocked()
        {
            if (failedMessageCount >= failureDropMessageThreshold)
            {
                return true;
            }

            if (firstFailureUtc.HasValue)
            {
                TimeSpan failureDuration = DateTime.UtcNow - firstFailureUtc.Value;
                return failureDuration.TotalSeconds >= failureDropTimeThresholdSeconds;
            }

            return false;
        }

        private string BuildPayload(List<MetricMessage> messages)
        {
            StringBuilder builder = new StringBuilder();
            builder.Append("{\"messages\":[");

            for (int i = 0; i < messages.Count; i++)
            {
                if (i > 0)
                {
                    builder.Append(",");
                }

                builder.Append(MessageJson(messages[i]));
            }

            builder.Append("]}");
            return builder.ToString();
        }

        private static string MessageJson(MetricMessage message)
        {
            StringBuilder builder = new StringBuilder();
            builder.Append("{");
            builder.Append("\"clientname\":\"").Append(JsonEscape(message.ClientName)).Append("\",");
            builder.Append("\"timestamp\":\"").Append(JsonEscape(message.Timestamp)).Append("\",");
            builder.Append("\"metric\":\"").Append(JsonEscape(message.Metric)).Append("\",");
            builder.Append("\"action\":\"").Append(JsonEscape(message.Action)).Append("\"");
            if (message.Status != null)
            {
                builder.Append(",\"status\":").Append(message.Status);
            }

            builder.Append("}");
            return builder.ToString();
        }

        // How many queued metrics the next request takes: up to batchSize,
        // ending the batch early rather than exceeding the server's body limit.
        private int BatchCountLocked()
        {
            int size = Encoding.UTF8.GetByteCount("{\"messages\":[]}");
            int limit = Math.Min(batchSize, metricCache.Count);
            int count = 0;
            while (count < limit)
            {
                size += Encoding.UTF8.GetByteCount(MessageJson(metricCache[count])) + (count > 0 ? 1 : 0);
                if (count > 0 && size > MaxBodyBytes)
                {
                    break;
                }

                count++;
            }

            return count;
        }

        private void RememberLocked(string metricName, int field, string state)
        {
            if (string.IsNullOrEmpty(metricName) || metricName.Length > MaxFieldChars)
            {
                return;
            }

            if (field == 1 && IsSystemPower(metricName))
            {
                // "System Power - User" and "System Power - Schedule" are one state.
                metricName = SystemPower;
            }

            string[] device;
            if (!deviceStates.TryGetValue(metricName, out device))
            {
                if (deviceOrder.Count >= MaxStatusNames)
                {
                    LogStatusLimitLocked();
                    return;
                }

                device = new string[2];
                deviceStates[metricName] = device;
                deviceOrder.Add(metricName);
            }

            device[field] = state;
        }

        // The system power names of Implementation_Guide.md, as the server matches them.
        private static bool IsSystemPower(string name)
        {
            string value = name.Trim().ToLowerInvariant();
            return value == "system power" || value == "system" ||
                value.StartsWith("system power - ", StringComparison.Ordinal) ||
                value.StartsWith("system - ", StringComparison.Ordinal);
        }

        private void LogStatusLimitLocked()
        {
            if (!statusLimitLogged)
            {
                statusLimitLogged = true;
                Log("Heartbeat status lists at most " + MaxStatusDevices + " devices and " + MaxStatusBytes +
                    " bytes; later devices are left out. Their events are still sent.", "warning");
            }
        }

        // The heartbeat status snapshot as JSON, at most MaxStatusBytes.
        private string StatusSnapshotLocked()
        {
            StringBuilder head = new StringBuilder();
            head.Append("{\"v\":1,\"client\":\"crestron-csharp/").Append(Version).Append("\"");
            head.Append(",\"program_start\":\"").Append(programStart).Append("\"");
            if (heartbeatIntervalSeconds != 0)
            {
                head.Append(",\"interval_s\":").Append(heartbeatIntervalSeconds.ToString(CultureInfo.InvariantCulture));
            }

            head.Append(",\"devices\":{");
            StringBuilder devices = new StringBuilder();
            int size = Encoding.UTF8.GetByteCount(head.ToString()) + 2;
            int count = 0;
            foreach (string name in deviceOrder)
            {
                string[] device = deviceStates[name];
                if (device[0] == null && name != SystemPower)
                {
                    // Only Start and Stop: a source or a mute, not a device.
                    continue;
                }

                StringBuilder entry = new StringBuilder();
                entry.Append(devices.Length > 0 ? "," : string.Empty);
                entry.Append("\"").Append(JsonEscape(name)).Append("\":{");
                if (device[0] != null)
                {
                    entry.Append("\"connection\":\"").Append(device[0]).Append("\"");
                }

                if (device[1] != null)
                {
                    entry.Append(device[0] != null ? "," : string.Empty);
                    entry.Append("\"power\":\"").Append(device[1]).Append("\"");
                }

                entry.Append("}");
                string text = entry.ToString();
                int entrySize = Encoding.UTF8.GetByteCount(text);
                if (count >= MaxStatusDevices || size + entrySize > MaxStatusBytes)
                {
                    LogStatusLimitLocked();
                    break;
                }

                devices.Append(text);
                size += entrySize;
                count++;
            }

            return head.ToString() + devices.ToString() + "}}";
        }

        private static string JsonEscape(string value)
        {
            if (value == null)
            {
                return string.Empty;
            }

            StringBuilder builder = new StringBuilder(value.Length);
            for (int i = 0; i < value.Length; i++)
            {
                char c = value[i];
                switch (c)
                {
                    case '"':
                        builder.Append("\\\"");
                        break;
                    case '\\':
                        builder.Append("\\\\");
                        break;
                    case '\b':
                        builder.Append("\\b");
                        break;
                    case '\f':
                        builder.Append("\\f");
                        break;
                    case '\n':
                        builder.Append("\\n");
                        break;
                    case '\r':
                        builder.Append("\\r");
                        break;
                    case '\t':
                        builder.Append("\\t");
                        break;
                    default:
                        // U+2028 and U+2029 are escaped as the server does, so
                        // sizes measured here match the server's.
                        if (c < 32 || c == '\u2028' || c == '\u2029')
                        {
                            builder.Append("\\u");
                            builder.Append(((int)c).ToString("x4", CultureInfo.InvariantCulture));
                        }
                        else
                        {
                            builder.Append(c);
                        }

                        break;
                }
            }

            return builder.ToString();
        }

        private static bool ValidateAcknowledgement(string responseBody, int expectedCount, out string errorMessage)
        {
            if (string.IsNullOrEmpty(responseBody))
            {
                errorMessage = "empty response body";
                return false;
            }

            bool okValue;
            if (!TryReadJsonBoolean(responseBody, "ok", out okValue))
            {
                errorMessage = "response ok was missing or not a boolean";
                return false;
            }

            if (!okValue)
            {
                errorMessage = "response ok was not true";
                return false;
            }

            int countValue;
            if (!TryReadJsonInteger(responseBody, "count", out countValue))
            {
                errorMessage = "response count was missing or not an integer";
                return false;
            }

            if (countValue != expectedCount)
            {
                errorMessage = "response count " + countValue + " did not match sent count " + expectedCount;
                return false;
            }

            errorMessage = string.Empty;
            return true;
        }

        private static bool TryReadJsonBoolean(string json, string propertyName, out bool value)
        {
            int valueStart;
            value = false;

            if (!TryFindJsonPropertyValue(json, propertyName, out valueStart))
            {
                return false;
            }

            if (StartsWithJsonLiteral(json, valueStart, "true"))
            {
                value = true;
                return true;
            }

            if (StartsWithJsonLiteral(json, valueStart, "false"))
            {
                value = false;
                return true;
            }

            return false;
        }

        private static bool TryReadJsonInteger(string json, string propertyName, out int value)
        {
            int valueStart;
            value = 0;

            if (!TryFindJsonPropertyValue(json, propertyName, out valueStart))
            {
                return false;
            }

            int valueEnd = valueStart;
            if (valueEnd < json.Length && json[valueEnd] == '-')
            {
                valueEnd++;
            }

            int digitStart = valueEnd;
            while (valueEnd < json.Length && char.IsDigit(json[valueEnd]))
            {
                valueEnd++;
            }

            if (digitStart == valueEnd)
            {
                return false;
            }

            if (valueEnd < json.Length &&
                json[valueEnd] != ',' &&
                json[valueEnd] != '}' &&
                !char.IsWhiteSpace(json[valueEnd]))
            {
                return false;
            }

            return int.TryParse(
                json.Substring(valueStart, valueEnd - valueStart),
                NumberStyles.Integer,
                CultureInfo.InvariantCulture,
                out value);
        }

        private static bool TryFindJsonPropertyValue(string json, string propertyName, out int valueStart)
        {
            string propertyToken = "\"" + propertyName + "\"";
            int propertyIndex = json.IndexOf(propertyToken, StringComparison.Ordinal);
            valueStart = -1;

            if (propertyIndex < 0)
            {
                return false;
            }

            int colonIndex = json.IndexOf(':', propertyIndex + propertyToken.Length);
            if (colonIndex < 0)
            {
                return false;
            }

            valueStart = colonIndex + 1;
            while (valueStart < json.Length && char.IsWhiteSpace(json[valueStart]))
            {
                valueStart++;
            }

            return valueStart < json.Length;
        }

        private static bool StartsWithJsonLiteral(string json, int valueStart, string literal)
        {
            if (valueStart + literal.Length > json.Length)
            {
                return false;
            }

            if (string.Compare(json, valueStart, literal, 0, literal.Length, StringComparison.Ordinal) != 0)
            {
                return false;
            }

            int nextIndex = valueStart + literal.Length;
            return nextIndex >= json.Length ||
                json[nextIndex] == ',' ||
                json[nextIndex] == '}' ||
                char.IsWhiteSpace(json[nextIndex]);
        }

        private static string ReadResponseBody(WebResponse response)
        {
            try
            {
                using (Stream stream = response.GetResponseStream())
                {
                    if (stream == null)
                    {
                        return string.Empty;
                    }

                    using (StreamReader reader = new StreamReader(stream))
                    {
                        return reader.ReadToEnd();
                    }
                }
            }
            catch
            {
                return string.Empty;
            }
        }

        private void Log(string message, string level)
        {
            try
            {
                logger(message, level);
            }
            catch
            {
            }
        }

        private static void NoopLogger(string message, string level)
        {
        }

        private sealed class MetricMessage
        {
            public MetricMessage(string clientName, string timestamp, string metric, string action)
                : this(clientName, timestamp, metric, action, null)
            {
            }

            public MetricMessage(string clientName, string timestamp, string metric, string action, string status)
            {
                ClientName = clientName;
                Timestamp = timestamp;
                Metric = metric;
                Action = action;
                Status = status;
            }

            public string ClientName { get; private set; }

            public string Timestamp { get; private set; }

            public string Metric { get; private set; }

            public string Action { get; private set; }

            // Pre-built status snapshot JSON, or null.
            public string Status { get; private set; }
        }
    }
}
