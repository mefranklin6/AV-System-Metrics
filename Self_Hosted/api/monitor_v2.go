package main

import (
	"encoding/json"
	"strconv"
	"time"
)

// Live status of rooms that report with ingest contract v2
// (Ingest_Contract_v2.md). v2 records name a subject by ID, with its kind and
// label in the run's manifest; the engine keeps devices by label, as people
// read them, so v1 and v2 rooms look the same to the dashboard. A v2 room's
// states belong to its current run: when a new run starts, the states of the
// previous one are unknown until they are reported again.

// v2 attribute values the engine follows. Power maps onto the engine's
// Started/Stopped and comms onto Connected/Disconnected.
func v2PowerState(v any) (string, bool) {
	switch v {
	case "on", "warming":
		return actionStarted, true
	case "off", "cooling":
		return actionStopped, true
	}
	return "", false
}

func v2CommsState(v any) (string, bool) {
	switch v {
	case "online":
		return actionConnected, true
	case "offline":
		return actionDisconnected, true
	}
	return "", false
}

// v2Subject is one manifest entry, as v2_runs.subjects stores it.
type v2Subject struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Main  bool   `json:"main"`
}

// v2Status is the part of a stored status snapshot the engine reads.
type v2Status struct {
	IntervalS int64                     `json:"interval_s"`
	States    map[string]map[string]any `json:"states"`
}

// v2RunRow is a room's latest v2_runs row.
type v2RunRow struct {
	ClientName string
	Run        string
	LastSeenAt time.Time
	StartedTS  time.Time // zero when no full manifest arrived yet
	Agent      string
	Subjects   []byte // {"<id>": {...}}
	Status     []byte // nil when none
	StatusAt   time.Time
}

// v2StateRow is a stored v2 state record.
type v2StateRow struct {
	ID         int64
	ClientName string
	Run        string
	At         time.Time
	Subject    string
	Key        string
	Value      []byte // JSON
}

// v2RecordNotice is the ingest service's v2_record notification (see
// Self_Hosted/ingest_v2_store.go).
type v2RecordNotice struct {
	Type       string `json:"type"`
	ID         int64  `json:"id"`
	ClientName string `json:"clientname"`
	Run        string `json:"run"`
	Seq        int64  `json:"seq"`
	At         string `json:"at"`
	ReceivedAt string `json:"received_at"`
	RecordType string `json:"record_type"`
	Subject    string `json:"subject"`
	Kind       string `json:"kind"`
	Label      string `json:"label"`
	Key        string `json:"key"`
	Value      any    `json:"value"`
	ValueLabel string `json:"value_label"`
	Cause      string `json:"cause"`
	Main       bool   `json:"main"`
}

// v2BatchNotice is the ingest service's v2_batch notification.
type v2BatchNotice struct {
	Type       string `json:"type"`
	ClientName string `json:"clientname"`
	Run        string `json:"run"`
	ReceivedAt string `json:"received_at"`
	Status     bool   `json:"status"`
	Manifest   bool   `json:"manifest"`
}

// recordView is a v2 record in room details and the live stream. Label is
// the subject's label and ValueLabel the label of the source a source state
// names, from the run's manifest; both are null when not declared.
type recordView struct {
	ID         int64   `json:"id"`
	ClientName string  `json:"clientname"`
	Run        string  `json:"run"`
	Seq        int64   `json:"seq"`
	At         apiTime `json:"at"`
	ReceivedAt apiTime `json:"received_at"`
	Type       string  `json:"type"`
	Subject    *string `json:"subject"`
	Label      *string `json:"label"`
	Key        *string `json:"key"`
	Value      any     `json:"value"`
	ValueLabel *string `json:"value_label"`
	Cause      *string `json:"cause"`
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func recordFromNotice(n v2RecordNotice, at, received time.Time) recordView {
	return recordView{ID: n.ID, ClientName: n.ClientName, Run: n.Run, Seq: n.Seq, At: newAPITime(at),
		ReceivedAt: newAPITime(received), Type: n.RecordType, Subject: optional(n.Subject), Label: optional(n.Label),
		Key: optional(n.Key), Value: n.Value, ValueLabel: optional(n.ValueLabel), Cause: optional(n.Cause)}
}

func decodeV2Subjects(data []byte) map[string]v2Subject {
	subjects := map[string]v2Subject{}
	if len(data) > 0 {
		_ = json.Unmarshal(data, &subjects)
	}
	return subjects
}

func (r *roomState) v2Label(id string) string {
	if sub, ok := r.v2Subjects[id]; ok && sub.Label != "" {
		return sub.Label
	}
	return id
}

func (r *roomState) v2MainOutput() string {
	for id, sub := range r.v2Subjects {
		if sub.Kind == "output" && sub.Main {
			return id
		}
	}
	return ""
}

// startV2Run makes run the room's current run. A different run ends every
// state of the previous one (and of v1 reports), and returns the devices that
// were visible, so callers can publish their removal. Caller holds the lock.
func (r *roomState) startV2Run(run string) []*deviceState {
	if r.contract == 2 && r.v2Run == run {
		return nil
	}
	var removed []*deviceState
	if r.contract != 0 {
		for _, d := range r.devices {
			if d.visible() {
				removed = append(removed, d)
			}
		}
		r.devices = map[string]*deviceState{}
		r.systemPower, r.source, r.powerChangedAt = stateValue{}, sourceState{}, time.Time{}
		r.statusEventTime, r.programStart, r.clientVersion = time.Time{}, time.Time{}, ""
		r.v2Subjects = nil
	}
	r.contract, r.v2Run = 2, run
	return removed
}

// applyV2State applies one v2 state and returns the visible device whose
// state changed, if any. Caller holds the lock.
func (m *monitor) applyV2State(room *roomState, subject, key string, value any, at time.Time, origin, recordID string,
	now time.Time) *deviceState {
	switch key {
	case "power":
		state, ok := v2PowerState(value)
		if !ok {
			return nil
		}
		if subject == "room" {
			room.applySystemPower(state, at, origin)
			return nil
		}
		d := room.device(room.v2Label(subject))
		wasVisible := d.visible()
		d.declared = d.declared || origin == sourceEvent && room.v2Subjects[subject].Kind == "device"
		if d.power.apply(state, at, origin) && d.visible() || !wasVisible && d.visible() {
			return d
		}
	case "comms":
		state, ok := v2CommsState(value)
		if !ok {
			return nil
		}
		d := room.device(room.v2Label(subject))
		wasVisible := d.visible()
		d.hasConnection = d.hasConnection || origin == sourceEvent
		if origin == sourceEvent && !at.Before(now.Add(-m.settings.flapWindow)) {
			d.addReport(connectionReport{at: at, state: state, eventID: recordID})
		}
		if d.connection.apply(state, at, origin) || !wasVisible {
			return d
		}
	case "source":
		if subject != room.v2MainOutput() {
			return nil
		}
		name := ""
		if id, ok := value.(string); ok && id != "none" {
			name = room.v2Label(id)
		}
		room.source.apply(name, at, origin)
	}
	return nil
}

// applyV2Run applies a room's v2_runs row: metadata, the manifest, and the
// status snapshot, which corrects states older than it and lists devices.
// Caller holds the lock.
func (m *monitor) applyV2Run(room *roomState, row v2RunRow, changes *[]monitorChange) {
	for _, d := range room.startV2Run(row.Run) {
		if changes != nil {
			*changes = append(*changes, monitorChange{Type: changeDevice,
				Data: deviceChange{ClientName: room.name, Device: newDeviceView(d), Removed: true}})
		}
	}
	room.v2Subjects = decodeV2Subjects(row.Subjects)
	room.clientVersion = row.Agent
	room.programStart = row.StartedTS
	room.statusAt = row.StatusAt
	if len(row.Status) == 0 || !row.StatusAt.After(room.statusEventTime) && !room.statusEventTime.IsZero() {
		return
	}
	var status v2Status
	if err := json.Unmarshal(row.Status, &status); err != nil {
		return
	}
	if status.IntervalS > 0 {
		room.declaredInterval = time.Duration(status.IntervalS) * time.Second
	}
	at := row.StatusAt
	room.statusEventTime = at
	now := m.now()
	// A snapshot lists a device when it gives its connection, or the power
	// of a subject declared as a device. Listing comes first, so the
	// published changes already say the device is in the snapshot.
	listed := map[string]bool{}
	for subject, attrs := range status.States {
		if _, ok := attrs["comms"]; ok || room.v2Subjects[subject].Kind == "device" && attrs["power"] != nil {
			name := room.v2Label(subject)
			listed[name] = true
			d := room.device(name)
			if !d.inSnapshot && changes != nil {
				d.inSnapshot = true
				*changes = append(*changes, monitorChange{Type: changeDevice,
					Data: deviceChange{ClientName: room.name, Device: newDeviceView(d)}})
			}
			d.inSnapshot = true
		}
	}
	for subject, attrs := range status.States {
		for key, value := range attrs {
			if changed := m.applyV2State(room, subject, key, value, at, sourceSnapshot, "", now); changed != nil && changes != nil {
				*changes = append(*changes, monitorChange{Type: changeDevice,
					Data: deviceChange{ClientName: room.name, Device: newDeviceView(changed)}})
			}
		}
	}
	for name, d := range room.devices {
		if !d.inSnapshot || listed[name] {
			continue
		}
		d.inSnapshot = false
		if !d.visible() {
			if changes != nil {
				*changes = append(*changes, monitorChange{Type: changeDevice,
					Data: deviceChange{ClientName: room.name, Device: newDeviceView(d), Removed: true}})
			}
			delete(room.devices, name)
		}
	}
}

// applyV2Record applies one v2_record notification.
func (m *monitor) applyV2Record(n v2RecordNotice) {
	if n.ClientName == "" || n.ClientName == monitorExcludedClient {
		return
	}
	received, err := time.Parse(time.RFC3339Nano, n.ReceivedAt)
	if err != nil {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, n.At)
	if err != nil {
		return
	}
	now := m.now()
	var changes []monitorChange
	m.mu.Lock()
	room := m.roomLocked(n.ClientName)
	if received.After(room.lastSeen) {
		room.lastSeen = received
	}
	for _, d := range room.startV2Run(n.Run) {
		changes = append(changes, monitorChange{Type: changeDevice,
			Data: deviceChange{ClientName: room.name, Device: newDeviceView(d), Removed: true}})
	}
	// The notice carries what the manifest says about the subject, so the
	// engine need not wait for the run row to name it.
	if room.v2Subjects == nil {
		room.v2Subjects = map[string]v2Subject{}
	}
	if n.Subject != "" && n.Subject != "room" && n.Kind != "" {
		room.v2Subjects[n.Subject] = v2Subject{ID: n.Subject, Kind: n.Kind, Label: n.Label, Main: n.Main}
	}
	if id, ok := n.Value.(string); ok && n.Key == "source" && n.ValueLabel != "" {
		room.v2Subjects[id] = v2Subject{ID: id, Kind: "source", Label: n.ValueLabel}
	}
	if n.RecordType == "state" {
		if changed := m.applyV2State(room, n.Subject, n.Key, n.Value, at, sourceEvent, "v2:"+strconv.FormatInt(n.ID, 10), now); changed != nil {
			changes = append(changes, monitorChange{Type: changeDevice, Data: deviceChange{ClientName: room.name, Device: newDeviceView(changed)}})
		}
	}
	changes = append(changes, monitorChange{Type: changeRecord, Data: recordFromNotice(n, at, received)})
	m.refreshRoom(room, now, &changes)
	m.emit(changes)
	m.mu.Unlock()
}

// applyV2Batch applies a v2_batch notification: contact from the room, and
// a status counts as a heartbeat. It reports whether the run row should be
// read again.
func (m *monitor) applyV2Batch(n v2BatchNotice) bool {
	if n.ClientName == "" || n.ClientName == monitorExcludedClient {
		return false
	}
	received, err := time.Parse(time.RFC3339Nano, n.ReceivedAt)
	if err != nil {
		return false
	}
	now := m.now()
	var changes []monitorChange
	m.mu.Lock()
	room := m.roomLocked(n.ClientName)
	if received.After(room.lastSeen) {
		room.lastSeen = received
	}
	for _, d := range room.startV2Run(n.Run) {
		changes = append(changes, monitorChange{Type: changeDevice,
			Data: deviceChange{ClientName: room.name, Device: newDeviceView(d), Removed: true}})
	}
	if n.Status {
		room.observeHeartbeat(received)
	}
	m.refreshRoom(room, now, &changes)
	m.emit(changes)
	m.mu.Unlock()
	return n.Status || n.Manifest
}

// applyV2Runs applies v2_runs rows fetched after batch notifications.
func (m *monitor) applyV2Runs(rows []v2RunRow) {
	now := m.now()
	var changes []monitorChange
	m.mu.Lock()
	for _, row := range rows {
		if row.ClientName == monitorExcludedClient {
			continue
		}
		room := m.roomLocked(row.ClientName)
		if room.contract == 2 && room.v2Run != row.Run {
			continue // a newer run started since the notification
		}
		if row.LastSeenAt.After(room.lastSeen) {
			room.lastSeen = row.LastSeenAt
		}
		m.applyV2Run(room, row, &changes)
		m.refreshRoom(room, now, &changes)
	}
	m.emit(changes)
	m.mu.Unlock()
}

// roomLocked returns the named room, creating it. Caller holds the lock.
func (m *monitor) roomLocked(name string) *roomState {
	room := m.rooms[name]
	if room == nil {
		room = newRoomState(name)
		m.rooms[name] = room
	}
	return room
}

// useV1 marks a v1 report. A room that moves from v2 back to v1 starts again
// from v1 reports. Caller holds the lock.
func (r *roomState) useV1() {
	if r.contract == 2 {
		r.devices = map[string]*deviceState{}
		r.systemPower, r.source, r.powerChangedAt = stateValue{}, sourceState{}, time.Time{}
		r.statusEventTime = time.Time{}
		r.v2Run, r.v2Subjects = "", nil
	}
	r.contract = 1
}

// loadV2 adds v2 rooms to a load. A room that reported with both versions in
// the lookback is shown from the one it used last. Caller holds the lock.
func (m *monitor) loadV2(rooms map[string]*roomState, snap monitorSnapshot, cutoff, now time.Time) {
	current := map[string]v2RunRow{}
	for _, row := range snap.V2Runs {
		if row.ClientName == monitorExcludedClient || row.LastSeenAt.Before(cutoff) {
			continue
		}
		if old := rooms[row.ClientName]; old != nil && old.lastSeen.After(row.LastSeenAt) {
			continue
		}
		room := newRoomState(row.ClientName)
		if old := m.rooms[row.ClientName]; old != nil {
			room.returns, room.gaps = old.returns, old.gaps
		}
		room.lastSeen = row.LastSeenAt
		if row.Status != nil {
			room.lastHeartbeat = row.StatusAt
		}
		room.startV2Run(row.Run)
		room.v2Subjects = decodeV2Subjects(row.Subjects)
		rooms[row.ClientName] = room
		current[row.ClientName] = row
	}
	apply := func(rows []v2StateRow) {
		for _, st := range rows {
			room := rooms[st.ClientName]
			if room == nil || room.contract != 2 || room.v2Run != st.Run {
				continue
			}
			var value any
			if json.Unmarshal(st.Value, &value) != nil {
				continue
			}
			m.applyV2State(room, st.Subject, st.Key, value, st.At, sourceEvent, "v2:"+strconv.FormatInt(st.ID, 10), now)
		}
	}
	apply(snap.V2Latest)
	apply(snap.V2Window)
	for name, row := range current {
		m.applyV2Run(rooms[name], row, nil)
	}
}
