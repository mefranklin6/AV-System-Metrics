$ErrorActionPreference = 'Stop'
$clientSource = Get-Content -LiteralPath (Join-Path $PSScriptRoot 'MetricsClient.cs') -Raw
$testSource = @'
public static class FailureLoggingChecks
{
    private static System.Reflection.BindingFlags Flags =
        System.Reflection.BindingFlags.Instance | System.Reflection.BindingFlags.NonPublic;
    private static object Read(object client, string name)
    { return client.GetType().GetField(name, Flags).GetValue(client); }
    private static void Set(object client, string name, object value)
    { client.GetType().GetField(name, Flags).SetValue(client, value); }
    private static void Call(object client, string name, params object[] args)
    { client.GetType().GetMethod(name, Flags).Invoke(client, args); }
    private static void Check(bool condition, string message)
    { if (!condition) throw new System.Exception(message); }

    public static void Run()
    {
        var logs = new System.Collections.Generic.List<string>();
        using (var client = new AVSystemMetrics.Crestron.Metrics(
            (message, level) => logs.Add(level + ":" + message),
            "test", "https://example.invalid/metrics", "token", 2, 10, 3, 4, 300))
        {
            Check(logs.Exists(s => s.Contains("info:Metrics queue is memory-only")), "Missing startup log");
            var cache = (System.Collections.IList)Read(client, "metricCache");
            var batch = (System.Collections.IList)System.Activator.CreateInstance(cache.GetType());
            var messageType = cache.GetType().GetGenericArguments()[0];
            batch.Add(System.Activator.CreateInstance(messageType, "test", "2026-01-01T00:00:00Z", "one", "Trace"));
            batch.Add(System.Activator.CreateInstance(messageType, "test", "2026-01-01T00:00:01Z", "two", "Trace"));
            Call(client, "HandleHttpFailure", 503, batch, "unavailable");
            Check(cache.Count == 2, "Server error lost batch");
            Check(logs.Exists(s => s.Contains("warning:Requeued 2 metrics ahead of newer events")), "Missing retry log");
            cache.Clear();
            Call(client, "ResetFailureState", 2);
            Check(logs.Exists(s => s.Contains("Acknowledged 2 metrics; 0 metrics remain queued")), "Missing recovery log");
            Check((int)Read(client, "failedMessageCount") == 0, "Failure count not reset");
            Check(Read(client, "firstFailureUtc") == null, "Failure time not reset");
            Call(client, "ResetFailureState", 2);
            Check(logs.FindAll(s => s.Contains("delivery recovered")).Count == 1, "Duplicate recovery log");
            foreach (int elapsed in new int[] { 1, 301 })
            {
                cache.Clear(); logs.Clear();
                Set(client, "failedMessageCount", 0); Set(client, "firstFailureUtc", null);
                cache.Add(batch[0]); cache.Add(batch[1]); cache.Add(batch[0]); cache.Add(batch[1]);
                Call(client, "TrimCacheIfAllowedLocked");
                Check(cache.Count == 4, "Trimmed before threshold");
                Check(logs.Exists(s => s.Contains("dropping is not allowed yet")), "Missing overflow log");
                cache.Clear(); cache.Add(batch[0]); cache.Add(batch[1]);
                Set(client, "failedMessageCount", elapsed == 1 ? 2 : 0);
                Set(client, "firstFailureUtc", System.DateTime.UtcNow.AddSeconds(-elapsed));
                Call(client, "RecordSendFailure", batch);
                Check(cache.Count == 3, "Threshold did not trim oldest metric");
                Check(logs.Exists(s => s.Contains("Dropping 1 oldest cached metrics")), "Missing drop log");
                Check(logs.Exists(s => s.Contains("retained: 3 metrics")), "Missing retained count");
            }
            cache.Clear(); logs.Clear();
            Call(client, "HandleHttpFailure", 401, batch, "bad token");
            Check(cache.Count == 0, "Permanent error was requeued");
            Check(logs.Exists(s => s.Contains("Permanent client error 401. Dropping 2 metrics")), "Missing permanent error log");
            Call(client, "HandleHttpFailure", 429, batch, "limited");
            Check(cache.Count == 2, "Rate limited batch lost");
        }
        using (var client = new AVSystemMetrics.Crestron.Metrics(
            (message, level) => { throw new System.Exception("logger unavailable"); },
            "test", "https://example.invalid/metrics", "token"))
        { Call(client, "Log", "test", "error"); }
    }
}

public static class StatusSnapshotChecks
{
    private static System.Reflection.BindingFlags Flags =
        System.Reflection.BindingFlags.Instance | System.Reflection.BindingFlags.NonPublic;
    private static void Check(bool condition, string message)
    { if (!condition) throw new System.Exception(message); }
    private static System.Collections.IList Cache(object client)
    { return (System.Collections.IList)client.GetType().GetField("metricCache", Flags).GetValue(client); }
    private static string Prop(object message, string name)
    { return (string)message.GetType().GetProperty(name).GetValue(message, null); }
    private static string LastStatus(object client)
    {
        var cache = Cache(client);
        var last = cache[cache.Count - 1];
        Check(Prop(last, "Action") == "Heartbeat" && Prop(last, "Metric") == "Ok", "Last message is not a heartbeat: " + Prop(last, "Action") + " " + Prop(last, "Metric") + " of " + cache.Count);
        return Prop(last, "Status");
    }
    private static int Utf8(string text) { return System.Text.Encoding.UTF8.GetByteCount(text); }

    public static void Run()
    {
        var logs = new System.Collections.Generic.List<string>();
        using (var client = new AVSystemMetrics.Crestron.Metrics(
            (message, level) => logs.Add(level + ":" + message),
            "SCI-101", "https://example.invalid/metrics", "token", 25, 600, 250, 100, 300))
        {
            // As if a send were in progress, so Flush() only reschedules and
            // every queued message stays in the cache for inspection.
            client.GetType().GetField("sending", Flags).SetValue(client, true);
            client.HeartbeatIntervalSeconds = 60;
            client.Start("System Power - User");
            client.Start("Display 1");
            client.Connected("Projector 1");
            client.Start("Projector 1");
            client.Disconnected("Projector 1");
            client.Trace("Projector 1");
            client.Custom("Connected", "Camera \"1\"");
            client.Start("Source - HDMI 1");
            client.Start("Program Audio Mute");
            client.Connected("Display 1");
            client.Stop(" system - Inactivity");
            client.Heartbeat();
            string status = LastStatus(client);
            string start = (string)client.GetType().GetField("programStart", Flags).GetValue(client);
            string want = "{\"v\":1,\"client\":\"crestron-csharp/1.1.0\",\"program_start\":\"" + start +
                "\",\"interval_s\":60,\"devices\":{\"System Power\":{\"power\":\"Stopped\"}," +
                "\"Display 1\":{\"connection\":\"Connected\",\"power\":\"Started\"}," +
                "\"Projector 1\":{\"connection\":\"Disconnected\",\"power\":\"Started\"}}}";
            Check(status == want, "Unexpected snapshot: " + status);

            // The queued heartbeat keeps the state it was sent with.
            client.Connected("Projector 1");
            var queued = Cache(client)[Cache(client).Count - 2];
            Check(Prop(queued, "Status") == want, "Queued snapshot changed");

            client.ClearStatus();
            client.Heartbeat();
            Check(LastStatus(client).EndsWith("\"devices\":{}}"), "ClearStatus left devices");
            client.SendStatus = false;
            client.Heartbeat();
            Check(LastStatus(client) == null, "SendStatus=false still sent status");
            client.SendStatus = true;
            client.HeartbeatIntervalSeconds = 0;
            client.Heartbeat();
            Check(!LastStatus(client).Contains("interval_s"), "interval_s sent when 0");
            foreach (int bad in new int[] { 9, 3601, -1 })
            {
                bool threw = false;
                try { client.HeartbeatIntervalSeconds = bad; } catch (System.ArgumentException) { threw = true; }
                Check(threw, "Accepted interval " + bad);
            }

            Cache(client).Clear();
            for (int i = 0; i < 100; i++) { client.Start("Source - " + i); }
            for (int i = 0; i < 70; i++) { client.Connected("Device " + i); }
            client.Connected(new string('x', 129));
            client.Heartbeat();
            status = LastStatus(client);
            Check(status.Contains("\"Device 63\"") && !status.Contains("\"Device 64\"") && !status.Contains("xxx"), "Device limit not applied");
            Check(logs.FindAll(s => s.Contains("at most 64 devices")).Count == 1, "Device limit not logged once");

            client.ClearStatus();
            for (int i = 0; i < 40; i++) { client.Connected(i.ToString("000") + new string('\u00e9', 125)); }
            client.Heartbeat();
            status = LastStatus(client);
            Check(Utf8(status) <= 4096, "Snapshot over 4 KB: " + Utf8(status));
            Check(status.Contains("\"000") && !status.Contains("\"039"), "Size limit not applied");

            // Batches end before the 10 KB body limit.
            Cache(client).Clear();
            for (int i = 0; i < 25; i++) { client.Custom("Pressed", i.ToString("00") + new string('\u4e2d', 126)); }
            int count = (int)client.GetType().GetMethod("BatchCountLocked", Flags).Invoke(client, null);
            Check(count > 0 && count < 25, "Batch was not ended early: " + count);
            var build = client.GetType().GetMethod("BuildPayload", Flags);
            var cache = Cache(client);
            var first = (System.Collections.IList)System.Activator.CreateInstance(cache.GetType());
            for (int i = 0; i < count; i++) { first.Add(cache[i]); }
            Check(Utf8((string)build.Invoke(client, new object[] { first })) <= 10240, "Batch over 10 KB");
            first.Add(cache[count]);
            Check(Utf8((string)build.Invoke(client, new object[] { first })) > 10240, "Batch ended too early");

            Cache(client).Clear();
            for (int i = 0; i < 25; i++) { client.Trace("event-" + i); }
            count = (int)client.GetType().GetMethod("BatchCountLocked", Flags).Invoke(client, null);
            Check(count == 25, "Small messages did not fill the batch");
        }
    }
}
'@
Add-Type -TypeDefinition ($clientSource + [Environment]::NewLine + $testSource)
[FailureLoggingChecks]::Run()
[StatusSnapshotChecks]::Run()
Write-Output 'Crestron offline checks passed'
