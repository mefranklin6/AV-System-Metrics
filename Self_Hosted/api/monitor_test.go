package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

var monitorStart = time.Date(2026, 11, 11, 14, 0, 0, 0, time.UTC)

type monitorClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *monitorClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *monitorClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type monitorHarness struct {
	t       *testing.T
	clock   *monitorClock
	m       *monitor
	mu      sync.Mutex
	changes []monitorChange
	seq     int
}

func newMonitorHarness(t *testing.T) *monitorHarness {
	t.Helper()
	h := &monitorHarness{t: t, clock: &monitorClock{t: monitorStart}}
	h.m = newMonitor(defaultMonitorSettings(), h.clock.now)
	h.m.publish = func(c []monitorChange) {
		h.mu.Lock()
		h.changes = append(h.changes, c...)
		h.mu.Unlock()
	}
	h.m.load(monitorSnapshot{})
	h.take()
	return h
}

// take returns and clears the published changes.
func (h *monitorHarness) take() []monitorChange {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.changes
	h.changes = nil
	return out
}

// event applies a notification received now, with an event time offset
// from now (negative for buffered events).
func (h *monitorHarness) event(client, metric, action string, eventOffset time.Duration) {
	h.t.Helper()
	h.seq++
	now := h.clock.now()
	h.m.applyEvent(eventNotice{
		Type:           "event",
		EventID:        fmt.Sprintf("00000000-0000-4000-8000-%012d", h.seq),
		ClientName:     client,
		EventTimestamp: now.Add(eventOffset).Format(time.RFC3339Nano),
		ReceivedAt:     now.Format(time.RFC3339Nano),
		Metric:         metric,
		Action:         action,
	})
}

func (h *monitorHarness) heartbeat(client string) { h.event(client, "Ok", "Heartbeat", 0) }

func (h *monitorHarness) attention(kind, client, device string) *attentionItem {
	h.t.Helper()
	for _, item := range h.m.attentionItems() {
		if item.ID == attentionID(kind, client, device) {
			return &item
		}
	}
	return nil
}

func (h *monitorHarness) presence(client string) string {
	h.t.Helper()
	detail, ok := h.m.client(client)
	if !ok {
		h.t.Fatalf("no room %s", client)
	}
	return detail.Client.Presence.State
}

func attentionOps(changes []monitorChange) []string {
	var ops []string
	for _, c := range changes {
		if a, ok := c.Data.(attentionChange); ok {
			ops = append(ops, a.Op+" "+a.Item.ID)
		}
	}
	return ops
}

func TestMonitorPresenceWithAssumedInterval(t *testing.T) {
	h := newMonitorHarness(t)
	h.heartbeat("SCI-101")
	if got := h.presence("SCI-101"); got != presenceOnline {
		t.Fatalf("presence = %s", got)
	}
	detail, _ := h.m.client("SCI-101")
	if p := detail.Client.Presence; p.IntervalSource != intervalAssumed || p.HeartbeatIntervalSeconds != 300 || p.OfflineAfterSeconds != 900 {
		t.Fatalf("presence = %+v", p)
	}

	h.clock.advance(15 * time.Minute)
	h.m.tick()
	if h.attention(attentionRoomOffline, "SCI-101", "") != nil {
		t.Fatal("offline at exactly the threshold")
	}
	h.clock.advance(time.Second)
	h.m.tick()
	item := h.attention(attentionRoomOffline, "SCI-101", "")
	if item == nil || h.presence("SCI-101") != presenceOffline {
		t.Fatal("room not offline after the threshold")
	}
	if item.Summary != "SCI-101 has not reported for more than 15 minutes." {
		t.Fatalf("summary = %q", item.Summary)
	}
	if !item.Facts.LastSeenAt.Equal(monitorStart) || item.Facts.OfflineAfter != 15*time.Minute {
		t.Fatalf("facts = %+v", item.Facts)
	}

	// Any message brings the room back and closes the item.
	h.take()
	h.event("SCI-101", "Btn_Volume_Up Pressed", "Trace", 0)
	if h.attention(attentionRoomOffline, "SCI-101", "") != nil || h.presence("SCI-101") != presenceOnline {
		t.Fatal("room still offline after a message")
	}
	if ops := attentionOps(h.take()); len(ops) != 1 || ops[0] != "closed room_offline/SCI-101" {
		t.Fatalf("ops = %v", ops)
	}
}

func TestMonitorObservedAndDeclaredIntervals(t *testing.T) {
	h := newMonitorHarness(t)
	for i := 0; i < 3; i++ {
		h.heartbeat("LIB-210")
		h.clock.advance(time.Minute)
	}
	detail, _ := h.m.client("LIB-210")
	if p := detail.Client.Presence; p.IntervalSource != intervalObserved || p.HeartbeatIntervalSeconds != 60 || p.OfflineAfterSeconds != 180 {
		t.Fatalf("observed presence = %+v", p)
	}

	// A declared interval wins; MONITOR_OFFLINE_MIN is the floor.
	h.m.applyStatusRows([]clientStatusRow{{ClientName: "LIB-210", LastSeenAt: h.clock.now(), IntervalSeconds: 10}})
	detail, _ = h.m.client("LIB-210")
	if p := detail.Client.Presence; p.IntervalSource != intervalDeclared || p.HeartbeatIntervalSeconds != 10 || p.OfflineAfterSeconds != 180 {
		t.Fatalf("declared presence = %+v", p)
	}
	h.clock.advance(181 * time.Second)
	h.m.tick()
	item := h.attention(attentionRoomOffline, "LIB-210", "")
	if item == nil || item.Summary != "LIB-210 has not reported for more than 3 minutes. It reports every 10 seconds." {
		t.Fatalf("item = %+v", item)
	}
}

func TestMonitorRoomWithoutHeartbeatsIsNeverOffline(t *testing.T) {
	h := newMonitorHarness(t)
	h.event("OLD-1", "Projector 1", "Started", 0)
	h.clock.advance(48 * time.Hour)
	h.m.tick()
	if got := h.presence("OLD-1"); got != presenceNoHeartbeats {
		t.Fatalf("presence = %s", got)
	}
	if len(h.m.attentionItems()) != 0 {
		t.Fatal("attention for a room without heartbeats")
	}
}

func TestMonitorRoomRepeatedlyOffline(t *testing.T) {
	h := newMonitorHarness(t)
	beat := func(n int) {
		for i := 0; i < n; i++ {
			h.clock.advance(time.Minute)
			h.heartbeat("SCI-101")
		}
	}
	beat(4) // observed interval 1 minute: offline after 3 minutes
	for i := 0; i < 3; i++ {
		h.clock.advance(4 * time.Minute)
		h.m.tick()
		if h.presence("SCI-101") != presenceOffline {
			t.Fatalf("outage %d: room not offline", i)
		}
		h.heartbeat("SCI-101")
		beat(3)
	}
	item := h.attention(attentionRoomRepeatedlyOffline, "SCI-101", "")
	if item == nil {
		t.Fatal("no repeated-offline item after 3 returns")
	}
	if item.Summary != "SCI-101 stopped reporting and then reported again 3 times in the last 2 hours." {
		t.Fatalf("summary = %q", item.Summary)
	}
	// Returns age out of the 2-hour window.
	beat(121)
	h.m.tick()
	if h.attention(attentionRoomRepeatedlyOffline, "SCI-101", "") != nil {
		t.Fatal("repeated-offline item still open after the window")
	}
}

func TestMonitorDeviceConnection(t *testing.T) {
	h := newMonitorHarness(t)
	h.heartbeat("SCI-101")
	h.event("SCI-101", "Projector 1", "Connected", -time.Minute)
	h.take()
	h.clock.advance(time.Minute)
	h.event("SCI-101", "Projector 1", "Disconnected", 0)
	changes := h.take()
	if ops := attentionOps(changes); len(ops) != 1 || ops[0] != "opened device_disconnected/SCI-101/Projector%201" {
		t.Fatalf("ops = %v", ops)
	}
	var types []string
	for _, c := range changes {
		types = append(types, c.Type)
	}
	if strings.Join(types, ",") != "device,event,attention,client" {
		t.Fatalf("change types = %v", types)
	}
	item := h.attention(attentionDeviceDisconnected, "SCI-101", "Projector 1")
	if item.Summary != "Projector 1 in SCI-101 is Disconnected." || item.Device == nil || *item.Device != "Projector 1" {
		t.Fatalf("item = %+v", item)
	}
	opened := item.OpenedAt

	// A late, older Connected report counts toward history but does not move
	// the state backwards.
	h.clock.advance(time.Minute)
	h.event("SCI-101", "Projector 1", "Connected", -10*time.Minute)
	detail, _ := h.m.client("SCI-101")
	if dev := detail.Devices[0]; dev.Connection.State != actionDisconnected || dev.ChangesInWindow != 1 {
		t.Fatalf("device = %+v", dev)
	}
	if got := h.attention(attentionDeviceDisconnected, "SCI-101", "Projector 1"); got == nil || !got.OpenedAt.Equal(opened.Time) {
		t.Fatal("late event changed the open item")
	}
	if detail.Client.Devices != (deviceCounts{Total: 1, Disconnected: 1}) || detail.Client.AttentionCount != 1 {
		t.Fatalf("client = %+v", detail.Client)
	}

	h.event("SCI-101", "Projector 1", "Connected", 0)
	if h.attention(attentionDeviceDisconnected, "SCI-101", "Projector 1") != nil {
		t.Fatal("item still open after Connected")
	}
}

func TestMonitorPowerOnlyForDevicesAndSystemPower(t *testing.T) {
	h := newMonitorHarness(t)
	h.event("SCI-101", "Mic Mute", "Started", 0)
	h.event("SCI-101", "System Power - Touch Panel", "Started", 0)
	h.event("SCI-101", "Projector 1", "Started", 0)
	detail, _ := h.m.client("SCI-101")
	if len(detail.Devices) != 0 {
		t.Fatalf("devices without connection reports: %+v", detail.Devices)
	}
	if sp := detail.Client.SystemPower; sp == nil || sp.State != actionStarted || sp.Source != sourceEvent {
		t.Fatalf("system power = %+v", sp)
	}
	h.event("SCI-101", "Projector 1", "Connected", 0)
	detail, _ = h.m.client("SCI-101")
	if len(detail.Devices) != 1 || detail.Devices[0].Power == nil || detail.Devices[0].Power.State != actionStarted {
		t.Fatalf("devices = %+v", detail.Devices)
	}
}

func TestIsSystemPowerMetric(t *testing.T) {
	for metric, want := range map[string]bool{
		"System Power": true, "system": true, " SYSTEM POWER ": true,
		"System Power - Touch Panel": true, "System - Scheduled": true,
		"System Power-Off": false, "Systems": false, "Projector 1": false, "System Mute": false,
	} {
		if got := isSystemPowerMetric(metric); got != want {
			t.Fatalf("isSystemPowerMetric(%q) = %v", metric, got)
		}
	}
}

func TestMonitorRepeatedChanges(t *testing.T) {
	h := newMonitorHarness(t)
	h.heartbeat("SCI-101")
	states := []string{"Connected", "Disconnected", "Connected", "Disconnected"}
	for _, state := range states {
		h.event("SCI-101", "Projector 1", state, 0)
		h.clock.advance(time.Minute)
	}
	if h.attention(attentionDeviceRepeatedChanges, "SCI-101", "Projector 1") != nil {
		t.Fatal("3 changes opened an item (minimum is 4)")
	}
	h.event("SCI-101", "Projector 1", "Connected", 0)
	item := h.attention(attentionDeviceRepeatedChanges, "SCI-101", "Projector 1")
	if item == nil {
		t.Fatal("no item after 4 changes")
	}
	want := "Projector 1 in SCI-101 changed between Connected and Disconnected 4 times in the last 30 minutes. The latest report is Connected."
	if item.Summary != want {
		t.Fatalf("summary = %q", item.Summary)
	}
	opened := item.OpenedAt
	h.clock.advance(time.Minute)
	h.take()
	h.event("SCI-101", "Projector 1", "Disconnected", 0)
	item = h.attention(attentionDeviceRepeatedChanges, "SCI-101", "Projector 1")
	if item.Facts.Changes != 5 || !item.OpenedAt.Equal(opened.Time) || item.UpdatedAt.Equal(opened.Time) {
		t.Fatalf("updated item = %+v", item)
	}
	ops := attentionOps(h.take())
	if !strings.Contains(strings.Join(ops, ";"), "updated device_repeated_changes/SCI-101/Projector%201") {
		t.Fatalf("ops = %v", ops)
	}

	// The reports leave the window and the item closes on a tick.
	h.clock.advance(31 * time.Minute)
	h.heartbeat("SCI-101")
	h.m.tick()
	if h.attention(attentionDeviceRepeatedChanges, "SCI-101", "Projector 1") != nil {
		t.Fatal("item still open after the window passed")
	}
}

func snapshotJSON(t *testing.T, devices map[string]map[string]string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"v": 1, "devices": devices})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMonitorStatusSnapshot(t *testing.T) {
	h := newMonitorHarness(t)
	h.heartbeat("SCI-101")
	h.event("SCI-101", "Projector 1", "Connected", 0)
	now := h.clock.now()

	// An older snapshot does not override a newer event.
	h.m.applyStatusRows([]clientStatusRow{{
		ClientName: "SCI-101", LastSeenAt: now, LastHeartbeatAt: now, StatusAt: now,
		StatusEventTimestamp: now.Add(-time.Minute), IntervalSeconds: 60, ClientVersion: "extron-python/2.2.0",
		Status: snapshotJSON(t, map[string]map[string]string{
			"Projector 1":  {"connection": "Disconnected"},
			"Display 2":    {"connection": "Connected", "power": "Stopped"},
			"System Power": {"power": "Started"},
		}),
	}})
	detail, _ := h.m.client("SCI-101")
	if len(detail.Devices) != 2 || detail.Devices[1].Connection.State != actionConnected || detail.Devices[1].Connection.Source != sourceEvent {
		t.Fatalf("devices = %+v", detail.Devices)
	}
	if d := detail.Devices[0]; d.Name != "Display 2" || !d.InSnapshot || d.Power.State != actionStopped || d.Power.Source != sourceSnapshot {
		t.Fatalf("snapshot device = %+v", d)
	}
	if sp := detail.Client.SystemPower; sp == nil || sp.Source != sourceSnapshot {
		t.Fatalf("system power = %+v", sp)
	}
	if v := detail.Client.ClientVersion; v == nil || *v != "extron-python/2.2.0" {
		t.Fatalf("client version = %v", v)
	}

	// A newer snapshot corrects a missed event and drops devices it no
	// longer lists (unless they reported Connected/Disconnected themselves).
	h.clock.advance(time.Minute)
	later := h.clock.now()
	h.m.applyStatusRows([]clientStatusRow{{
		ClientName: "SCI-101", LastSeenAt: later, LastHeartbeatAt: later, StatusAt: later,
		StatusEventTimestamp: later, IntervalSeconds: 60,
		Status: snapshotJSON(t, map[string]map[string]string{"Projector 1": {"connection": "Disconnected"}}),
	}})
	detail, _ = h.m.client("SCI-101")
	if len(detail.Devices) != 1 || detail.Devices[0].Connection.State != actionDisconnected || detail.Devices[0].Connection.Source != sourceSnapshot {
		t.Fatalf("devices = %+v", detail.Devices)
	}
	item := h.attention(attentionDeviceDisconnected, "SCI-101", "Projector 1")
	if item == nil || item.Summary != "Projector 1 in SCI-101 is Disconnected. This comes from the room's latest status report." {
		t.Fatalf("item = %+v", item)
	}

	// The same row fetched again changes nothing.
	h.take()
	h.m.applyStatusRows([]clientStatusRow{{
		ClientName: "SCI-101", LastSeenAt: later, LastHeartbeatAt: later, StatusAt: later,
		StatusEventTimestamp: later, IntervalSeconds: 60,
		Status: snapshotJSON(t, map[string]map[string]string{"Projector 1": {"connection": "Disconnected"}}),
	}})
	if c := h.take(); len(c) != 0 {
		t.Fatalf("repeat snapshot published %+v", c)
	}
}

func TestMonitorLoad(t *testing.T) {
	h := newMonitorHarness(t)
	now := h.clock.now()
	snap := monitorSnapshot{
		Clients: []clientStatusRow{
			{ClientName: "SCI-101", LastSeenAt: now.Add(-time.Minute), LastHeartbeatAt: now.Add(-time.Minute)},
			{ClientName: "LIB-210", LastSeenAt: now.Add(-time.Hour), LastHeartbeatAt: now.Add(-time.Hour)},
			{ClientName: monitorExcludedClient, LastSeenAt: now},
			{ClientName: "GONE-1", LastSeenAt: now.Add(-31 * day), LastHeartbeatAt: now.Add(-31 * day)},
		},
		Latest: []stateReportRow{
			{ClientName: "SCI-101", Metric: "Projector 1", Action: "Disconnected", EventTimestamp: now.Add(-2 * time.Minute), EventID: "a"},
			{ClientName: "SCI-101", Metric: "System", Action: "Started", EventTimestamp: now.Add(-3 * time.Hour), EventID: "b"},
			{ClientName: "NOROW", Metric: "Projector 1", Action: "Disconnected", EventTimestamp: now, EventID: "c"},
		},
		Window: []stateReportRow{
			{ClientName: "SCI-101", Metric: "Projector 1", Action: "Connected", EventTimestamp: now.Add(-5 * time.Minute), EventID: "d"},
			{ClientName: "SCI-101", Metric: "Projector 1", Action: "Disconnected", EventTimestamp: now.Add(-2 * time.Minute), EventID: "a"},
		},
	}
	h.m.load(snap)
	changes := h.take()
	if len(changes) != 1 || changes[0].Type != changeReset {
		t.Fatalf("load published %+v", changes)
	}
	if info := h.m.info(); info.State != monitorLive || info.Rooms != 2 {
		t.Fatalf("info = %+v", info)
	}
	detail, _ := h.m.client("SCI-101")
	if len(detail.Devices) != 1 || detail.Devices[0].ChangesInWindow != 1 || detail.Client.SystemPower == nil {
		t.Fatalf("detail = %+v", detail)
	}
	if h.attention(attentionRoomOffline, "LIB-210", "") == nil || h.attention(attentionDeviceDisconnected, "SCI-101", "Projector 1") == nil {
		t.Fatalf("attention = %+v", h.m.attentionItems())
	}
	opened := h.attention(attentionRoomOffline, "LIB-210", "").OpenedAt

	// Reloading keeps the open items' opened_at.
	h.clock.advance(time.Minute)
	h.m.load(snap)
	if got := h.attention(attentionRoomOffline, "LIB-210", ""); got == nil || !got.OpenedAt.Equal(opened.Time) {
		t.Fatalf("reload changed opened_at: %+v", got)
	}
	// Ordered by kind: offline rooms first.
	if items := h.m.attentionItems(); len(items) != 2 || items[0].Kind != attentionRoomOffline {
		t.Fatalf("order = %+v", items)
	}
}

func TestMonitorReconnectingFreezesPresence(t *testing.T) {
	h := newMonitorHarness(t)
	h.heartbeat("SCI-101")
	h.m.setPhase(monitorReconnecting)
	h.clock.advance(time.Hour)
	h.m.tick()
	if h.presence("SCI-101") != presenceOnline || len(h.m.attentionItems()) != 0 {
		t.Fatal("presence changed while reconnecting")
	}
	if info := h.m.info(); info.State != monitorReconnecting {
		t.Fatalf("info = %+v", info)
	}
}

func TestMonitorIgnoresSystemClientAndBadNotices(t *testing.T) {
	h := newMonitorHarness(t)
	h.event(monitorExcludedClient, "update.sh", "Trace", 0)
	h.m.applyEvent(eventNotice{Type: "event", ClientName: "SCI-101", ReceivedAt: "not a time", EventTimestamp: "x"})
	h.m.applyStatusRows([]clientStatusRow{{ClientName: monitorExcludedClient, LastSeenAt: h.clock.now()}})
	if info := h.m.info(); info.Rooms != 0 {
		t.Fatalf("rooms = %d", info.Rooms)
	}
}

func TestMonitorHeartbeatsArePublishedOnlyAsTransitions(t *testing.T) {
	h := newMonitorHarness(t)
	h.heartbeat("SCI-101")
	h.take()
	for i := 0; i < 5; i++ {
		h.clock.advance(time.Minute)
		h.heartbeat("SCI-101")
	}
	// The observed interval settles after two gaps; after that nothing changes.
	h.take()
	h.clock.advance(time.Minute)
	h.heartbeat("SCI-101")
	if c := h.take(); len(c) != 0 {
		t.Fatalf("heartbeat published %+v", c)
	}
}

func TestAttentionWording(t *testing.T) {
	device := "Projector 1"
	items := []attentionItem{
		{Kind: attentionRoomOffline, ClientName: "SCI-101", Facts: attentionFacts{OfflineAfter: 15 * time.Minute}},
		{Kind: attentionRoomOffline, ClientName: "SCI-101", Facts: attentionFacts{OfflineAfter: 3 * time.Minute, HeartbeatInterval: time.Minute, IntervalSource: intervalDeclared}},
		{Kind: attentionRoomOffline, ClientName: "SCI-101", Facts: attentionFacts{OfflineAfter: 90 * time.Minute, HeartbeatInterval: 30 * time.Minute, IntervalSource: intervalObserved}},
		{Kind: attentionDeviceDisconnected, ClientName: "SCI-101", Device: &device, Facts: attentionFacts{State: actionDisconnected, Source: sourceEvent}},
		{Kind: attentionDeviceDisconnected, ClientName: "SCI-101", Device: &device, Facts: attentionFacts{State: actionDisconnected, Source: sourceSnapshot}},
		{Kind: attentionDeviceRepeatedChanges, ClientName: "SCI-101", Device: &device, Facts: attentionFacts{Changes: 6, Window: 30 * time.Minute, LastChangeState: actionConnected}},
		{Kind: attentionRoomRepeatedlyOffline, ClientName: "SCI-101", Facts: attentionFacts{ReturnedOnlineTimes: 3, Window: 2 * time.Hour}},
	}
	forbidden := []string{
		"replace", "repair", "fix", "fail", "bad", "critical", "severe", "urgent", "broken", "fault", "error",
		"problem", "issue", "cable", "should", "must", "need", "recommend", "please", "check", "ticket",
		"help desk", "helpdesk", "training", "user", "unplug", "reboot", "restart", "power cycle", "likely", "probably",
	}
	for _, item := range items {
		text := attentionSummary(item)
		if text == "" || !strings.HasSuffix(text, ".") {
			t.Fatalf("summary %q", text)
		}
		lower := strings.ToLower(text)
		for _, word := range forbidden {
			if strings.Contains(lower, word) {
				t.Fatalf("summary %q uses %q", text, word)
			}
		}
		for _, digitColon := range []string{":", " ago", " since "} {
			if strings.Contains(lower, digitColon) {
				t.Fatalf("summary %q contains a clock or elapsed time (%q)", text, digitColon)
			}
		}
	}
	if got := attentionSummary(items[2]); got != "SCI-101 has not reported for more than 1 hour 30 minutes. It has been reporting about every 30 minutes." {
		t.Fatalf("observed summary = %q", got)
	}
}

func TestFormatPeriod(t *testing.T) {
	for d, want := range map[time.Duration]string{
		45 * time.Second:              "45 seconds",
		time.Minute:                   "1 minute",
		15 * time.Minute:              "15 minutes",
		time.Hour:                     "1 hour",
		90 * time.Minute:              "1 hour 30 minutes",
		2 * day:                       "2 days",
		day + time.Hour + time.Minute: "1 day 1 hour 1 minute",
		10 * time.Second:              "10 seconds",
		time.Minute + 30*time.Second:  "1 minute",
	} {
		if got := formatPeriod(d); got != want {
			t.Fatalf("formatPeriod(%s) = %q, want %q", d, got, want)
		}
	}
	if formatTimes(1) != "once" || formatTimes(4) != "4 times" {
		t.Fatal("formatTimes")
	}
}

func TestAttentionFactsJSON(t *testing.T) {
	b, err := json.Marshal(attentionFacts{State: actionDisconnected, Since: monitorStart, Source: sourceEvent})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"since":"2026-11-11T14:00:00.000000Z","source":"event","state":"Disconnected"}` {
		t.Fatalf("facts = %s", b)
	}
}

func TestSourceName(t *testing.T) {
	cases := map[string]string{
		"Source - HDMI 1":       "HDMI 1",
		"source-Lectern PC":     "Lectern PC",
		"Source:  Doc   Cam ":   "Doc Cam",
		"Source Select: PC":     "PC",
		"Input - Wireless":      "Wireless",
		"INPUT:Laptop":          "Laptop",
		"Source -":              "",
		"Sources - PC":          "",
		"Source PC":             "",
		"Program Audio":         "",
		"Btn_Source_PC Pressed": "",
	}
	for metric, want := range cases {
		got, ok := sourceName(metric)
		if got != want || ok != (want != "") {
			t.Errorf("sourceName(%q) = %q, %v; want %q", metric, got, ok, want)
		}
	}
}

func mainSource(t *testing.T, h *monitorHarness, client string) string {
	t.Helper()
	detail, ok := h.m.client(client)
	if !ok {
		t.Fatalf("no room %s", client)
	}
	if detail.Client.MainSource == nil {
		return ""
	}
	return detail.Client.MainSource.State
}

func TestMonitorMainSourceFromEvents(t *testing.T) {
	h := newMonitorHarness(t)
	h.heartbeat("SCI-101")
	h.event("SCI-101", "System Power", "Started", -time.Minute)
	h.event("SCI-101", "Source - Lectern PC", "Started", -50*time.Second)
	if got := mainSource(t, h, "SCI-101"); got != "Lectern PC" {
		t.Fatalf("source = %q", got)
	}
	// A source is not a device.
	if detail, _ := h.m.client("SCI-101"); len(detail.Devices) != 0 || detail.Client.MainSource.Source != sourceEvent {
		t.Fatalf("detail = %+v", detail)
	}
	h.take()
	h.event("SCI-101", "Source: HDMI 1", "Started", -40*time.Second)
	if got := mainSource(t, h, "SCI-101"); got != "HDMI 1" {
		t.Fatalf("source = %q", got)
	}
	published := false
	for _, c := range h.take() {
		if v, ok := c.Data.(clientView); ok && v.MainSource != nil && v.MainSource.State == "HDMI 1" {
			published = true
		}
	}
	if !published {
		t.Fatal("source change was not published")
	}
	// An older report does not move it back; Stopped of another source
	// does not end it; Trace is not a selection.
	h.event("SCI-101", "Source - Lectern PC", "Started", -45*time.Second)
	h.event("SCI-101", "Source - Lectern PC", "Stopped", -30*time.Second)
	h.event("SCI-101", "Source - Wireless", "Trace", -25*time.Second)
	if got := mainSource(t, h, "SCI-101"); got != "HDMI 1" {
		t.Fatalf("source = %q", got)
	}
	h.event("SCI-101", "source - hdmi 1", "Stopped", -20*time.Second)
	if got := mainSource(t, h, "SCI-101"); got != "" {
		t.Fatalf("source after Stopped = %q", got)
	}
}

func TestMonitorMainSourceEndsWithSystemPower(t *testing.T) {
	h := newMonitorHarness(t)
	h.heartbeat("SCI-101")
	h.event("SCI-101", "System Power", "Started", -10*time.Minute)
	h.event("SCI-101", "Source - PC", "Started", -9*time.Minute)
	h.event("SCI-101", "System Power", "Stopped", -5*time.Minute)
	if got := mainSource(t, h, "SCI-101"); got != "" {
		t.Fatalf("source after power off = %q", got)
	}
	// Powering on again does not bring back the earlier session's source.
	h.event("SCI-101", "System Power", "Started", -time.Minute)
	if got := mainSource(t, h, "SCI-101"); got != "" {
		t.Fatalf("source after power on = %q", got)
	}
	h.event("SCI-101", "Source - HDMI", "Started", -50*time.Second)
	if got := mainSource(t, h, "SCI-101"); got != "HDMI" {
		t.Fatalf("source = %q", got)
	}
}

func TestMonitorMainSourceFromSnapshotAndLoad(t *testing.T) {
	h := newMonitorHarness(t)
	now := h.clock.now()
	row := func(at time.Time, source *string) clientStatusRow {
		status := map[string]any{"v": 1, "devices": map[string]any{"System Power": map[string]string{"power": "Started"}}}
		if source != nil {
			status["main_source"] = *source
		}
		raw, _ := json.Marshal(status)
		return clientStatusRow{ClientName: "GCP-1", LastSeenAt: at, LastHeartbeatAt: at, StatusAt: at,
			StatusEventTimestamp: at, IntervalSeconds: 20, Status: raw}
	}
	pc, none := "PC", ""
	h.m.applyStatusRows([]clientStatusRow{row(now, &pc)})
	if got := mainSource(t, h, "GCP-1"); got != "PC" {
		t.Fatalf("source = %q", got)
	}
	if detail, _ := h.m.client("GCP-1"); detail.Client.MainSource.Source != sourceSnapshot {
		t.Fatalf("origin = %+v", detail.Client.MainSource)
	}
	// A snapshot without the field (any v1 client) leaves it alone.
	h.clock.advance(time.Minute)
	h.m.applyStatusRows([]clientStatusRow{row(h.clock.now(), nil)})
	if got := mainSource(t, h, "GCP-1"); got != "PC" {
		t.Fatalf("source = %q", got)
	}
	h.clock.advance(time.Minute)
	h.m.applyStatusRows([]clientStatusRow{row(h.clock.now(), &none)})
	if got := mainSource(t, h, "GCP-1"); got != "" {
		t.Fatalf("source after none = %q", got)
	}

	// After a reload, the newest source event wins whatever the row order.
	at := h.clock.now()
	h.m.load(monitorSnapshot{
		Clients: []clientStatusRow{{ClientName: "SCI-101", LastSeenAt: at, LastHeartbeatAt: at}},
		Latest: []stateReportRow{
			{ClientName: "SCI-101", Metric: "Source - HDMI 1", Action: "Started", EventTimestamp: at.Add(-time.Minute), EventID: "a"},
			{ClientName: "SCI-101", Metric: "Source - PC", Action: "Started", EventTimestamp: at.Add(-2 * time.Minute), EventID: "b"},
			{ClientName: "SCI-101", Metric: "System Power", Action: "Started", EventTimestamp: at.Add(-3 * time.Minute), EventID: "c"},
		},
	})
	if got := mainSource(t, h, "SCI-101"); got != "HDMI 1" {
		t.Fatalf("source after load = %q", got)
	}
}

func TestMonitorMainSourceKeptWhenPowerFirstSeenInSnapshot(t *testing.T) {
	h := newMonitorHarness(t)
	h.heartbeat("SCI-101")
	h.event("SCI-101", "Source - PC", "Started", -time.Minute)
	// The first snapshot says power is on. That is not a change after the
	// selection, so the source stays.
	now := h.clock.now()
	raw, _ := json.Marshal(map[string]any{"v": 1, "devices": map[string]any{"System Power": map[string]string{"power": "Started"}}})
	h.m.applyStatusRows([]clientStatusRow{{ClientName: "SCI-101", LastSeenAt: now, LastHeartbeatAt: now, StatusAt: now,
		StatusEventTimestamp: now, IntervalSeconds: 60, Status: raw}})
	if got := mainSource(t, h, "SCI-101"); got != "PC" {
		t.Fatalf("source = %q", got)
	}
	// A later snapshot reporting power off ends it.
	h.clock.advance(time.Minute)
	later := h.clock.now()
	raw, _ = json.Marshal(map[string]any{"v": 1, "devices": map[string]any{"System Power": map[string]string{"power": "Stopped"}}})
	h.m.applyStatusRows([]clientStatusRow{{ClientName: "SCI-101", LastSeenAt: later, LastHeartbeatAt: later, StatusAt: later,
		StatusEventTimestamp: later, IntervalSeconds: 60, Status: raw}})
	if got := mainSource(t, h, "SCI-101"); got != "" {
		t.Fatalf("source after power off = %q", got)
	}
}
