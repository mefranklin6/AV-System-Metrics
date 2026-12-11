--[[
AV-System-Metrics Q-SYS Lua client.

Copy this file into a Q-SYS Lua Module named "metrics_client", then require it
from a Control Script:

    local Metrics = require("metrics_client")

    metrics = Metrics.new({
        processor_name = "boardroom-qsys-core",
        uri = "https://example.lambda-url.us-west-1.on.aws/",
        bearer_token = "change-me-long-random-token"
    })

    metrics:trace("System Initialized")
]]

local rapidjson = require("rapidjson")

local Metrics = {}
Metrics.__index = Metrics
Metrics.__version__ = "2.2.0"

local MAX_BATCH_SIZE = 25
local MAX_BODY_BYTES = 10240
local MAX_FIELD_CHARS = 128
local MAX_STATUS_BYTES = 4096
local MAX_STATUS_DEVICES = 64
-- Names remembered for the status snapshot. Larger than the device limit
-- because sources and mutes also use start() and stop().
local MAX_STATUS_NAMES = 256
local SYSTEM_POWER = "System Power"

-- The system power names of Implementation_Guide.md, as the server matches them.
local function is_system_power(name)
    local value = string.lower(name:match("^%s*(.-)%s*$"))
    return value == "system power" or value == "system" or
        value:sub(1, 15) == "system power - " or value:sub(1, 9) == "system - "
end

local function char_count(text)
    if utf8 ~= nil and utf8.len ~= nil then
        return utf8.len(text) or #text
    end
    return #text
end

local function default_logger(message, level)
    print(string.format("%s: %s", string.upper(tostring(level or "info")), tostring(message)))
end

local function is_blank(value)
    return value == nil or tostring(value) == ""
end

local function current_seconds()
    if Timer ~= nil and Timer.Now ~= nil then
        local ok, value = pcall(Timer.Now)
        if ok and type(value) == "number" then
            return value
        end
    end

    if os ~= nil and os.time ~= nil then
        return os.time()
    end

    return 0
end

local function utc_timestamp()
    if os ~= nil and os.date ~= nil then
        local ok, value = pcall(os.date, "!%Y-%m-%dT%H:%M:%SZ")
        if ok and type(value) == "string" then
            return value
        end

        ok, value = pcall(os.date, "%Y-%m-%dT%H:%M:%SZ")
        if ok and type(value) == "string" then
            return value
        end
    end

    return "1970-01-01T00:00:00Z"
end

local function get_setting(settings, snake_name, camel_name, default_value)
    local value = settings[snake_name]
    if value == nil and camel_name ~= nil then
        value = settings[camel_name]
    end
    if value == nil then
        return default_value
    end
    return value
end

local function get_number(value, default_value)
    local number_value = tonumber(value)
    if number_value == nil then
        return default_value
    end
    return number_value
end

function Metrics.new(logger_or_settings, processor_name, uri, bearer_token,
                     batch_size, flush_interval, max_cache_size,
                     failure_drop_message_threshold, failure_drop_time_threshold,
                     request_timeout)
    local self = setmetatable({}, Metrics)

    if type(logger_or_settings) == "table" then
        local settings = logger_or_settings
        self.logger = get_setting(settings, "logger", nil, default_logger)
        self.processor_name = get_setting(settings, "processor_name", "processorName", nil)
        if self.processor_name == nil then
            self.processor_name = get_setting(settings, "client_name", "clientName", settings.clientname)
        end
        self.uri = get_setting(settings, "uri", nil, nil)
        self.bearer_token = get_setting(settings, "bearer_token", "bearerToken", nil)
        self.batch_size = get_number(get_setting(settings, "batch_size", "batchSize", 20), 20)
        self.flush_interval = get_number(get_setting(settings, "flush_interval", "flushInterval", 10), 10)
        self.max_cache_size = get_number(get_setting(settings, "max_cache_size", "maxCacheSize", 250), 250)
        self.failure_drop_message_threshold = get_number(get_setting(settings, "failure_drop_message_threshold", "failureDropMessageThreshold", 100), 100)
        self.failure_drop_time_threshold = get_number(get_setting(settings, "failure_drop_time_threshold", "failureDropTimeThreshold", 300), 300)
        self.request_timeout = get_number(get_setting(settings, "request_timeout", "requestTimeout", 10), 10)
        self.send_status = get_setting(settings, "send_status", "sendStatus", true) ~= false
        self.heartbeat_interval = get_setting(settings, "heartbeat_interval", "heartbeatInterval", nil)
    else
        self.logger = logger_or_settings or default_logger
        self.processor_name = processor_name
        self.uri = uri
        self.bearer_token = bearer_token
        self.batch_size = get_number(batch_size or 20, 20)
        self.flush_interval = get_number(flush_interval or 10, 10)
        self.max_cache_size = get_number(max_cache_size or 250, 250)
        self.failure_drop_message_threshold = get_number(failure_drop_message_threshold or 100, 100)
        self.failure_drop_time_threshold = get_number(failure_drop_time_threshold or 300, 300)
        self.request_timeout = get_number(request_timeout or 10, 10)
        self.send_status = true
        self.heartbeat_interval = nil
    end

    -- Last-known state of each device, from connected()/disconnected() and
    -- start()/stop(), in the order first seen. Heartbeats carry it as a
    -- status snapshot.
    self._device_status = {}
    self._device_order = {}
    self._status_limit_logged = false
    self._program_start = utc_timestamp()

    self._metric_cache = {}
    self._flush_scheduled = false
    self._sending = false
    self._failed_message_count = 0
    self._first_failure_time = nil

    self:_validate_settings()
    self:_log("Metrics settings validated successfully", "info")
    self:_log(string.format(
        "Metrics queue is memory-only; pending metrics are lost on restart or power loss. " ..
        "Flush interval: %gs; request timeout: %gs; cache target: %d; " ..
        "oldest metrics may be dropped after %d failed message attempts or %gs of failures.",
        self.flush_interval, self.request_timeout, self.max_cache_size,
        self.failure_drop_message_threshold, self.failure_drop_time_threshold
    ), "info")

    return self
end

Metrics.New = Metrics.new

function Metrics:_validate_settings()
    if Timer == nil or Timer.CallAfter == nil then
        error("Q-SYS Timer.CallAfter is required")
    end

    if HttpClient == nil or HttpClient.Upload == nil then
        error("Q-SYS HttpClient.Upload is required")
    end

    if is_blank(self.processor_name) then
        error("processor_name can not be empty")
    end

    if is_blank(self.uri) then
        error("uri can not be empty")
    end

    if is_blank(self.bearer_token) then
        error("bearer_token can not be empty")
    end

    if self.batch_size < 1 or self.batch_size > MAX_BATCH_SIZE then
        error("batch_size must be between 1 and 25")
    end

    if self.flush_interval <= 0 then
        error("flush_interval must be greater than 0")
    end

    if self.max_cache_size < self.batch_size then
        error("max_cache_size must be greater than or equal to batch_size")
    end

    if self.failure_drop_message_threshold < 1 then
        error("failure_drop_message_threshold must be at least 1")
    end

    if self.failure_drop_time_threshold <= 0 then
        error("failure_drop_time_threshold must be greater than 0")
    end

    if self.request_timeout <= 0 then
        error("request_timeout must be greater than 0")
    end

    if self.heartbeat_interval ~= nil then
        local seconds = tonumber(self.heartbeat_interval)
        if seconds == nil or seconds ~= math.floor(seconds) or seconds < 10 or seconds > 3600 then
            error("heartbeat_interval must be a whole number of seconds from 10 to 3600, or nil")
        end
        -- Sent as 60, never 60.0, which the server would not accept.
        self.heartbeat_interval = math.tointeger and math.tointeger(seconds) or seconds
    end
end

function Metrics:_log(message, level)
    if type(self.logger) == "function" then
        pcall(self.logger, tostring(message), level or "info")
    else
        default_logger(message, level)
    end
end

function Metrics:_can_drop_oldest_metrics()
    if self._failed_message_count >= self.failure_drop_message_threshold then
        return true
    end

    if self._first_failure_time ~= nil then
        return (current_seconds() - self._first_failure_time) >= self.failure_drop_time_threshold
    end

    return false
end

function Metrics:_trim_cache_if_allowed()
    if #self._metric_cache <= self.max_cache_size then
        return
    end

    if not self:_can_drop_oldest_metrics() then
        self:_log(
            string.format(
                "Metric cache size is %d, max is %d, but dropping is not allowed yet.",
                #self._metric_cache,
                self.max_cache_size
            ),
            "warning"
        )
        return
    end

    local drop_count = #self._metric_cache - self.max_cache_size
    for _ = 1, drop_count do
        table.remove(self._metric_cache, 1)
    end

    self:_log(
        string.format(
            "Dropping %d oldest cached metrics after send failures. " ..
            "Failed message attempts: %d; failure duration: %.1fs; retained: %d metrics.",
            drop_count,
            self._failed_message_count,
            self._first_failure_time ~= nil and (current_seconds() - self._first_failure_time) or 0,
            #self._metric_cache
        ),
        "warning"
    )
end

function Metrics:_cache_metric(action, metric_name, status_field)
    local metric = tostring(metric_name or "")
    action = tostring(action or "")
    if status_field ~= nil then
        self:_remember(metric, status_field, action)
    end

    local message = {
        clientname = tostring(self.processor_name),
        timestamp = utc_timestamp(),
        metric = metric,
        action = action
    }
    if action == "Heartbeat" and self.send_status then
        message.status = self:_status_snapshot()
    end
    table.insert(self._metric_cache, message)

    self:_trim_cache_if_allowed()

    if #self._metric_cache >= self.batch_size then
        self:flush()
    else
        self:_schedule_flush()
    end
end

function Metrics:_schedule_flush()
    if self._flush_scheduled then
        return
    end

    self._flush_scheduled = true

    Timer.CallAfter(function()
        self._flush_scheduled = false
        self:flush()
    end, self.flush_interval)
end

function Metrics:_remember(metric, field, state)
    if metric == "" or char_count(metric) > MAX_FIELD_CHARS then
        return
    end

    if field == "power" and is_system_power(metric) then
        -- "System Power - User" and "System Power - Schedule" are one state.
        metric = SYSTEM_POWER
    end

    local device = self._device_status[metric]
    if device == nil then
        if #self._device_order >= MAX_STATUS_NAMES then
            self:_log_status_limit()
            return
        end
        device = {}
        self._device_status[metric] = device
        table.insert(self._device_order, metric)
    end
    device[field] = state
end

function Metrics:_log_status_limit()
    if not self._status_limit_logged then
        self._status_limit_logged = true
        self:_log(string.format(
            "Heartbeat status lists at most %d devices and %d bytes; " ..
            "later devices are left out. Their events are still sent.",
            MAX_STATUS_DEVICES, MAX_STATUS_BYTES
        ), "warning")
    end
end

-- The heartbeat status snapshot, at most MAX_STATUS_BYTES of JSON. Tables
-- are marked as objects, because rapidjson writes an empty table as [].
function Metrics:_status_snapshot()
    local devices = rapidjson.object()
    local status = rapidjson.object({
        v = 1,
        client = "qsys-lua/" .. Metrics.__version__,
        program_start = self._program_start,
        devices = devices
    })
    if self.heartbeat_interval ~= nil then
        status.interval_s = self.heartbeat_interval
    end

    local size = #rapidjson.encode(status)
    local listed = 0
    for _, name in ipairs(self._device_order) do
        local state = self._device_status[name]
        -- Only start() and stop(): a source or a mute, not a device.
        if state.connection ~= nil or name == SYSTEM_POWER then
            local entry = rapidjson.object({ connection = state.connection, power = state.power })
            local entry_size = #rapidjson.encode(rapidjson.object({ [name] = entry })) - 2
            if listed > 0 then
                entry_size = entry_size + 1
            end
            if listed >= MAX_STATUS_DEVICES or size + entry_size > MAX_STATUS_BYTES then
                self:_log_status_limit()
                break
            end
            devices[name] = entry
            size = size + entry_size
            listed = listed + 1
        end
    end
    return status
end

function Metrics:clear_status()
    self._device_status = {}
    self._device_order = {}
    self._status_limit_logged = false
end

Metrics.ClearStatus = Metrics.clear_status

-- How many queued metrics the next request takes: up to batch_size, ending
-- the batch early rather than exceeding the server's body limit.
function Metrics:_batch_count()
    local size = #'{"messages":[]}'
    local count = 0
    for i = 1, math.min(self.batch_size, #self._metric_cache) do
        local encoded = rapidjson.encode(self._metric_cache[i])
        size = size + #(encoded or "") + (count > 0 and 1 or 0)
        if count > 0 and size > MAX_BODY_BYTES then
            break
        end
        count = count + 1
    end
    return count
end

function Metrics:_take_batch()
    local count = self:_batch_count()
    local batch = {}

    for i = 1, count do
        batch[i] = self._metric_cache[i]
    end

    for _ = 1, count do
        table.remove(self._metric_cache, 1)
    end

    return batch
end

function Metrics:flush()
    if self._sending then
        self:_schedule_flush()
        return
    end

    if #self._metric_cache == 0 then
        return
    end

    self._sending = true
    self:_send_batch(self:_take_batch())
end

Metrics.Flush = Metrics.flush

function Metrics:_send_batch(messages)
    local payload, encode_error = rapidjson.encode({ messages = messages })
    if payload == nil then
        self:_log("Could not encode metrics payload: " .. tostring(encode_error), "error")
        self:_record_send_failure(messages)
        self:_finish_send()
        return
    end

    local ok, upload_error = pcall(function()
        HttpClient.Upload {
            Url = self.uri,
            Method = "POST",
            Data = payload,
            Headers = {
                ["Content-Type"] = "application/json",
                ["Authorization"] = "Bearer " .. tostring(self.bearer_token)
            },
            Timeout = self.request_timeout,
            EventHandler = function(_, code, data, err)
                self:_handle_response(code, data, err, messages)
            end
        }
    end)

    if not ok then
        self:_log("Metrics upload failed: " .. tostring(upload_error), "error")
        self:_record_send_failure(messages)
        self:_finish_send()
    end
end

function Metrics:_handle_response(code, data, err, messages)
    local status_code = tonumber(code) or 0

    if status_code >= 200 and status_code < 300 then
        self:_log("Server response status: " .. tostring(status_code), "info")
        if data ~= nil and tostring(data) ~= "" then
            self:_log(data, "info")
        end

        local ack_ok, ack_error = self:_validate_server_ack(data, #messages)
        if ack_ok then
            -- The self-hosted service lists status snapshots it ignored. The
            -- messages were accepted, so this is not a failure.
            if string.find(tostring(data), '"warnings"', 1, true) then
                self:_log("Server warnings: " .. tostring(data), "warning")
            end
            self:_reset_failure_state(#messages)
        else
            self:_log(
                string.format(
                    "Server acknowledgement validation failed: %s. Will retry %d metrics.",
                    tostring(ack_error),
                    #messages
                ),
                "error"
            )
            self:_record_send_failure(messages)
        end

        self:_finish_send()
        return
    end

    if status_code == 429 then
        self:_log(
            string.format("Server rate limited request (429). Will retry %d metrics.", #messages),
            "warning"
        )
        self:_record_send_failure(messages)
    elseif status_code >= 400 and status_code < 500 then
        self:_log(
            string.format("Permanent client error %d. Dropping %d metrics.", status_code, #messages),
            "error"
        )
        if data ~= nil and tostring(data) ~= "" then
            self:_log(data, "error")
        end
    elseif status_code >= 500 then
        self:_log(
            string.format("Server error %d. Will retry %d metrics.", status_code, #messages),
            "error"
        )
        self:_record_send_failure(messages)
    else
        self:_log(
            string.format("HTTP request failed. Code=%s Error=%s. Will retry %d metrics.", tostring(code), tostring(err), #messages),
            "error"
        )
        self:_record_send_failure(messages)
    end

    self:_finish_send()
end

function Metrics:_validate_server_ack(data, expected_count)
    if data == nil or tostring(data) == "" then
        return false, "empty response body"
    end

    local decode_ok, ack, decode_error = pcall(rapidjson.decode, tostring(data))
    if not decode_ok then
        return false, "invalid JSON response: " .. tostring(ack)
    end

    if ack == nil then
        return false, "invalid JSON response: " .. tostring(decode_error)
    end

    if type(ack) ~= "table" then
        return false, "response JSON was not an object"
    end

    if ack.ok ~= true then
        return false, "response ok was not true"
    end

    if type(ack.count) ~= "number" then
        return false, "response count was not a number"
    end

    if ack.count ~= expected_count then
        return false, string.format(
            "response count %s did not match sent count %d",
            tostring(ack.count),
            expected_count
        )
    end

    return true, nil
end

function Metrics:_finish_send()
    self._sending = false

    if #self._metric_cache > 0 then
        self:_schedule_flush()
    end
end

function Metrics:_record_send_failure(messages)
    if self._first_failure_time == nil then
        self._first_failure_time = current_seconds()
    end

    self._failed_message_count = self._failed_message_count + #messages

    for i = #messages, 1, -1 do
        table.insert(self._metric_cache, 1, messages[i])
    end

    self:_trim_cache_if_allowed()
    self:_log(string.format(
        "Requeued %d metrics ahead of newer events; %d metrics queued after trimming. " ..
        "Retry flush interval: %gs (new events may trigger an earlier attempt). " ..
        "Failed message attempts: %d; failure duration: %.1fs.",
        #messages, #self._metric_cache, self.flush_interval,
        self._failed_message_count, current_seconds() - self._first_failure_time
    ), "warning")
end

function Metrics:_reset_failure_state(acknowledged_count)
    if self._first_failure_time ~= nil then
        self:_log(string.format(
            "Metrics delivery recovered after %.1fs and %d failed message attempts. " ..
            "Acknowledged %d metrics; %d metrics remain queued.",
            current_seconds() - self._first_failure_time, self._failed_message_count,
            acknowledged_count, #self._metric_cache
        ), "info")
    end
    self._failed_message_count = 0
    self._first_failure_time = nil
end

function Metrics:start(metric_name)
    self:_cache_metric("Started", metric_name, "power")
end

Metrics.Start = Metrics.start

function Metrics:heartbeat()
    self:_cache_metric("Heartbeat", "Ok")
end

Metrics.Heartbeat = Metrics.heartbeat

function Metrics:stop(metric_name)
    self:_cache_metric("Stopped", metric_name, "power")
end

Metrics.Stop = Metrics.stop

function Metrics:trace(metric_name)
    self:_cache_metric("Trace", metric_name)
end

Metrics.Trace = Metrics.trace

function Metrics:connected(metric_name)
    self:_cache_metric("Connected", metric_name, "connection")
end

Metrics.Connected = Metrics.connected

function Metrics:disconnected(metric_name)
    self:_cache_metric("Disconnected", metric_name, "connection")
end

Metrics.Disconnected = Metrics.disconnected

function Metrics:custom(action, metric_name)
    self:_cache_metric(action, metric_name)
end

Metrics.Custom = Metrics.custom

return Metrics
