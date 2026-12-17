--[[
AV System Metrics client for Q-SYS Lua (ingest contract v2).

Reports what happens in a room (room and device power, the source on screen,
connections, mutes, levels, control presses and device readings) to an AV
System Metrics server, which accepts contract v2 at /v2/ingest. Code and
documentation: https://github.com/mefranklin6/AV-System-Metrics

Copy this file into a Q-SYS Lua Module named "metrics_client", then require it
from a Control Script:

    local Metrics = require("metrics_client")

    metrics = Metrics.new({
        processor_name = "SCI-101",
        uri = "https://metrics.example.edu/v2/ingest",
        bearer_token = "the-token-from-the-server",
        program_name = "Standard Classroom",
    })

    metrics:power("room", "warming", "user", "Lectern Panel")
    metrics:source("Lectern PC", nil, "program")
    metrics:power("Projector 1", "on")
    metrics:press("Help")

Every call returns true when a record was queued (or nothing needed sending,
such as a state that repeats the last value) and false when the call was
invalid; the reason is logged as an error. Calls never raise an error and never
wait for the network. Settings are checked once, in Metrics.new, which does
raise an error for a bad setting.
]]

local rapidjson = require("rapidjson")

local Metrics = {}
Metrics.__version__ = "3.0.0"

local AGENT = "qsys-lua/" .. Metrics.__version__
local CONTRACT_VERSION = "2.0"

-- Limits of Ingest_Contract_v2.md.
local ID_MAX = 64
local LABEL_MAX = 64
local MAX_BATCH_SIZE = 50
local BODY_BUDGET = 60000 -- bytes; the server's limit is 64 KB
local MAX_MANIFEST_SUBJECTS = 256
local MAX_STATUS_BYTES = 8192
local MEASURE_REPEAT_SECONDS = 3600
local MAX_BACKOFF_SECONDS = 300
local PLACEHOLDER_TOKEN = "change-me-long-random-token"

local MAIN_OUTPUT_LABEL = "Main Display"
local DEFAULT_PANEL_LABEL = "Touch Panel"

local KINDS = { "device", "output", "source", "audio", "panel", "control", "sensor" }
local DEVICE_TYPES = { "projector", "display", "camera", "microphone", "speaker", "dsp", "switcher", "codec",
    "wireless-presentation", "lighting", "screen", "shade", "other" }
local SOURCE_TYPES = { "pc", "laptop", "hdmi", "usb-c", "doc-cam", "wireless", "camera", "codec", "streaming",
    "tv", "disc", "other" }
local SENSOR_TYPES = { "occupancy" }
local ROLES = { "help", "navigation", "repeat" }
local POWER_VALUES = { "off", "warming", "on", "cooling" }
local CAUSES = { "user", "schedule", "inactivity", "remote", "restore", "program", "device" }
local MEASURES = { "lamp_hours", "laser_hours", "filter_hours", "power_hours", "temperature_c" }
-- Attributes with their own method; state() takes x- attributes.
local STANDARD_ATTRIBUTES = { "power", "comms", "source", "mute", "level", "page", "occupancy", "sharing", "fault" }

-- Words that suggest a type or role, checked in order; the first match wins.
-- A phrase matches whole words of the name ("Doc Cam" matches "Doc Cam 1",
-- not "Doctor"). The Developer Guide lists the same words.
local DEVICE_GUESSES = {
    { "microphone", { "mic", "mics", "microphone", "microphones", "lavalier", "lav" } },
    { "screen", { "screen", "projection screen" } },
    { "shade", { "shade", "shades", "blind", "blinds" } },
    { "lighting", { "light", "lights", "lighting" } },
    { "projector", { "projector", "proj" } },
    { "display", { "display", "monitor", "tv", "lcd", "led wall", "flat panel", "video wall" } },
    { "camera", { "camera", "cam", "ptz" } },
    { "speaker", { "speaker", "speakers" } },
    { "dsp", { "dsp", "audio processor" } },
    { "switcher", { "switcher", "switch", "matrix", "scaler" } },
    { "codec", { "codec", "vtc" } },
    { "wireless-presentation", { "wireless", "solstice", "airmedia", "clickshare", "sharelink" } },
}
local SOURCE_GUESSES = {
    { "doc-cam", { "doc cam", "doccam", "document camera", "visualizer" } },
    { "laptop", { "laptop", "guest" } },
    { "pc", { "pc", "computer", "desktop", "mac", "workstation" } },
    { "wireless", { "wireless", "solstice", "airmedia", "clickshare", "sharelink", "airplay", "miracast" } },
    { "usb-c", { "usb c", "usbc" } },
    { "hdmi", { "hdmi" } },
    { "streaming", { "stream", "streaming", "apple tv", "roku", "chromecast" } },
    { "tv", { "tv", "cable", "iptv" } },
    { "disc", { "disc", "dvd", "blu ray", "bluray" } },
    { "codec", { "codec", "vtc", "zoom", "teams" } },
    { "camera", { "camera", "cam", "ptz" } },
}
local ROLE_GUESSES = {
    { "help", { "help" } },
    { "navigation", { "nav", "navigation", "page", "menu", "tab", "back", "home" } },
    { "repeat", { "up", "down", "volume", "vol", "zoom", "pan", "tilt", "focus", "left", "right", "in", "out",
        "slider", "sldr", "fader" } },
}

local STATUS_OK = "OK"
local STATUS_RETRYING = "Retrying"
local STATUS_DROPPING = "Dropping"

-- Settings Metrics.new accepts, with their defaults (false: none).
local SETTINGS = {
    logger = false, processor_name = false, uri = false, bearer_token = false,
    program_name = "Control program", program_version = false, program_config = false,
    room_label = false, building = false, name_types = false,
    batch_size = 25, flush_interval = 5, status_interval = 60, max_cache_size = 500,
    request_timeout = 10, agent = AGENT,
}

-- ------------------------------------------------------------------ helpers

local function contains(list, value)
    for _, item in ipairs(list) do
        if item == value then
            return true
        end
    end
    return false
end

local function strip(text)
    return (text:gsub("^%s+", ""):gsub("%s+$", ""))
end

local function quote(value)
    return string.format("%q", tostring(value):sub(1, 40))
end

local function default_logger(message, level)
    print(string.format("%s: %s", string.upper(tostring(level or "info")), tostring(message)))
end

-- Seconds from a steady clock, for intervals.
local function current_seconds()
    if Timer ~= nil and Timer.Now ~= nil then
        local ok, value = pcall(Timer.Now)
        if ok and type(value) == "number" then
            return value
        end
    end
    return os.time()
end

-- os.time() has whole seconds only. The wall clock with milliseconds is the
-- steady clock plus an offset, kept within the current os.time() second:
-- whenever os.time() ticks over, the offset is pulled up to it, so after the
-- first tick the milliseconds line up with the real second boundary.
local clock_offset = nil

local function wall_seconds()
    local whole = os.time()
    local steady = current_seconds()
    if clock_offset == nil then
        clock_offset = whole - steady
    end
    local now = steady + clock_offset
    if now < whole then
        clock_offset = whole - steady
        now = whole
    elseif now >= whole + 1 then
        clock_offset = whole + 0.999 - steady
        now = whole + 0.999
    end
    return now
end

-- RFC 3339 UTC with milliseconds and a Z, e.g. 2026-12-15T13:58:02.310Z.
local function utc_stamp()
    local now = wall_seconds()
    local seconds = math.floor(now)
    local ms = math.floor((now - seconds) * 1000)
    if ms > 999 then
        ms = 999
    end
    local ok, text = pcall(os.date, "!%Y-%m-%dT%H:%M:%S", seconds)
    if not ok or type(text) ~= "string" then
        text = "1970-01-01T00:00:00"
    end
    return text .. string.format(".%03dZ", ms)
end

-- Seeded once when the module loads, so each client made in this script
-- gets its own run ID.
do
    local seed = os.time() * 1000003
    local ok, cpu = pcall(os.clock)
    if ok and type(cpu) == "number" then
        seed = seed + math.floor(cpu * 1000000)
    end
    seed = seed + math.floor((current_seconds() % 1) * 1000000) * 7919
    seed = seed + (tonumber(tostring({}):match("0x(%x+)") or "0", 16) or 0)
    math.randomseed(seed % 2147483647)
end

local function random_hex(count)
    local out = {}
    for i = 1, count do
        out[i] = string.format("%x", math.random(0, 15))
    end
    return table.concat(out)
end

-- A UUID v4 for this program run. Q-SYS Lua has no secure random source,
-- and the contract needs a run ID that is only unique for this client, so
-- the first 8 digits are the start time in seconds and the rest come from
-- math.random. A program cannot start twice in the same second, so two runs
-- of one client never share the time part; the random part (seeded from the
-- time, CPU clock and a memory address) separates clients made in one script.
local function new_run_id()
    return string.format("%08x-%s-4%s-%x%s-%s", os.time() % 4294967296, random_hex(4), random_hex(3),
        math.random(8, 11), random_hex(3), random_hex(12))
end

-- The contract's rule for turning a name into an ID: "Projector 1" ->
-- "projector-1". Returns "" when the name gives no usable ID, and for the
-- name "room", which means the room itself.
local function make_id(name)
    local text = string.lower(tostring(name)):gsub("[^a-z0-9]+", "-")
    text = text:gsub("^%-+", ""):gsub("%-+$", "")
    text = text:sub(1, ID_MAX):gsub("%-+$", "")
    if text == "room" then
        return ""
    end
    return text
end

-- Why text cannot be a label, or "".
local function label_problem(text)
    if type(text) ~= "string" or text == "" then
        return "is empty"
    end
    local length = utf8.len(text)
    if length == nil then
        return "is not valid UTF-8"
    end
    if length > LABEL_MAX then
        return string.format("is longer than %d characters", LABEL_MAX)
    end
    if text:find("%c") then
        return "contains a control character"
    end
    return ""
end

local function words(name)
    local text = string.lower(tostring(name)):gsub("[^a-z0-9]+", " ")
    return " " .. strip(text) .. " "
end

-- The type (device, source) or role (control) a name suggests, or "".
local function guess_type(name, kind)
    local tables = { device = DEVICE_GUESSES, source = SOURCE_GUESSES, control = ROLE_GUESSES }
    local text = words(name)
    for _, guess in ipairs(tables[kind] or {}) do
        for _, phrase in ipairs(guess[2]) do
            if text:find(" " .. phrase .. " ", 1, true) then
                return guess[1]
            end
        end
    end
    return ""
end

-- An x- name for an extension attribute or event; "" if unusable.
local function x_name(text)
    local id = make_id(text)
    if id == "" then
        return ""
    end
    if id:sub(1, 2) == "x-" then
        return id
    end
    return (("x-" .. id):sub(1, ID_MAX):gsub("%-+$", ""))
end

local function is_number(value)
    return type(value) == "number" and value == value and value ~= math.huge and value ~= -math.huge
end

-- 2.0 -> 2, so whole numbers are sent without a fraction.
local function tidy_number(value)
    if math.type(value) == "float" and value == math.floor(value) and math.abs(value) < 2 ^ 53 then
        return math.tointeger(value)
    end
    return value
end

-- A whole number setting as an integer, or nil.
local function whole_number(value)
    if math.type(value) == "integer" then
        return value
    end
    if math.type(value) == "float" and value == math.floor(value) and math.abs(value) < 2 ^ 53 then
        return math.tointeger(value)
    end
    return nil
end

local function encode(value)
    local ok, text = pcall(rapidjson.encode, value)
    if ok and type(text) == "string" then
        return text
    end
    return nil, tostring(text)
end

local function plain(value)
    if type(value) == "string" or type(value) == "number" or type(value) == "boolean" then
        return tostring(value)
    end
    return ""
end

local function is_list(value)
    return type(value) == "table" and (next(value) == nil or #value > 0)
end

-- Check a 200 answer. Returns ok, problem, ack; the counts must add up to
-- the records sent.
local function validate_ack(body, expected)
    if body == nil or tostring(body) == "" then
        return false, "empty response body", nil
    end
    local ok, ack, decode_error = pcall(rapidjson.decode, tostring(body))
    if not ok then
        return false, "invalid JSON response: " .. tostring(ack), nil
    end
    if ack == nil then
        return false, "invalid JSON response: " .. tostring(decode_error), nil
    end
    if type(ack) ~= "table" or ack.ok ~= true then
        return false, "response ok was not true", nil
    end
    local total = 0
    for _, key in ipairs({ "accepted", "duplicates" }) do
        local n = ack[key]
        if n == nil then
            n = 0
        end
        if math.type(n) ~= "integer" or n < 0 then
            return false, string.format("response %s was not a count", key), nil
        end
        total = total + n
    end
    local rejected = ack.rejected
    if rejected == nil or rejected == rapidjson.null then
        rejected = {}
        ack.rejected = rejected
    end
    if not is_list(rejected) then
        return false, "response rejected was not a list", nil
    end
    total = total + #rejected
    if total ~= expected then
        return false, string.format("response counts add up to %d, sent %d", total, expected), nil
    end
    return true, "", ack
end

-- The code and detail of an RFC 9457 problem, or the start of the body.
local function problem_text(body)
    local text = tostring(body or "")
    local ok, problem = pcall(rapidjson.decode, text)
    if ok and type(problem) == "table" then
        return strip(plain(problem.code) .. " " .. plain(problem.detail)):sub(1, 200)
    end
    return text:sub(1, 200)
end

local function retry_after(headers)
    if type(headers) ~= "table" then
        return 0
    end
    for key, value in pairs(headers) do
        if type(key) == "string" and key:lower() == "retry-after" then
            if type(value) == "table" then
                value = value[1]
            end
            local seconds = tonumber(value)
            if seconds == nil or seconds ~= seconds then
                return 0
            end
            return math.max(0, math.min(seconds, MAX_BACKOFF_SECONDS))
        end
    end
    return 0
end

-- {Podium = "pc"} or "Podium=pc; Ask Desk=help" -> {podium = "pc", ...}.
-- Returns the table, or nil and the problem.
local function parse_name_types(value)
    local pairs_list = {}
    if type(value) == "table" then
        for name, kind in pairs(value) do
            table.insert(pairs_list, { tostring(name), tostring(kind) })
        end
    elseif value ~= nil and value ~= false then
        for part in (tostring(value) .. ";"):gmatch("([^;]*);") do
            if strip(part) ~= "" then
                local name, kind = part:match("^([^=]*)=(.*)$")
                table.insert(pairs_list, { name or part, kind or "" })
            end
        end
    end
    local out = {}
    for _, pair in ipairs(pairs_list) do
        local name, word = strip(pair[1]), make_id(pair[2])
        if name == "" or word == "" then
            return nil, string.format("name_types entry %s is not Name=type", quote(pair[1] .. "=" .. pair[2]))
        end
        if not contains(DEVICE_TYPES, word) and not contains(SOURCE_TYPES, word) and not contains(ROLES, word) then
            return nil, string.format("name_types: %s is not a device type, source type or control role",
                quote(pair[2]))
        end
        out[name:lower()] = word
    end
    return out
end

local function copy(entry)
    local out = {}
    for key, value in pairs(entry) do
        out[key] = value
    end
    return out
end

-- ----------------------------------------------------------------- subjects

-- Subjects of this run, by ID and by kind and name. One name can name two
-- kinds of thing (a camera that is also a source), so names are looked up
-- per kind.
local function new_registry()
    return { entries = {}, order = {}, by_name = {} }
end

-- ID for a name of this kind, or of any kind when kind is nil.
local function registry_find(registry, name, kind)
    local key = strip(tostring(name)):lower()
    if kind ~= nil then
        return registry.by_name[kind .. "\0" .. key]
    end
    for _, sid in ipairs(registry.order) do
        if registry.entries[sid].label:lower() == key then
            return sid
        end
    end
    return nil
end

-- Returns id, new entry or nil, note. A known name keeps its ID.
local function registry_declare(registry, name, kind, fields)
    local problem = label_problem(name)
    if problem ~= "" then
        return nil, nil, string.format("name %s %s", quote(name), problem)
    end
    local existing = registry_find(registry, name, kind)
    if existing ~= nil then
        return existing, nil, ""
    end
    if #registry.order >= MAX_MANIFEST_SUBJECTS then
        return nil, nil, string.format("more than %d subjects", MAX_MANIFEST_SUBJECTS)
    end
    local base = make_id(name)
    if base == "" then
        return nil, nil, string.format("name %s gives no usable ID", quote(name))
    end
    local sid, n = base, 2
    while registry.entries[sid] ~= nil do
        local suffix = "-" .. n
        sid = base:sub(1, ID_MAX - #suffix) .. suffix
        n = n + 1
    end
    local entry = { id = sid, kind = kind, label = name }
    for key, value in pairs(fields or {}) do
        entry[key] = value
    end
    registry.entries[sid] = entry
    table.insert(registry.order, sid)
    registry.by_name[kind .. "\0" .. name:lower()] = sid
    local note = ""
    if sid ~= base then
        note = string.format("name %s has the same ID as another name; using %s", quote(name), sid)
    end
    return sid, entry, note
end

local function registry_subjects(registry)
    local out = rapidjson.array()
    for _, sid in ipairs(registry.order) do
        table.insert(out, copy(registry.entries[sid]))
    end
    return out
end

-- ------------------------------------------------------------------- client

-- metrics.delivery_status reads like a field: OK, Retrying (sends are
-- failing) or Dropping (records were discarded while sends were failing).
Metrics.__index = function(self, key)
    if key == "delivery_status" then
        if self._first_failure_time == nil then
            return STATUS_OK
        end
        return self._dropped_while_failing and STATUS_DROPPING or STATUS_RETRYING
    end
    return Metrics[key]
end

local function setting(settings, name)
    local value = settings[name]
    if value == nil then
        value = settings[(name:gsub("_(%a)", string.upper))]
    end
    if value == nil and SETTINGS[name] ~= false then
        value = SETTINGS[name]
    end
    return value
end

function Metrics.new(settings)
    if type(settings) ~= "table" then
        error("Metrics.new takes a table of settings, e.g. Metrics.new({processor_name = ..., uri = ..., " ..
            "bearer_token = ...})", 2)
    end
    for key in pairs(settings) do
        local snake = tostring(key):gsub("(%u)", function(c) return "_" .. c:lower() end)
        if SETTINGS[key] == nil and SETTINGS[snake] == nil then
            error("unknown setting " .. tostring(key), 2)
        end
    end

    local self = setmetatable({}, Metrics)
    self.logger = setting(settings, "logger") or default_logger
    self.processor_name = setting(settings, "processor_name")
    self.uri = setting(settings, "uri")
    self.bearer_token = setting(settings, "bearer_token")
    self.batch_size = setting(settings, "batch_size")
    self.flush_interval = setting(settings, "flush_interval")
    self.status_interval = setting(settings, "status_interval")
    self.max_cache_size = setting(settings, "max_cache_size")
    self.request_timeout = setting(settings, "request_timeout")
    self.agent = setting(settings, "agent")
    local program_name = setting(settings, "program_name")
    local program_version = setting(settings, "program_version")
    local program_config = setting(settings, "program_config")
    local room_label = setting(settings, "room_label")
    local building = setting(settings, "building")
    local name_types, problem = parse_name_types(setting(settings, "name_types"))
    if name_types == nil then
        error(problem, 2)
    end
    self.name_types = name_types
    problem = self:_check_settings(program_name, room_label)
    if problem ~= nil then
        error(problem, 2)
    end

    self.run = new_run_id()
    self.registry = new_registry()
    self.queue = {}         -- records; those already sent once keep their seq
    self.next_seq = 1
    self.states = {}        -- subject -> {attr = value}, for repeats and the status
    self._measures = {}     -- subject \0 name -> {value, time}
    self.dropped = 0
    self.failures = 0
    self.last_error = ""
    self.body_budget = BODY_BUDGET
    self._status_due = true
    self._flush_scheduled = false
    self._sending = false
    self._first_failure_time = nil
    self._dropped_while_failing = false
    self._not_before = 0    -- current_seconds() before which automatic sends wait
    self._status_size_logged = false

    local sid = registry_declare(self.registry, MAIN_OUTPUT_LABEL, "output", { main = true })
    self.main_output = sid
    local manifest = {
        type = "manifest", at = utc_stamp(), program = { name = program_name },
        room = { label = room_label or self.processor_name }, subjects = registry_subjects(self.registry),
    }
    if program_version then
        manifest.program.version = tostring(program_version)
    end
    if program_config then
        manifest.program.config = tostring(program_config)
    end
    if building then
        manifest.room.building = tostring(building)
    end
    -- The run's first manifest waits in the queue until the first send, so
    -- subjects declared before then join it.
    self._manifest = manifest
    table.insert(self.queue, manifest)

    self:_log(string.format(
        "Sending to %s as %s, run %s. Records wait in memory and are lost on restart; " ..
        "status every %ds, flush every %gs.",
        self.uri, self.processor_name, self.run, self.status_interval, self.flush_interval), "info")
    self:_schedule_flush()
    self:_schedule_status()
    return self
end

Metrics.New = Metrics.new

-- ------------------------------------------------------------ settings

function Metrics:_check_settings(program_name, room_label)
    if Timer == nil or Timer.CallAfter == nil then
        return "Q-SYS Timer.CallAfter is required"
    end
    if HttpClient == nil or HttpClient.Upload == nil then
        return "Q-SYS HttpClient.Upload is required"
    end
    local client = self.processor_name
    if type(client) ~= "string" or #client < 1 or #client > 64 or not client:find("^[A-Za-z0-9%._%-]+$") then
        return "processor_name must be 1 to 64 letters, digits, dots, dashes or underscores"
    end
    if client:upper():sub(1, 5) == "AVSM-" then
        return "processor names starting with AVSM- are reserved for the server"
    end
    local uri = tostring(self.uri or ""):lower()
    if uri:sub(1, 8) ~= "https://" and uri:sub(1, 7) ~= "http://" then
        return "uri must start with https:// or http://"
    end
    if type(self.bearer_token) ~= "string" or self.bearer_token == "" then
        return "bearer_token can not be empty"
    end
    if self.bearer_token == PLACEHOLDER_TOKEN then
        return "bearer_token is still the example token; use the token from the server"
    end
    if label_problem(program_name) ~= "" then
        return "program_name " .. label_problem(program_name)
    end
    if room_label ~= nil and label_problem(room_label) ~= "" then
        return "room_label " .. label_problem(room_label)
    end
    if type(self.agent) ~= "string" or label_problem(self.agent) ~= "" then
        return "agent must be text of 1 to 64 characters"
    end
    self.batch_size = whole_number(self.batch_size)
    if self.batch_size == nil or self.batch_size < 1 or self.batch_size > MAX_BATCH_SIZE then
        return string.format("batch_size must be 1 to %d", MAX_BATCH_SIZE)
    end
    if not is_number(self.flush_interval) or self.flush_interval <= 0 or self.flush_interval > 3600 then
        return "flush_interval must be more than 0 and at most 3600 seconds"
    end
    self.status_interval = whole_number(self.status_interval)
    if self.status_interval == nil or self.status_interval < 10 or self.status_interval > 3600 then
        return "status_interval must be a whole number of seconds from 10 to 3600"
    end
    self.max_cache_size = whole_number(self.max_cache_size)
    if self.max_cache_size == nil or self.max_cache_size < self.batch_size then
        return "max_cache_size must be a whole number of at least batch_size"
    end
    if not is_number(self.request_timeout) or self.request_timeout <= 0 then
        return "request_timeout must be greater than 0"
    end
    return nil
end

function Metrics:_log(message, level)
    -- A logging failure must not interrupt queueing or delivery.
    if type(self.logger) == "function" then
        pcall(self.logger, tostring(message), level or "info")
    else
        pcall(default_logger, message, level)
    end
end

function Metrics:_invalid(why)
    self:_log("Not sent: " .. why, "error")
    return false
end

-- ------------------------------------------------------------ subjects

-- The type or role for a new subject: from name_types if it suits this
-- kind, else guessed from the name, else fallback.
function Metrics:_type_fields(name, kind, fallback)
    local allowed = ({ device = DEVICE_TYPES, source = SOURCE_TYPES, control = ROLES })[kind]
    if allowed == nil then
        return nil
    end
    local chosen = self.name_types[name:lower()] or ""
    if not contains(allowed, chosen) then
        chosen = guess_type(name, kind)
        if chosen == "" then
            chosen = fallback or ""
        end
    end
    if kind == "control" then
        if chosen ~= "" then
            return { role = chosen }
        end
        return nil
    end
    return { type = chosen ~= "" and chosen or "other" }
end

-- Add entries to a manifest's subject list. An entry whose ID is already
-- listed replaces it, because the server refuses a manifest that lists an
-- ID twice.
local function merge_subjects(subjects, entries)
    for _, entry in ipairs(entries) do
        local replaced = false
        for i, listed in ipairs(subjects) do
            if listed.id == entry.id then
                subjects[i] = copy(entry)
                replaced = true
                break
            end
        end
        if not replaced then
            table.insert(subjects, copy(entry))
        end
    end
end

-- Put new subjects in the run's first manifest while it waits, or in a
-- partial manifest.
function Metrics:_add_subjects(entries)
    if self._manifest.seq == nil then
        merge_subjects(self._manifest.subjects, entries)
        return
    end
    local last = self.queue[#self.queue]
    if last ~= nil and last.type == "manifest" and last.partial and last.seq == nil then
        merge_subjects(last.subjects, entries)
        return
    end
    local subjects = rapidjson.array()
    merge_subjects(subjects, entries)
    table.insert(self.queue, { type = "manifest", at = utc_stamp(), partial = true, subjects = subjects })
    self:_queued()
end

-- ID for a name, declaring it when new; nil after logging why not. A new
-- device, source or control without a type or role in fields gets one from
-- name_types or the name, else fallback.
function Metrics:_subject(name, kind, fields, fallback)
    if type(name) ~= "string" then
        self:_invalid(string.format("a %s name must be text", kind))
        return nil
    end
    name = strip(name)
    fields = copy(fields or {})
    if fields.type == nil and fields.role == nil then
        local typed = self:_type_fields(name, kind, fallback)
        for key, value in pairs(typed or {}) do
            fields[key] = value
        end
    end
    local sid, entry, note = registry_declare(self.registry, name, kind, fields)
    if sid == nil then
        self:_invalid(note)
        return nil
    end
    if note ~= "" then
        self:_log(note, "warning")
    end
    if entry ~= nil then
        self:_add_subjects({ entry })
    end
    return sid
end

-- Declare a subject so it is in the manifest before it is used.
-- kind: device, output, source, audio, panel, control or sensor.
-- type_or_role: a device or source type, "occupancy" for a sensor, or help,
-- navigation or repeat for a control; other text is sent as an x- type.
-- main = true makes an output the room's main output.
function Metrics:declare(name, kind, type_or_role, main)
    if not contains(KINDS, kind) then
        return self:_invalid("kind must be one of " .. table.concat(KINDS, ", "))
    end
    if type(name) ~= "string" or strip(name) == "" then
        return self:_invalid(string.format("a %s name must be text", kind))
    end
    if strip(name):lower() == "room" then
        return self:_invalid("the room is always declared")
    end
    local fields = {}
    if type_or_role ~= nil then
        local word = make_id(type_or_role)
        if word == "" then
            return self:_invalid(string.format("type %s gives no usable ID", quote(type_or_role)))
        end
        if kind == "control" then
            if not contains(ROLES, word) then
                return self:_invalid("a control role must be help, navigation or repeat")
            end
            fields.role = word
        elseif kind == "device" or kind == "source" or kind == "sensor" then
            local allowed = ({ device = DEVICE_TYPES, source = SOURCE_TYPES, sensor = SENSOR_TYPES })[kind]
            if contains(allowed, word) or word:sub(1, 2) == "x-" then
                fields.type = word
            else
                fields.type = (("x-" .. word):sub(1, ID_MAX):gsub("%-+$", ""))
            end
        else
            return self:_invalid("only devices, sources, sensors and controls have a type or role")
        end
    end
    if main and kind ~= "output" then
        return self:_invalid("only an output can be the main output")
    end
    name = strip(name)
    local known = registry_find(self.registry, name, kind)
    if known ~= nil then
        if main and known ~= self.main_output then
            self:_set_main(known)
        end
        return true
    end
    if kind == "sensor" and next(fields) == nil then
        fields = { type = "occupancy" }
    end
    local sid = self:_subject(name, kind, fields)
    if sid == nil then
        return false
    end
    if main then
        self:_set_main(sid)
    end
    return true
end

-- Make sid the main output; the previous one stops being main.
function Metrics:_set_main(sid)
    local registry = self.registry
    local old = self.main_output
    self.main_output = sid
    local changed = {}
    for _, item in ipairs({ { old, false }, { sid, true } }) do
        local entry = registry.entries[item[1]]
        if entry ~= nil then
            entry.main = item[2] or nil
            table.insert(changed, entry)
        end
    end
    if self._manifest.seq == nil then
        -- Not sent yet: the default Main Display goes if it is unused.
        local entry = registry.entries[old]
        if entry ~= nil and entry.label == MAIN_OUTPUT_LABEL and self.states[old] == nil then
            registry.entries[old] = nil
            for i, id in ipairs(registry.order) do
                if id == old then
                    table.remove(registry.order, i)
                    break
                end
            end
            registry.by_name["output\0" .. MAIN_OUTPUT_LABEL:lower()] = nil
        end
        self._manifest.subjects = registry_subjects(registry)
        return
    end
    self:_add_subjects(changed)
end

-- The ID for a via name, or nil.
function Metrics:_via(via, cause)
    if via == nil then
        return nil
    end
    if cause ~= "user" then
        self:_log("via is only sent with cause user; ignored", "warning")
        return nil
    end
    if type(via) ~= "string" or strip(via) == "" then
        self:_log("via must be a panel or control name; ignored", "warning")
        return nil
    end
    return registry_find(self.registry, via) or self:_subject(via, "panel")
end

-- cause, problem.
local function check_cause(cause)
    if cause == nil then
        return nil, ""
    end
    local c = strip(tostring(cause)):lower()
    if contains(CAUSES, c) then
        return c, ""
    end
    return nil, string.format("cause %s is not one of %s", quote(cause), table.concat(CAUSES, ", "))
end

-- ------------------------------------------------------------- states

function Metrics:_state(subject, attr, value, cause, via, db)
    local problem
    cause, problem = check_cause(cause)
    if problem ~= "" then
        -- The state is still worth sending; the cause is left out.
        self:_log(problem .. "; sent without a cause", "error")
    end
    local via_id = self:_via(via, cause)
    local known = self.states[subject]
    if known == nil then
        known = {}
        self.states[subject] = known
    end
    if known[attr] ~= nil and known[attr] == value then
        return true
    end
    known[attr] = value
    local record = { type = "state", at = utc_stamp(), subject = subject, attr = attr, value = value }
    record.cause = cause
    record.via = via_id
    record.db = db
    if attr == "level" then
        -- Only the newest level per subject waits in the queue.
        for i = #self.queue, 1, -1 do
            local r = self.queue[i]
            if r.seq == nil and r.type == "state" and r.attr == "level" and r.subject == subject then
                table.remove(self.queue, i)
            end
        end
    end
    table.insert(self.queue, record)
    self:_queued()
    return true
end

local function is_room(name)
    return type(name) == "string" and strip(name):lower() == "room"
end

-- The room's or a device's power: off, warming, on or cooling (true and
-- false mean on and off). name "room" is the room.
function Metrics:power(name, value, cause, via)
    if type(value) == "boolean" then
        value = value and "on" or "off"
    end
    local v = strip(tostring(value)):lower()
    if not contains(POWER_VALUES, v) then
        return self:_invalid("power must be off, warming, on or cooling")
    end
    if is_room(name) then
        return self:_state("room", "power", v, cause, via)
    end
    local sid = self:_subject(name, "device")
    return sid ~= nil and self:_state(sid, "power", v, cause, via)
end

-- Whether the program can communicate with a device or panel.
function Metrics:connection(name, connected)
    if type(connected) ~= "boolean" then
        return self:_invalid("connected must be true or false")
    end
    local sid = type(name) == "string" and registry_find(self.registry, name, "panel") or nil
    sid = sid or self:_subject(name, "device")
    return sid ~= nil and self:_state(sid, "comms", connected and "online" or "offline")
end

-- The source an output shows; nil or "none" for no source. output nil is
-- the main output.
function Metrics:source(source, output, cause, via)
    local out
    if output == nil then
        out = self.main_output
    else
        out = self:_subject(output, "output")
        if out == nil then
            return false
        end
    end
    local value
    if source == nil or (type(source) == "string" and strip(source):lower() == "none") then
        value = "none"
    else
        value = self:_subject(source, "source")
        if value == nil then
            return false
        end
    end
    return self:_state(out, "source", value, cause, via)
end

-- An audio channel's mute, or a device's (a microphone).
function Metrics:mute(name, on, cause, via)
    if type(on) ~= "boolean" then
        return self:_invalid("mute must be true or false")
    end
    local sid = type(name) == "string" and registry_find(self.registry, name, "device") or nil
    sid = sid or self:_subject(name, "audio")
    return sid ~= nil and self:_state(sid, "mute", on, cause, via)
end

-- An audio channel's level from 0 to 100, with the device's own level in dB
-- when known.
function Metrics:level(name, value, db, cause, via)
    if not is_number(value) or value < 0 or value > 100 then
        return self:_invalid("level must be a number from 0 to 100")
    end
    if db ~= nil and not is_number(db) then
        return self:_invalid("db must be a number")
    end
    local sid = self:_subject(name, "audio")
    if sid == nil then
        return false
    end
    value = tidy_number(math.floor(value * 10 + 0.5) / 10)
    return self:_state(sid, "level", value, cause, via, db ~= nil and tidy_number(db) or nil)
end

-- The page or popup a panel shows. panel nil is "Touch Panel".
function Metrics:page(page, panel)
    local pid = type(page) == "string" and make_id(page) or ""
    if pid == "" then
        return self:_invalid("page name gives no usable ID")
    end
    local sid = self:_subject(panel == nil and DEFAULT_PANEL_LABEL or panel, "panel")
    return sid ~= nil and self:_state(sid, "page", pid)
end

-- true or "occupied", false or "vacant". sensor nil is the room.
function Metrics:occupancy(occupied, sensor)
    local v
    if type(occupied) == "boolean" then
        v = occupied and "occupied" or "vacant"
    else
        v = strip(tostring(occupied)):lower()
    end
    if v ~= "occupied" and v ~= "vacant" then
        return self:_invalid("occupancy must be occupied or vacant")
    end
    if sensor == nil or is_room(sensor) then
        return self:_state("room", "occupancy", v)
    end
    local sid = self:_subject(sensor, "sensor", { type = "occupancy" })
    return sid ~= nil and self:_state(sid, "occupancy", v)
end

-- Whether a wireless presentation source is receiving a share.
function Metrics:sharing(source, active)
    if type(active) ~= "boolean" then
        return self:_invalid("sharing must be true or false")
    end
    local sid = self:_subject(source, "source", nil, "wireless")
    return sid ~= nil and self:_state(sid, "sharing", active)
end

-- The fault code a device reports; nil or "none" when it has none.
function Metrics:fault(device, code)
    if code == nil or (type(code) == "string" and strip(code):lower() == "none") then
        code = "none"
    elseif type(code) ~= "string" or label_problem(strip(code)) ~= "" then
        return self:_invalid("a fault code must be text of 1 to 64 characters")
    end
    local sid = self:_subject(device, "device")
    return sid ~= nil and self:_state(sid, "fault", strip(code))
end

local function value_problem(value, what)
    if type(value) == "string" then
        local problem = label_problem(value)
        if problem ~= "" then
            return what .. " " .. problem
        end
    elseif type(value) ~= "boolean" and not is_number(value) then
        return what .. " must be text, a number or true/false"
    end
    return nil
end

-- Any other state, as an x- attribute ("Lift" -> x-lift). value is text of
-- up to 64 characters, a number or true/false.
function Metrics:state(name, attr, value, cause, via)
    if type(attr) == "string" and contains(STANDARD_ATTRIBUTES, make_id(attr)) then
        local standard = make_id(attr)
        return self:_invalid(string.format("use %s() for the %s attribute", standard, standard))
    end
    local x = type(attr) == "string" and x_name(attr) or ""
    if x == "" then
        return self:_invalid("attribute name gives no usable ID")
    end
    local problem = value_problem(value, "a state value")
    if problem then
        return self:_invalid(problem)
    end
    local sid = self:_any_subject(name)
    return sid ~= nil and self:_state(sid, x, tidy_number(value), cause, via)
end

function Metrics:_any_subject(name)
    if name == nil or is_room(name) then
        return "room"
    end
    local found = type(name) == "string" and registry_find(self.registry, name) or nil
    return found or self:_subject(name, "device")
end

-- ---------------------------------------------------- events, measures

function Metrics:_event(subject, event, value)
    table.insert(self.queue, { type = "event", at = utc_stamp(), subject = subject, event = event, value = value })
    self:_queued()
    return true
end

function Metrics:_control_event(control, event)
    local sid = self:_subject(control, "control")
    return sid ~= nil and self:_event(sid, event)
end

-- A control was pressed: one use of it.
function Metrics:press(control)
    return self:_control_event(control, "pressed")
end

-- A control was held past the program's hold time.
function Metrics:hold(control)
    return self:_control_event(control, "held")
end

-- A control was released. Most programs do not need it.
function Metrics:release(control)
    return self:_control_event(control, "released")
end

-- Any other event, as an x- event ("Lift Stuck" -> x-lift-stuck), with an
-- optional text (up to 64 characters), number or true/false.
function Metrics:event(name, event, value)
    local x = type(event) == "string" and x_name(event) or ""
    if x == "" then
        return self:_invalid("event name gives no usable ID")
    end
    if value ~= nil then
        local problem = value_problem(value, "an event value")
        if problem then
            return self:_invalid(problem)
        end
    end
    local sid = self:_any_subject(name)
    return sid ~= nil and self:_event(sid, x, value ~= nil and tidy_number(value) or nil)
end

-- A device's reading: lamp_hours, laser_hours, filter_hours, power_hours,
-- temperature_c, or any other name as an x- measure. The same value is sent
-- at most once an hour.
function Metrics:measure(device, name, value)
    if type(name) ~= "string" then
        return self:_invalid("a measure name must be text")
    end
    local parts = {}
    for word in name:lower():gsub("%-", " "):gmatch("%S+") do
        table.insert(parts, word)
    end
    local key = table.concat(parts, "_")
    local measure = contains(MEASURES, key) and key or x_name(name)
    if measure == "" then
        return self:_invalid("measure name gives no usable ID")
    end
    if not is_number(value) then
        return self:_invalid("a measure value must be a finite number")
    end
    local sid = self:_subject(device, "device")
    if sid == nil then
        return false
    end
    value = tidy_number(value)
    local now = current_seconds()
    local last = self._measures[sid .. "\0" .. measure]
    if last ~= nil and last[1] == value and now - last[2] < MEASURE_REPEAT_SECONDS then
        return true
    end
    self._measures[sid .. "\0" .. measure] = { value, now }
    table.insert(self.queue, { type = "measure", at = utc_stamp(), subject = sid, name = measure, value = value })
    self:_queued()
    return true
end

-- -------------------------------------------------------------- queue

function Metrics:_queued()
    self:_trim()
    if #self.queue >= self.batch_size then
        self:_flush(false)
    else
        self:_schedule_flush()
    end
end

-- Discard the oldest records other than manifests above max_cache_size.
function Metrics:_trim()
    local excess = #self.queue - self.max_cache_size
    if excess <= 0 then
        return
    end
    local kept = {}
    for _, r in ipairs(self.queue) do
        if excess > 0 and r.type ~= "manifest" then
            excess = excess - 1
            self.dropped = self.dropped + 1
        else
            table.insert(kept, r)
        end
    end
    self.queue = kept
    if self._first_failure_time ~= nil then
        self._dropped_while_failing = true
    end
    self:_log(string.format("Queue full: discarded the oldest records; %d discarded in this run.", self.dropped),
        "warning")
end

function Metrics:_schedule_flush(delay)
    if self._flush_scheduled then
        return
    end
    self._flush_scheduled = true
    local ok, err = pcall(Timer.CallAfter, function()
        self._flush_scheduled = false
        self:_flush(false)
    end, delay == nil and self.flush_interval or math.max(delay, 0.01))
    if not ok then
        self._flush_scheduled = false
        self:_log("Could not schedule a flush: " .. tostring(err), "error")
    end
end

function Metrics:_schedule_status()
    local ok, err = pcall(Timer.CallAfter, function()
        local tick_ok, tick_err = pcall(self.status_tick, self)
        self:_schedule_status()
        if not tick_ok then
            self:_log("Status send failed: " .. tostring(tick_err), "error")
        end
    end, self.status_interval)
    if not ok then
        self:_log("Could not schedule the status: " .. tostring(err), "error")
    end
end

-- The status timer: the next batch carries a status, even with no records.
-- Runs by itself every status_interval seconds.
function Metrics:status_tick()
    self._status_due = true
    self:_flush(false)
end

function Metrics:status_snapshot()
    local states = rapidjson.object()
    for subject, attrs in pairs(self.states) do
        if next(attrs) ~= nil then
            states[subject] = rapidjson.object(copy(attrs))
        end
    end
    local status = rapidjson.object({
        interval_s = self.status_interval, dropped = self.dropped, queued = #self.queue, states = states,
    })
    local text = encode(status)
    if text ~= nil and #text > MAX_STATUS_BYTES and not self._status_size_logged then
        self._status_size_logged = true
        self:_log(string.format("The status is larger than %d bytes, so the server will ignore it. Its records " ..
            "are still sent.", MAX_STATUS_BYTES), "warning")
    end
    return status
end

-- Move the next records into a batch and number them.
function Metrics:_take_batch()
    local records = rapidjson.array()
    local size = 400
    while #self.queue > 0 and #records < self.batch_size do
        local r = self.queue[1]
        local text, problem = encode(r)
        if text == nil then
            table.remove(self.queue, 1)
            self:_log("Could not encode a " .. tostring(r.type) .. " record; discarded: " .. problem, "error")
        else
            local n = #text + 30
            if #records > 0 and size + n > self.body_budget then
                break
            end
            if r.seq == nil then
                r.seq = self.next_seq
                self.next_seq = self.next_seq + 1
            end
            table.insert(records, table.remove(self.queue, 1))
            size = size + n
        end
    end
    return records
end

-- Send the next batch now, even while waiting to retry. Sends also happen by
-- themselves after flush_interval, when batch_size records are waiting and
-- when a status is due.
function Metrics:flush()
    self:_flush(true)
end

-- Send the next batch. Unless now is true, wait while a failed send backs
-- off or the server asked to wait (429 Retry-After).
function Metrics:_flush(now)
    if self._sending then
        self:_schedule_flush()
        return
    end
    local wait = self._not_before - current_seconds()
    if not now and wait > 0 then
        self._flush_scheduled = false
        self:_schedule_flush(wait)
        return
    end
    local records = self:_take_batch()
    local with_status = self._status_due
    if #records == 0 and not with_status then
        return
    end
    self._sending = true
    self._status_due = false
    self:_send(records, with_status)
end

function Metrics:build_body(records, with_status)
    local body = {
        v = CONTRACT_VERSION, client = self.processor_name, run = self.run, sent_at = utc_stamp(),
        agent = self.agent, records = rapidjson.array(records),
    }
    if with_status then
        body.status = self:status_snapshot()
    end
    return encode(body)
end

function Metrics:_send(records, with_status)
    local body, problem = self:build_body(records, with_status)
    if body == nil then
        self:_log(string.format("Could not encode the batch: %s. Will retry %d records.", problem, #records), "error")
        self.last_error = ("Encode failed: " .. problem):sub(1, 256)
        self:_finish(self:_failed(records, with_status))
        return
    end
    local answered = false
    local ok, err = pcall(HttpClient.Upload, {
        Url = self.uri,
        Method = "POST",
        Data = body,
        Headers = {
            ["Content-Type"] = "application/json",
            ["Authorization"] = "Bearer " .. self.bearer_token,
        },
        Timeout = self.request_timeout,
        EventHandler = function(_, code, data, error_text, headers)
            if answered then
                return
            end
            answered = true
            local handled, retry_in = pcall(self._answer, self, code, data, error_text, headers, records, with_status)
            if not handled then
                self:_log("Handling the answer failed: " .. tostring(retry_in), "error")
                retry_in = nil
            end
            self:_finish(retry_in)
        end,
    })
    if not ok and not answered then
        answered = true
        self:_log(string.format("Send failed: %s. Will retry %d records.", tostring(err), #records), "error")
        self.last_error = ("Send failed: " .. tostring(err)):sub(1, 256)
        self:_finish(self:_failed(records, with_status))
    end
end

function Metrics:_finish(retry_in)
    self._sending = false
    if retry_in ~= nil then
        self._not_before = current_seconds() + retry_in
        self:_schedule_flush(retry_in)
    elseif #self.queue > 0 then
        self:_schedule_flush()
    end
end

-- Handle one answer. Returns a retry delay in seconds, or nil.
function Metrics:_answer(code, data, error_text, headers, records, with_status)
    local status = tonumber(code) or 0
    if status >= 200 and status < 300 then
        local ok, problem, ack = validate_ack(data, #records)
        if ok then
            self:_delivered(records)
            self:_report(ack)
            return nil
        end
        self:_log(string.format("Server acknowledgement was not valid: %s. Will retry %d records.", problem,
            #records), "error")
        self.last_error = ("Bad acknowledgement: " .. problem):sub(1, 256)
        return self:_failed(records, with_status)
    end
    if status == 429 then
        self:_log(string.format("Server rate limited the request (429). Will retry %d records.", #records),
            "warning")
        self.last_error = "HTTP 429 rate limited"
        return math.max(self:_failed(records, with_status), retry_after(headers))
    end
    if status >= 400 and status < 500 then
        local detail = problem_text(data)
        local what = strip(string.format("HTTP %d %s", status, detail))
        self:_log(string.format("Server refused the batch: %s. Dropping %d records.", what, #records), "error")
        self.last_error = string.format("%s; %d records dropped", what, #records):sub(1, 256)
        return nil
    end
    if status >= 500 then
        self:_log(string.format("Server error %d. Will retry %d records.", status, #records), "error")
        self.last_error = "HTTP " .. status
        return self:_failed(records, with_status)
    end
    local reason = tostring(error_text or ("code " .. tostring(code)))
    self:_log(string.format("Network request failed: %s. Will retry %d records.", reason, #records), "error")
    self.last_error = ("Network: " .. reason):sub(1, 256)
    return self:_failed(records, with_status)
end

-- Log rejected records and warnings from a 200 answer. Warnings are never
-- failures.
function Metrics:_report(ack)
    local rejected = ack.rejected
    for _, item in ipairs(rejected) do
        if type(item) == "table" then
            self:_log(strip(string.format("Server rejected record seq %s: %s %s", plain(item.seq), plain(item.code),
                plain(item.detail))), "error")
        end
    end
    if is_list(ack.warnings) then
        for _, item in ipairs(ack.warnings) do
            if type(item) == "table" then
                local seq = plain(item.seq)
                self:_log(strip(string.format("Server warning%s: %s %s", seq ~= "" and (" for seq " .. seq) or "",
                    plain(item.code), plain(item.detail))), "warning")
            end
        end
    end
    if #rejected > 0 then
        local first = type(rejected[1]) == "table" and plain(rejected[1].code) or ""
        self.last_error = string.format("%d records rejected; first: %s", #rejected, first):sub(1, 256)
    end
end

function Metrics:_delivered(records)
    self._not_before = 0
    if self._first_failure_time ~= nil then
        self:_log(string.format("Delivery recovered after %.1fs and %d failed attempts.",
            current_seconds() - self._first_failure_time, self.failures), "info")
    end
    self.failures = 0
    self._first_failure_time = nil
    self._dropped_while_failing = false
    self.last_error = ""
    self:_log(string.format("Delivered %d records; %d queued.", #records, #self.queue), "debug")
end

-- Put a failed batch back in front, keeping its numbers. Returns the backoff
-- delay.
function Metrics:_failed(records, with_status)
    if self._first_failure_time == nil then
        self._first_failure_time = current_seconds()
    end
    self.failures = self.failures + 1
    for i = #records, 1, -1 do
        table.insert(self.queue, 1, records[i])
    end
    self._status_due = self._status_due or with_status
    self:_trim()
    local delay = math.min(self.flush_interval * 2 ^ math.min(self.failures - 1, 10), MAX_BACKOFF_SECONDS)
    self:_log(string.format("Requeued %d records; %d queued; retry in %.0fs.", #records, #self.queue, delay),
        "warning")
    return delay
end

-- Q-SYS style aliases.
for alias, name in pairs({
    Declare = "declare", Power = "power", Connection = "connection", Source = "source", Mute = "mute",
    Level = "level", Page = "page", Occupancy = "occupancy", Sharing = "sharing", Fault = "fault",
    State = "state", Press = "press", Hold = "hold", Release = "release", Event = "event",
    Measure = "measure", Flush = "flush", StatusTick = "status_tick",
}) do
    Metrics[alias] = Metrics[name]
end

-- Helpers, for tests and for programs that want the same IDs.
Metrics.make_id = make_id
Metrics.guess_type = guess_type
Metrics.label_problem = label_problem
Metrics.validate_ack = validate_ack
Metrics.parse_name_types = parse_name_types
Metrics.utc_stamp = utc_stamp
Metrics.AGENT = AGENT
Metrics.PLACEHOLDER_TOKEN = PLACEHOLDER_TOKEN

return Metrics
