$ErrorActionPreference = 'Stop'
$clientSource = Get-Content -LiteralPath (Join-Path $PSScriptRoot 'MetricsClient.cs') -Raw
$testSource = @'
namespace CrestronTests
{
using System;
using System.Collections.Generic;
using System.Linq;
using System.Net;
using System.Text;
using AVSystemMetrics.Crestron;


public static class CrestronChecks
{
    // ------------------------------------------------------------ harness

    // Scheduled callbacks run only when a check says so; sends run at once.
    private sealed class Harness
    {
        public readonly List<KeyValuePair<string, string>> Logs = new List<KeyValuePair<string, string>>();
        public readonly List<KeyValuePair<double, Action>> Scheduled = new List<KeyValuePair<double, Action>>();
        public readonly List<string> Bodies = new List<string>();
        public readonly Queue<object> Answers = new Queue<object>();

        public Metrics Client(MetricsOptions options = null, string name = "SCI-101")
        {
            options = options ?? new MetricsOptions();
            if (options.ProgramName == "Control program") { options.ProgramName = "Standard Classroom"; }
            return new Metrics((m, l) => Logs.Add(new KeyValuePair<string, string>(m, l)), name,
                "https://metrics.example.edu/v2/ingest", "test-token", options, Send, Schedule);
        }

        private void Schedule(double delay, Action callback)
        {
            if (delay == 0) { callback(); }
            else { Scheduled.Add(new KeyValuePair<double, Action>(delay, callback)); }
        }

        private Metrics.HttpAnswer Send(byte[] body)
        {
            string text = Encoding.UTF8.GetString(body);
            Bodies.Add(text);
            object answer = Answers.Count > 0 ? Answers.Dequeue() : null;
            if (answer is Exception) { throw (Exception)answer; }
            if (answer is Metrics.HttpAnswer) { return (Metrics.HttpAnswer)answer; }
            if (answer is string) { return Answer(200, (string)answer); }
            return Answer(200, Ack(Recs(Body(Bodies.Count - 1)).Count));
        }

        public Dictionary<string, object> Body(int i) { return (Dictionary<string, object>)MiniJson.Parse(Bodies[i]); }
        public Dictionary<string, object> Last() { return Body(Bodies.Count - 1); }

        public List<Dictionary<string, object>> Records()
        {
            var all = new List<Dictionary<string, object>>();
            for (int i = 0; i < Bodies.Count; i++) { all.AddRange(Recs(Body(i))); }
            return all;
        }

        public List<string> States()
        {
            return Records().Where(r => (string)r["type"] == "state")
                .Select(r => r["subject"] + "|" + r["attr"] + "|" + Canon(r["value"])).ToList();
        }

        public bool Logged(string text, string level)
        {
            return Logs.Any(e => e.Key.Contains(text) && e.Value == level);
        }

        public int Count(string level) { return Logs.Count(e => e.Value == level); }
    }

    private static List<Dictionary<string, object>> Recs(Dictionary<string, object> body)
    {
        return ((List<object>)body["records"]).Cast<Dictionary<string, object>>().ToList();
    }

    private static List<Dictionary<string, object>> Subjects(Dictionary<string, object> manifest)
    {
        return ((List<object>)manifest["subjects"]).Cast<Dictionary<string, object>>().ToList();
    }

    private static Metrics.HttpAnswer Answer(int status, string body, string retryAfter = null)
    {
        var a = new Metrics.HttpAnswer();
        a.Status = status;
        a.Body = body;
        a.RetryAfter = retryAfter;
        return a;
    }

    private static string Ack(int accepted, int duplicates = 0, string rejected = "[]", string warnings = null)
    {
        return "{\"ok\": true, \"accepted\": " + accepted + ", \"duplicates\": " + duplicates + ", \"rejected\": " +
            rejected + (warnings == null ? "" : ", \"warnings\": " + warnings) + "}";
    }

    // JSON written with ' for ", parsed.
    private static object J(string json) { return MiniJson.Parse(json.Replace('\'', '"')); }

    // Parsed JSON as text with sorted keys, for comparisons.
    private static string Canon(object v)
    {
        if (v == null) { return "null"; }
        if (v is bool) { return (bool)v ? "true" : "false"; }
        if (v is long) { return ((long)v).ToString(System.Globalization.CultureInfo.InvariantCulture); }
        if (v is double) { return ((double)v).ToString("R", System.Globalization.CultureInfo.InvariantCulture); }
        if (v is string) { return "\"" + v + "\""; }
        var list = v as List<object>;
        if (list != null) { return "[" + string.Join(",", list.Select(Canon)) + "]"; }
        var map = (Dictionary<string, object>)v;
        return "{" + string.Join(",", map.Keys.OrderBy(k => k, StringComparer.Ordinal)
            .Select(k => "\"" + k + "\":" + Canon(map[k]))) + "}";
    }

    private static void Check(bool condition, string message)
    {
        if (!condition) { throw new Exception(message); }
    }

    private static void Eq(object want, object got, string what)
    {
        if (!Equals(want, got)) { throw new Exception(what + ": wanted " + want + ", got " + got); }
    }

    private static void Same(IEnumerable<string> want, IEnumerable<string> got, string what)
    {
        Eq(string.Join(" ; ", want), string.Join(" ; ", got), what);
    }

    private static MetricsOptions Opt(Action<MetricsOptions> set)
    {
        var o = new MetricsOptions();
        set(o);
        return o;
    }

    // ------------------------------------------------------------ helpers

    static void IdsFromNames()
    {
        Eq("projector-1", Metrics.MakeId("Projector 1"), "Projector 1");
        Eq("lectern-pc", Metrics.MakeId("  Lectern PC "), "Lectern PC");
        Eq("doc-cam-usb-c", Metrics.MakeId("Doc_Cam / USB-C"), "Doc_Cam / USB-C");
        Eq("", Metrics.MakeId("Room"), "Room");
        Eq("", Metrics.MakeId("!!!"), "!!!");
        Eq(64, Metrics.MakeId(new string('a', 80)).Length, "long name");
        Eq(new string('a', 63), Metrics.MakeId(new string('a', 63) + " b"), "cut at a dash");
    }

    static void Labels()
    {
        Eq("", Metrics.LabelProblem("Projector 1"), "good label");
        Check(Metrics.LabelProblem("").Contains("empty"), "empty label");
        Check(Metrics.LabelProblem(new string('x', 65)).Contains("64"), "long label");
        Check(Metrics.LabelProblem("a\tb").Contains("control"), "control character");
    }

    static void TypeGuessesUseWholeWords()
    {
        Eq("projector", Metrics.GuessType("Projector 1", "device"), "Projector 1");
        Eq("microphone", Metrics.GuessType("Lectern Mic 2", "device"), "Lectern Mic 2");
        Eq("pc", Metrics.GuessType("Lectern PC", "source"), "Lectern PC");
        Eq("doc-cam", Metrics.GuessType("Doc Cam", "source"), "Doc Cam");
        Eq("", Metrics.GuessType("Doctor", "source"), "Doctor");
        Eq("help", Metrics.GuessType("Help", "control"), "Help");
        Eq("repeat", Metrics.GuessType("Volume Up", "control"), "Volume Up");
        Eq("", Metrics.GuessType("Projector", "control"), "Projector as a control");
    }

    static void AckCountsMustAddUp()
    {
        string p;
        Check(Metrics.ValidateAck(Ack(2, 1, "[{\"seq\": 3}]"), 4, out p) != null, "good ack: " + p);
        Check(Metrics.ValidateAck(Ack(2), 3, out p) == null, "short ack");
        Check(Metrics.ValidateAck("{\"ok\": true, \"count\": 2}", 2, out p) == null, "v1 ack");
        Check(Metrics.ValidateAck("", 0, out p) == null, "empty ack");
        Check(Metrics.ValidateAck("{\"ok\": true, \"accepted\": true}", 1, out p) == null, "boolean count");
        Check(Metrics.ValidateAck("{\"ok\": true, \"accepted\": 1.5}", 1, out p) == null, "fractional count");
        Check(Metrics.ValidateAck("not json", 1, out p) == null && p.Contains("JSON"), "bad JSON");
    }

    static void NameTypes()
    {
        var types = Metrics.ParseNameTypes("Podium=pc; Ask Desk = help");
        Eq("pc", types["podium"], "Podium");
        Eq("help", types["ask desk"], "Ask Desk");
        foreach (string bad in new[] { "Podium=toaster", "Podium" })
        {
            bool threw = false;
            try { Metrics.ParseNameTypes(bad); } catch (ArgumentException) { threw = true; }
            Check(threw, "accepted name types " + bad);
        }
    }

    // ----------------------------------------------------------- settings

    static void SettingsAreChecked()
    {
        var cases = new List<Tuple<MetricsOptions, string, string, string>>
        {
            Tuple.Create(new MetricsOptions(), "SCI 101", "t", "https://x/v2/ingest"),
            Tuple.Create(new MetricsOptions(), "AVSM-X", "t", "https://x/v2/ingest"),
            Tuple.Create(new MetricsOptions(), "SCI-101", "", "https://x/v2/ingest"),
            Tuple.Create(new MetricsOptions(), "SCI-101", "change-me-long-random-token", "https://x/v2/ingest"),
            Tuple.Create(Opt(o => o.BatchSize = 51), "SCI-101", "t", "https://x/v2/ingest"),
            Tuple.Create(Opt(o => o.StatusIntervalSeconds = 5), "SCI-101", "t", "https://x/v2/ingest"),
            Tuple.Create(Opt(o => o.MaxCacheSize = 10), "SCI-101", "t", "https://x/v2/ingest"),
            Tuple.Create(Opt(o => o.ProgramName = ""), "SCI-101", "t", "https://x/v2/ingest"),
            Tuple.Create(Opt(o => o.FlushIntervalSeconds = 0), "SCI-101", "t", "https://x/v2/ingest"),
            Tuple.Create(Opt(o => o.NameTypes = "Podium=toaster"), "SCI-101", "t", "https://x/v2/ingest"),
            Tuple.Create(new MetricsOptions(), "SCI-101", "t", "ftp://x"),
        };
        foreach (var c in cases)
        {
            bool threw = false;
            try { new Metrics(null, c.Item2, c.Item4, c.Item3, c.Item1, b => null, (d, a) => { }); }
            catch (ArgumentException) { threw = true; }
            Check(threw, "accepted settings for " + c.Item2 + " " + c.Item4);
        }
    }

    static void EachClientStartIsANewRun()
    {
        var h = new Harness();
        Metrics a = h.Client(), b = h.Client();
        Check(a.Run != b.Run, "same run twice");
        Eq(36, a.Run.Length, "run length");
    }

    // ----------------------------------------------------------- manifest

    static void FirstBatchHasTheManifestWithDeclaredSubjectsAndAStatus()
    {
        var h = new Harness();
        var m = h.Client(Opt(o => { o.ProgramVersion = "4.2.0"; o.Building = "SCI"; }));
        Check(m.Declare("Projector 1", "device"), "declare device");
        Check(m.Declare("Lectern PC", "source"), "declare source");
        Check(m.Declare("Help", "control"), "declare control");
        Check(m.Declare("Ceiling Sensor", "sensor"), "declare sensor");
        m.Flush();
        var body = h.Body(0);
        Eq("2.0", body["v"], "v");
        Eq("SCI-101", body["client"], "client");
        Eq(m.Run, body["run"], "run");
        Check(((string)body["agent"]).StartsWith("crestron-csharp/3."), "agent");
        Check(((string)body["sent_at"]).EndsWith("Z"), "sent_at");
        var manifest = Recs(body)[0];
        Eq(1L, manifest["seq"], "manifest seq");
        Eq("manifest", manifest["type"], "manifest type");
        Eq(Canon(J("{'name': 'Standard Classroom', 'version': '4.2.0'}")), Canon(manifest["program"]), "program");
        Eq(Canon(J("{'label': 'SCI-101', 'building': 'SCI'}")), Canon(manifest["room"]), "room");
        Eq(Canon(J("[{'id': 'main-display', 'kind': 'output', 'label': 'Main Display', 'main': true}," +
            "{'id': 'projector-1', 'kind': 'device', 'label': 'Projector 1', 'type': 'projector'}," +
            "{'id': 'lectern-pc', 'kind': 'source', 'label': 'Lectern PC', 'type': 'pc'}," +
            "{'id': 'help', 'kind': 'control', 'label': 'Help', 'role': 'help'}," +
            "{'id': 'ceiling-sensor', 'kind': 'sensor', 'label': 'Ceiling Sensor', 'type': 'occupancy'}]")),
            Canon(manifest["subjects"]), "subjects");
        Eq(Canon(J("{'interval_s': 60, 'dropped': 0, 'queued': 0, 'states': {}}")), Canon(body["status"]), "status");
    }

    static void NamesUsedLaterAreDeclaredInAPartialManifestFirst()
    {
        var h = new Harness();
        var m = h.Client();
        m.Flush();
        m.Power("Projector 1", "on", "user");
        m.Source("HDMI 1", null, "user");
        m.Flush();
        var records = Recs(h.Body(1));
        Same(new[] { "manifest", "state", "manifest", "state" }, records.Select(r => (string)r["type"]), "types");
        Eq(true, records[0]["partial"], "partial");
        Same(new[] { "projector-1", "hdmi-1" },
            records.Where(r => (string)r["type"] == "manifest").Select(r => string.Join(",", Subjects(r).Select(s => s["id"]))),
            "declared ids");
        Same(new[] { "2", "3", "4", "5" }, records.Select(r => r["seq"].ToString()), "seqs");
    }

    static void NamesUsedTogetherShareOnePartialManifest()
    {
        var h = new Harness();
        var m = h.Client();
        m.Flush();
        m.Declare("Projector 1", "device");
        m.Declare("HDMI 1", "source");
        m.Flush();
        var records = Recs(h.Body(1));
        Eq(1, records.Count, "records");
        Same(new[] { "projector-1", "hdmi-1" }, Subjects(records[0]).Select(s => (string)s["id"]), "ids");
    }

    static void DeclaredTypesAndNameTypesBeatGuesses()
    {
        var h = new Harness();
        var m = h.Client(Opt(o => o.NameTypes = "Podium=pc; Ask Desk=help"));
        m.Declare("Wall Projector", "device", "display");
        m.Declare("Cart", "device", "lift");
        m.Source("Podium");
        m.Press("Ask Desk");
        m.Flush();
        var subjects = Subjects(Recs(h.Body(0))[0]).ToDictionary(s => (string)s["id"]);
        Eq("display", subjects["wall-projector"]["type"], "declared type");
        Eq("x-lift", subjects["cart"]["type"], "x- type");
        Eq("pc", subjects["podium"]["type"], "name type");
        Eq("help", subjects["ask-desk"]["role"], "name role");
    }

    static void UnknownNamesGetTypeOtherAndControlsNoRole()
    {
        var h = new Harness();
        var m = h.Client();
        m.Power("Thing", "on");
        m.Press("Start");
        m.Flush();
        var subjects = Subjects(Recs(h.Body(0))[0]).ToDictionary(s => (string)s["id"]);
        Eq("other", subjects["thing"]["type"], "type");
        Check(!subjects["start"].ContainsKey("role"), "role sent");
    }

    static void SameIdNamesGetANumber()
    {
        var h = new Harness();
        var m = h.Client();
        m.Power("Projector 1", "on");
        m.Power("Projector-1", "on");
        m.Flush();
        Same(new[] { "main-display", "projector-1", "projector-1-2" },
            Subjects(Recs(h.Body(0))[0]).Select(s => (string)s["id"]), "ids");
        Check(h.Logged("same ID", "warning"), "no warning");
    }

    static void ADeclaredMainOutputReplacesMainDisplay()
    {
        var h = new Harness();
        var m = h.Client();
        m.Declare("Front Screen", "output", null, true);
        m.Source("Lectern PC");
        m.Flush();
        var records = Recs(h.Body(0));
        var outputs = Subjects(records[0]).Where(s => (string)s["kind"] == "output").Select(Canon);
        Same(new[] { Canon(J("{'id': 'front-screen', 'kind': 'output', 'label': 'Front Screen', 'main': true}")) },
            outputs, "outputs");
        Eq("front-screen", records[1]["subject"], "source output");
    }

    static void AMainOutputDeclaredAfterTheFirstSendUpdatesTheManifest()
    {
        var h = new Harness();
        var m = h.Client();
        m.Flush();
        m.Declare("Front Screen", "output", null, true);
        m.Flush();
        Eq(0, h.Count("warning") + h.Count("error"), "problems logged");
        var partial = Recs(h.Body(1))[0];
        Eq(true, partial["partial"], "partial");
        // In order, so an ID listed twice fails.
        Same(new[] { "front-screen:true", "main-display:" },
            Subjects(partial).Select(s => s["id"] + ":" + (s.ContainsKey("main") ? Canon(s["main"]) : "")), "subjects");
        m.Source("Lectern PC");
        m.Flush();
        Eq("front-screen", Recs(h.Last()).Last()["subject"], "source output");
    }

    // ------------------------------------------------------------- states

    static void TheCallsSendTheContractRecords()
    {
        var h = new Harness();
        var m = h.Client();
        var results = new[]
        {
            m.Power("room", "warming", "user", "Lectern Panel"),
            m.Power("Projector 1", true, "program"),
            m.Connection("Projector 1", false),
            m.Source("Lectern PC", null, "program"),
            m.Source("Doc Cam", "Side Display", "user"),
            m.Source(null),
            m.Mute("Program Audio", true, "user"),
            m.Level("Program Audio", 40.0, -20.0),
            m.Page("Home"),
            m.Page("Camera Controls", "Rear Panel"),
            m.Occupancy(true),
            m.Occupancy("vacant", "Ceiling Sensor"),
            m.Sharing("Solstice", true),
            m.Fault("Projector 1", "Lamp"),
            m.Fault("Projector 1", null),
            m.State("Lift", "Position", "down"),
            m.State("room", "Temperature Setpoint", 21.5),
        };
        Check(results.All(r => r), "a call returned false");
        m.Flush();
        Same(new[]
        {
            "room|power|\"warming\"",
            "projector-1|power|\"on\"",
            "projector-1|comms|\"offline\"",
            "main-display|source|\"lectern-pc\"",
            "side-display|source|\"doc-cam\"",
            "main-display|source|\"none\"",
            "program-audio|mute|true",
            "program-audio|level|40",
            "touch-panel|page|\"home\"",
            "rear-panel|page|\"camera-controls\"",
            "room|occupancy|\"occupied\"",
            "ceiling-sensor|occupancy|\"vacant\"",
            "solstice|sharing|true",
            "projector-1|fault|\"Lamp\"",
            "projector-1|fault|\"none\"",
            "lift|x-position|\"down\"",
            "room|x-temperature-setpoint|21.5",
        }, h.States(), "states");
        var records = h.Records().Where(r => (string)r["type"] == "state").ToList();
        Eq("user", records[0]["cause"], "cause");
        Eq("lectern-panel", records[0]["via"], "via");
        Eq(-20L, records[7]["db"], "db");
        Check(!records[2].ContainsKey("cause"), "cause on a connection");
        var subjects = Subjects(Recs(h.Body(0))[0]).ToDictionary(s => (string)s["id"]);
        Eq("panel", subjects["lectern-panel"]["kind"], "via kind");
        Eq("wireless", subjects["solstice"]["type"], "sharing type");
        Eq("device", subjects["lift"]["kind"], "x- subject kind");
        Eq("output", subjects["side-display"]["kind"], "named output");
        Eq("occupancy", subjects["ceiling-sensor"]["type"], "sensor type");
        Eq(0, h.Count("warning") + h.Count("error"), "problems logged");
    }

    static void ARepeatedStateIsNotSentAgain()
    {
        var h = new Harness();
        var m = h.Client();
        m.Power("room", "on");
        Check(m.Power("room", "on", "user"), "repeat returned false");
        m.Mute("Mic", false);
        m.Mute("Mic", 0 == 1);
        m.Power("room", "off");
        m.Flush();
        Same(new[] { "room|power|\"on\"", "mic|mute|false", "room|power|\"off\"" }, h.States(), "states");
    }

    static void OnlyTheNewestQueuedLevelIsSent()
    {
        var h = new Harness();
        var m = h.Client();
        foreach (int v in new[] { 10, 20, 30 }) { m.Level("Program Audio", v); }
        m.Flush();
        Same(new[] { "program-audio|level|30" }, h.States(), "levels");
        m.Level("Program Audio", 31);
        m.Level("Program Audio", 32.04);
        m.Flush();
        Same(new[] { "program-audio|level|30", "program-audio|level|32" }, h.States(), "levels after a send");
    }

    static void MuteGoesToADeviceAndConnectionToAPanel()
    {
        var h = new Harness();
        var m = h.Client();
        m.Power("Lectern Mic", "on");
        m.Mute("Lectern Mic", true);
        m.Declare("Lectern Panel", "panel");
        m.Connection("Lectern Panel", true);
        m.Flush();
        Same(new[] { "lectern-mic|power|\"on\"", "lectern-mic|mute|true", "lectern-panel|comms|\"online\"" },
            h.States(), "states");
    }

    static void InvalidCallsAreLoggedAndNotSent()
    {
        var h = new Harness();
        var m = h.Client();
        var calls = new List<Func<bool>>
        {
            () => m.Power("room", "standby"),
            () => m.Power("", "on"),
            () => m.Power("!!!", "on"),
            () => m.Power(null, "on"),
            () => m.Connection(new string('x', 65), true),
            () => m.Level("Program", 101),
            () => m.Level("Program", double.NaN),
            () => m.Level("Program", 50, double.PositiveInfinity),
            () => m.Mute(null, true),
            () => m.Page("!!!"),
            () => m.Occupancy("maybe"),
            () => m.Fault("Projector", new string('x', 65)),
            () => m.State("Lift", "power", "on"),
            () => m.State("Lift", "Position", new object()),
            () => m.State("Lift", "Position", null),
            () => m.Event("Lift", "", null),
            () => m.Event("Lift", "Stuck", new List<int>()),
            () => m.Measure("Projector", "Lamp Hours", double.NaN),
            () => m.Measure("Projector", "!!!", 1),
            () => m.Declare("Thing", "robot"),
            () => m.Declare("Help", "control", "toaster"),
            () => m.Declare("Room", "device"),
            () => m.Declare("Mixer", "audio", "dsp"),
            () => m.Declare("Projector", "device", null, true),
        };
        for (int i = 0; i < calls.Count; i++) { Check(!calls[i](), "invalid call " + i + " returned true"); }
        m.Flush();
        Same(new string[0], h.States(), "states");
        Eq(calls.Count, h.Count("error"), "errors logged");
    }

    static void AnUnknownCauseIsLoggedAndLeftOut()
    {
        var h = new Harness();
        var m = h.Client();
        Check(m.Power("room", "on", "usr"), "power with a bad cause");
        m.Power("Projector", "on", "program", "Panel");
        m.Flush();
        var records = h.Records().Where(r => (string)r["type"] == "state").ToList();
        Check(!records[0].ContainsKey("cause"), "bad cause sent");
        Check(!records[1].ContainsKey("via"), "via sent without cause user");
        Check(h.Logged("cause 'usr'", "error"), "bad cause not logged");
        Check(h.Logged("via is only sent with cause user", "warning"), "via not logged");
    }

    // --------------------------------------------------- events, measures

    static void ControlEvents()
    {
        var h = new Harness();
        var m = h.Client();
        m.Press("Help");
        m.Hold("Volume Up");
        m.Release("Volume Up");
        m.Event("room", "Fire Alarm", true);
        m.Event("Lift", "x-stuck", 3);
        m.Flush();
        Same(new[] { "help|pressed|null", "volume-up|held|null", "volume-up|released|null", "room|x-fire-alarm|true",
            "lift|x-stuck|3" },
            h.Records().Where(r => (string)r["type"] == "event")
                .Select(r => r["subject"] + "|" + r["event"] + "|" + (r.ContainsKey("value") ? Canon(r["value"]) : "null")),
            "events");
        var subjects = Subjects(Recs(h.Body(0))[0]).ToDictionary(s => (string)s["id"]);
        Eq("repeat", subjects["volume-up"]["role"], "role");
    }

    static void MeasuresRepeatAtMostHourlyUnlessChanged()
    {
        var h = new Harness();
        var m = h.Client();
        DateTime now = DateTime.UtcNow;
        m.Clock = () => now;
        m.Measure("Projector 1", "Lamp Hours", 1200.0);
        m.Measure("Projector 1", "lamp_hours", 1200);
        m.Measure("Projector 1", "lamp_hours", 1201);
        m.Measure("Projector 1", "Fan Speed", 3);
        now = now.AddMinutes(59);
        m.Measure("Projector 1", "lamp-hours", 1201);
        now = now.AddMinutes(2);
        m.Measure("Projector 1", "lamp_hours", 1201);
        m.Flush();
        Same(new[] { "projector-1|lamp_hours|1200", "projector-1|lamp_hours|1201", "projector-1|x-fan-speed|3",
            "projector-1|lamp_hours|1201" },
            h.Records().Where(r => (string)r["type"] == "measure").Select(r => r["subject"] + "|" + r["name"] + "|" + Canon(r["value"])),
            "measures");
    }

    // ----------------------------------------------------------- delivery

    static void AFullBatchIsSentAtOnceAndOthersAfterTheFlushInterval()
    {
        var h = new Harness();
        var m = h.Client(Opt(o => o.BatchSize = 3));
        foreach (string name in new[] { "A", "B", "C" }) { m.Declare(name, "control"); }
        m.Flush();
        Eq(1, h.Bodies.Count, "bodies");
        m.Press("A");
        Eq(1, h.Bodies.Count, "bodies after one press");
        Check(h.Scheduled.Any(s => s.Key == 5), "no flush after 5 s");
        m.Press("B");
        m.Press("C");
        Eq(2, h.Bodies.Count, "bodies after a full batch");
        Eq(3, Recs(h.Body(1)).Count, "records in the full batch");
    }

    static void TheBodyStaysUnderTheLimit()
    {
        var h = new Harness();
        var m = h.Client(Opt(o => { o.BatchSize = 50; o.MaxCacheSize = 500; }));
        for (int i = 0; i < 250; i++) { m.Declare("Device " + i + " " + new string('x', 50), "device"); }
        m.Flush();
        Check(Encoding.UTF8.GetByteCount(h.Bodies[0]) < 64 * 1024, "first body over 64 KB");
        m.BodyBudget = 3000;
        for (int i = 0; i < 40; i++) { m.State("Device " + i + " " + new string('x', 50), "Note", new string('y', 64)); }
        Eq(1, h.Bodies.Count, "sent before the flush");
        m.Flush();
        int count = Recs(h.Body(1)).Count;
        Check(count > 0 && count < 40, "batch not ended early: " + count);
        Check(Encoding.UTF8.GetByteCount(h.Bodies[1]) < 3000 + 400, "body over budget");
        Eq(40 - count, m.Queue.Count, "records left queued");
    }

    static void TheStatusTimerSendsAStatusWithNoRecords()
    {
        var h = new Harness();
        var m = h.Client();
        m.Flush();
        m.Power("room", "on");
        m.Flush();
        var status = h.Scheduled.Where(s => s.Key == 60).Select(s => s.Value).ToList();
        Eq(1, status.Count, "status timers");
        status[0]();
        var body = h.Last();
        Eq(0, Recs(body).Count, "records");
        Eq(Canon(J("{'room': {'power': 'on'}}")), Canon(((Dictionary<string, object>)body["status"])["states"]), "states");
        Eq(2, h.Scheduled.Count(s => s.Key == 60), "status not rescheduled");
        m.StatusTick();
        Eq(4, h.Bodies.Count, "StatusTick did not send");
    }

    static void FailuresRequeueAheadKeepingSeqAndAt()
    {
        var h = new Harness();
        var m = h.Client();
        m.Press("Help");
        h.Answers.Enqueue(new WebException("refused"));
        m.Flush();
        var first = Recs(h.Body(0));
        Eq("Retrying", m.DeliveryStatus, "status after a failure");
        Check(h.Logged("Requeued 2 records", "warning"), "requeue not logged");
        Check(m.LastError.StartsWith("Network"), "last error " + m.LastError);
        m.Press("Help");
        m.Flush();
        var second = Recs(h.Body(1));
        Same(first.Select(Canon), second.Take(2).Select(Canon), "retried records");
        Same(new[] { "1", "2", "3" }, second.Select(r => r["seq"].ToString()), "seqs");
        Check(h.Body(1).ContainsKey("status"), "status lost");
        Eq("OK", m.DeliveryStatus, "status after recovery");
        Eq("", m.LastError, "last error after recovery");
        Check(h.Logged("Delivery recovered", "info"), "recovery not logged");
    }

    static void RetryableAnswers()
    {
        var answers = new object[]
        {
            Answer(503, "unavailable"), new TimeoutException("slow"), new WebException("timed out"),
            Ack(5), "{\"ok\": true, \"count\": 2}", "{\"ok\": false}", Answer(500, ""),
        };
        foreach (object answer in answers)
        {
            var h = new Harness();
            var m = h.Client();
            h.Answers.Enqueue(answer);
            m.Flush();
            Eq(1, h.Bodies.Count, "sends for " + answer);
            Eq(1, m.Queue.Count, "queued after " + answer);
            Eq(1L, m.Queue[0].Seq, "seq after " + answer);
            Eq("Retrying", m.DeliveryStatus, "status after " + answer);
        }
    }

    static void BackoffWaitsAndAnExplicitFlushDoesNot()
    {
        var h = new Harness();
        var m = h.Client();
        h.Answers.Enqueue(Answer(503, ""));
        m.Flush();
        h.Scheduled.Clear();
        m.StatusTick();
        Eq(1, h.Bodies.Count, "sent while backing off");
        Check(h.Scheduled.Any(s => s.Key > 4 && s.Key <= 5), "no retry after the backoff");
        m.Flush();
        Eq(2, h.Bodies.Count, "explicit flush waited");
    }

    static void RateLimitsWaitForRetryAfter()
    {
        var h = new Harness();
        var m = h.Client();
        h.Answers.Enqueue(Answer(429, "", "120"));
        m.Flush();
        Eq(1, m.Queue.Count, "queued after 429");
        Check(h.Logged("rate limited", "warning"), "429 not logged");
        // The flush timer that was already waiting, and new records, wait too.
        var pending = h.Scheduled.Where(s => s.Key == 5).Select(s => s.Value).ToList();
        h.Scheduled.Clear();
        pending[0]();
        m.Press("Help");
        m.StatusTick();
        Eq(1, h.Bodies.Count, "sent before Retry-After");
        Check(h.Scheduled.Max(s => s.Key) > 110, "did not wait for Retry-After");
        // An explicit flush sends at once.
        m.Flush();
        Eq(2, h.Bodies.Count, "explicit flush waited");
    }

    static void RefusedBatchesAreDroppedWithTheProblemLogged()
    {
        var h = new Harness();
        var m = h.Client();
        h.Answers.Enqueue(Answer(400,
            "{\"type\": \"about:blank\", \"code\": \"invalid_envelope\", \"detail\": \"client is not a room name\"}"));
        m.Flush();
        Eq(0, m.Queue.Count, "queued after 400");
        Check(h.Logged("HTTP 400 invalid_envelope client is not a room name", "error"), "problem not logged");
        Check(m.LastError.Contains("records dropped"), "last error " + m.LastError);
        foreach (int code in new[] { 401, 403, 405, 413, 415 })
        {
            h.Answers.Enqueue(Answer(code, "not json"));
            m.Press("Help");
            m.Flush();
            Eq(0, m.Queue.Count, "queued after " + code);
            Check(h.Logged("HTTP " + code + " not json", "error"), code + " not logged");
        }
    }

    static void RejectionsAndWarningsAreLoggedNotRetried()
    {
        var h = new Harness();
        var m = h.Client();
        m.Power("room", "on");
        h.Answers.Enqueue(Ack(1, 0, "[{\"index\": 1, \"seq\": 2, \"code\": \"invalid_value\", \"detail\": \"bad\"}]",
            "[{\"code\": \"clock_skew\", \"detail\": \"312 s behind\"}, {\"index\": 0, \"seq\": 1, \"code\": \"undeclared_subject\", \"detail\": \"x\\u00e9\"}]"));
        m.Flush();
        Eq(0, m.Queue.Count, "queued after 200");
        Check(h.Logged("rejected record seq 2: invalid_value bad", "error"), "rejection not logged");
        Check(h.Logged("Server warning: clock_skew 312 s behind", "warning"), "warning not logged");
        Check(h.Logged("Server warning for seq 1: undeclared_subject xé", "warning"), "record warning not logged");
        Eq("OK", m.DeliveryStatus, "status");
        Check(m.LastError.Contains("1 records rejected; first: invalid_value"), "last error " + m.LastError);
    }

    static void AFullQueueDropsTheOldestRecordsButNotManifests()
    {
        var h = new Harness();
        var m = h.Client(Opt(o => { o.BatchSize = 2; o.MaxCacheSize = 3; }));
        for (int i = 0; i < 10; i++) { h.Answers.Enqueue(new WebException("down")); }
        for (int i = 0; i < 5; i++) { m.Press("Button " + i); }
        Eq("manifest", m.Queue[0].Type, "first queued");
        Eq(3, m.Queue.Count, "queued");
        Check(m.Dropped > 0, "nothing dropped");
        Eq("Dropping", m.DeliveryStatus, "status");
        Check(h.Logged("Queue full", "warning"), "drop not logged");
        h.Answers.Clear();
        m.Flush();
        Eq((long)m.Dropped, ((Dictionary<string, object>)h.Last()["status"])["dropped"], "status dropped");
    }

    static void AFailingLoggerDoesNotStopDelivery()
    {
        var bodies = new List<string>();
        var m = new Metrics((msg, level) => { throw new Exception("log full"); }, "SCI-101", "https://x/v2/ingest", "t",
            null, b => { bodies.Add(Encoding.UTF8.GetString(b)); return Answer(200, "garbage"); }, (d, a) => { if (d == 0) { a(); } });
        Check(m.Power("room", "on"), "power");
        Check(!m.Power("room", "standby"), "invalid power");
        m.Flush();
        Eq(1, bodies.Count, "bodies");
    }

    static void CallsAfterDisposeAreRefused()
    {
        var h = new Harness();
        var m = h.Client();
        m.Dispose();
        Check(!m.Press("Help"), "press after dispose");
        m.Flush();
        Eq(0, h.Bodies.Count, "sent after dispose");
    }

    // The real HTTP request, against a local listener.
    static void TheRequestHasTheTokenAndJson()
    {
        var tcp = new System.Net.Sockets.TcpListener(IPAddress.Loopback, 0);
        tcp.Start();
        int port = ((IPEndPoint)tcp.LocalEndpoint).Port;
        tcp.Stop();
        var listener = new HttpListener();
        listener.Prefixes.Add("http://127.0.0.1:" + port + "/");
        listener.Start();
        try
        {
            string method = null, auth = null, type = null, body = null;
            var served = new System.Threading.ManualResetEvent(false);
            listener.BeginGetContext(ar =>
            {
                var ctx = listener.EndGetContext(ar);
                method = ctx.Request.HttpMethod;
                auth = ctx.Request.Headers["Authorization"];
                type = ctx.Request.ContentType;
                using (var reader = new System.IO.StreamReader(ctx.Request.InputStream)) { body = reader.ReadToEnd(); }
                byte[] answer = Encoding.UTF8.GetBytes("{\"code\": \"rate_limited\"}");
                ctx.Response.StatusCode = 429;
                ctx.Response.Headers["Retry-After"] = "30";
                ctx.Response.ContentType = "application/problem+json";
                ctx.Response.OutputStream.Write(answer, 0, answer.Length);
                ctx.Response.Close();
                served.Set();
            }, null);
            var logs = new List<string>();
            var m = new Metrics((msg, level) => { lock (logs) { logs.Add(level + ":" + msg); } }, "SCI-101",
                "http://127.0.0.1:" + port + "/v2/ingest", "test-token",
                Opt(o => { o.RequestTimeoutSeconds = 5; o.StatusIntervalSeconds = 3600; o.FlushIntervalSeconds = 1; }),
                null, null);
            using (m)
            {
                m.Flush();
                Check(served.WaitOne(10000), "no request arrived");
                var deadline = DateTime.UtcNow.AddSeconds(10);
                while (m.DeliveryStatus == "OK" && DateTime.UtcNow < deadline) { System.Threading.Thread.Sleep(20); }
            }
            Eq("POST", method, "method");
            Eq("Bearer test-token", auth, "authorization");
            Eq("application/json", type, "content type");
            Eq("2.0", ((Dictionary<string, object>)MiniJson.Parse(body))["v"], "body");
            lock (logs)
            {
                Check(logs.Any(l => l.Contains("records in 30s")), "Retry-After not used: " + string.Join(" | ", logs));
            }
        }
        finally
        {
            listener.Close();
        }
    }

    public static int Run()
    {
        var checks = typeof(CrestronChecks).GetMethods(System.Reflection.BindingFlags.Static | System.Reflection.BindingFlags.NonPublic)
            .Where(mi => mi.GetParameters().Length == 0 && mi.ReturnType == typeof(void)).ToList();
        var failed = new List<string>();
        foreach (var check in checks)
        {
            try { check.Invoke(null, null); }
            catch (System.Reflection.TargetInvocationException ex)
            {
                failed.Add(check.Name + ": " + ex.InnerException.Message);
            }
        }

        foreach (string f in failed) { Console.Error.WriteLine("FAIL " + f); }
        if (failed.Count > 0) { throw new Exception(failed.Count + " of " + checks.Count + " Crestron checks failed"); }
        return checks.Count;
    }
}
}
'@
Add-Type -TypeDefinition ($clientSource + [Environment]::NewLine + $testSource)
$count = [CrestronTests.CrestronChecks]::Run()
Write-Output "Crestron offline checks passed ($count checks)"
