package main

import (
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// The status engine keeps the live state of every room in memory: presence
// (online, offline, no heartbeats), device communication and power, system
// power, and the attention items the Help Desk works from. It is rebuilt
// from the database when the server starts or the change listener
// reconnects, and kept current by the ingest service's notifications.
//
// It reports what the data shows and never interprets it: a device is any
// metric that reports Connected or Disconnected, or that a heartbeat status
// snapshot lists. Started and Stopped are read as power only for those
// metrics and for the system power names of Implementation_Guide.md, because
// programs also use them for mutes and sources. A source name with Started
// (Source - <name> and the other prefixes below) is the source on the room's
// main display until another source starts, it stops, or system power stops.

const (
	// monitorExcludedClient is the server's own lifecycle client.
	monitorExcludedClient = "AVSM-System"
	// assumedHeartbeatInterval applies when a room neither declares its
	// heartbeat interval nor has sent enough heartbeats to observe it. It is
	// the example interval in Implementation_Guide.md.
	assumedHeartbeatInterval = 5 * time.Minute
	offlineIntervalMultiple  = 3
	observedGapCount         = 5
	minObservedGap           = 5 * time.Second
	maxObservedGap           = 2 * time.Hour
	// A room that went offline and came back roomOfflineMinReturns times
	// within roomOfflineWindow gets an attention item.
	roomOfflineWindow     = 2 * time.Hour
	roomOfflineMinReturns = 3
	monitorTickInterval   = 5 * time.Second
	// maxReportsPerDevice bounds the connection reports kept per device
	// inside the repeated-changes window.
	maxReportsPerDevice = 1000
)

// Presence states.
const (
	presenceOnline       = "online"
	presenceOffline      = "offline"
	presenceNoHeartbeats = "no_heartbeats"
)

// Where a state or interval came from.
const (
	sourceEvent      = "event"
	sourceSnapshot   = "snapshot"
	intervalDeclared = "declared"
	intervalObserved = "observed"
	intervalAssumed  = "assumed"
)

// Attention item kinds, in the order the list is sorted.
const (
	attentionRoomOffline           = "room_offline"
	attentionDeviceDisconnected    = "device_disconnected"
	attentionDeviceRepeatedChanges = "device_repeated_changes"
	attentionRoomRepeatedlyOffline = "room_repeatedly_offline"
)

var attentionKindOrder = map[string]int{
	attentionRoomOffline:           0,
	attentionDeviceDisconnected:    1,
	attentionDeviceRepeatedChanges: 2,
	attentionRoomRepeatedlyOffline: 3,
}

// Engine phases.
const (
	monitorStarting     = "starting"
	monitorLive         = "live"
	monitorReconnecting = "reconnecting"
)

const (
	actionConnected    = "Connected"
	actionDisconnected = "Disconnected"
	actionStarted      = "Started"
	actionStopped      = "Stopped"
)

// monitorSettings are the configurable rules (MONITOR_* settings).
type monitorSettings struct {
	offlineMin     time.Duration
	flapWindow     time.Duration
	flapMinChanges int
	lookback       time.Duration
}

// isSystemPowerMetric matches the system power names of
// Implementation_Guide.md: System Power and System, optionally followed by
// " - <reason>". Matching ignores case and surrounding spaces.
func isSystemPowerMetric(metric string) bool {
	m := strings.ToLower(strings.TrimSpace(metric))
	return m == "system power" || m == "system" ||
		strings.HasPrefix(m, "system power - ") || strings.HasPrefix(m, "system - ")
}

// sourcePrefixes are the source forms of Implementation_Guide.md, the same
// defaults as the Metrics Visualizer's Source prefixes. Spaces in a prefix
// are optional in the metric, and case is ignored.
var sourcePrefixes = [][]string{{"source", "-"}, {"source:"}, {"source", "select:"}, {"input", "-"}, {"input:"}}

// sourceName returns the source a metric names, or false.
func sourceName(metric string) (string, bool) {
	for _, parts := range sourcePrefixes {
		rest := strings.TrimSpace(metric)
		matched := true
		for _, part := range parts {
			if len(rest) < len(part) || !strings.EqualFold(rest[:len(part)], part) {
				matched = false
				break
			}
			rest = strings.TrimLeft(rest[len(part):], " \t")
		}
		if name := strings.Join(strings.Fields(rest), " "); matched && name != "" {
			return name, true
		}
	}
	return "", false
}

// sourceState is the source on the room's main display.
type sourceState struct {
	name       string    // "" for none or unknown
	since      time.Time // event time of the report that set name
	lastReport time.Time
	origin     string // sourceEvent or sourceSnapshot
}

// apply records a report of name ("" for none) and reports whether it
// changed. Older reports never move it backwards.
func (s *sourceState) apply(name string, at time.Time, origin string) bool {
	if !s.lastReport.IsZero() && at.Before(s.lastReport) {
		return false
	}
	s.lastReport = at
	if name == s.name {
		return false
	}
	s.name, s.since, s.origin = name, at, origin
	return true
}

// stateValue is the current value of one state (connection, power).
type stateValue struct {
	State      string    // "" when unknown
	Since      time.Time // event time when it entered State
	LastReport time.Time // event time of the newest report, for ordering
	Source     string
}

// apply records a report and reports whether the state changed. Reports
// older than the newest one never move the state backwards.
func (v *stateValue) apply(state string, at time.Time, source string) bool {
	if v.State != "" && at.Before(v.LastReport) {
		return false
	}
	if state == v.State {
		v.LastReport = at
		return false
	}
	*v = stateValue{State: state, Since: at, LastReport: at, Source: source}
	return true
}

type connectionReport struct {
	at      time.Time
	state   string
	eventID string
}

type deviceState struct {
	name       string
	connection stateValue
	power      stateValue
	// reports are the connection reports inside the repeated-changes
	// window, sorted by event time.
	reports        []connectionReport
	hasConnection  bool // has reported Connected or Disconnected
	inSnapshot     bool // listed in the latest status snapshot
	declared       bool // a v2 manifest declares it a device
	lastPowerEvent time.Time
}

// visible reports whether the device is listed. A v1 name is a device only
// once it has a connection state; a v2 manifest says so directly.
func (d *deviceState) visible() bool { return d.hasConnection || d.inSnapshot || d.declared }

// addReport keeps a connection report inside the window, once per event.
func (d *deviceState) addReport(r connectionReport) {
	if r.eventID != "" {
		for _, existing := range d.reports {
			if existing.eventID == r.eventID {
				return
			}
		}
	}
	i := sort.Search(len(d.reports), func(i int) bool { return d.reports[i].at.After(r.at) })
	d.reports = append(d.reports, connectionReport{})
	copy(d.reports[i+1:], d.reports[i:])
	d.reports[i] = r
	if len(d.reports) > maxReportsPerDevice {
		d.reports = d.reports[len(d.reports)-maxReportsPerDevice:]
	}
}

// prune drops reports older than the window start.
func (d *deviceState) prune(windowStart time.Time) {
	i := 0
	for i < len(d.reports) && d.reports[i].at.Before(windowStart) {
		i++
	}
	if i > 0 {
		d.reports = append(d.reports[:0], d.reports[i:]...)
	}
}

// changes counts the changes between Connected and Disconnected among the
// reports in the window.
func (d *deviceState) changes() int {
	n := 0
	for i := 1; i < len(d.reports); i++ {
		if d.reports[i].state != d.reports[i-1].state {
			n++
		}
	}
	return n
}

type roomState struct {
	name             string
	lastSeen         time.Time
	lastHeartbeat    time.Time // zero when the room never sent a heartbeat
	declaredInterval time.Duration
	gaps             []time.Duration // recent observed heartbeat gaps
	clientVersion    string
	programStart     time.Time
	statusAt         time.Time
	statusEventTime  time.Time
	systemPower      stateValue
	// powerChangedAt is the event time of the newest system power change
	// known to be a change: from an event, or between two known states.
	powerChangedAt time.Time
	source         sourceState
	devices        map[string]*deviceState
	offline        bool
	returns        []time.Time // when the room came back online
	view           clientView  // last published summary, for change detection
	// contract is the ingest contract version the room last reported with:
	// 1, 2, or 0 before its first report.
	contract   int
	v2Run      string               // the current run of a v2 room
	v2Subjects map[string]v2Subject // that run's manifest, by subject ID
}

func newRoomState(name string) *roomState {
	return &roomState{name: name, devices: map[string]*deviceState{}}
}

func (r *roomState) device(name string) *deviceState {
	d := r.devices[name]
	if d == nil {
		d = &deviceState{name: name}
		r.devices[name] = d
	}
	return d
}

// interval returns the heartbeat interval used for the offline threshold.
func (r *roomState) interval() (time.Duration, string) {
	if r.declaredInterval > 0 {
		return r.declaredInterval, intervalDeclared
	}
	if len(r.gaps) >= 2 {
		sorted := append([]time.Duration(nil), r.gaps...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		return sorted[len(sorted)/2], intervalObserved
	}
	return assumedHeartbeatInterval, intervalAssumed
}

func (s monitorSettings) offlineAfter(interval time.Duration) time.Duration {
	return max(offlineIntervalMultiple*interval, s.offlineMin)
}

// applySystemPower applies a system power report. A snapshot's first
// report of a state only says the state held by then, so it does not count
// as a change.
func (r *roomState) applySystemPower(state string, at time.Time, origin string) {
	known := r.systemPower.State != ""
	if r.systemPower.apply(state, at, origin) && (origin == sourceEvent || known) {
		r.powerChangedAt = at
	}
}

// mainSourceView is the source on the main display, or nil when there is
// none or it is unknown. A source selected before system power last
// changed belongs to an earlier session (power went off after it, and may
// have come back on), and so does one selected before power was reported
// off.
func (r *roomState) mainSourceView() *stateView {
	s := r.source
	if s.name == "" || r.powerChangedAt.After(s.since) {
		return nil
	}
	if r.systemPower.State == actionStopped && r.systemPower.Since.After(s.since) {
		return nil
	}
	return &stateView{State: s.name, Since: newAPITime(s.since), Source: s.origin}
}

// presence evaluates the room at now.
func (r *roomState) presence(now time.Time, s monitorSettings) string {
	if r.lastHeartbeat.IsZero() {
		return presenceNoHeartbeats
	}
	interval, _ := r.interval()
	if now.Sub(r.lastSeen) > s.offlineAfter(interval) {
		return presenceOffline
	}
	return presenceOnline
}

func (r *roomState) observeHeartbeat(receivedAt time.Time) {
	if !r.lastHeartbeat.IsZero() {
		gap := receivedAt.Sub(r.lastHeartbeat)
		if gap >= minObservedGap && gap <= maxObservedGap {
			r.gaps = append(r.gaps, gap)
			if len(r.gaps) > observedGapCount {
				r.gaps = r.gaps[len(r.gaps)-observedGapCount:]
			}
		}
	}
	if receivedAt.After(r.lastHeartbeat) {
		r.lastHeartbeat = receivedAt
	}
}

// ---- Published views ----

type presenceView struct {
	State                    string   `json:"state"`
	LastSeenAt               apiTime  `json:"last_seen_at"`
	LastHeartbeatAt          *apiTime `json:"last_heartbeat_at"`
	HeartbeatIntervalSeconds int64    `json:"heartbeat_interval_seconds"`
	IntervalSource           string   `json:"interval_source"`
	OfflineAfterSeconds      int64    `json:"offline_after_seconds"`
}

type stateView struct {
	State  string  `json:"state"`
	Since  apiTime `json:"since"`
	Source string  `json:"source"`
}

func newStateView(v stateValue) *stateView {
	if v.State == "" {
		return nil
	}
	return &stateView{State: v.State, Since: newAPITime(v.Since), Source: v.Source}
}

type deviceCounts struct {
	Total        int `json:"total"`
	Connected    int `json:"connected"`
	Disconnected int `json:"disconnected"`
}

// clientView is a room's summary in /api/v1/status/clients.
type clientView struct {
	ClientName     string       `json:"clientname"`
	Contract       int          `json:"contract"`
	Presence       presenceView `json:"presence"`
	SystemPower    *stateView   `json:"system_power"`
	MainSource     *stateView   `json:"main_source"`
	Devices        deviceCounts `json:"devices"`
	AttentionCount int          `json:"attention_count"`
	ClientVersion  *string      `json:"client_version"`
	ProgramStart   *apiTime     `json:"program_start"`
	StatusAt       *apiTime     `json:"status_at"`
}

// sameExceptLastSeen reports whether two views differ only in the times
// every heartbeat moves (last seen, last heartbeat, status received), which
// are not worth a change message.
func (v clientView) sameExceptLastSeen(o clientView) bool {
	p, q := v.Presence, o.Presence
	return v.ClientName == o.ClientName && v.Contract == o.Contract &&
		p.State == q.State && p.HeartbeatIntervalSeconds == q.HeartbeatIntervalSeconds &&
		p.IntervalSource == q.IntervalSource && p.OfflineAfterSeconds == q.OfflineAfterSeconds &&
		(p.LastHeartbeatAt == nil) == (q.LastHeartbeatAt == nil) &&
		sameStateView(v.SystemPower, o.SystemPower) && sameStateView(v.MainSource, o.MainSource) &&
		v.Devices == o.Devices &&
		v.AttentionCount == o.AttentionCount && sameString(v.ClientVersion, o.ClientVersion) &&
		sameTime(v.ProgramStart, o.ProgramStart) && (v.StatusAt == nil) == (o.StatusAt == nil)
}

func sameStateView(a, b *stateView) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.State == b.State && a.Since.Equal(b.Since.Time) && a.Source == b.Source
}

func sameString(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameTime(a, b *apiTime) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(b.Time)
}

type deviceView struct {
	Name            string     `json:"name"`
	Connection      *stateView `json:"connection"`
	Power           *stateView `json:"power"`
	ChangesInWindow int        `json:"changes_in_window"`
	InSnapshot      bool       `json:"in_snapshot"`
}

func newDeviceView(d *deviceState) deviceView {
	return deviceView{
		Name:            d.name,
		Connection:      newStateView(d.connection),
		Power:           newStateView(d.power),
		ChangesInWindow: d.changes(),
		InSnapshot:      d.inSnapshot,
	}
}

// ---- Attention items ----

// attentionFacts holds the structured facts of an item. Zero values are
// left out of the JSON. It is comparable, so updates are detected by value.
type attentionFacts struct {
	LastSeenAt          time.Time
	OfflineAfter        time.Duration
	HeartbeatInterval   time.Duration
	IntervalSource      string
	State               string
	Since               time.Time
	Source              string
	Changes             int
	Window              time.Duration
	LastChangeState     string
	LastChangeAt        time.Time
	ReturnedOnlineTimes int
}

func (f attentionFacts) MarshalJSON() ([]byte, error) {
	out := map[string]any{}
	setTime := func(key string, t time.Time) {
		if !t.IsZero() {
			out[key] = newAPITime(t)
		}
	}
	setSeconds := func(key string, d time.Duration) {
		if d > 0 {
			out[key] = int64(d / time.Second)
		}
	}
	setString := func(key, value string) {
		if value != "" {
			out[key] = value
		}
	}
	setTime("last_seen_at", f.LastSeenAt)
	setSeconds("offline_after_seconds", f.OfflineAfter)
	setSeconds("heartbeat_interval_seconds", f.HeartbeatInterval)
	setString("interval_source", f.IntervalSource)
	setString("state", f.State)
	setTime("since", f.Since)
	setString("source", f.Source)
	if f.Changes > 0 {
		out["changes"] = f.Changes
	}
	setSeconds("window_seconds", f.Window)
	setString("last_change_state", f.LastChangeState)
	setTime("last_change_at", f.LastChangeAt)
	if f.ReturnedOnlineTimes > 0 {
		out["returned_online_times"] = f.ReturnedOnlineTimes
	}
	return json.Marshal(out)
}

type attentionItem struct {
	ID         string         `json:"id"`
	Kind       string         `json:"kind"`
	ClientName string         `json:"clientname"`
	Device     *string        `json:"device"`
	OpenedAt   apiTime        `json:"opened_at"`
	UpdatedAt  apiTime        `json:"updated_at"`
	Summary    string         `json:"summary"`
	Facts      attentionFacts `json:"facts"`
}

func attentionID(kind, client, device string) string {
	id := kind + "/" + url.PathEscape(client)
	if device != "" {
		id += "/" + url.PathEscape(device)
	}
	return id
}

// ---- Change messages ----

// Change message types, published to the live stream.
const (
	changeEvent     = "event"
	changeRecord    = "record"
	changeClient    = "client"
	changeDevice    = "device"
	changeAttention = "attention"
	changeReset     = "reset"
	changeMonitor   = "monitor"
)

// Reasons in a reset message.
const (
	// resetReloaded: the server loaded the state again from the database.
	resetReloaded = "reloaded"
	// resetResumeUnavailable: the stream cannot resume from the requested
	// position (too old, or from before a server restart).
	resetResumeUnavailable = "resume_unavailable"
)

// streamReset tells clients to load the snapshot endpoints again.
type streamReset struct {
	Reason string `json:"reason"`
}

// Attention operations.
const (
	attentionOpened  = "opened"
	attentionUpdated = "updated"
	attentionClosed  = "closed"
)

type monitorChange struct {
	Type string
	Data any
}

type deviceChange struct {
	ClientName string     `json:"clientname"`
	Device     deviceView `json:"device"`
	Removed    bool       `json:"removed,omitempty"`
}

type attentionChange struct {
	Op   string        `json:"op"`
	Item attentionItem `json:"item"`
}

// ---- Inputs ----

// eventNotice is one ingest notification (see Self_Hosted/store.go).
type eventNotice struct {
	Type           string `json:"type"`
	ID             *int64 `json:"id"`
	EventID        string `json:"event_id"`
	ClientName     string `json:"clientname"`
	EventTimestamp string `json:"event_timestamp"`
	ReceivedAt     string `json:"received_at"`
	Metric         string `json:"metric"`
	Action         string `json:"action"`
}

// clientStatusRow is one client_status row.
type clientStatusRow struct {
	ClientName           string
	LastSeenAt           time.Time
	LastHeartbeatAt      time.Time // zero when null
	Status               []byte    // normalized snapshot JSON, nil when none
	StatusAt             time.Time
	StatusEventTimestamp time.Time
	IntervalSeconds      int64
	ClientVersion        string
	ProgramStart         time.Time
}

// stateReportRow is a stored Connected/Disconnected/Started/Stopped event.
type stateReportRow struct {
	ClientName     string
	Metric         string
	Action         string
	EventTimestamp time.Time
	EventID        string
}

// monitorSnapshot is everything the engine loads from the database.
type monitorSnapshot struct {
	Clients []clientStatusRow
	// Latest connection and power report per room and metric.
	Latest []stateReportRow
	// Connection reports inside the repeated-changes window.
	Window []stateReportRow
	// Each v2 room's latest run, the latest power, comms and source state
	// per subject in that run, and comms states inside the window.
	V2Runs   []v2RunRow
	V2Latest []v2StateRow
	V2Window []v2StateRow
}

// statusSnapshot is the shape ingest stores in client_status.status.
type statusSnapshot struct {
	Devices map[string]struct {
		Connection string `json:"connection"`
		Power      string `json:"power"`
	} `json:"devices"`
	// MainSource comes only from rooms that report with ingest contract v2.
	MainSource *string `json:"main_source"`
}

// ---- Engine ----

type monitor struct {
	mu         sync.RWMutex
	settings   monitorSettings
	now        func() time.Time
	rooms      map[string]*roomState
	attention  map[string]*attentionItem
	phase      string
	phaseSince time.Time
	// publish receives the changes of each update while the engine is
	// locked, so a snapshot and its stream position always agree. It must
	// not block or call back into the engine.
	publish func([]monitorChange)
	// position returns the stream position after the last published change.
	position func() string
}

func newMonitor(settings monitorSettings, now func() time.Time) *monitor {
	return &monitor{
		settings:   settings,
		now:        now,
		rooms:      map[string]*roomState{},
		attention:  map[string]*attentionItem{},
		phase:      monitorStarting,
		phaseSince: now(),
	}
}

func (m *monitor) emit(changes []monitorChange) {
	if len(changes) > 0 && m.publish != nil {
		m.publish(changes)
	}
}

// setPhase records whether the engine is following changes live.
func (m *monitor) setPhase(phase string) {
	m.mu.Lock()
	if m.phase != phase {
		m.phase, m.phaseSince = phase, m.now()
		m.emit([]monitorChange{{Type: changeMonitor, Data: m.infoLocked()}})
	}
	m.mu.Unlock()
}

// load replaces the room state with a snapshot from the database. Open
// attention items that still apply keep their opened_at time, and each
// room's observed heartbeat gaps and recent returns online are kept. Clients reload
// everything after it, so it publishes a single reset.
func (m *monitor) load(snap monitorSnapshot) {
	now := m.now()
	m.mu.Lock()
	cutoff := now.Add(-m.settings.lookback)
	rooms := make(map[string]*roomState, len(snap.Clients))
	for _, row := range snap.Clients {
		if row.ClientName == monitorExcludedClient || row.LastSeenAt.Before(cutoff) {
			continue
		}
		room := newRoomState(row.ClientName)
		if old := m.rooms[row.ClientName]; old != nil {
			room.returns, room.gaps = old.returns, old.gaps
		}
		room.lastSeen = row.LastSeenAt
		room.lastHeartbeat = row.LastHeartbeatAt
		room.contract = 1
		rooms[row.ClientName] = room
	}
	for _, report := range snap.Latest {
		if room := rooms[report.ClientName]; room != nil {
			m.applyReport(room, report.Metric, report.Action, report.EventTimestamp, report.EventID, now)
		}
	}
	for _, report := range snap.Window {
		if room := rooms[report.ClientName]; room != nil {
			m.applyReport(room, report.Metric, report.Action, report.EventTimestamp, report.EventID, now)
		}
	}
	for _, row := range snap.Clients {
		if room := rooms[row.ClientName]; room != nil {
			m.applyStatusRow(room, row, nil)
		}
	}
	m.loadV2(rooms, snap, cutoff, now)
	m.rooms = rooms
	for id, item := range m.attention {
		if rooms[item.ClientName] == nil {
			delete(m.attention, id)
		}
	}
	for _, room := range rooms {
		room.offline = room.presence(now, m.settings) == presenceOffline
		m.refreshAttention(room, now, nil)
		room.view = m.clientViewLocked(room, now)
	}
	m.phase, m.phaseSince = monitorLive, now
	m.emit([]monitorChange{{Type: changeReset, Data: streamReset{Reason: resetReloaded}}})
	m.mu.Unlock()
}

// applyEvent applies one ingest notification.
func (m *monitor) applyEvent(n eventNotice) {
	if n.ClientName == "" || n.ClientName == monitorExcludedClient {
		return
	}
	received, err := time.Parse(time.RFC3339Nano, n.ReceivedAt)
	if err != nil {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, n.EventTimestamp)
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
	room.useV1()
	if n.Action == "Heartbeat" {
		room.observeHeartbeat(received)
	} else {
		if changed := m.applyReport(room, n.Metric, n.Action, at, n.EventID, now); changed != nil {
			changes = append(changes, monitorChange{Type: changeDevice, Data: deviceChange{ClientName: room.name, Device: newDeviceView(changed)}})
		}
		changes = append(changes, monitorChange{Type: changeEvent, Data: liveEvent(n, at, received)})
	}
	m.refreshRoom(room, now, &changes)
	m.emit(changes)
	m.mu.Unlock()
}

// liveEvent is the stream form of a new event, matching /api/v1/events.
type liveEventView struct {
	ID             *int64  `json:"id"`
	ClientName     string  `json:"clientname"`
	EventTimestamp apiTime `json:"event_timestamp"`
	Metric         string  `json:"metric"`
	Action         string  `json:"action"`
	EventID        string  `json:"event_id"`
	ReceivedAt     apiTime `json:"received_at"`
}

func liveEvent(n eventNotice, at, received time.Time) liveEventView {
	return liveEventView{ID: n.ID, ClientName: n.ClientName, EventTimestamp: newAPITime(at), Metric: n.Metric,
		Action: n.Action, EventID: n.EventID, ReceivedAt: newAPITime(received)}
}

// applyReport applies a Connected, Disconnected, Started, or Stopped report
// and returns the visible device whose state changed, if any. Caller holds
// the lock.
func (m *monitor) applyReport(room *roomState, metric, action string, at time.Time, eventID string, now time.Time) *deviceState {
	switch action {
	case actionConnected, actionDisconnected:
		d := room.device(metric)
		wasVisible := d.visible()
		d.hasConnection = true
		if !at.Before(now.Add(-m.settings.flapWindow)) {
			d.addReport(connectionReport{at: at, state: action, eventID: eventID})
		}
		changed := d.connection.apply(action, at, sourceEvent)
		if changed || !wasVisible {
			return d
		}
	case actionStarted, actionStopped:
		if name, ok := sourceName(metric); ok {
			if action == actionStarted {
				room.source.apply(name, at, sourceEvent)
			} else if strings.EqualFold(name, room.source.name) {
				room.source.apply("", at, sourceEvent)
			}
			return nil
		}
		if isSystemPowerMetric(metric) {
			room.applySystemPower(action, at, sourceEvent)
			return nil
		}
		d := room.device(metric)
		changed := d.power.apply(action, at, sourceEvent)
		if changed && d.visible() {
			return d
		}
	}
	return nil
}

// applyStatusRows applies client_status rows fetched after status
// notifications.
func (m *monitor) applyStatusRows(rows []clientStatusRow) {
	now := m.now()
	var changes []monitorChange
	m.mu.Lock()
	for _, row := range rows {
		if row.ClientName == monitorExcludedClient {
			continue
		}
		room := m.roomLocked(row.ClientName)
		if room.contract == 2 && !row.LastSeenAt.After(room.lastSeen) {
			continue // the room moved to v2; this row is older
		}
		room.useV1()
		if row.LastSeenAt.After(room.lastSeen) {
			room.lastSeen = row.LastSeenAt
		}
		if row.LastHeartbeatAt.After(room.lastHeartbeat) {
			room.lastHeartbeat = row.LastHeartbeatAt
		}
		m.applyStatusRow(room, row, &changes)
		m.refreshRoom(room, now, &changes)
	}
	m.emit(changes)
	m.mu.Unlock()
}

// applyStatusRow applies a room's stored snapshot and metadata. A snapshot
// corrects device states that are older than it, lists devices, and drops
// devices that only an earlier snapshot listed. Caller holds the lock.
func (m *monitor) applyStatusRow(room *roomState, row clientStatusRow, changes *[]monitorChange) {
	room.declaredInterval = time.Duration(row.IntervalSeconds) * time.Second
	room.clientVersion = row.ClientVersion
	room.programStart = row.ProgramStart
	room.statusAt = row.StatusAt
	if len(row.Status) == 0 || !row.StatusEventTimestamp.After(room.statusEventTime) && !room.statusEventTime.IsZero() {
		return
	}
	var snap statusSnapshot
	if err := json.Unmarshal(row.Status, &snap); err != nil {
		return
	}
	at := row.StatusEventTimestamp
	room.statusEventTime = at
	if snap.MainSource != nil {
		room.source.apply(*snap.MainSource, at, sourceSnapshot)
	}
	listed := map[string]bool{}
	for name, entry := range snap.Devices {
		if isSystemPowerMetric(name) {
			if entry.Power != "" {
				room.applySystemPower(entry.Power, at, sourceSnapshot)
			}
			continue
		}
		listed[name] = true
		d := room.device(name)
		changed := !d.inSnapshot && !d.hasConnection
		d.inSnapshot = true
		if entry.Connection != "" && d.connection.apply(entry.Connection, at, sourceSnapshot) {
			changed = true
		}
		if entry.Power != "" && d.power.apply(entry.Power, at, sourceSnapshot) {
			changed = true
		}
		if changed && changes != nil {
			*changes = append(*changes, monitorChange{Type: changeDevice, Data: deviceChange{ClientName: room.name, Device: newDeviceView(d)}})
		}
	}
	for name, d := range room.devices {
		if !d.inSnapshot || listed[name] {
			continue
		}
		d.inSnapshot = false
		if !d.hasConnection {
			if changes != nil {
				*changes = append(*changes, monitorChange{Type: changeDevice, Data: deviceChange{ClientName: room.name, Device: newDeviceView(d), Removed: true}})
			}
			delete(room.devices, name)
		}
	}
}

// tick re-evaluates presence and the time windows of every room.
func (m *monitor) tick() {
	now := m.now()
	var changes []monitorChange
	m.mu.Lock()
	if m.phase == monitorLive {
		for _, room := range m.rooms {
			m.refreshRoom(room, now, &changes)
		}
	}
	m.emit(changes)
	m.mu.Unlock()
}

// refreshRoom updates presence transitions, windows, and attention items,
// and records a client change when the summary changed. While the listener
// is reconnecting, last-seen times are not current, so presence is left
// alone. Caller holds the lock.
func (m *monitor) refreshRoom(room *roomState, now time.Time, changes *[]monitorChange) {
	if m.phase == monitorLive {
		offline := room.presence(now, m.settings) == presenceOffline
		if room.offline && !offline {
			room.returns = append(room.returns, now)
		}
		room.offline = offline
	}
	windowStart := now.Add(-m.settings.flapWindow)
	for _, d := range room.devices {
		d.prune(windowStart)
	}
	returnsStart := now.Add(-roomOfflineWindow)
	for len(room.returns) > 0 && room.returns[0].Before(returnsStart) {
		room.returns = room.returns[1:]
	}
	m.refreshAttention(room, now, changes)
	view := m.clientViewLocked(room, now)
	if !view.sameExceptLastSeen(room.view) && changes != nil {
		*changes = append(*changes, monitorChange{Type: changeClient, Data: view})
	}
	room.view = view
}

// desiredAttention lists the items the room's state calls for now.
func (m *monitor) desiredAttention(room *roomState, now time.Time) []attentionItem {
	var items []attentionItem
	add := func(kind, device string, facts attentionFacts) {
		item := attentionItem{ID: attentionID(kind, room.name, device), Kind: kind, ClientName: room.name, Facts: facts}
		if device != "" {
			name := device
			item.Device = &name
		}
		items = append(items, item)
	}
	if room.offline {
		interval, source := room.interval()
		add(attentionRoomOffline, "", attentionFacts{
			LastSeenAt: room.lastSeen, OfflineAfter: m.settings.offlineAfter(interval),
			HeartbeatInterval: interval, IntervalSource: source,
		})
	}
	for _, d := range room.devices {
		if !d.visible() {
			continue
		}
		if d.connection.State == actionDisconnected {
			add(attentionDeviceDisconnected, d.name, attentionFacts{State: actionDisconnected, Since: d.connection.Since, Source: d.connection.Source})
		}
		if n := d.changes(); n >= m.settings.flapMinChanges {
			last := d.reports[len(d.reports)-1]
			add(attentionDeviceRepeatedChanges, d.name, attentionFacts{
				Changes: n, Window: m.settings.flapWindow, LastChangeState: last.state, LastChangeAt: last.at,
			})
		}
	}
	if len(room.returns) >= roomOfflineMinReturns {
		add(attentionRoomRepeatedlyOffline, "", attentionFacts{ReturnedOnlineTimes: len(room.returns), Window: roomOfflineWindow})
	}
	return items
}

// refreshAttention opens, updates, and closes the room's items. Caller
// holds the lock.
func (m *monitor) refreshAttention(room *roomState, now time.Time, changes *[]monitorChange) {
	desired := m.desiredAttention(room, now)
	keep := make(map[string]bool, len(desired))
	for _, item := range desired {
		keep[item.ID] = true
		item.Summary = attentionSummary(item)
		existing := m.attention[item.ID]
		switch {
		case existing == nil:
			item.OpenedAt, item.UpdatedAt = newAPITime(now), newAPITime(now)
			stored := item
			m.attention[item.ID] = &stored
			if changes != nil {
				*changes = append(*changes, monitorChange{Type: changeAttention, Data: attentionChange{Op: attentionOpened, Item: stored}})
			}
		case existing.Facts != item.Facts:
			existing.Facts, existing.Summary, existing.UpdatedAt = item.Facts, item.Summary, newAPITime(now)
			if changes != nil {
				*changes = append(*changes, monitorChange{Type: changeAttention, Data: attentionChange{Op: attentionUpdated, Item: *existing}})
			}
		}
	}
	for id, item := range m.attention {
		if item.ClientName == room.name && !keep[id] {
			delete(m.attention, id)
			if changes != nil {
				closed := *item
				closed.UpdatedAt = newAPITime(now)
				*changes = append(*changes, monitorChange{Type: changeAttention, Data: attentionChange{Op: attentionClosed, Item: closed}})
			}
		}
	}
}

func (m *monitor) clientViewLocked(room *roomState, now time.Time) clientView {
	interval, source := room.interval()
	state := room.presence(now, m.settings)
	if m.phase != monitorLive && state != presenceNoHeartbeats {
		// Last-seen times stop moving while the listener reconnects, so
		// presence keeps its last evaluated value instead of aging.
		state = presenceOnline
		if room.offline {
			state = presenceOffline
		}
	}
	view := clientView{
		ClientName: room.name,
		Presence: presenceView{
			State:                    state,
			LastSeenAt:               newAPITime(room.lastSeen),
			HeartbeatIntervalSeconds: int64(interval / time.Second),
			IntervalSource:           source,
			OfflineAfterSeconds:      int64(m.settings.offlineAfter(interval) / time.Second),
		},
		Contract:    room.contract,
		SystemPower: newStateView(room.systemPower),
		MainSource:  room.mainSourceView(),
	}
	if !room.lastHeartbeat.IsZero() {
		t := newAPITime(room.lastHeartbeat)
		view.Presence.LastHeartbeatAt = &t
	}
	for _, d := range room.devices {
		if !d.visible() {
			continue
		}
		view.Devices.Total++
		switch d.connection.State {
		case actionConnected:
			view.Devices.Connected++
		case actionDisconnected:
			view.Devices.Disconnected++
		}
	}
	for _, item := range m.attention {
		if item.ClientName == room.name {
			view.AttentionCount++
		}
	}
	if room.clientVersion != "" {
		v := room.clientVersion
		view.ClientVersion = &v
	}
	if !room.programStart.IsZero() {
		t := newAPITime(room.programStart)
		view.ProgramStart = &t
	}
	if !room.statusAt.IsZero() {
		t := newAPITime(room.statusAt)
		view.StatusAt = &t
	}
	return view
}

// ---- Reads ----

type monitorInfo struct {
	State string  `json:"state"`
	Since apiTime `json:"since"`
	Rooms int     `json:"rooms"`
}

func (m *monitor) info() monitorInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.infoLocked()
}

func (m *monitor) infoLocked() monitorInfo {
	return monitorInfo{State: m.phase, Since: newAPITime(m.phaseSince), Rooms: len(m.rooms)}
}

// snapshot runs read with the engine read-locked and returns the stream
// position that matches what read saw ("" without a stream).
func (m *monitor) snapshot(read func(now time.Time)) string {
	now := m.now()
	m.mu.RLock()
	defer m.mu.RUnlock()
	read(now)
	if m.position == nil {
		return ""
	}
	return m.position()
}

// ready reports whether the engine has loaded its first snapshot.
func (m *monitor) ready() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.phase != monitorStarting
}

// clients returns every room's summary, sorted by name.
func (m *monitor) clients() []clientView {
	var views []clientView
	m.snapshot(func(now time.Time) { views = m.clientsLocked(now) })
	return views
}

func (m *monitor) clientsLocked(now time.Time) []clientView {
	views := make([]clientView, 0, len(m.rooms))
	for _, room := range m.rooms {
		views = append(views, m.clientViewLocked(room, now))
	}
	sort.Slice(views, func(i, j int) bool { return views[i].ClientName < views[j].ClientName })
	return views
}

type clientDetail struct {
	Client    clientView      `json:"client"`
	Devices   []deviceView    `json:"devices"`
	Attention []attentionItem `json:"attention"`
}

// client returns one room's detail, or false when the room is unknown.
func (m *monitor) client(name string) (clientDetail, bool) {
	var detail clientDetail
	var found bool
	m.snapshot(func(now time.Time) { detail, found = m.clientLocked(name, now) })
	return detail, found
}

func (m *monitor) clientLocked(name string, now time.Time) (clientDetail, bool) {
	room := m.rooms[name]
	if room == nil {
		return clientDetail{}, false
	}
	detail := clientDetail{Client: m.clientViewLocked(room, now), Devices: []deviceView{}, Attention: []attentionItem{}}
	for _, d := range room.devices {
		if d.visible() {
			detail.Devices = append(detail.Devices, newDeviceView(d))
		}
	}
	sort.Slice(detail.Devices, func(i, j int) bool { return detail.Devices[i].Name < detail.Devices[j].Name })
	for _, item := range m.attention {
		if item.ClientName == name {
			detail.Attention = append(detail.Attention, *item)
		}
	}
	sortAttention(detail.Attention)
	return detail, true
}

// attentionItems returns the open items, ordered by kind, then newest first.
func (m *monitor) attentionItems() []attentionItem {
	var items []attentionItem
	m.snapshot(func(time.Time) { items = m.attentionLocked() })
	return items
}

func (m *monitor) attentionLocked() []attentionItem {
	items := make([]attentionItem, 0, len(m.attention))
	for _, item := range m.attention {
		items = append(items, *item)
	}
	sortAttention(items)
	return items
}

func sortAttention(items []attentionItem) {
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if attentionKindOrder[a.Kind] != attentionKindOrder[b.Kind] {
			return attentionKindOrder[a.Kind] < attentionKindOrder[b.Kind]
		}
		if !a.OpenedAt.Equal(b.OpenedAt.Time) {
			return a.OpenedAt.After(b.OpenedAt.Time)
		}
		return a.ID < b.ID
	})
}
