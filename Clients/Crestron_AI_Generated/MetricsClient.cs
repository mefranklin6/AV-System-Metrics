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
    /// Optional settings for <see cref="Metrics"/>. Every property has a default.
    /// </summary>
    public sealed class MetricsOptions
    {
        public MetricsOptions()
        {
            ProgramName = "Control program";
            BatchSize = 25;
            FlushIntervalSeconds = 5;
            StatusIntervalSeconds = 60;
            MaxCacheSize = 500;
            RequestTimeoutSeconds = 10;
            Agent = Metrics.DefaultAgent;
        }

        /// <summary>The control program's name, for the manifest (64 characters at most).</summary>
        public string ProgramName { get; set; }

        /// <summary>The program's version, or null.</summary>
        public string ProgramVersion { get; set; }

        /// <summary>Text that changes when the room configuration changes, or null.</summary>
        public string ProgramConfig { get; set; }

        /// <summary>The room's name as people say it; null means the processor name.</summary>
        public string RoomLabel { get; set; }

        /// <summary>Building code used for grouping, or null.</summary>
        public string Building { get; set; }

        /// <summary>
        /// Types and roles that replace the guesses from names, as Name=type
        /// pairs: "Podium=pc; Ask Desk=help".
        /// </summary>
        public string NameTypes { get; set; }

        /// <summary>Records per request, 1 to 50.</summary>
        public int BatchSize { get; set; }

        /// <summary>Seconds a record waits before it is sent, more than 0 and at most 3600.</summary>
        public double FlushIntervalSeconds { get; set; }

        /// <summary>Seconds between status snapshots, 10 to 3600.</summary>
        public int StatusIntervalSeconds { get; set; }

        /// <summary>Records kept while the server cannot be reached; at least BatchSize.</summary>
        public int MaxCacheSize { get; set; }

        /// <summary>Seconds to wait for the server's answer.</summary>
        public double RequestTimeoutSeconds { get; set; }

        /// <summary>Client module name and version sent with every request.</summary>
        public string Agent { get; set; }
    }

    /// <summary>
    /// Reports what happens in a room to an AV System Metrics server under
    /// ingest contract v2 (POST /v2/ingest).
    /// </summary>
    /// <remarks>
    /// Every call returns true when a record was queued (or nothing needed
    /// sending, such as a state that repeats the last value) and false when
    /// the call was invalid; the reason is logged as an error. Calls never
    /// throw and never wait for the network: records are queued and sent in
    /// batches from a timer.
    /// </remarks>
    public sealed class Metrics : IDisposable
    {
        /// <summary>Client version, sent in the agent text.</summary>
        public const string Version = "3.0.0";

        public const string DefaultAgent = "crestron-csharp/" + Version;

        public const string StatusOk = "OK";
        public const string StatusRetrying = "Retrying";
        public const string StatusDropping = "Dropping";

        private const string ContractVersion = "2.0";
        private const int IdMax = 64;
        private const int LabelMax = 64;
        private const int MaxBatchSize = 50;
        private const int MaxManifestSubjects = 256;
        private const int MaxStatusBytes = 8192;
        private const double MeasureRepeatSeconds = 3600;
        private const double MaxBackoffSeconds = 300;
        private const string PlaceholderToken = "change-me-long-random-token";
        private const string MainOutputLabel = "Main Display";
        private const string DefaultPanelLabel = "Touch Panel";

        private static readonly string[] Kinds = { "device", "output", "source", "audio", "panel", "control", "sensor" };
        private static readonly string[] DeviceTypes =
        {
            "projector", "display", "camera", "microphone", "speaker", "dsp", "switcher", "codec",
            "wireless-presentation", "lighting", "screen", "shade", "other"
        };
        private static readonly string[] SourceTypes =
        {
            "pc", "laptop", "hdmi", "usb-c", "doc-cam", "wireless", "camera", "codec", "streaming",
            "tv", "disc", "other"
        };
        private static readonly string[] SensorTypes = { "occupancy" };
        private static readonly string[] Roles = { "help", "navigation", "repeat" };
        private static readonly string[] PowerValues = { "off", "warming", "on", "cooling" };
        private static readonly string[] Causes = { "user", "schedule", "inactivity", "remote", "restore", "program", "device" };
        private static readonly string[] Measures = { "lamp_hours", "laser_hours", "filter_hours", "power_hours", "temperature_c" };

        // Attributes with their own method; State() takes x- attributes.
        private static readonly string[] StandardAttributes =
        {
            "power", "comms", "source", "mute", "level", "page", "occupancy", "sharing", "fault"
        };

        private static readonly string[] AttributeMethods =
        {
            "Power", "Connection", "Source", "Mute", "Level", "Page", "Occupancy", "Sharing", "Fault"
        };

        // Words that suggest a type or role, checked in order; the first match
        // wins. A phrase matches whole words of the name ("Doc Cam" matches
        // "Doc Cam 1", not "Doctor"). The Developer Guide lists the same words.
        private static readonly string[][] DeviceGuesses =
        {
            new[] { "microphone", "mic", "mics", "microphone", "microphones", "lavalier", "lav" },
            new[] { "screen", "screen", "projection screen" },
            new[] { "shade", "shade", "shades", "blind", "blinds" },
            new[] { "lighting", "light", "lights", "lighting" },
            new[] { "projector", "projector", "proj" },
            new[] { "display", "display", "monitor", "tv", "lcd", "led wall", "flat panel", "video wall" },
            new[] { "camera", "camera", "cam", "ptz" },
            new[] { "speaker", "speaker", "speakers" },
            new[] { "dsp", "dsp", "audio processor" },
            new[] { "switcher", "switcher", "switch", "matrix", "scaler" },
            new[] { "codec", "codec", "vtc" },
            new[] { "wireless-presentation", "wireless", "solstice", "airmedia", "clickshare", "sharelink" },
        };

        private static readonly string[][] SourceGuesses =
        {
            new[] { "doc-cam", "doc cam", "doccam", "document camera", "visualizer" },
            new[] { "laptop", "laptop", "guest" },
            new[] { "pc", "pc", "computer", "desktop", "mac", "workstation" },
            new[] { "wireless", "wireless", "solstice", "airmedia", "clickshare", "sharelink", "airplay", "miracast" },
            new[] { "usb-c", "usb c", "usbc" },
            new[] { "hdmi", "hdmi" },
            new[] { "streaming", "stream", "streaming", "apple tv", "roku", "chromecast" },
            new[] { "tv", "tv", "cable", "iptv" },
            new[] { "disc", "disc", "dvd", "blu ray", "bluray" },
            new[] { "codec", "codec", "vtc", "zoom", "teams" },
            new[] { "camera", "camera", "cam", "ptz" },
        };

        private static readonly string[][] RoleGuesses =
        {
            new[] { "help", "help" },
            new[] { "navigation", "nav", "navigation", "page", "menu", "tab", "back", "home" },
            new[] { "repeat", "up", "down", "volume", "vol", "zoom", "pan", "tilt", "focus", "left", "right", "in", "out",
                "slider", "sldr", "fader" },
        };

        private readonly object syncRoot = new object();
        private readonly Action<string, string> logger;
        private readonly string processorName;
        private readonly string uri;
        private readonly string bearerToken;
        private readonly int batchSize;
        private readonly double flushInterval;
        private readonly int statusInterval;
        private readonly int maxCacheSize;
        private readonly double requestTimeout;
        private readonly string agent;
        private readonly string run;
        private readonly Dictionary<string, string> nameTypes;

        private readonly Func<byte[], HttpAnswer> sender;
        private readonly Action<double, Action> scheduler;

        private readonly Registry registry = new Registry();
        private readonly Record manifest;
        private string mainOutput;

        // Records waiting to be sent; those already sent once keep their Seq.
        internal readonly List<Record> Queue = new List<Record>();
        private long nextSeq = 1;

        // Last value sent for each subject and attribute, for repeats and the status.
        private readonly Dictionary<string, Dictionary<string, object>> states =
            new Dictionary<string, Dictionary<string, object>>();
        private readonly Dictionary<string, MeasureMark> measures = new Dictionary<string, MeasureMark>();

        private long dropped;
        private bool statusDue = true;
        private bool flushScheduled;
        private bool sending;
        private int failures;
        private DateTime? firstFailureUtc;
        private bool droppedWhileFailing;
        private DateTime notBeforeUtc = DateTime.MinValue;
        private string lastError = string.Empty;
        private bool statusSizeLogged;
        private bool disposed;
        private Timer flushTimer;
        private Timer statusTimer;

        // Bytes a request body may use; the server's limit is 64 KB.
        internal int BodyBudget = 60000;

        // The clock, replaceable for tests.
        internal Func<DateTime> Clock = UtcNow;

        public Metrics(Action<string, string> logger, string processorName, string uri, string bearerToken)
            : this(logger, processorName, uri, bearerToken, null, null, null)
        {
        }

        public Metrics(
            Action<string, string> logger,
            string processorName,
            string uri,
            string bearerToken,
            MetricsOptions options)
            : this(logger, processorName, uri, bearerToken, options, null, null)
        {
        }

        /// <summary>
        /// sender replaces the HTTP request and scheduler replaces the timers
        /// (a delay of 0 means "run now in the background").
        /// </summary>
        internal Metrics(
            Action<string, string> logger,
            string processorName,
            string uri,
            string bearerToken,
            MetricsOptions options,
            Func<byte[], HttpAnswer> sender,
            Action<double, Action> scheduler)
        {
            if (options == null)
            {
                options = new MetricsOptions();
            }

            this.logger = logger ?? NoopLogger;
            this.processorName = processorName;
            this.uri = uri;
            this.bearerToken = bearerToken;
            this.batchSize = options.BatchSize;
            this.flushInterval = options.FlushIntervalSeconds;
            this.statusInterval = options.StatusIntervalSeconds;
            this.maxCacheSize = options.MaxCacheSize;
            this.requestTimeout = options.RequestTimeoutSeconds;
            this.agent = string.IsNullOrEmpty(options.Agent) ? DefaultAgent : options.Agent;
            this.sender = sender ?? HttpSend;
            this.scheduler = scheduler;
            this.nameTypes = ParseNameTypes(options.NameTypes);
            ValidateSettings(options);

            this.run = Guid.NewGuid().ToString();

            Subject main;
            string note;
            mainOutput = registry.Declare(MainOutputLabel, "output", null, out main, out note);
            main.Main = true;

            // The run's first manifest waits in the queue until the first send,
            // so subjects declared before then join it.
            manifest = new Record();
            manifest.Type = "manifest";
            manifest.At = Stamp();
            manifest.ProgramName = options.ProgramName;
            manifest.ProgramVersion = EmptyToNull(options.ProgramVersion);
            manifest.ProgramConfig = EmptyToNull(options.ProgramConfig);
            manifest.RoomLabel = options.RoomLabel ?? processorName;
            manifest.Building = EmptyToNull(options.Building);
            manifest.Subjects = registry.Subjects();
            Queue.Add(manifest);

            Log("Sending to " + uri + " as " + processorName + ", run " + run +
                ". Records wait in memory and are lost on restart; status every " + statusInterval +
                "s, flush every " + Number(flushInterval) + "s.", "info");
            ScheduleFlush(-1);
            ScheduleStatus();
        }

        /// <summary>ID of this program run.</summary>
        public string Run
        {
            get { return run; }
        }

        /// <summary>Records discarded in this run because the queue was full.</summary>
        public long Dropped
        {
            get { lock (syncRoot) { return dropped; } }
        }

        /// <summary>
        /// OK, Retrying (sends are failing) or Dropping (records were discarded
        /// while sends were failing).
        /// </summary>
        public string DeliveryStatus
        {
            get
            {
                lock (syncRoot)
                {
                    if (!firstFailureUtc.HasValue)
                    {
                        return StatusOk;
                    }

                    return droppedWhileFailing ? StatusDropping : StatusRetrying;
                }
            }
        }

        /// <summary>The last delivery problem, or empty after a successful send.</summary>
        public string LastError
        {
            get { lock (syncRoot) { return lastError; } }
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

                if (statusTimer != null)
                {
                    statusTimer.Dispose();
                    statusTimer = null;
                }
            }
        }

        // ------------------------------------------------------------ helpers

        /// <summary>
        /// The contract's rule for turning a name into an ID: "Projector 1"
        /// gives "projector-1". Returns "" when the name gives no usable ID,
        /// and for the name "room", which means the room itself.
        /// </summary>
        public static string MakeId(string name)
        {
            if (name == null)
            {
                return string.Empty;
            }

            StringBuilder builder = new StringBuilder();
            bool dash = false;
            string lower = name.ToLowerInvariant();
            for (int i = 0; i < lower.Length; i++)
            {
                char c = lower[i];
                if ((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'))
                {
                    builder.Append(c);
                    dash = false;
                }
                else if (!dash)
                {
                    builder.Append('-');
                    dash = true;
                }
            }

            string text = builder.ToString().Trim('-');
            if (text.Length > IdMax)
            {
                text = text.Substring(0, IdMax).Trim('-');
            }

            return text == "room" ? string.Empty : text;
        }

        /// <summary>The type (device, source) or role (control) a name suggests, or "".</summary>
        public static string GuessType(string name, string kind)
        {
            string[][] table;
            if (kind == "device")
            {
                table = DeviceGuesses;
            }
            else if (kind == "source")
            {
                table = SourceGuesses;
            }
            else if (kind == "control")
            {
                table = RoleGuesses;
            }
            else
            {
                return string.Empty;
            }

            string words = Words(name);
            for (int i = 0; i < table.Length; i++)
            {
                for (int j = 1; j < table[i].Length; j++)
                {
                    if (words.IndexOf(" " + table[i][j] + " ", StringComparison.Ordinal) >= 0)
                    {
                        return table[i][0];
                    }
                }
            }

            return string.Empty;
        }

        private static string Words(string name)
        {
            StringBuilder builder = new StringBuilder(" ");
            bool space = true;
            string lower = (name ?? string.Empty).ToLowerInvariant();
            for (int i = 0; i < lower.Length; i++)
            {
                char c = lower[i];
                if ((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'))
                {
                    builder.Append(c);
                    space = false;
                }
                else if (!space)
                {
                    builder.Append(' ');
                    space = true;
                }
            }

            if (!space)
            {
                builder.Append(' ');
            }

            return builder.ToString();
        }

        /// <summary>Why text cannot be a label, or "".</summary>
        internal static string LabelProblem(string text)
        {
            if (string.IsNullOrEmpty(text))
            {
                return "is empty";
            }

            int length = 0;
            for (int i = 0; i < text.Length; i++)
            {
                char c = text[i];
                if (c < 32 || c == 127)
                {
                    return "contains a control character";
                }

                if (!char.IsLowSurrogate(c))
                {
                    length++;
                }
            }

            if (length > LabelMax)
            {
                return "is longer than " + LabelMax + " characters";
            }

            return string.Empty;
        }

        // An x- name for an extension attribute, event or measure; "" if unusable.
        private static string XName(string text)
        {
            string id = MakeId(text);
            if (id.Length == 0)
            {
                return string.Empty;
            }

            if (id.StartsWith("x-", StringComparison.Ordinal))
            {
                return id;
            }

            id = "x-" + id;
            return (id.Length > IdMax ? id.Substring(0, IdMax) : id).Trim('-');
        }

        internal static Dictionary<string, string> ParseNameTypes(string value)
        {
            Dictionary<string, string> result = new Dictionary<string, string>();
            if (string.IsNullOrEmpty(value))
            {
                return result;
            }

            string[] parts = value.Split(';');
            for (int i = 0; i < parts.Length; i++)
            {
                string part = parts[i];
                if (part.Trim().Length == 0)
                {
                    continue;
                }

                int equals = part.IndexOf('=');
                string name = (equals < 0 ? part : part.Substring(0, equals)).Trim();
                string kind = equals < 0 ? string.Empty : part.Substring(equals + 1);
                string word = MakeId(kind);
                if (name.Length == 0 || word.Length == 0)
                {
                    string shown = part.Trim();
                    throw new ArgumentException("NameTypes entry '" + (shown.Length > 40 ? shown.Substring(0, 40) : shown) +
                        "' is not Name=type");
                }

                if (!Contains(DeviceTypes, word) && !Contains(SourceTypes, word) && !Contains(Roles, word))
                {
                    throw new ArgumentException("NameTypes: '" + kind.Trim() +
                        "' is not a device type, source type or control role");
                }

                result[name.ToLowerInvariant()] = word;
            }

            return result;
        }

        private static bool Contains(string[] values, string value)
        {
            return Array.IndexOf(values, value) >= 0;
        }

        private static string EmptyToNull(string value)
        {
            return string.IsNullOrEmpty(value) ? null : value;
        }

        private static string Short(string value)
        {
            if (value == null)
            {
                return "null";
            }

            return value.Length > 40 ? value.Substring(0, 40) : value;
        }

        private static string Cut(string value, int length)
        {
            return value.Length > length ? value.Substring(0, length) : value;
        }

        private static DateTime UtcNow()
        {
            return DateTime.UtcNow;
        }

        private string Stamp()
        {
            return Clock().ToString("yyyy-MM-dd'T'HH:mm:ss.fff'Z'", CultureInfo.InvariantCulture);
        }

        // Numbers (any numeric type) as a finite double; null otherwise.
        private static double? AsNumber(object value)
        {
            if (value == null || value is bool || value is string || value is char)
            {
                return null;
            }

            if (value is double || value is float || value is decimal || value is int || value is long ||
                value is short || value is byte || value is sbyte || value is uint || value is ulong || value is ushort)
            {
                double d = Convert.ToDouble(value, CultureInfo.InvariantCulture);
                if (double.IsNaN(d) || double.IsInfinity(d))
                {
                    return null;
                }

                return d;
            }

            return null;
        }

        private static bool IsFinite(double value)
        {
            return !double.IsNaN(value) && !double.IsInfinity(value);
        }

        // ------------------------------------------------------------ settings

        private void ValidateSettings(MetricsOptions options)
        {
            string client = processorName;
            bool clientOk = !string.IsNullOrEmpty(client) && client.Length <= 64;
            if (clientOk)
            {
                for (int i = 0; i < client.Length; i++)
                {
                    char c = client[i];
                    if (!((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
                        c == '.' || c == '_' || c == '-'))
                    {
                        clientOk = false;
                    }
                }
            }

            if (!clientOk)
            {
                throw new ArgumentException("processorName must be 1 to 64 letters, digits, dots, dashes or underscores");
            }

            if (client.ToUpperInvariant().StartsWith("AVSM-", StringComparison.Ordinal))
            {
                throw new ArgumentException("processor names starting with AVSM- are reserved for the server");
            }

            string lowerUri = (uri ?? string.Empty).ToLowerInvariant();
            if (!lowerUri.StartsWith("https://", StringComparison.Ordinal) &&
                !lowerUri.StartsWith("http://", StringComparison.Ordinal))
            {
                throw new ArgumentException("uri must start with https:// or http://");
            }

            if (string.IsNullOrEmpty(bearerToken))
            {
                throw new ArgumentException("bearerToken can not be empty");
            }

            if (bearerToken == PlaceholderToken)
            {
                throw new ArgumentException("bearerToken is still the example token; use the token from the server");
            }

            string problem = LabelProblem(options.ProgramName);
            if (problem.Length > 0)
            {
                throw new ArgumentException("ProgramName " + problem);
            }

            if (options.RoomLabel != null && LabelProblem(options.RoomLabel).Length > 0)
            {
                throw new ArgumentException("RoomLabel " + LabelProblem(options.RoomLabel));
            }

            string[] optional = { options.ProgramVersion, options.ProgramConfig, options.Building };
            string[] optionalNames = { "ProgramVersion", "ProgramConfig", "Building" };
            for (int i = 0; i < optional.Length; i++)
            {
                if (!string.IsNullOrEmpty(optional[i]) && LabelProblem(optional[i]).Length > 0)
                {
                    throw new ArgumentException(optionalNames[i] + " " + LabelProblem(optional[i]));
                }
            }

            if (LabelProblem(agent).Length > 0)
            {
                throw new ArgumentException("Agent " + LabelProblem(agent));
            }

            if (batchSize < 1 || batchSize > MaxBatchSize)
            {
                throw new ArgumentException("BatchSize must be 1 to " + MaxBatchSize);
            }

            if (!IsFinite(flushInterval) || flushInterval <= 0 || flushInterval > 3600)
            {
                throw new ArgumentException("FlushIntervalSeconds must be more than 0 and at most 3600");
            }

            if (statusInterval < 10 || statusInterval > 3600)
            {
                throw new ArgumentException("StatusIntervalSeconds must be from 10 to 3600");
            }

            if (maxCacheSize < batchSize)
            {
                throw new ArgumentException("MaxCacheSize must be at least BatchSize");
            }

            if (!IsFinite(requestTimeout) || requestTimeout <= 0)
            {
                throw new ArgumentException("RequestTimeoutSeconds must be greater than 0");
            }
        }

        private void Log(string message, string level)
        {
            // A logging failure must not interrupt queueing or delivery.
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

        private bool Invalid(string why)
        {
            Log("Not sent: " + why, "error");
            return false;
        }

        // ------------------------------------------------------------ subjects

        // The type or role for a new subject: from NameTypes if it suits this
        // kind, else guessed from the name, else fallback. Null for kinds
        // without a type or role.
        private void TypeFields(string name, string kind, string fallback, Subject fields)
        {
            string[] allowed;
            if (kind == "device")
            {
                allowed = DeviceTypes;
            }
            else if (kind == "source")
            {
                allowed = SourceTypes;
            }
            else if (kind == "control")
            {
                allowed = Roles;
            }
            else
            {
                return;
            }

            string chosen;
            if (!nameTypes.TryGetValue(name.ToLowerInvariant(), out chosen) || !Contains(allowed, chosen))
            {
                chosen = GuessType(name, kind);
                if (chosen.Length == 0)
                {
                    chosen = fallback ?? string.Empty;
                }
            }

            if (kind == "control")
            {
                if (chosen.Length > 0)
                {
                    fields.Role = chosen;
                }
            }
            else
            {
                fields.Type = chosen.Length > 0 ? chosen : "other";
            }
        }

        // Put new subjects in the run's first manifest while it waits, or in a
        // partial manifest.
        private void AddSubjects(List<Subject> entries)
        {
            lock (syncRoot)
            {
                if (manifest.Seq == 0)
                {
                    MergeSubjects(manifest.Subjects, entries);
                    return;
                }

                if (Queue.Count > 0)
                {
                    Record last = Queue[Queue.Count - 1];
                    if (last.Type == "manifest" && last.Partial && last.Seq == 0)
                    {
                        MergeSubjects(last.Subjects, entries);
                        return;
                    }
                }

                Record partial = new Record();
                partial.Type = "manifest";
                partial.At = Stamp();
                partial.Partial = true;
                partial.Subjects = new List<Subject>();
                for (int i = 0; i < entries.Count; i++)
                {
                    partial.Subjects.Add(entries[i].Clone());
                }

                if (disposed)
                {
                    return;
                }

                Queue.Add(partial);
            }

            Queued();
        }

        // Adds copies of entries to a waiting manifest's subjects; an entry
        // with an ID already listed replaces it, so no ID appears twice.
        private static void MergeSubjects(List<Subject> target, List<Subject> entries)
        {
            for (int i = 0; i < entries.Count; i++)
            {
                Subject copy = entries[i].Clone();
                int at = target.FindIndex(delegate(Subject s) { return s.Id == copy.Id; });
                if (at >= 0)
                {
                    target[at] = copy;
                }
                else
                {
                    target.Add(copy);
                }
            }
        }

        // ID for a name, declaring it when new; null after logging why not. A
        // new device, source or control without a type or role in fields gets
        // one from NameTypes or the name, else fallback.
        private string SubjectId(string name, string kind, Subject fields, string fallback)
        {
            if (name == null)
            {
                Invalid("a " + kind + " name must be text");
                return null;
            }

            name = name.Trim();
            Subject wanted = fields == null ? new Subject() : fields.Clone();
            if (wanted.Type == null && wanted.Role == null)
            {
                TypeFields(name, kind, fallback, wanted);
            }

            string sid;
            Subject entry;
            string note;
            lock (syncRoot)
            {
                sid = registry.Declare(name, kind, wanted, out entry, out note);
            }

            if (sid == null)
            {
                Invalid(note);
                return null;
            }

            if (note.Length > 0)
            {
                Log(note, "warning");
            }

            if (entry != null)
            {
                List<Subject> entries = new List<Subject>();
                entries.Add(entry);
                AddSubjects(entries);
            }

            return sid;
        }

        private string SubjectId(string name, string kind)
        {
            return SubjectId(name, kind, null, null);
        }

        private string Find(string name, string kind)
        {
            if (name == null)
            {
                return null;
            }

            lock (syncRoot)
            {
                return registry.Find(name.Trim(), kind);
            }
        }

        private static bool IsRoom(string name)
        {
            return name != null && name.Trim().ToLowerInvariant() == "room";
        }

        public bool Declare(string name, string kind)
        {
            return Declare(name, kind, null, false);
        }

        public bool Declare(string name, string kind, string typeOrRole)
        {
            return Declare(name, kind, typeOrRole, false);
        }

        /// <summary>
        /// Declares a subject so it is in the manifest before it is used.
        /// kind: device, output, source, audio, panel, control or sensor.
        /// typeOrRole: a device or source type, "occupancy" for a sensor, or
        /// help, navigation or repeat for a control; other text is sent as an
        /// x- type. main = true makes an output the room's main output.
        /// </summary>
        public bool Declare(string name, string kind, string typeOrRole, bool main)
        {
            try
            {
                kind = kind == null ? string.Empty : kind.Trim().ToLowerInvariant();
                if (!Contains(Kinds, kind))
                {
                    return Invalid("kind must be one of " + string.Join(", ", Kinds));
                }

                if (name == null || name.Trim().Length == 0)
                {
                    return Invalid("a " + kind + " name must be text");
                }

                if (IsRoom(name))
                {
                    return Invalid("the room is always declared");
                }

                Subject fields = new Subject();
                if (typeOrRole != null)
                {
                    string word = MakeId(typeOrRole);
                    if (word.Length == 0)
                    {
                        return Invalid("type '" + Short(typeOrRole) + "' gives no usable ID");
                    }

                    if (kind == "control")
                    {
                        if (!Contains(Roles, word))
                        {
                            return Invalid("a control role must be help, navigation or repeat");
                        }

                        fields.Role = word;
                    }
                    else if (kind == "device" || kind == "source" || kind == "sensor")
                    {
                        string[] allowed = kind == "device" ? DeviceTypes : kind == "source" ? SourceTypes : SensorTypes;
                        fields.Type = Contains(allowed, word) || word.StartsWith("x-", StringComparison.Ordinal)
                            ? word
                            : Cut("x-" + word, IdMax).Trim('-');
                    }
                    else
                    {
                        return Invalid("only devices, sources, sensors and controls have a type or role");
                    }
                }

                if (main && kind != "output")
                {
                    return Invalid("only an output can be the main output");
                }

                name = name.Trim();
                string known = Find(name, kind);
                if (known != null)
                {
                    if (main && known != mainOutput)
                    {
                        SetMain(known);
                    }

                    return true;
                }

                if (kind == "sensor" && fields.Type == null)
                {
                    fields.Type = "occupancy";
                }

                string sid = SubjectId(name, kind, fields, null);
                if (sid == null)
                {
                    return false;
                }

                if (main)
                {
                    SetMain(sid);
                }

                return true;
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        // Makes sid the main output; the previous one stops being main.
        private void SetMain(string sid)
        {
            List<Subject> changed = new List<Subject>();
            bool first;
            lock (syncRoot)
            {
                string old = mainOutput;
                mainOutput = sid;
                Subject oldEntry = registry.Get(old);
                if (oldEntry != null)
                {
                    oldEntry.Main = false;
                    changed.Add(oldEntry);
                }

                Subject newEntry = registry.Get(sid);
                if (newEntry != null)
                {
                    newEntry.Main = true;
                    changed.Add(newEntry);
                }

                first = manifest.Seq == 0;
                if (first)
                {
                    // Not sent yet: the default Main Display goes if it is unused.
                    if (oldEntry != null && oldEntry.Label == MainOutputLabel && !states.ContainsKey(old))
                    {
                        registry.Remove(old);
                    }

                    manifest.Subjects = registry.Subjects();
                }
            }

            if (!first)
            {
                AddSubjects(changed);
            }
        }

        // The ID for a via name, or null.
        private string Via(string via, string cause)
        {
            if (via == null)
            {
                return null;
            }

            if (cause != "user")
            {
                Log("via is only sent with cause user; ignored", "warning");
                return null;
            }

            if (via.Trim().Length == 0)
            {
                Log("via must be a panel or control name; ignored", "warning");
                return null;
            }

            string found = Find(via, null);
            return found ?? SubjectId(via, "panel");
        }

        private static string CheckCause(string cause, out string problem)
        {
            problem = string.Empty;
            if (cause == null)
            {
                return null;
            }

            string c = cause.Trim().ToLowerInvariant();
            if (Contains(Causes, c))
            {
                return c;
            }

            problem = "cause '" + Short(cause) + "' is not one of " + string.Join(", ", Causes);
            return null;
        }

        private bool Unexpected(Exception ex)
        {
            Log("Not sent: unexpected error: " + ex.Message, "error");
            return false;
        }

        private bool AppendLocked(Record record)
        {
            if (disposed)
            {
                Log("Not sent: the metrics client was disposed", "error");
                return false;
            }

            Queue.Add(record);
            return true;
        }

        // ------------------------------------------------------------- states

        private bool StateRecord(string subject, string attr, object value, string cause, string via, double? db)
        {
            string problem;
            cause = CheckCause(cause, out problem);
            if (problem.Length > 0)
            {
                // The state is still worth sending; the cause is left out.
                Log(problem + "; sent without a cause", "error");
            }

            string viaId = Via(via, cause);
            lock (syncRoot)
            {
                Dictionary<string, object> known;
                if (!states.TryGetValue(subject, out known))
                {
                    known = new Dictionary<string, object>();
                    states[subject] = known;
                }

                object last;
                if (known.TryGetValue(attr, out last) && object.Equals(last, value))
                {
                    return true;
                }

                Record record = new Record();
                record.Type = "state";
                record.At = Stamp();
                record.Subject = subject;
                record.Attr = attr;
                record.Value = value;
                record.Cause = cause;
                record.Via = viaId;
                record.Db = db;

                if (attr == "level")
                {
                    // Only the newest level per subject waits in the queue.
                    Queue.RemoveAll(delegate(Record r)
                    {
                        return r.Seq == 0 && r.Type == "state" && r.Attr == "level" && r.Subject == subject;
                    });
                }

                if (!AppendLocked(record))
                {
                    return false;
                }

                known[attr] = value;
            }

            Queued();
            return true;
        }

        public bool Power(string name, string value)
        {
            return Power(name, value, null, null);
        }

        public bool Power(string name, string value, string cause)
        {
            return Power(name, value, cause, null);
        }

        /// <summary>
        /// The room's or a device's power: off, warming, on or cooling. name
        /// "room" is the room. via names the panel or control used, with cause "user".
        /// </summary>
        public bool Power(string name, string value, string cause, string via)
        {
            try
            {
                string v = value == null ? string.Empty : value.Trim().ToLowerInvariant();
                if (!Contains(PowerValues, v))
                {
                    return Invalid("power must be off, warming, on or cooling");
                }

                if (IsRoom(name))
                {
                    return StateRecord("room", "power", v, cause, via, null);
                }

                string sid = SubjectId(name, "device");
                return sid != null && StateRecord(sid, "power", v, cause, via, null);
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        public bool Power(string name, bool on)
        {
            return Power(name, on ? "on" : "off", null, null);
        }

        public bool Power(string name, bool on, string cause)
        {
            return Power(name, on ? "on" : "off", cause, null);
        }

        public bool Power(string name, bool on, string cause, string via)
        {
            return Power(name, on ? "on" : "off", cause, via);
        }

        /// <summary>Whether the program can communicate with a device or panel.</summary>
        public bool Connection(string name, bool connected)
        {
            try
            {
                string sid = Find(name, "panel") ?? SubjectId(name, "device");
                return sid != null && StateRecord(sid, "comms", connected ? "online" : "offline", null, null, null);
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        public bool Source(string source)
        {
            return Source(source, null, null, null);
        }

        public bool Source(string source, string output)
        {
            return Source(source, output, null, null);
        }

        public bool Source(string source, string output, string cause)
        {
            return Source(source, output, cause, null);
        }

        /// <summary>
        /// The source an output shows; null or "none" for no source. output
        /// null is the main output.
        /// </summary>
        public bool Source(string source, string output, string cause, string via)
        {
            try
            {
                string outputId;
                if (output == null)
                {
                    lock (syncRoot)
                    {
                        outputId = mainOutput;
                    }
                }
                else
                {
                    outputId = SubjectId(output, "output");
                    if (outputId == null)
                    {
                        return false;
                    }
                }

                string value;
                if (source == null || source.Trim().ToLowerInvariant() == "none")
                {
                    value = "none";
                }
                else
                {
                    value = SubjectId(source, "source");
                    if (value == null)
                    {
                        return false;
                    }
                }

                return StateRecord(outputId, "source", value, cause, via, null);
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        public bool Mute(string name, bool on)
        {
            return Mute(name, on, null, null);
        }

        public bool Mute(string name, bool on, string cause)
        {
            return Mute(name, on, cause, null);
        }

        /// <summary>An audio channel's mute, or a device's (a microphone) when a device has that name.</summary>
        public bool Mute(string name, bool on, string cause, string via)
        {
            try
            {
                string sid = Find(name, "device") ?? SubjectId(name, "audio");
                return sid != null && StateRecord(sid, "mute", on, cause, via, null);
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        public bool Level(string name, double value)
        {
            return Level(name, value, null, null, null);
        }

        public bool Level(string name, double value, double db)
        {
            return Level(name, value, db, null, null);
        }

        public bool Level(string name, double value, double? db, string cause)
        {
            return Level(name, value, db, cause, null);
        }

        /// <summary>
        /// An audio channel's level from 0 to 100, with the device's own level
        /// in dB when known (db null otherwise).
        /// </summary>
        public bool Level(string name, double value, double? db, string cause, string via)
        {
            try
            {
                if (!IsFinite(value) || value < 0 || value > 100)
                {
                    return Invalid("level must be a number from 0 to 100");
                }

                if (db.HasValue && !IsFinite(db.Value))
                {
                    return Invalid("db must be a number");
                }

                string sid = SubjectId(name, "audio");
                if (sid == null)
                {
                    return false;
                }

                return StateRecord(sid, "level", Math.Round(value, 1), cause, via, db);
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        public bool Page(string page)
        {
            return Page(page, null);
        }

        /// <summary>The page or popup a panel shows. panel null is "Touch Panel".</summary>
        public bool Page(string page, string panel)
        {
            try
            {
                string pageId = MakeId(page);
                if (pageId.Length == 0)
                {
                    return Invalid("page name gives no usable ID");
                }

                string sid = SubjectId(panel ?? DefaultPanelLabel, "panel");
                return sid != null && StateRecord(sid, "page", pageId, null, null, null);
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        public bool Occupancy(bool occupied)
        {
            return Occupancy(occupied ? "occupied" : "vacant", null);
        }

        public bool Occupancy(bool occupied, string sensor)
        {
            return Occupancy(occupied ? "occupied" : "vacant", sensor);
        }

        public bool Occupancy(string value)
        {
            return Occupancy(value, null);
        }

        /// <summary>"occupied" or "vacant" (or true/false). sensor null is the room.</summary>
        public bool Occupancy(string value, string sensor)
        {
            try
            {
                string v = value == null ? string.Empty : value.Trim().ToLowerInvariant();
                if (v != "occupied" && v != "vacant")
                {
                    return Invalid("occupancy must be occupied or vacant");
                }

                if (sensor == null || IsRoom(sensor))
                {
                    return StateRecord("room", "occupancy", v, null, null, null);
                }

                Subject fields = new Subject();
                fields.Type = "occupancy";
                string sid = SubjectId(sensor, "sensor", fields, null);
                return sid != null && StateRecord(sid, "occupancy", v, null, null, null);
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        /// <summary>Whether a wireless presentation source is receiving a share.</summary>
        public bool Sharing(string source, bool active)
        {
            try
            {
                string sid = SubjectId(source, "source", null, "wireless");
                return sid != null && StateRecord(sid, "sharing", active, null, null, null);
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        /// <summary>The fault code a device reports; null or "none" when it has none.</summary>
        public bool Fault(string device, string code)
        {
            try
            {
                if (code == null || code.Trim().ToLowerInvariant() == "none")
                {
                    code = "none";
                }
                else if (LabelProblem(code.Trim()).Length > 0)
                {
                    return Invalid("a fault code must be text of 1 to 64 characters");
                }

                string sid = SubjectId(device, "device");
                return sid != null && StateRecord(sid, "fault", code.Trim(), null, null, null);
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        public bool State(string name, string attr, object value)
        {
            return State(name, attr, value, null, null);
        }

        public bool State(string name, string attr, object value, string cause)
        {
            return State(name, attr, value, cause, null);
        }

        /// <summary>
        /// Any other state, as an x- attribute ("Lift" gives x-lift). value is
        /// text of up to 64 characters, a number or true/false. name null or
        /// "room" is the room.
        /// </summary>
        public bool State(string name, string attr, object value, string cause, string via)
        {
            try
            {
                int standard = Array.IndexOf(StandardAttributes, MakeId(attr));
                if (standard >= 0)
                {
                    return Invalid("use " + AttributeMethods[standard] + "() for the " + StandardAttributes[standard] +
                        " attribute");
                }

                string x = XName(attr);
                if (x.Length == 0)
                {
                    return Invalid("attribute name gives no usable ID");
                }

                object checkedValue;
                string problem = ScalarProblem(value, "a state value", out checkedValue);
                if (problem != null)
                {
                    return Invalid(problem);
                }

                string sid = AnySubject(name);
                return sid != null && StateRecord(sid, x, checkedValue, cause, via, null);
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        // Null when value is text (a valid label), true/false or a finite
        // number; numbers come back as double.
        private static string ScalarProblem(object value, string what, out object result)
        {
            result = null;
            string text = value as string;
            if (text != null)
            {
                string problem = LabelProblem(text);
                if (problem.Length > 0)
                {
                    return what + " " + problem;
                }

                result = text;
                return null;
            }

            if (value is bool)
            {
                result = value;
                return null;
            }

            double? number = AsNumber(value);
            if (number.HasValue)
            {
                result = number.Value;
                return null;
            }

            return what + " must be text, a number or true/false";
        }

        private string AnySubject(string name)
        {
            if (name == null || IsRoom(name))
            {
                return "room";
            }

            return Find(name, null) ?? SubjectId(name, "device");
        }

        // ---------------------------------------------------- events, measures

        private bool EventRecord(string subject, string eventName, object value)
        {
            Record record = new Record();
            record.Type = "event";
            record.At = Stamp();
            record.Subject = subject;
            record.EventName = eventName;
            record.Value = value;
            lock (syncRoot)
            {
                if (!AppendLocked(record))
                {
                    return false;
                }
            }

            Queued();
            return true;
        }

        private bool ControlEvent(string control, string eventName)
        {
            try
            {
                string sid = SubjectId(control, "control");
                return sid != null && EventRecord(sid, eventName, null);
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        /// <summary>A control was pressed: one use of it.</summary>
        public bool Press(string control)
        {
            return ControlEvent(control, "pressed");
        }

        /// <summary>A control was held past the program's hold time.</summary>
        public bool Hold(string control)
        {
            return ControlEvent(control, "held");
        }

        /// <summary>A control was released. Most programs do not need it.</summary>
        public bool Release(string control)
        {
            return ControlEvent(control, "released");
        }

        public bool Event(string name, string eventName)
        {
            return Event(name, eventName, null);
        }

        /// <summary>
        /// Any other event, as an x- event ("Lift Stuck" gives x-lift-stuck),
        /// with an optional text (up to 64 characters), number or true/false.
        /// name null or "room" is the room.
        /// </summary>
        public bool Event(string name, string eventName, object value)
        {
            try
            {
                string x = XName(eventName);
                if (x.Length == 0)
                {
                    return Invalid("event name gives no usable ID");
                }

                object checkedValue = null;
                if (value != null)
                {
                    string problem = ScalarProblem(value, "an event value", out checkedValue);
                    if (problem != null)
                    {
                        return Invalid(problem);
                    }
                }

                string sid = AnySubject(name);
                return sid != null && EventRecord(sid, x, checkedValue);
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        /// <summary>
        /// A device's reading: lamp_hours, laser_hours, filter_hours,
        /// power_hours, temperature_c, or any other name as an x- measure. The
        /// same value is sent at most once an hour.
        /// </summary>
        public bool Measure(string device, string name, double value)
        {
            try
            {
                if (name == null)
                {
                    return Invalid("a measure name must be text");
                }

                string key = string.Join("_", name.Trim().ToLowerInvariant().Replace("-", " ")
                    .Split(new[] { ' ', '\t', '\r', '\n' }, StringSplitOptions.RemoveEmptyEntries));
                string measure = Contains(Measures, key) ? key : XName(name);
                if (measure.Length == 0)
                {
                    return Invalid("measure name gives no usable ID");
                }

                if (!IsFinite(value))
                {
                    return Invalid("a measure value must be a finite number");
                }

                string sid = SubjectId(device, "device");
                if (sid == null)
                {
                    return false;
                }

                lock (syncRoot)
                {
                    DateTime now = Clock();
                    string markKey = sid + "\n" + measure;
                    MeasureMark last;
                    if (measures.TryGetValue(markKey, out last) && last.Value == value &&
                        (now - last.At).TotalSeconds < MeasureRepeatSeconds)
                    {
                        return true;
                    }

                    Record record = new Record();
                    record.Type = "measure";
                    record.At = Stamp();
                    record.Subject = sid;
                    record.Name = measure;
                    record.Value = value;
                    if (!AppendLocked(record))
                    {
                        return false;
                    }

                    measures[markKey] = new MeasureMark(value, now);
                }

                Queued();
                return true;
            }
            catch (Exception ex)
            {
                return Unexpected(ex);
            }
        }

        // -------------------------------------------------------------- queue

        private void Queued()
        {
            bool full;
            lock (syncRoot)
            {
                Trim();
                full = Queue.Count >= batchSize;
            }

            if (full)
            {
                FlushCore(false);
            }
            else
            {
                ScheduleFlush(-1);
            }
        }

        // Discards the oldest records other than manifests above MaxCacheSize.
        // Call with the lock held.
        private void Trim()
        {
            int excess = Queue.Count - maxCacheSize;
            if (excess <= 0)
            {
                return;
            }

            List<Record> kept = new List<Record>(Queue.Count);
            for (int i = 0; i < Queue.Count; i++)
            {
                Record r = Queue[i];
                if (excess > 0 && r.Type != "manifest")
                {
                    excess--;
                    dropped++;
                    continue;
                }

                kept.Add(r);
            }

            Queue.Clear();
            Queue.AddRange(kept);
            if (firstFailureUtc.HasValue)
            {
                droppedWhileFailing = true;
            }

            Log("Queue full: discarded the oldest records; " + dropped + " discarded in this run.", "warning");
        }

        // Runs callback after delaySeconds on a timer (slot 0: flush, 1:
        // status), or at once on the thread pool when delaySeconds is 0.
        private void Schedule(int slot, double delaySeconds, Action callback)
        {
            if (scheduler != null)
            {
                scheduler(delaySeconds, callback);
                return;
            }

            WaitCallback safe = delegate
            {
                try
                {
                    callback();
                }
                catch (Exception ex)
                {
                    Log("Metrics timer failed: " + ex.Message, "error");
                }
            };

            if (delaySeconds <= 0)
            {
                ThreadPool.QueueUserWorkItem(safe);
                return;
            }

            long ms = (long)Math.Ceiling(delaySeconds * 1000);
            lock (syncRoot)
            {
                if (disposed)
                {
                    return;
                }

                Timer timer = new Timer(delegate(object state) { safe(state); }, null, ms, Timeout.Infinite);
                if (slot == 0)
                {
                    if (flushTimer != null)
                    {
                        flushTimer.Dispose();
                    }

                    flushTimer = timer;
                }
                else
                {
                    if (statusTimer != null)
                    {
                        statusTimer.Dispose();
                    }

                    statusTimer = timer;
                }
            }
        }

        // delaySeconds below 0 means the flush interval.
        private void ScheduleFlush(double delaySeconds)
        {
            lock (syncRoot)
            {
                if (flushScheduled || disposed)
                {
                    return;
                }

                flushScheduled = true;
            }

            try
            {
                Schedule(0, delaySeconds < 0 ? flushInterval : Math.Max(delaySeconds, 0.01), delegate
                {
                    lock (syncRoot)
                    {
                        flushScheduled = false;
                    }

                    FlushCore(false);
                });
            }
            catch (Exception ex)
            {
                lock (syncRoot)
                {
                    flushScheduled = false;
                }

                Log("Could not schedule a flush: " + ex.Message, "error");
            }
        }

        private void ScheduleStatus()
        {
            try
            {
                Schedule(1, statusInterval, delegate
                {
                    try
                    {
                        StatusTick();
                    }
                    finally
                    {
                        lock (syncRoot)
                        {
                            if (!disposed)
                            {
                                ScheduleStatus();
                            }
                        }
                    }
                });
            }
            catch (Exception ex)
            {
                Log("Could not schedule the status: " + ex.Message, "error");
            }
        }

        /// <summary>
        /// The status timer: the next batch carries a status, even with no
        /// records. Runs by itself every StatusIntervalSeconds.
        /// </summary>
        public void StatusTick()
        {
            lock (syncRoot)
            {
                statusDue = true;
            }

            FlushCore(false);
        }

        /// <summary>
        /// Sends the next batch now, even while waiting to retry. Sends also
        /// happen by themselves after the flush interval, when BatchSize
        /// records are waiting and when a status is due.
        /// </summary>
        public void Flush()
        {
            FlushCore(true);
        }

        // Moves the next records into a batch and numbers them. Call with the
        // lock held.
        private List<Record> TakeBatch()
        {
            List<Record> records = new List<Record>();
            int size = 400;
            while (Queue.Count > 0 && records.Count < batchSize)
            {
                Record r = Queue[0];
                int n = Encoding.UTF8.GetByteCount(RecordJson(r)) + 30;
                if (records.Count > 0 && size + n > BodyBudget)
                {
                    break;
                }

                if (r.Seq == 0)
                {
                    r.Seq = nextSeq;
                    nextSeq++;
                }

                records.Add(r);
                Queue.RemoveAt(0);
                size += n;
            }

            return records;
        }

        // Sends the next batch. Unless now is true, waits while a failed send
        // backs off or the server asked to wait (429 Retry-After).
        private void FlushCore(bool now)
        {
            List<Record> records;
            bool withStatus;
            lock (syncRoot)
            {
                if (disposed)
                {
                    return;
                }

                if (sending)
                {
                    ScheduleFlush(-1);
                    return;
                }

                double wait = (notBeforeUtc - Clock()).TotalSeconds;
                if (!now && wait > 0)
                {
                    flushScheduled = false;
                    ScheduleFlush(wait);
                    return;
                }

                records = TakeBatch();
                withStatus = statusDue;
                if (records.Count == 0 && !withStatus)
                {
                    return;
                }

                sending = true;
                statusDue = false;
            }

            try
            {
                Schedule(2, 0, delegate { Send(records, withStatus); });
            }
            catch (Exception ex)
            {
                Log("Could not start a send: " + ex.Message + ". Requeueing " + records.Count + " records.", "error");
                lock (syncRoot)
                {
                    sending = false;
                    Queue.InsertRange(0, records);
                    statusDue = statusDue || withStatus;
                }

                ScheduleFlush(-1);
            }
        }

        private void Send(List<Record> records, bool withStatus)
        {
            double? retryIn = null;
            try
            {
                retryIn = Deliver(records, withStatus);
            }
            finally
            {
                bool more;
                lock (syncRoot)
                {
                    sending = false;
                    more = Queue.Count > 0;
                    if (retryIn.HasValue)
                    {
                        notBeforeUtc = Clock().AddSeconds(retryIn.Value);
                    }
                }

                if (retryIn.HasValue)
                {
                    ScheduleFlush(retryIn.Value);
                }
                else if (more)
                {
                    ScheduleFlush(-1);
                }
            }
        }

        internal string BuildBody(List<Record> records, bool withStatus)
        {
            StringBuilder builder = new StringBuilder();
            builder.Append("{\"v\":\"").Append(ContractVersion).Append("\"");
            builder.Append(",\"client\":").Append(JsonString(processorName));
            builder.Append(",\"run\":\"").Append(run).Append("\"");
            builder.Append(",\"sent_at\":\"").Append(Stamp()).Append("\"");
            builder.Append(",\"agent\":").Append(JsonString(agent));
            builder.Append(",\"records\":[");
            for (int i = 0; i < records.Count; i++)
            {
                if (i > 0)
                {
                    builder.Append(",");
                }

                builder.Append(RecordJson(records[i]));
            }

            builder.Append("]");
            if (withStatus)
            {
                builder.Append(",\"status\":").Append(StatusJson());
            }

            builder.Append("}");
            return builder.ToString();
        }

        // The status snapshot as JSON.
        internal string StatusJson()
        {
            string json;
            lock (syncRoot)
            {
                StringBuilder builder = new StringBuilder();
                builder.Append("{\"interval_s\":").Append(statusInterval.ToString(CultureInfo.InvariantCulture));
                builder.Append(",\"dropped\":").Append(dropped.ToString(CultureInfo.InvariantCulture));
                builder.Append(",\"queued\":").Append(Queue.Count.ToString(CultureInfo.InvariantCulture));
                builder.Append(",\"states\":{");
                bool firstSubject = true;
                foreach (KeyValuePair<string, Dictionary<string, object>> subject in states)
                {
                    if (subject.Value.Count == 0)
                    {
                        continue;
                    }

                    builder.Append(firstSubject ? string.Empty : ",");
                    firstSubject = false;
                    builder.Append(JsonString(subject.Key)).Append(":{");
                    bool firstAttr = true;
                    foreach (KeyValuePair<string, object> attr in subject.Value)
                    {
                        builder.Append(firstAttr ? string.Empty : ",");
                        firstAttr = false;
                        builder.Append(JsonString(attr.Key)).Append(":").Append(JsonValue(attr.Value));
                    }

                    builder.Append("}");
                }

                builder.Append("}}");
                json = builder.ToString();
            }

            if (Encoding.UTF8.GetByteCount(json) > MaxStatusBytes && !statusSizeLogged)
            {
                statusSizeLogged = true;
                Log("The status is larger than " + MaxStatusBytes + " bytes, so the server will ignore it. " +
                    "Its records are still sent.", "warning");
            }

            return json;
        }

        // Sends one batch. Returns a retry delay in seconds, or null.
        private double? Deliver(List<Record> records, bool withStatus)
        {
            HttpAnswer answer;
            try
            {
                answer = sender(Encoding.UTF8.GetBytes(BuildBody(records, withStatus)));
            }
            catch (WebException ex)
            {
                Log("Network request failed: " + ex.Message + ". Will retry " + records.Count + " records.", "error");
                SetLastError(Cut("Network: " + ex.Message, 256));
                return Failed(records, withStatus);
            }
            catch (Exception ex)
            {
                Log("Send failed: " + ex.Message + ". Will retry " + records.Count + " records.", "error");
                SetLastError(Cut("Send failed: " + ex.Message, 256));
                return Failed(records, withStatus);
            }

            try
            {
                int code = answer.Status;
                if (code >= 200 && code < 300)
                {
                    string problem;
                    Dictionary<string, object> ack = ValidateAck(answer.Body, records.Count, out problem);
                    if (ack != null)
                    {
                        Delivered(records);
                        Report(ack);
                        return null;
                    }

                    Log("Server acknowledgement was not valid: " + problem + ". Will retry " + records.Count + " records.",
                        "error");
                    SetLastError(Cut("Bad acknowledgement: " + problem, 256));
                    return Failed(records, withStatus);
                }

                if (code == 429)
                {
                    SetLastError("HTTP 429 rate limited");
                    double wait = Math.Max(Failed(records, withStatus), RetryAfter(answer.RetryAfter));
                    Log("Server rate limited the request (429). Will retry " + records.Count + " records in " +
                        wait.ToString("F0", CultureInfo.InvariantCulture) + "s.", "warning");
                    return wait;
                }

                if (code >= 400 && code < 500)
                {
                    string detail = ProblemText(answer.Body);
                    Log("Server refused the batch: HTTP " + code + " " + detail + ". Dropping " + records.Count + " records.",
                        "error");
                    SetLastError(Cut("HTTP " + code + " " + detail + "; " + records.Count + " records dropped", 256));
                    return null;
                }

                Log("Server error " + code + ". Will retry " + records.Count + " records.", "error");
                SetLastError("HTTP " + code);
                return Failed(records, withStatus);
            }
            catch (Exception ex)
            {
                Log("Could not read the server's answer: " + ex.Message, "error");
                return null;
            }
        }

        private void SetLastError(string text)
        {
            lock (syncRoot)
            {
                lastError = text;
            }
        }

        private static double RetryAfter(string header)
        {
            double seconds;
            if (header != null &&
                double.TryParse(header.Trim(), NumberStyles.Float, CultureInfo.InvariantCulture, out seconds) &&
                IsFinite(seconds))
            {
                return Math.Max(0, Math.Min(seconds, MaxBackoffSeconds));
            }

            return 0;
        }

        // Logs rejected records and warnings from a 200 answer. Warnings are
        // never failures.
        private void Report(Dictionary<string, object> ack)
        {
            List<object> rejected = Get(ack, "rejected") as List<object>;
            List<object> warnings = Get(ack, "warnings") as List<object>;
            if (rejected != null)
            {
                for (int i = 0; i < rejected.Count; i++)
                {
                    Dictionary<string, object> item = rejected[i] as Dictionary<string, object>;
                    if (item == null)
                    {
                        continue;
                    }

                    Log("Server rejected record seq " + Text(Get(item, "seq")) + ": " + Text(Get(item, "code")) + " " +
                        Text(Get(item, "detail")), "error");
                }
            }

            if (warnings != null)
            {
                for (int i = 0; i < warnings.Count; i++)
                {
                    Dictionary<string, object> item = warnings[i] as Dictionary<string, object>;
                    if (item == null)
                    {
                        continue;
                    }

                    string seq = item.ContainsKey("seq") ? " for seq " + Text(item["seq"]) : string.Empty;
                    Log("Server warning" + seq + ": " + Text(Get(item, "code")) + " " + Text(Get(item, "detail")),
                        "warning");
                }
            }

            if (rejected != null && rejected.Count > 0)
            {
                Dictionary<string, object> first = rejected[0] as Dictionary<string, object>;
                SetLastError(Cut(rejected.Count + " records rejected; first: " +
                    (first == null ? string.Empty : Text(Get(first, "code"))), 256));
            }
        }

        private void Delivered(List<Record> records)
        {
            int queued;
            lock (syncRoot)
            {
                notBeforeUtc = DateTime.MinValue;
                if (firstFailureUtc.HasValue)
                {
                    Log("Delivery recovered after " +
                        (Clock() - firstFailureUtc.Value).TotalSeconds.ToString("F1", CultureInfo.InvariantCulture) +
                        "s and " + failures + " failed attempts.", "info");
                }

                failures = 0;
                firstFailureUtc = null;
                droppedWhileFailing = false;
                lastError = string.Empty;
                queued = Queue.Count;
            }

            Log("Delivered " + records.Count + " records; " + queued + " queued.", "debug");
        }

        // Puts a failed batch back in front, keeping its numbers. Returns the
        // backoff delay.
        private double Failed(List<Record> records, bool withStatus)
        {
            double delay;
            int queued;
            lock (syncRoot)
            {
                if (!firstFailureUtc.HasValue)
                {
                    firstFailureUtc = Clock();
                }

                failures++;
                Queue.InsertRange(0, records);
                statusDue = statusDue || withStatus;
                Trim();
                delay = Math.Min(flushInterval * Math.Pow(2, Math.Min(failures - 1, 10)), MaxBackoffSeconds);
                queued = Queue.Count;
            }

            Log("Requeued " + records.Count + " records; " + queued + " queued; retry in " +
                delay.ToString("F0", CultureInfo.InvariantCulture) + "s.", "warning");
            return delay;
        }

        // ------------------------------------------------------- HTTP and JSON

        private HttpAnswer HttpSend(byte[] body)
        {
            HttpWebRequest request = (HttpWebRequest)WebRequest.Create(uri);
            request.Method = "POST";
            request.ContentType = "application/json";
            request.Accept = "application/json";
            request.Headers["Authorization"] = "Bearer " + bearerToken;
            request.ContentLength = body.Length;
            request.Timeout = (int)Math.Ceiling(requestTimeout * 1000);
            request.ReadWriteTimeout = request.Timeout;

            using (Stream requestStream = request.GetRequestStream())
            {
                requestStream.Write(body, 0, body.Length);
            }

            HttpWebResponse response;
            try
            {
                response = (HttpWebResponse)request.GetResponse();
            }
            catch (WebException ex)
            {
                response = ex.Response as HttpWebResponse;
                if (response == null)
                {
                    throw;
                }
            }

            using (response)
            {
                HttpAnswer answer = new HttpAnswer();
                answer.Status = (int)response.StatusCode;
                answer.RetryAfter = response.Headers["Retry-After"];
                answer.Body = ReadResponseBody(response);
                return answer;
            }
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

                    using (StreamReader reader = new StreamReader(stream, Encoding.UTF8))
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

        /// <summary>
        /// Checks a 200 answer: ok is true and accepted + duplicates + the
        /// rejected entries add up to the records sent. Returns the parsed
        /// answer, or null with the problem.
        /// </summary>
        internal static Dictionary<string, object> ValidateAck(string body, int expected, out string problem)
        {
            problem = string.Empty;
            if (string.IsNullOrEmpty(body))
            {
                problem = "empty response body";
                return null;
            }

            object parsed;
            try
            {
                parsed = MiniJson.Parse(body);
            }
            catch (FormatException ex)
            {
                problem = "invalid JSON response: " + ex.Message;
                return null;
            }

            Dictionary<string, object> ack = parsed as Dictionary<string, object>;
            if (ack == null || !(Get(ack, "ok") is bool) || !(bool)Get(ack, "ok"))
            {
                problem = "response ok was not true";
                return null;
            }

            long total = 0;
            string[] keys = { "accepted", "duplicates" };
            for (int i = 0; i < keys.Length; i++)
            {
                object n = Get(ack, keys[i]);
                if (n == null && !ack.ContainsKey(keys[i]))
                {
                    continue;
                }

                if (!(n is long) || (long)n < 0)
                {
                    problem = "response " + keys[i] + " was not a count";
                    return null;
                }

                total += (long)n;
            }

            object rejected = Get(ack, "rejected");
            if (rejected != null)
            {
                List<object> list = rejected as List<object>;
                if (list == null)
                {
                    problem = "response rejected was not a list";
                    return null;
                }

                total += list.Count;
            }

            if (total != expected)
            {
                problem = "response counts add up to " + total + ", sent " + expected;
                return null;
            }

            return ack;
        }

        /// <summary>The code and detail of an RFC 9457 problem, or the start of the body.</summary>
        internal static string ProblemText(string body)
        {
            body = body ?? string.Empty;
            try
            {
                Dictionary<string, object> problem = MiniJson.Parse(body) as Dictionary<string, object>;
                if (problem != null)
                {
                    return Cut((Text(Get(problem, "code")) + " " + Text(Get(problem, "detail"))).Trim(), 200);
                }
            }
            catch (FormatException)
            {
            }

            return Cut(body, 200);
        }

        private static object Get(Dictionary<string, object> map, string key)
        {
            object value;
            return map.TryGetValue(key, out value) ? value : null;
        }

        private static string Text(object value)
        {
            if (value == null)
            {
                return string.Empty;
            }

            if (value is double)
            {
                return Number((double)value);
            }

            if (value is long)
            {
                return ((long)value).ToString(CultureInfo.InvariantCulture);
            }

            if (value is bool)
            {
                return (bool)value ? "true" : "false";
            }

            return value.ToString();
        }

        private static string Number(double value)
        {
            if (value == Math.Floor(value) && Math.Abs(value) < 9007199254740992.0)
            {
                return ((long)value).ToString(CultureInfo.InvariantCulture);
            }

            return value.ToString("R", CultureInfo.InvariantCulture);
        }

        private static string JsonValue(object value)
        {
            if (value is bool)
            {
                return (bool)value ? "true" : "false";
            }

            if (value is double)
            {
                return Number((double)value);
            }

            return JsonString(value == null ? string.Empty : value.ToString());
        }

        internal static string RecordJson(Record r)
        {
            StringBuilder b = new StringBuilder();
            b.Append("{\"seq\":").Append(r.Seq.ToString(CultureInfo.InvariantCulture));
            b.Append(",\"at\":\"").Append(r.At).Append("\"");
            b.Append(",\"type\":\"").Append(r.Type).Append("\"");
            if (r.Type == "manifest")
            {
                if (r.Partial)
                {
                    b.Append(",\"partial\":true");
                }
                else
                {
                    b.Append(",\"program\":{\"name\":").Append(JsonString(r.ProgramName));
                    if (r.ProgramVersion != null)
                    {
                        b.Append(",\"version\":").Append(JsonString(r.ProgramVersion));
                    }

                    if (r.ProgramConfig != null)
                    {
                        b.Append(",\"config\":").Append(JsonString(r.ProgramConfig));
                    }

                    b.Append("},\"room\":{\"label\":").Append(JsonString(r.RoomLabel));
                    if (r.Building != null)
                    {
                        b.Append(",\"building\":").Append(JsonString(r.Building));
                    }

                    b.Append("}");
                }

                b.Append(",\"subjects\":[");
                for (int i = 0; i < r.Subjects.Count; i++)
                {
                    Subject s = r.Subjects[i];
                    b.Append(i > 0 ? "," : string.Empty);
                    b.Append("{\"id\":").Append(JsonString(s.Id));
                    b.Append(",\"kind\":").Append(JsonString(s.Kind));
                    b.Append(",\"label\":").Append(JsonString(s.Label));
                    if (s.Type != null)
                    {
                        b.Append(",\"type\":").Append(JsonString(s.Type));
                    }

                    if (s.Role != null)
                    {
                        b.Append(",\"role\":").Append(JsonString(s.Role));
                    }

                    if (s.Main)
                    {
                        b.Append(",\"main\":true");
                    }

                    b.Append("}");
                }

                b.Append("]}");
                return b.ToString();
            }

            b.Append(",\"subject\":").Append(JsonString(r.Subject));
            if (r.Type == "state")
            {
                b.Append(",\"attr\":").Append(JsonString(r.Attr));
            }
            else if (r.Type == "event")
            {
                b.Append(",\"event\":").Append(JsonString(r.EventName));
            }
            else
            {
                b.Append(",\"name\":").Append(JsonString(r.Name));
            }

            if (r.Value != null)
            {
                b.Append(",\"value\":").Append(JsonValue(r.Value));
            }

            if (r.Cause != null)
            {
                b.Append(",\"cause\":").Append(JsonString(r.Cause));
            }

            if (r.Via != null)
            {
                b.Append(",\"via\":").Append(JsonString(r.Via));
            }

            if (r.Db.HasValue)
            {
                b.Append(",\"db\":").Append(Number(r.Db.Value));
            }

            b.Append("}");
            return b.ToString();
        }

        private static string JsonString(string value)
        {
            if (value == null)
            {
                return "null";
            }

            StringBuilder builder = new StringBuilder(value.Length + 2);
            builder.Append('"');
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
                        if (c < 32 || c == 127 || c == '\u2028' || c == '\u2029')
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

            builder.Append('"');
            return builder.ToString();
        }

        // ------------------------------------------------------------- types

        internal sealed class HttpAnswer
        {
            public int Status;
            public string Body;
            public string RetryAfter;
        }

        private struct MeasureMark
        {
            public readonly double Value;
            public readonly DateTime At;

            public MeasureMark(double value, DateTime at)
            {
                Value = value;
                At = at;
            }
        }

        internal sealed class Subject
        {
            public string Id;
            public string Kind;
            public string Label;
            public string Type;
            public string Role;
            public bool Main;

            public Subject Clone()
            {
                return (Subject)MemberwiseClone();
            }
        }

        internal sealed class Record
        {
            public long Seq;
            public string At;
            public string Type;

            // state, event, measure
            public string Subject;
            public string Attr;
            public string EventName;
            public string Name;
            public object Value;
            public string Cause;
            public string Via;
            public double? Db;

            // manifest
            public bool Partial;
            public string ProgramName;
            public string ProgramVersion;
            public string ProgramConfig;
            public string RoomLabel;
            public string Building;
            public List<Subject> Subjects;
        }

        // Subjects of this run, by ID and by kind and name. One name can name
        // two kinds of thing (a camera that is also a source), so names are
        // looked up per kind.
        private sealed class Registry
        {
            private readonly Dictionary<string, Subject> entries = new Dictionary<string, Subject>();
            private readonly List<string> order = new List<string>();
            private readonly Dictionary<string, string> byName = new Dictionary<string, string>();

            public Subject Get(string id)
            {
                Subject entry;
                return id != null && entries.TryGetValue(id, out entry) ? entry : null;
            }

            // ID for a name of this kind, or of any kind when kind is null.
            public string Find(string name, string kind)
            {
                string key = name.ToLowerInvariant();
                if (kind != null)
                {
                    string id;
                    return byName.TryGetValue(kind + "\n" + key, out id) ? id : null;
                }

                for (int i = 0; i < order.Count; i++)
                {
                    if (entries[order[i]].Label.ToLowerInvariant() == key)
                    {
                        return order[i];
                    }
                }

                return null;
            }

            // Returns the ID, with entry set when the subject is new; null
            // with note set when the name cannot be used. A known name keeps
            // its ID.
            public string Declare(string name, string kind, Subject fields, out Subject entry, out string note)
            {
                entry = null;
                note = string.Empty;
                string problem = LabelProblem(name);
                if (problem.Length > 0)
                {
                    note = "name '" + Short(name) + "' " + problem;
                    return null;
                }

                string existing = Find(name, kind);
                if (existing != null)
                {
                    return existing;
                }

                if (order.Count >= MaxManifestSubjects)
                {
                    note = "more than " + MaxManifestSubjects + " subjects";
                    return null;
                }

                string id = MakeId(name);
                if (id.Length == 0)
                {
                    note = "name '" + Short(name) + "' gives no usable ID";
                    return null;
                }

                string sid = id;
                int n = 2;
                while (entries.ContainsKey(sid))
                {
                    string suffix = "-" + n.ToString(CultureInfo.InvariantCulture);
                    sid = Cut(id, IdMax - suffix.Length) + suffix;
                    n++;
                }

                entry = fields == null ? new Subject() : fields.Clone();
                entry.Id = sid;
                entry.Kind = kind;
                entry.Label = name;
                entries[sid] = entry;
                order.Add(sid);
                byName[kind + "\n" + name.ToLowerInvariant()] = sid;
                if (sid != id)
                {
                    note = "name '" + name + "' has the same ID as another name; using " + sid;
                }

                return sid;
            }

            public void Remove(string id)
            {
                Subject entry = Get(id);
                if (entry == null)
                {
                    return;
                }

                entries.Remove(id);
                order.Remove(id);
                byName.Remove(entry.Kind + "\n" + entry.Label.ToLowerInvariant());
            }

            public List<Subject> Subjects()
            {
                List<Subject> result = new List<Subject>(order.Count);
                for (int i = 0; i < order.Count; i++)
                {
                    result.Add(entries[order[i]].Clone());
                }

                return result;
            }
        }
    }

    /// <summary>A small JSON reader for the server's answers.</summary>
    internal static class MiniJson
    {
        /// <summary>
        /// Objects become Dictionary&lt;string, object&gt;, arrays List&lt;object&gt;,
        /// whole numbers long, other numbers double. Throws FormatException.
        /// </summary>
        public static object Parse(string text)
        {
            int i = 0;
            object value = ReadValue(text, ref i);
            SkipSpace(text, ref i);
            if (i != text.Length)
            {
                throw new FormatException("unexpected text at " + i);
            }

            return value;
        }

        private static void SkipSpace(string s, ref int i)
        {
            while (i < s.Length && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n'))
            {
                i++;
            }
        }

        private static object ReadValue(string s, ref int i)
        {
            SkipSpace(s, ref i);
            if (i >= s.Length)
            {
                throw new FormatException("unexpected end");
            }

            char c = s[i];
            if (c == '{')
            {
                Dictionary<string, object> map = new Dictionary<string, object>();
                i++;
                SkipSpace(s, ref i);
                if (i < s.Length && s[i] == '}')
                {
                    i++;
                    return map;
                }

                while (true)
                {
                    SkipSpace(s, ref i);
                    if (i >= s.Length || s[i] != '"')
                    {
                        throw new FormatException("expected a name at " + i);
                    }

                    string key = ReadString(s, ref i);
                    SkipSpace(s, ref i);
                    if (i >= s.Length || s[i] != ':')
                    {
                        throw new FormatException("expected ':' at " + i);
                    }

                    i++;
                    map[key] = ReadValue(s, ref i);
                    SkipSpace(s, ref i);
                    if (i < s.Length && s[i] == ',')
                    {
                        i++;
                        continue;
                    }

                    if (i < s.Length && s[i] == '}')
                    {
                        i++;
                        return map;
                    }

                    throw new FormatException("expected ',' or '}' at " + i);
                }
            }

            if (c == '[')
            {
                List<object> list = new List<object>();
                i++;
                SkipSpace(s, ref i);
                if (i < s.Length && s[i] == ']')
                {
                    i++;
                    return list;
                }

                while (true)
                {
                    list.Add(ReadValue(s, ref i));
                    SkipSpace(s, ref i);
                    if (i < s.Length && s[i] == ',')
                    {
                        i++;
                        continue;
                    }

                    if (i < s.Length && s[i] == ']')
                    {
                        i++;
                        return list;
                    }

                    throw new FormatException("expected ',' or ']' at " + i);
                }
            }

            if (c == '"')
            {
                return ReadString(s, ref i);
            }

            if (Literal(s, ref i, "true"))
            {
                return true;
            }

            if (Literal(s, ref i, "false"))
            {
                return false;
            }

            if (Literal(s, ref i, "null"))
            {
                return null;
            }

            return ReadNumber(s, ref i);
        }

        private static bool Literal(string s, ref int i, string word)
        {
            if (string.CompareOrdinal(s, i, word, 0, word.Length) == 0)
            {
                i += word.Length;
                return true;
            }

            return false;
        }

        private static string ReadString(string s, ref int i)
        {
            StringBuilder builder = new StringBuilder();
            i++;
            while (i < s.Length)
            {
                char c = s[i++];
                if (c == '"')
                {
                    return builder.ToString();
                }

                if (c != '\\')
                {
                    builder.Append(c);
                    continue;
                }

                if (i >= s.Length)
                {
                    break;
                }

                char e = s[i++];
                switch (e)
                {
                    case '"':
                    case '\\':
                    case '/':
                        builder.Append(e);
                        break;
                    case 'b':
                        builder.Append('\b');
                        break;
                    case 'f':
                        builder.Append('\f');
                        break;
                    case 'n':
                        builder.Append('\n');
                        break;
                    case 'r':
                        builder.Append('\r');
                        break;
                    case 't':
                        builder.Append('\t');
                        break;
                    case 'u':
                        int code;
                        if (i + 4 > s.Length ||
                            !int.TryParse(s.Substring(i, 4), NumberStyles.HexNumber, CultureInfo.InvariantCulture, out code))
                        {
                            throw new FormatException("bad \\u escape at " + i);
                        }

                        builder.Append((char)code);
                        i += 4;
                        break;
                    default:
                        throw new FormatException("bad escape at " + i);
                }
            }

            throw new FormatException("unterminated string");
        }

        private static object ReadNumber(string s, ref int i)
        {
            int start = i;
            bool whole = true;
            if (i < s.Length && s[i] == '-')
            {
                i++;
            }

            while (i < s.Length)
            {
                char c = s[i];
                if (c >= '0' && c <= '9')
                {
                    i++;
                }
                else if (c == '.' || c == 'e' || c == 'E' || c == '+' || c == '-')
                {
                    whole = false;
                    i++;
                }
                else
                {
                    break;
                }
            }

            string text = s.Substring(start, i - start);
            if (whole)
            {
                long n;
                if (long.TryParse(text, NumberStyles.AllowLeadingSign, CultureInfo.InvariantCulture, out n))
                {
                    return n;
                }
            }

            double d;
            if (text.Length > 0 &&
                double.TryParse(text, NumberStyles.Float, CultureInfo.InvariantCulture, out d))
            {
                return d;
            }

            throw new FormatException("bad value at " + start);
        }
    }
}
