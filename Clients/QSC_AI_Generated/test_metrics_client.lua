-- Offline checks of the heartbeat status snapshot, batching and server
-- warnings, with mock Q-SYS Timer and HttpClient. Needs Lua 5.3 and
-- lua-rapidjson (Q-SYS Cores provide both); see README.md to run it.

local rapidjson = require("rapidjson")

local scheduled = {}
local uploads = {}
Timer = {
    CallAfter = function(callback, delay) table.insert(scheduled, { callback = callback, delay = delay }) end,
    Now = function() return os.time() end
}
HttpClient = {
    Upload = function(request) table.insert(uploads, request) end
}

package.path = "./?.lua;" .. package.path
local Metrics = require("metrics_client")

local failures = 0
local function check(condition, message)
    if not condition then
        failures = failures + 1
        print("FAIL: " .. message)
    end
end

local function new_client(settings)
    local logs = {}
    settings = settings or {}
    settings.logger = function(message, level) table.insert(logs, level .. ":" .. tostring(message)) end
    settings.processor_name = settings.processor_name or "SCI-101"
    settings.uri = "https://example.invalid/metrics"
    settings.bearer_token = "token"
    local client = Metrics.new(settings)
    -- As if a send were in progress, so flush() only reschedules and every
    -- queued message stays in the cache for inspection.
    client._sending = true
    return client, logs
end

local function count_logs(logs, text)
    local n = 0
    for _, line in ipairs(logs) do
        if string.find(line, text, 1, true) then n = n + 1 end
    end
    return n
end

local function last_status(client)
    local message = client._metric_cache[#client._metric_cache]
    check(message.action == "Heartbeat" and message.metric == "Ok", "last message is a heartbeat")
    return message.status
end

local function size(value) return #rapidjson.encode(value) end

local function count_keys(t)
    local n = 0
    for _ in pairs(t) do n = n + 1 end
    return n
end

-- Last-known states, from the calls the program already makes.
do
    local client = new_client({ heartbeat_interval = 60 })
    client:start("System Power - User")
    client:start("Display 1")
    client:connected("Projector 1")
    client:start("Projector 1")
    client:disconnected("Projector 1")
    client:trace("Projector 1")
    client:custom("Connected", "Camera 1")
    client:start("Source - HDMI 1")
    client:start("Program Audio Mute")
    client:connected("Display 1")
    client:stop(" system - Inactivity")
    client:heartbeat()
    local status = last_status(client)
    check(status.v == 1, "v is 1")
    check(math.type(status.interval_s) == "integer" and status.interval_s == 60, "interval_s is the integer 60")
    check(status.client == "qsys-lua/2.2.0", "client version")
    check(status.program_start == client._program_start, "program_start")
    check(count_keys(status.devices) == 3, "only devices with a connection state, and system power")
    check(status.devices["System Power"].power == "Stopped", "system power names are one state")
    check(status.devices["Display 1"].connection == "Connected"
        and status.devices["Display 1"].power == "Started", "Display 1 state")
    check(status.devices["Projector 1"].connection == "Disconnected"
        and status.devices["Projector 1"].power == "Started", "Projector 1 state")
    check(status.devices["Camera 1"] == nil, "custom actions are left out")

    -- The queued heartbeat keeps the state it was sent with.
    client:connected("Projector 1")
    check(client._metric_cache[#client._metric_cache - 1].status.devices["Projector 1"].connection == "Disconnected",
        "queued snapshot unchanged")
end

-- Options and clear_status().
do
    local client = new_client({ heartbeatInterval = 30.0 })
    check(math.type(client.heartbeat_interval) == "integer", "30.0 becomes an integer")
    client:connected("Projector 1")
    client:ClearStatus()
    client:heartbeat()
    local status = last_status(client)
    check(rapidjson.encode(status.devices) == "{}", "cleared devices encode as an object")
    client.send_status = false
    client:heartbeat()
    check(last_status(client) == nil, "send_status = false sends no status")
    client.send_status = true
    client.heartbeat_interval = nil
    client:heartbeat()
    check(last_status(client).interval_s == nil, "no interval_s without heartbeat_interval")

    for _, bad in ipairs({ 9, 3601, 60.5, "soon" }) do
        local ok = pcall(new_client, { heartbeat_interval = bad })
        check(not ok, "heartbeat_interval " .. tostring(bad) .. " is refused")
    end
end

-- 64 devices and 4 KB at most.
do
    local client, logs = new_client()
    for i = 0, 99 do client:start("Source - " .. i) end
    for i = 0, 69 do client:connected("Device " .. i) end
    client:connected(string.rep("x", 129))
    client:heartbeat()
    local devices = last_status(client).devices
    check(count_keys(devices) == 64, "at most 64 devices")
    check(devices["Device 63"] ~= nil and devices["Device 64"] == nil, "first 64 devices kept")
    check(count_logs(logs, "at most 64 devices") == 1, "limit logged once")

    client:clear_status()
    for i = 0, 39 do client:connected(string.format("%03d", i) .. string.rep("\u{e9}", 125)) end
    client:heartbeat()
    local status = last_status(client)
    check(size(status) <= 4096, "snapshot at most 4096 bytes, got " .. size(status))
    check(status.devices["000" .. string.rep("\u{e9}", 125)] ~= nil, "first device kept")
    check(count_keys(status.devices) < 40, "later devices left out")
end

-- Batches end before the 10 KB body limit.
do
    local client = new_client({ batch_size = 25 })
    for i = 0, 24 do client:custom("Pressed", string.format("%02d", i) .. string.rep("\u{4e2d}", 126)) end
    local count = client:_batch_count()
    check(count > 0 and count < 25, "batch ended early, took " .. count)
    local first = {}
    for i = 1, count do first[i] = client._metric_cache[i] end
    check(size({ messages = first }) <= 10240, "batch within 10 KB")
    first[count + 1] = client._metric_cache[count + 1]
    check(size({ messages = first }) > 10240, "batch not ended too early")

    client._metric_cache = {}
    for i = 1, 30 do client:trace("event-" .. i) end
    check(client:_batch_count() == 25, "small messages fill the batch")
end

-- A status heartbeat is sent, and server warnings are logged, not failures.
do
    local client, logs = new_client({ batch_size = 2 })
    client._sending = false
    client:connected("Projector 1")
    client:heartbeat()
    check(#uploads == 1, "a full batch is uploaded")
    local body = rapidjson.decode(uploads[1].Data)
    check(body.messages[2].status.devices["Projector 1"].connection == "Connected", "status in the request body")
    uploads[1].EventHandler(nil, 201,
        '{"ok":true,"count":2,"warnings":[{"index":1,"warning":"status ignored: status.v must be 1"}]}', nil)
    check(#client._metric_cache == 0, "accepted batch is not requeued")
    check(count_logs(logs, "warning:Server warnings:") == 1, "warnings logged")
    check(count_logs(logs, "Requeued") == 0, "warnings are not failures")
end

if failures > 0 then
    print(failures .. " check(s) failed")
    os.exit(1)
end
print("Q-SYS offline checks passed")
