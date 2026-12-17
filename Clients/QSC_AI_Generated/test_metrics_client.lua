-- Offline checks of the contract v2 client, with mock Q-SYS Timer and
-- HttpClient; no hardware or server needed. Needs Lua 5.3 and lua-rapidjson
-- (Q-SYS Cores provide both); see README.md to run it.
--
-- Timer callbacks run only when a check calls them. Uploads are answered at
-- once from the `answers` list (a 200 that accepts every record when it is
-- empty), and the request body is decoded into `bodies`.

local rapidjson = require("rapidjson")

local clock = 1000
local scheduled, uploads, bodies, raw_bodies, answers, logs

local function reset()
    scheduled, uploads, bodies, raw_bodies, answers, logs = {}, {}, {}, {}, {}, {}
end
reset()

Timer = {
    CallAfter = function(callback, delay) table.insert(scheduled, { delay = delay, callback = callback }) end,
    Now = function() return clock end,
}

local function ack(accepted, duplicates, rejected, warnings)
    local body = { ok = true, accepted = accepted, duplicates = duplicates or 0, rejected = rapidjson.array(rejected or {}) }
    if warnings ~= nil then
        body.warnings = rapidjson.array(warnings)
    end
    return { code = 200, data = rapidjson.encode(body) }
end

HttpClient = {
    Upload = function(request)
        table.insert(uploads, request)
        table.insert(raw_bodies, request.Data)
        local body = rapidjson.decode(request.Data)
        table.insert(bodies, body)
        local answer = table.remove(answers, 1) or ack(#body.records)
        if answer.raise then
            error(answer.raise)
        end
        request.EventHandler(request, answer.code, answer.data, answer.err, answer.headers or {})
    end,
}

package.path = "./?.lua;" .. package.path
local Metrics = require("metrics_client")

-- ------------------------------------------------------------- harness

local failures, current = 0, ""

local function check(condition, message)
    if not condition then
        failures = failures + 1
        print("FAIL [" .. current .. "]: " .. message)
    end
end

local function deep_equal(a, b)
    if type(a) ~= "table" or type(b) ~= "table" then
        return a == b and math.type(a) == math.type(b)
    end
    for k, v in pairs(a) do
        if not deep_equal(v, b[k]) then return false end
    end
    for k in pairs(b) do
        if a[k] == nil then return false end
    end
    return true
end

local function show(value)
    local ok, text = pcall(rapidjson.encode, value, { sort_keys = true })
    return ok and text or tostring(value)
end

local function equal(actual, expected, message)
    check(deep_equal(actual, expected), message .. ": got " .. show(actual) .. ", want " .. show(expected))
end

local function test(name, fn)
    current = name
    reset()
    clock = clock + 10000
    local ok, err = pcall(fn)
    if not ok then
        failures = failures + 1
        print("ERROR [" .. name .. "]: " .. tostring(err))
    end
end

local function client(options)
    options = options or {}
    options.logger = options.logger or function(message, level) table.insert(logs, { message, level }) end
    options.processor_name = options.processor_name or "SCI-101"
    options.uri = options.uri or "https://metrics.example.edu/v2/ingest"
    options.bearer_token = options.bearer_token or "test-token"
    options.program_name = options.program_name or "Standard Classroom"
    return Metrics.new(options)
end

local function logged(text, level)
    for _, entry in ipairs(logs) do
        if entry[2] == level and entry[1]:find(text, 1, true) then return true end
    end
    return false
end

local function count_level(level)
    local n = 0
    for _, entry in ipairs(logs) do
        if entry[2] == level then n = n + 1 end
    end
    return n
end

local function records()
    local out = {}
    for _, body in ipairs(bodies) do
        for _, r in ipairs(body.records) do table.insert(out, r) end
    end
    return out
end

local function of_type(kind)
    local out = {}
    for _, r in ipairs(records()) do
        if r.type == kind then table.insert(out, r) end
    end
    return out
end

local function states()
    local out = {}
    for _, r in ipairs(of_type("state")) do table.insert(out, { r.subject, r.attr, r.value }) end
    return out
end

local function by_id(subjects)
    local out = {}
    for _, s in ipairs(subjects) do out[s.id] = s end
    return out
end

local function field(list, name)
    local out = {}
    for i, item in ipairs(list) do out[i] = item[name] end
    return out
end

local function delays()
    local out = {}
    for _, s in ipairs(scheduled) do table.insert(out, s.delay) end
    return out
end

local function contains(list, value)
    for _, item in ipairs(list) do
        if item == value then return true end
    end
    return false
end

-- ------------------------------------------------------------- helpers

test("ids from names", function()
    local make_id = Metrics.make_id
    equal(make_id("Projector 1"), "projector-1", "Projector 1")
    equal(make_id("  Lectern PC "), "lectern-pc", "Lectern PC")
    equal(make_id("Doc_Cam / USB-C"), "doc-cam-usb-c", "punctuation runs")
    equal(make_id("Room"), "", "room is the room")
    equal(make_id("!!!"), "", "no usable ID")
    equal(#make_id(string.rep("a", 80)), 64, "cut to 64")
    equal(make_id(string.rep("a", 63) .. " b"), string.rep("a", 63), "no dash at the cut")
    equal(make_id("Caf\u{e9} 2"), "caf-2", "non-ASCII letters separate words")
end)

test("labels", function()
    local label_problem = Metrics.label_problem
    equal(label_problem("Projector 1"), "", "a good label")
    check(label_problem(""):find("empty"), "empty")
    check(label_problem(string.rep("x", 65)):find("64"), "too long")
    equal(label_problem(string.rep("\u{e9}", 64)), "", "64 characters, not bytes")
    check(label_problem("a\tb"):find("control"), "control character")
    check(label_problem("\255"):find("UTF%-8"), "invalid UTF-8")
end)

test("type guesses use whole words", function()
    local guess = Metrics.guess_type
    equal(guess("Projector 1", "device"), "projector", "projector")
    equal(guess("Lectern Mic 2", "device"), "microphone", "mic")
    equal(guess("Lectern PC", "source"), "pc", "pc")
    equal(guess("Doc Cam", "source"), "doc-cam", "doc cam")
    equal(guess("Doctor", "source"), "", "not a part of a word")
    equal(guess("Help", "control"), "help", "help")
    equal(guess("Volume Up", "control"), "repeat", "repeat")
    equal(guess("Projector", "control"), "", "no control role")
end)

test("ack counts must add up", function()
    local validate = Metrics.validate_ack
    check(validate(ack(2, 1, { { seq = 3 } }).data, 4), "accepted + duplicates + rejected")
    check(not validate(ack(2).data, 3), "short count")
    check(not validate('{"ok": true, "count": 2}', 2), "a v1 answer")
    check(not validate("", 0), "empty body")
    check(not validate('{"ok": true, "accepted": true}', 1), "accepted not a count")
    check(not validate('{"ok": true, "accepted": 1, "rejected": {"a": 1}}', 1), "rejected not a list")
end)

test("name types", function()
    local parse = Metrics.parse_name_types
    equal(parse("Podium=pc; Ask Desk = help"), { podium = "pc", ["ask desk"] = "help" }, "text form")
    equal(parse({ Wall = "Display" }), { wall = "display" }, "table form")
    check(parse("Podium=toaster") == nil, "unknown type refused")
    check(parse("Podium") == nil, "no type refused")
end)

test("utc stamps have milliseconds", function()
    check(Metrics.utc_stamp():find("^%d%d%d%d%-%d%d%-%d%dT%d%d:%d%d:%d%d%.%d%d%dZ$"), Metrics.utc_stamp())
end)

-- ------------------------------------------------------------ settings

test("settings are checked", function()
    local bad = {
        { processor_name = "SCI 101" }, { processor_name = "AVSM-X" }, { bearer_token = "" },
        { bearer_token = Metrics.PLACEHOLDER_TOKEN }, { batch_size = 51 }, { status_interval = 5 },
        { status_interval = 60.5 }, { max_cache_size = 10 }, { program_name = "" }, { uri = "ftp://x" },
        { name_types = "Podium=toaster" }, { heartbeat_interval = 60 },
    }
    for _, options in ipairs(bad) do
        local ok = pcall(client, options)
        check(not ok, "refused: " .. show(options))
    end
    local m = client({ statusInterval = 30.0 })
    check(math.type(m.status_interval) == "integer" and m.status_interval == 30, "camelCase, and 30.0 becomes 30")
end)

test("each client start is a new run", function()
    local a, b = client(), client()
    check(a.run ~= b.run, "different runs")
    check(a.run:find("^%x%x%x%x%x%x%x%x%-%x%x%x%x%-4%x%x%x%-[89ab]%x%x%x%-%x%x%x%x%x%x%x%x%x%x%x%x$"),
        "a UUID v4: " .. a.run)
end)

-- ------------------------------------------------------------ manifest

test("first batch has the manifest with declared subjects and a status", function()
    local m = client({ program_version = "4.2.0", building = "SCI" })
    check(m:declare("Projector 1", "device"), "declare device")
    m:declare("Lectern PC", "source")
    m:declare("Help", "control")
    m:declare("Ceiling Sensor", "sensor")
    m:flush()
    local body = bodies[1]
    equal({ body.v, body.client, body.run }, { "2.0", "SCI-101", m.run }, "envelope")
    equal(body.agent, "qsys-lua/3.0.0", "agent")
    check(body.sent_at:find("%.%d%d%dZ$"), "sent_at with milliseconds")
    local manifest = body.records[1]
    equal({ manifest.seq, manifest.type }, { 1, "manifest" }, "manifest is seq 1")
    equal(manifest.program, { name = "Standard Classroom", version = "4.2.0" }, "program")
    equal(manifest.room, { label = "SCI-101", building = "SCI" }, "room")
    equal(manifest.subjects, {
        { id = "main-display", kind = "output", label = "Main Display", main = true },
        { id = "projector-1", kind = "device", label = "Projector 1", type = "projector" },
        { id = "lectern-pc", kind = "source", label = "Lectern PC", type = "pc" },
        { id = "help", kind = "control", label = "Help", role = "help" },
        { id = "ceiling-sensor", kind = "sensor", label = "Ceiling Sensor", type = "occupancy" },
    }, "subjects in order")
    equal(body.status, { interval_s = 60, dropped = 0, queued = 0, states = {} }, "status")
    check(raw_bodies[1]:find('"states":{}', 1, true), "empty states encode as an object")
end)

test("a status-only batch has an empty records array", function()
    local m = client()
    m:flush()
    m:status_tick()
    check(#bodies == 2, "status sent")
    check(raw_bodies[2]:find('"records":[]', 1, true), "records encode as an array: " .. raw_bodies[2])
end)

test("names used later are declared in a partial manifest first", function()
    local m = client()
    m:flush()
    m:power("Projector 1", "on", "user")
    m:source("HDMI 1", nil, "user")
    m:flush()
    local rs = bodies[2].records
    equal(field(rs, "type"), { "manifest", "state", "manifest", "state" }, "each name declared before use")
    check(rs[1].partial == true, "partial")
    equal({ rs[1].subjects[1].id, rs[3].subjects[1].id }, { "projector-1", "hdmi-1" }, "partial subjects")
    equal({ #rs[1].subjects, #rs[3].subjects }, { 1, 1 }, "one subject each")
    equal(field(rs, "seq"), { 2, 3, 4, 5 }, "seq continues")
end)

test("names used together share one partial manifest", function()
    local m = client()
    m:flush()
    m:declare("Projector 1", "device")
    m:declare("HDMI 1", "source")
    m:flush()
    local rs = bodies[2].records
    equal(#rs, 1, "one record")
    equal(field(rs[1].subjects, "id"), { "projector-1", "hdmi-1" }, "both subjects")
end)

test("declared types and name types beat guesses", function()
    local m = client({ name_types = "Podium=pc; Ask Desk=help" })
    m:declare("Wall Projector", "device", "display")
    m:declare("Cart", "device", "lift")
    m:source("Podium")
    m:press("Ask Desk")
    m:flush()
    local subjects = by_id(bodies[1].records[1].subjects)
    equal(subjects["wall-projector"].type, "display", "declared type")
    equal(subjects["cart"].type, "x-lift", "other types are x-")
    equal(subjects["podium"].type, "pc", "name type")
    equal(subjects["ask-desk"].role, "help", "name type role")
end)

test("unknown names get type other and controls no role", function()
    local m = client()
    m:power("Thing", "on")
    m:press("Start")
    m:flush()
    local subjects = by_id(bodies[1].records[1].subjects)
    equal(subjects["thing"].type, "other", "type other")
    check(subjects["start"].role == nil, "no role")
end)

test("same-ID names get a number", function()
    local m = client()
    m:power("Projector 1", "on")
    m:power("Projector-1", "on")
    m:flush()
    equal(field(bodies[1].records[1].subjects, "id"), { "main-display", "projector-1", "projector-1-2" }, "ids")
    check(logged("same ID", "warning"), "logged")
end)

test("a declared main output replaces Main Display", function()
    local m = client()
    m:declare("Front Screen", "output", nil, true)
    m:source("Lectern PC")
    m:flush()
    local rs = bodies[1].records
    local outputs = {}
    for _, s in ipairs(rs[1].subjects) do
        if s.kind == "output" then table.insert(outputs, s) end
    end
    equal(outputs, { { id = "front-screen", kind = "output", label = "Front Screen", main = true } }, "outputs")
    equal(rs[2].subject, "front-screen", "source goes to the new main output")
end)

test("a main output declared after the first send updates the manifest once", function()
    local m = client()
    m:flush()
    m:declare("Rear Screen", "output", nil, true)
    m:flush()
    local partial = bodies[2].records[1]
    check(partial.partial == true, "partial")
    equal(partial.subjects, {
        { id = "rear-screen", kind = "output", label = "Rear Screen", main = true },
        { id = "main-display", kind = "output", label = "Main Display" },
    }, "each ID once, in order")
    m:source("Lectern PC")
    m:flush()
    equal(of_type("state")[1].subject, "rear-screen", "the main output changed")
end)

-- -------------------------------------------------------------- states

test("the calls send the contract records", function()
    local m = client()
    m:power("room", "warming", "user", "Lectern Panel")
    m:power("Projector 1", true, "program")
    m:connection("Projector 1", false)
    m:source("Lectern PC", nil, "program")
    m:source("Doc Cam", "Side Display", "user")
    m:source(nil)
    m:mute("Program Audio", true, "user")
    m:level("Program Audio", 40.0, -20.0)
    m:page("Home")
    m:page("Camera Controls", "Rear Panel")
    m:occupancy(true)
    m:occupancy("vacant", "Ceiling Sensor")
    m:sharing("Solstice", true)
    m:fault("Projector 1", "Lamp")
    m:fault("Projector 1", nil)
    m:state("Lift", "Position", "down")
    m:flush()
    equal(states(), {
        { "room", "power", "warming" },
        { "projector-1", "power", "on" },
        { "projector-1", "comms", "offline" },
        { "main-display", "source", "lectern-pc" },
        { "side-display", "source", "doc-cam" },
        { "main-display", "source", "none" },
        { "program-audio", "mute", true },
        { "program-audio", "level", 40 },
        { "touch-panel", "page", "home" },
        { "rear-panel", "page", "camera-controls" },
        { "room", "occupancy", "occupied" },
        { "ceiling-sensor", "occupancy", "vacant" },
        { "solstice", "sharing", true },
        { "projector-1", "fault", "Lamp" },
        { "projector-1", "fault", "none" },
        { "lift", "x-position", "down" },
    }, "states")
    local rs = of_type("state")
    equal({ rs[1].cause, rs[1].via }, { "user", "lectern-panel" }, "cause and via")
    equal(rs[8].db, -20, "db as a whole number")
    check(rs[3].cause == nil, "no cause when not given")
    check(rs[4].via == nil, "no via when not given")
    local subjects = by_id(bodies[1].records[1].subjects)
    equal(subjects["lectern-panel"].kind, "panel", "via declares a panel")
    equal(subjects["solstice"].type, "wireless", "sharing source is wireless")
    equal(subjects["lift"].kind, "device", "state subject is a device")
    equal(subjects["side-display"].kind, "output", "named output")
    equal(subjects["program-audio"].kind, "audio", "audio channel")
end)

test("a repeated state is not sent again", function()
    local m = client()
    m:power("room", "on")
    check(m:power("room", "on", "user"), "a repeat still returns true")
    m:mute("Mic", false)
    m:mute("Mic", 0 == 1)
    m:power("room", "off")
    m:flush()
    equal(states(), { { "room", "power", "on" }, { "mic", "mute", false }, { "room", "power", "off" } }, "states")
end)

test("only the newest queued level is sent", function()
    local m = client()
    for _, v in ipairs({ 10, 20, 30 }) do m:level("Program Audio", v) end
    m:flush()
    equal(states(), { { "program-audio", "level", 30 } }, "levels")
    m:level("Program Audio", 31.26)
    m:flush()
    equal(states()[2], { "program-audio", "level", 31.3 }, "rounded to one decimal")
end)

test("mute goes to a device with that name", function()
    local m = client()
    m:power("Lectern Mic", "on")
    m:mute("Lectern Mic", true)
    m:flush()
    equal(states()[2], { "lectern-mic", "mute", true }, "device mute")
end)

test("connection goes to a panel with that name", function()
    local m = client()
    m:declare("Lectern Panel", "panel")
    m:connection("Lectern Panel", true)
    m:flush()
    equal(states(), { { "lectern-panel", "comms", "online" } }, "panel comms")
end)

test("invalid calls are logged and not sent", function()
    local m = client()
    local calls = {
        function() return m:power("room", "standby") end,
        function() return m:power("", "on") end,
        function() return m:power("!!!", "on") end,
        function() return m:power(nil, "on") end,
        function() return m:connection("Projector", "yes") end,
        function() return m:level("Program", 101) end,
        function() return m:level("Program", 0 / 0) end,
        function() return m:level("Program", 50, "loud") end,
        function() return m:mute("Program", "on") end,
        function() return m:page("!!!") end,
        function() return m:occupancy("maybe") end,
        function() return m:fault("Projector", string.rep("x", 65)) end,
        function() return m:state("Lift", "power", "on") end,
        function() return m:state("Lift", "Position", { a = 1 }) end,
        function() return m:event("Lift", "", nil) end,
        function() return m:measure("Projector", "Lamp Hours", "many") end,
        function() return m:measure("Projector", "Lamp Hours", math.huge) end,
        function() return m:declare("Thing", "robot") end,
        function() return m:declare("Help", "control", "toaster") end,
        function() return m:declare("Room", "device") end,
        function() return m:declare("Screen", "audio", nil, true) end,
    }
    for i, call in ipairs(calls) do
        local ok, result = pcall(call)
        check(ok and result == false, "call " .. i .. " returns false without an error")
    end
    m:flush()
    equal(states(), {}, "nothing sent")
    equal(count_level("error"), #calls, "one error logged per call")
end)

test("an unknown cause is logged and left out", function()
    local m = client()
    check(m:power("room", "on", "usr"), "still sent")
    m:power("Projector", "on", "program", "Panel")
    m:flush()
    local rs = of_type("state")
    check(rs[1].cause == nil, "no cause")
    check(rs[2].via == nil, "no via without cause user")
    check(logged('cause "usr"', "error"), "cause logged")
    check(logged("via is only sent with cause user", "warning"), "via logged")
end)

-- ------------------------------------------------- events and measures

test("control and x- events", function()
    local m = client()
    m:press("Help")
    m:hold("Volume Up")
    m:release("Volume Up")
    m:event("room", "Fire Alarm", true)
    m:event("Lift", "Stuck", 2.0)
    m:flush()
    local events = {}
    for _, r in ipairs(of_type("event")) do table.insert(events, { r.subject, r.event, r.value }) end
    equal(events, { { "help", "pressed" }, { "volume-up", "held" }, { "volume-up", "released" },
        { "room", "x-fire-alarm", true }, { "lift", "x-stuck", 2 } }, "events")
    equal(by_id(bodies[1].records[1].subjects)["volume-up"].role, "repeat", "control role guessed")
end)

test("measures repeat at most hourly unless changed", function()
    local m = client()
    m:measure("Projector 1", "Lamp Hours", 1200.0)
    m:measure("Projector 1", "lamp_hours", 1200)
    m:measure("Projector 1", "lamp-hours", 1201)
    m:measure("Projector 1", "Fan Speed", 3)
    m:flush()
    clock = clock + 3599
    m:measure("Projector 1", "Fan Speed", 3)
    clock = clock + 2
    m:measure("Projector 1", "Fan Speed", 3)
    m:flush()
    local measures = {}
    for _, r in ipairs(of_type("measure")) do table.insert(measures, { r.subject, r.name, r.value }) end
    equal(measures, { { "projector-1", "lamp_hours", 1200 }, { "projector-1", "lamp_hours", 1201 },
        { "projector-1", "x-fan-speed", 3 }, { "projector-1", "x-fan-speed", 3 } }, "measures")
end)

-- ------------------------------------------------------------ delivery

test("a full batch is sent at once and others after the flush interval", function()
    local m = client({ batch_size = 3 })
    for _, name in ipairs({ "A", "B", "C" }) do m:declare(name, "control") end
    m:flush()
    equal(#bodies, 1, "first flush")
    m:press("A")
    equal(#bodies, 1, "not full yet")
    check(contains(delays(), 5), "a flush waits 5 s")
    m:press("B")
    m:press("C")
    equal(#bodies, 2, "a full batch goes at once")
    equal(#bodies[2].records, 3, "three records")
end)

test("the flush timer sends what is queued", function()
    local m = client()
    m:flush()
    m:press("Help")
    local timers = {}
    for _, s in ipairs(scheduled) do
        if s.delay == 5 then table.insert(timers, s.callback) end
    end
    timers[1]()
    equal(#bodies, 2, "sent by the timer")
end)

test("the body stays under the limit", function()
    local m = client({ batch_size = 50, max_cache_size = 500 })
    for i = 0, 249 do m:declare(string.format("Device %d %s", i, string.rep("x", 50)), "device") end
    m:flush()
    check(#raw_bodies[1] < 64 * 1024, "under 64 KB: " .. #raw_bodies[1])
    m.body_budget = 3000
    m._flush = function() end
    for i = 0, 39 do m:state(string.format("Device %d %s", i, string.rep("x", 50)), "Note", string.rep("y", 64)) end
    m._flush = nil
    m:flush()
    check(#bodies[2].records < 40, "batch ended early: " .. #bodies[2].records)
    check(#bodies[2].records > 1, "batch not empty")
    check(#raw_bodies[2] < 3000 + 400, "within the budget: " .. #raw_bodies[2])
    m:flush()
    equal(bodies[3].records[1].seq, bodies[2].records[#bodies[2].records].seq + 1, "the rest follows in order")
end)

test("the status timer sends a status with no records", function()
    local m = client()
    m:flush()
    m:power("room", "on")
    m:flush()
    local timers = {}
    for _, s in ipairs(scheduled) do
        if s.delay == 60 then table.insert(timers, s.callback) end
    end
    equal(#timers, 1, "one status timer")
    local before = #scheduled
    timers[1]()
    local body = bodies[#bodies]
    equal(#body.records, 0, "no records")
    equal(body.status.states, { room = { power = "on" } }, "states")
    local again = false
    for i = before + 1, #scheduled do
        if scheduled[i].delay == 60 then again = true end
    end
    check(again, "the status timer is scheduled again")
end)

test("failures requeue ahead keeping seq and at", function()
    local m = client()
    m:press("Help")
    answers = { { code = 0, err = "connection refused" } }
    m:flush()
    local first = bodies[1].records
    equal(m.delivery_status, "Retrying", "delivery status")
    check(logged("Requeued 2 records", "warning"), "requeue logged")
    check(m.last_error:find("connection refused", 1, true), "last_error")
    m:press("Help")
    m:flush()
    local second = bodies[2].records
    equal({ second[1], second[2] }, { first[1], first[2] }, "same records, same seq and at")
    equal(field(second, "seq"), { 1, 2, 3 }, "seq")
    check(bodies[2].status ~= nil, "the status is sent again")
    equal(m.delivery_status, "OK", "recovered")
    check(logged("Delivery recovered", "info"), "recovery logged")
    equal(m.last_error, "", "last_error cleared")
end)

test("failures back off", function()
    local m = client()
    answers = { { code = 503 }, { code = 503 } }
    m:flush()
    check(m._not_before - clock == 5, "first failure waits 5 s")
    m:press("Help")
    m:flush()
    check(m._not_before - clock == 10, "second failure waits 10 s")
    scheduled = {}
    m:status_tick()
    equal(#bodies, 2, "an automatic send waits for the backoff")
    check(scheduled[1] and scheduled[1].delay > 9, "rescheduled for the backoff")
end)

test("retryable answers", function()
    local cases = {
        { code = 503 }, { code = 0, err = "timeout" }, ack(5), { code = 200, data = '{"ok": true, "count": 2}' },
        { raise = "no network" },
    }
    for i, answer in ipairs(cases) do
        bodies = {}
        local m = client()
        answers = { answer }
        m:flush()
        equal(#m.queue, 1, "case " .. i .. " requeued")
        equal(m.queue[1].seq, 1, "case " .. i .. " keeps seq")
        equal(m.delivery_status, "Retrying", "case " .. i .. " status")
    end
end)

test("rate limits wait for Retry-After", function()
    local m = client()
    answers = { { code = 429, headers = { ["retry-after"] = "120" } } }
    m:flush()
    equal(#m.queue, 1, "requeued")
    -- The flush timer that was already waiting, and new records, wait too.
    local pending = {}
    for _, s in ipairs(scheduled) do
        if s.delay == 5 then table.insert(pending, s.callback) end
    end
    scheduled = {}
    pending[1]()
    m:press("Help")
    m:status_tick()
    equal(#bodies, 1, "nothing sent while waiting")
    local longest = 0
    for _, d in ipairs(delays()) do longest = math.max(longest, d) end
    check(longest > 110, "waits for Retry-After: " .. longest)
    -- An explicit flush sends at once.
    m:flush()
    equal(#bodies, 2, "flush() does not wait")
end)

test("refused batches are dropped with the problem logged", function()
    local m = client()
    answers = { { code = 400, data = '{"code":"invalid_envelope","detail":"client is not a room name"}' } }
    m:flush()
    equal(#m.queue, 0, "dropped")
    check(logged("HTTP 400 invalid_envelope client is not a room name", "error"), "problem logged")
    check(m.last_error:find("records dropped", 1, true), "last_error: " .. m.last_error)
    equal(m.delivery_status, "OK", "not a retry")
end)

test("rejections and warnings are logged, not retried", function()
    local m = client()
    m:power("room", "on")
    answers = { ack(1, 0, { { index = 1, seq = 2, code = "invalid_value", detail = "bad" } },
        { { code = "clock_skew", detail = "312 s behind" }, { index = 0, seq = 1, code = "undeclared_subject",
            detail = "x" } }) }
    m:flush()
    equal(#m.queue, 0, "not requeued")
    check(logged("Server rejected record seq 2: invalid_value bad", "error"), "rejection logged")
    check(logged("Server warning: clock_skew 312 s behind", "warning"), "warning logged")
    check(logged("Server warning for seq 1: undeclared_subject x", "warning"), "record warning logged")
    equal(m.delivery_status, "OK", "warnings are not failures")
    check(m.last_error:find("1 records rejected", 1, true), "last_error: " .. m.last_error)
end)

test("a full queue drops the oldest records but not manifests", function()
    local m = client({ batch_size = 2, max_cache_size = 3 })
    m._flush = function() end
    for i = 0, 4 do m:press("Button " .. i) end
    m._flush = nil
    equal(m.queue[1].type, "manifest", "manifest kept")
    equal(#m.queue, 3, "capped")
    check(m.dropped > 0, "counted")
    check(logged("Queue full", "warning"), "logged")
    m:flush()
    equal(bodies[#bodies].status.dropped, m.dropped, "status.dropped")
end)

test("dropping while failing shows in delivery_status", function()
    local m = client({ batch_size = 2, max_cache_size = 2 })
    answers = { { code = 503 } }
    m:flush()
    m._flush = function() end
    for i = 0, 3 do m:press("Button " .. i) end
    equal(m.delivery_status, "Dropping", "delivery status")
end)

test("the request has the token and json", function()
    local m = client()
    m:flush()
    local request = uploads[1]
    equal(request.Url, "https://metrics.example.edu/v2/ingest", "url")
    equal(request.Method, "POST", "method")
    equal(request.Headers["Authorization"], "Bearer test-token", "token")
    equal(request.Headers["Content-Type"], "application/json", "content type")
    equal(request.Timeout, 10, "timeout")
end)

test("a failing logger does not stop delivery", function()
    local m = client({ logger = function() error("log full") end })
    m:power("room", "on")
    m:flush()
    equal(#bodies, 1, "sent")
end)

test("Q-SYS style aliases", function()
    local m = Metrics.New({ processor_name = "SCI-101", uri = "https://x/v2/ingest", bearer_token = "t",
        logger = function() end })
    check(m:Power("room", "on") and m:Press("Help"), "aliases work")
    m:Flush()
    equal(#bodies, 1, "sent")
end)

if failures > 0 then
    print(failures .. " check(s) failed")
    os.exit(1)
end
print("Q-SYS offline checks passed")
