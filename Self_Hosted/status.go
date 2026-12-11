package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf8"
)

// The optional heartbeat status snapshot. Clients attach it to Heartbeat
// messages to report their last-known device states. It is advisory: an
// invalid snapshot is dropped with a warning while the heartbeat itself is
// still accepted, because rejecting the batch would make clients drop real
// events along with it.
const (
	heartbeatAction             = "Heartbeat"
	statusVersion               = 1
	maxStatusBytes              = 4096
	maxStatusDevices            = 64
	maxClientVersionLen         = 64
	minHeartbeatIntervalSeconds = 10
	maxHeartbeatIntervalSeconds = 3600
)

var (
	connectionStates = map[string]bool{"Connected": true, "Disconnected": true}
	powerStates      = map[string]bool{"Started": true, "Stopped": true}
)

// statusReport is the normalized snapshot stored in client_status.status.
// Unknown fields in the request are dropped so stored data keeps one shape.
type statusReport struct {
	V               int                     `json:"v"`
	IntervalSeconds *int                    `json:"interval_s,omitempty"`
	Client          string                  `json:"client,omitempty"`
	ProgramStart    *time.Time              `json:"program_start,omitempty"`
	Devices         map[string]deviceStatus `json:"devices"`
}

type deviceStatus struct {
	Connection string `json:"connection,omitempty"`
	Power      string `json:"power,omitempty"`
}

type messageWarning struct {
	Index   int    `json:"index"`
	Warning string `json:"warning"`
}

// statusFromMessage returns the message's snapshot, or a warning when a
// status was sent but cannot be used. Both are empty when there is none.
func statusFromMessage(message map[string]any, action string) (*statusReport, string) {
	raw, present := message["status"]
	if !present || raw == nil {
		return nil, ""
	}
	if action != heartbeatAction {
		return nil, "status ignored: only Heartbeat messages may carry status"
	}
	report, problem := parseStatus(raw)
	if problem != "" {
		return nil, "status ignored: " + problem
	}
	return report, ""
}

func parseStatus(raw any) (*statusReport, string) {
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, "status must be an object"
	}
	if size, err := encodedSize(object); err != nil || size > maxStatusBytes {
		return nil, fmt.Sprintf("status must be at most %d bytes of JSON", maxStatusBytes)
	}

	version, ok := object["v"].(json.Number)
	if !ok || version.String() != "1" {
		return nil, fmt.Sprintf("status.v must be %d", statusVersion)
	}
	report := &statusReport{V: statusVersion, Devices: map[string]deviceStatus{}}

	if value, present := object["interval_s"]; present && value != nil {
		number, ok := value.(json.Number)
		seconds, err := number.Int64()
		if !ok || err != nil || seconds < minHeartbeatIntervalSeconds || seconds > maxHeartbeatIntervalSeconds {
			return nil, fmt.Sprintf("status.interval_s must be a whole number from %d to %d", minHeartbeatIntervalSeconds, maxHeartbeatIntervalSeconds)
		}
		interval := int(seconds)
		report.IntervalSeconds = &interval
	}

	if value, present := object["client"]; present && value != nil {
		client, ok := value.(string)
		if !ok || client == "" || utf8.RuneCountInString(client) > maxClientVersionLen {
			return nil, fmt.Sprintf("status.client must be a string of 1 to %d characters", maxClientVersionLen)
		}
		report.Client = client
	}

	if value, present := object["program_start"]; present && value != nil {
		text, ok := value.(string)
		if !ok {
			return nil, "status.program_start must be an ISO 8601 timestamp"
		}
		started, ok := parseTimestamp(text)
		if !ok {
			return nil, "status.program_start must be an ISO 8601 timestamp"
		}
		report.ProgramStart = &started
	}

	if value, present := object["devices"]; present && value != nil {
		devices, ok := value.(map[string]any)
		if !ok {
			return nil, "status.devices must be an object"
		}
		if len(devices) > maxStatusDevices {
			return nil, fmt.Sprintf("status.devices may list at most %d devices", maxStatusDevices)
		}
		for name, entry := range devices {
			if name == "" || utf8.RuneCountInString(name) > maxFieldLen {
				return nil, fmt.Sprintf("status.devices names must be 1 to %d characters", maxFieldLen)
			}
			device, problem := parseDeviceStatus(entry)
			if problem != "" {
				return nil, fmt.Sprintf("status.devices entry %q: %s", name, problem)
			}
			report.Devices[name] = device
		}
	}

	return report, ""
}

func parseDeviceStatus(entry any) (deviceStatus, string) {
	object, ok := entry.(map[string]any)
	if !ok {
		return deviceStatus{}, "must be an object"
	}
	var device deviceStatus
	if value, present := object["connection"]; present && value != nil {
		state, ok := value.(string)
		if !ok || !connectionStates[state] {
			return deviceStatus{}, "connection must be Connected or Disconnected"
		}
		device.Connection = state
	}
	if value, present := object["power"]; present && value != nil {
		state, ok := value.(string)
		if !ok || !powerStates[state] {
			return deviceStatus{}, "power must be Started or Stopped"
		}
		device.Power = state
	}
	if device.Connection == "" && device.Power == "" {
		return deviceStatus{}, "needs connection or power"
	}
	return device, ""
}

func encodedSize(value any) (int, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return 0, err
	}
	return len(bytes.TrimSpace(buffer.Bytes())), nil
}

// clientState is what client_status already records for one client.
type clientState struct {
	lastHeartbeatStoredTS time.Time // zero when none has been stored
	statusEventTimestamp  time.Time // zero when no snapshot has been stored
}

// clientUpdate is what one request changes in client_status for one client.
type clientUpdate struct {
	lastHeartbeatAt    time.Time // zero when the request has no heartbeat
	heartbeatStoredTS  time.Time // zero when no heartbeat row is stored
	status             *statusReport
	statusReceivedAt   time.Time
	statusEventTimeUTC time.Time
}

// planClientItems decides, for one client's items in request order, which
// rows go into metric_events and what to record in client_status.
//
// Heartbeats are always counted for presence, but at most one heartbeat row
// is stored per client per storeInterval bucket of the processor's own clock
// (event_timestamp). Bucketing by event time, not arrival time, keeps hourly
// coverage intact when a processor uploads a backlog of buffered heartbeats.
// A heartbeat from a different bucket than the last stored one is stored even
// when it is older, so a processor clock that jumped recovers immediately.
// storeInterval <= 0 stores every heartbeat.
//
// A snapshot replaces the stored one unless it is older (by event_timestamp),
// so a late, buffered snapshot never overwrites a newer state.
func planClientItems(prev clientState, items []metricItem, storeInterval time.Duration) ([]bool, clientUpdate) {
	store := make([]bool, len(items))
	var update clientUpdate
	lastStored := prev.lastHeartbeatStoredTS
	statusTime := prev.statusEventTimestamp

	for i, item := range items {
		if item.Action != heartbeatAction {
			store[i] = true
			continue
		}
		if item.ReceivedAt.After(update.lastHeartbeatAt) {
			update.lastHeartbeatAt = item.ReceivedAt
		}
		if storeInterval <= 0 || lastStored.IsZero() ||
			!item.EventTimestamp.Truncate(storeInterval).Equal(lastStored.Truncate(storeInterval)) {
			store[i] = true
			lastStored = item.EventTimestamp
			update.heartbeatStoredTS = item.EventTimestamp
		}
		if item.Status != nil && (statusTime.IsZero() || !item.EventTimestamp.Before(statusTime)) {
			update.status = item.Status
			update.statusReceivedAt = item.ReceivedAt
			update.statusEventTimeUTC = item.EventTimestamp
			statusTime = item.EventTimestamp
		}
	}
	return store, update
}
