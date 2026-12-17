package main

import (
	"encoding/json"
	"testing"
	"time"
)

const (
	v2RunA = "6f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f"
	v2RunB = "7f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f"
)

// v2Record applies a v2_record notice received now, with the record's time
// offset from now.
func (h *monitorHarness) v2Record(n v2RecordNotice, offset time.Duration) {
	h.t.Helper()
	h.seq++
	now := h.clock.now()
	n.Type, n.ID = "v2_record", int64(h.seq)
	if n.RecordType == "" {
		n.RecordType = "state"
	}
	if n.Run == "" {
		n.Run = v2RunA
	}
	n.Seq = int64(h.seq)
	n.At = now.Add(offset).Format(time.RFC3339Nano)
	n.ReceivedAt = now.Format(time.RFC3339Nano)
	h.m.applyV2Record(n)
}

func device(t *testing.T, h *monitorHarness, client, name string) *deviceView {
	t.Helper()
	detail, ok := h.m.client(client)
	if !ok {
		t.Fatalf("no room %s", client)
	}
	for _, d := range detail.Devices {
		if d.Name == name {
			return &d
		}
	}
	return nil
}

func TestMonitorV2Records(t *testing.T) {
	h := newMonitorHarness(t)
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", Subject: "room", Key: "power", Value: "warming"}, -time.Minute)
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", Subject: "projector-1", Kind: "device", Label: "Projector 1",
		Key: "comms", Value: "online"}, -50*time.Second)
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", Subject: "main-display", Kind: "output", Label: "Main Display",
		Main: true, Key: "source", Value: "hdmi-1", ValueLabel: "HDMI 1"}, -40*time.Second)
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", RecordType: "event", Subject: "help", Kind: "control",
		Label: "Help", Key: "pressed"}, -30*time.Second)

	detail, ok := h.m.client("SCI-101")
	if !ok || detail.Client.Contract != 2 {
		t.Fatalf("detail = %+v", detail)
	}
	if detail.Client.SystemPower == nil || detail.Client.SystemPower.State != actionStarted {
		t.Fatalf("system power = %+v", detail.Client.SystemPower)
	}
	if got := mainSource(t, h, "SCI-101"); got != "HDMI 1" {
		t.Fatalf("source = %q", got)
	}
	// Outputs, sources and controls are not devices.
	if len(detail.Devices) != 1 || detail.Devices[0].Name != "Projector 1" || detail.Devices[0].Connection.State != actionConnected {
		t.Fatalf("devices = %+v", detail.Devices)
	}

	records := 0
	for _, c := range h.take() {
		if r, ok := c.Data.(recordView); ok {
			records++
			if c.Type != changeRecord || r.ClientName != "SCI-101" || r.Run != v2RunA {
				t.Fatalf("record change = %+v", c)
			}
			if r.Key != nil && *r.Key == "source" && (r.ValueLabel == nil || *r.ValueLabel != "HDMI 1" || r.Label == nil || *r.Label != "Main Display") {
				t.Fatalf("source record = %+v", r)
			}
		}
	}
	if records != 4 {
		t.Fatalf("records published = %d", records)
	}

	// A disconnected device needs attention; an unknown value is ignored.
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", Subject: "projector-1", Kind: "device", Label: "Projector 1",
		Key: "comms", Value: "offline"}, -20*time.Second)
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", Subject: "projector-1", Kind: "device", Label: "Projector 1",
		Key: "comms", Value: "sleeping"}, -10*time.Second)
	if d := device(t, h, "SCI-101", "Projector 1"); d == nil || d.Connection.State != actionDisconnected {
		t.Fatalf("projector = %+v", d)
	}
	if h.attention(attentionDeviceDisconnected, "SCI-101", "Projector 1") == nil {
		t.Fatal("no attention item for the disconnected device")
	}

	// A source on another output is not the main source; "none" ends it.
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", Subject: "confidence", Kind: "output", Label: "Confidence",
		Key: "source", Value: "pc", ValueLabel: "PC"}, -5*time.Second)
	if got := mainSource(t, h, "SCI-101"); got != "HDMI 1" {
		t.Fatalf("source = %q", got)
	}
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", Subject: "main-display", Kind: "output", Label: "Main Display",
		Main: true, Key: "source", Value: "none"}, 0)
	if got := mainSource(t, h, "SCI-101"); got != "" {
		t.Fatalf("source after none = %q", got)
	}
}

func TestMonitorV2DeclaredDevicePower(t *testing.T) {
	h := newMonitorHarness(t)
	// A device declared as one is listed from its power alone.
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", Subject: "projector", Kind: "device", Label: "Projector",
		Key: "power", Value: "on"}, 0)
	d := device(t, h, "SCI-101", "Projector")
	if d == nil || d.Power == nil || d.Power.State != actionStarted || d.Connection != nil {
		t.Fatalf("projector = %+v", d)
	}
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", Subject: "projector", Kind: "device", Label: "Projector",
		Key: "power", Value: "cooling"}, 0)
	if d := device(t, h, "SCI-101", "Projector"); d.Power.State != actionStopped {
		t.Fatalf("projector = %+v", d)
	}
}

func TestMonitorV2NewRunResetsStates(t *testing.T) {
	h := newMonitorHarness(t)
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", Subject: "projector-1", Kind: "device", Label: "Projector 1",
		Key: "comms", Value: "offline"}, 0)
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", Subject: "room", Key: "power", Value: "on"}, 0)
	if h.attention(attentionDeviceDisconnected, "SCI-101", "Projector 1") == nil {
		t.Fatal("no attention item")
	}
	h.take()

	h.clock.advance(time.Minute)
	h.m.applyV2Batch(v2BatchNotice{Type: "v2_batch", ClientName: "SCI-101", Run: v2RunB,
		ReceivedAt: h.clock.now().Format(time.RFC3339Nano), Manifest: true})
	detail, _ := h.m.client("SCI-101")
	if len(detail.Devices) != 0 || detail.Client.SystemPower != nil {
		t.Fatalf("detail after new run = %+v", detail)
	}
	if h.attention(attentionDeviceDisconnected, "SCI-101", "Projector 1") != nil {
		t.Fatal("attention item kept after a new run")
	}
	removed := false
	for _, c := range h.take() {
		if d, ok := c.Data.(deviceChange); ok && d.Removed && d.Device.Name == "Projector 1" {
			removed = true
		}
	}
	if !removed {
		t.Fatal("device removal was not published")
	}
}

func v2RunRowFor(t *testing.T, client, run string, at time.Time, subjects map[string]v2Subject, states map[string]map[string]any) v2RunRow {
	t.Helper()
	subs, err := json.Marshal(subjects)
	if err != nil {
		t.Fatal(err)
	}
	row := v2RunRow{ClientName: client, Run: run, LastSeenAt: at, StartedTS: at.Add(-time.Hour), Agent: "ECS 2.0.0",
		Subjects: subs, StatusAt: at}
	if states != nil {
		row.Status, err = json.Marshal(map[string]any{"interval_s": 30, "states": states})
		if err != nil {
			t.Fatal(err)
		}
	}
	return row
}

var v2TestSubjects = map[string]v2Subject{
	"projector-1":  {ID: "projector-1", Kind: "device", Label: "Projector 1"},
	"mic-1":        {ID: "mic-1", Kind: "channel", Label: "Mic 1"},
	"main-display": {ID: "main-display", Kind: "output", Label: "Main Display", Main: true},
	"pc":           {ID: "pc", Kind: "source", Label: "Lectern PC"},
}

func TestMonitorV2StatusSnapshot(t *testing.T) {
	h := newMonitorHarness(t)
	now := h.clock.now()
	h.m.applyV2Batch(v2BatchNotice{ClientName: "SCI-101", Run: v2RunA, ReceivedAt: now.Format(time.RFC3339Nano), Status: true})
	h.m.applyV2Runs([]v2RunRow{v2RunRowFor(t, "SCI-101", v2RunA, now, v2TestSubjects, map[string]map[string]any{
		"room":         {"power": "on"},
		"projector-1":  {"power": "on", "comms": "online"},
		"mic-1":        {"mute": false},
		"main-display": {"source": "pc"},
	})})
	detail, _ := h.m.client("SCI-101")
	c := detail.Client
	if c.Contract != 2 || c.ClientVersion == nil || *c.ClientVersion != "ECS 2.0.0" || c.ProgramStart == nil ||
		c.Presence.HeartbeatIntervalSeconds != 30 || c.Presence.IntervalSource != "declared" {
		t.Fatalf("client = %+v", c)
	}
	if c.MainSource == nil || c.MainSource.State != "Lectern PC" || c.MainSource.Source != sourceSnapshot {
		t.Fatalf("main source = %+v", c.MainSource)
	}
	if len(detail.Devices) != 1 || !detail.Devices[0].InSnapshot || detail.Devices[0].Power.State != actionStarted {
		t.Fatalf("devices = %+v", detail.Devices)
	}

	// A later snapshot without the device unlists it.
	h.clock.advance(30 * time.Second)
	later := h.clock.now()
	h.m.applyV2Runs([]v2RunRow{v2RunRowFor(t, "SCI-101", v2RunA, later, v2TestSubjects, map[string]map[string]any{"room": {"power": "on"}})})
	if detail, _ := h.m.client("SCI-101"); len(detail.Devices) != 0 {
		t.Fatalf("devices after unlisting = %+v", detail.Devices)
	}

	// A row for a run that has since been replaced is ignored.
	h.m.applyV2Batch(v2BatchNotice{ClientName: "SCI-101", Run: v2RunB, ReceivedAt: later.Format(time.RFC3339Nano)})
	h.m.applyV2Runs([]v2RunRow{v2RunRowFor(t, "SCI-101", v2RunA, later, v2TestSubjects, map[string]map[string]any{
		"projector-1": {"comms": "online"}})})
	if detail, _ := h.m.client("SCI-101"); len(detail.Devices) != 0 || detail.Client.ClientVersion != nil {
		t.Fatalf("detail after stale row = %+v", detail)
	}
}

func TestMonitorV2BatchAsks(t *testing.T) {
	h := newMonitorHarness(t)
	now := h.clock.now().Format(time.RFC3339Nano)
	if h.m.applyV2Batch(v2BatchNotice{ClientName: "SCI-101", Run: v2RunA, ReceivedAt: now}) {
		t.Fatal("a batch without status or manifest asked for the run row")
	}
	if !h.m.applyV2Batch(v2BatchNotice{ClientName: "SCI-101", Run: v2RunA, ReceivedAt: now, Status: true}) {
		t.Fatal("a status batch did not ask for the run row")
	}
	if h.presence("SCI-101") != presenceOnline {
		t.Fatalf("presence = %s", h.presence("SCI-101"))
	}
	if h.m.applyV2Batch(v2BatchNotice{ClientName: monitorExcludedClient, Run: v2RunA, ReceivedAt: now, Status: true}) ||
		h.m.applyV2Batch(v2BatchNotice{ClientName: "X", Run: v2RunA, ReceivedAt: "bad", Status: true}) {
		t.Fatal("bad notices asked for a run row")
	}
	if _, ok := h.m.client(monitorExcludedClient); ok {
		t.Fatal("system client shown")
	}
}

func TestMonitorV2AndV1(t *testing.T) {
	h := newMonitorHarness(t)
	h.heartbeat("SCI-101")
	h.event("SCI-101", "Projector_1", "Connected", -time.Minute)
	if detail, _ := h.m.client("SCI-101"); detail.Client.Contract != 1 || len(detail.Devices) != 1 {
		t.Fatalf("v1 detail = %+v", detail)
	}
	// Moving to v2 starts from the v2 reports.
	h.v2Record(v2RecordNotice{ClientName: "SCI-101", Subject: "display", Kind: "device", Label: "Display",
		Key: "comms", Value: "online"}, 0)
	detail, _ := h.m.client("SCI-101")
	if detail.Client.Contract != 2 || len(detail.Devices) != 1 || detail.Devices[0].Name != "Display" {
		t.Fatalf("v2 detail = %+v", detail)
	}
	// And back.
	h.event("SCI-101", "Projector_1", "Connected", 0)
	detail, _ = h.m.client("SCI-101")
	if detail.Client.Contract != 1 || len(detail.Devices) != 1 || detail.Devices[0].Name != "Projector_1" {
		t.Fatalf("v1 detail again = %+v", detail)
	}
}

func TestMonitorV2Load(t *testing.T) {
	h := newMonitorHarness(t)
	now := h.clock.now()
	snap := monitorSnapshot{
		V2Runs: []v2RunRow{
			v2RunRowFor(t, "SCI-101", v2RunA, now.Add(-time.Minute), v2TestSubjects, map[string]map[string]any{"room": {"power": "on"}}),
			v2RunRowFor(t, monitorExcludedClient, v2RunA, now, nil, nil),
			v2RunRowFor(t, "OLD-1", v2RunA, now.Add(-400*24*time.Hour), nil, nil),
		},
		V2Latest: []v2StateRow{
			{ID: 1, ClientName: "SCI-101", Run: v2RunA, At: now.Add(-5 * time.Minute), Subject: "projector-1", Key: "comms", Value: []byte(`"offline"`)},
			{ID: 2, ClientName: "SCI-101", Run: v2RunA, At: now.Add(-4 * time.Minute), Subject: "main-display", Key: "source", Value: []byte(`"pc"`)},
			// Another run's state is not this run's.
			{ID: 3, ClientName: "SCI-101", Run: v2RunB, At: now.Add(-3 * time.Minute), Subject: "mic-1", Key: "comms", Value: []byte(`"online"`)},
		},
		// Also a v1 room, and a room whose v1 report is newer than its v2 run.
		Clients: []clientStatusRow{
			{ClientName: "HOLT-155", LastSeenAt: now, LastHeartbeatAt: now},
			{ClientName: "BOTH-1", LastSeenAt: now, LastHeartbeatAt: now},
		},
	}
	snap.V2Runs = append(snap.V2Runs, v2RunRowFor(t, "BOTH-1", v2RunA, now.Add(-time.Hour), nil, nil))
	h.m.load(snap)

	views := map[string]clientView{}
	for _, v := range h.m.clients() {
		views[v.ClientName] = v
	}
	if len(views) != 3 || views["SCI-101"].Contract != 2 || views["HOLT-155"].Contract != 1 || views["BOTH-1"].Contract != 1 {
		t.Fatalf("views = %+v", views)
	}
	if got := mainSource(t, h, "SCI-101"); got != "Lectern PC" {
		t.Fatalf("source = %q", got)
	}
	if d := device(t, h, "SCI-101", "Projector 1"); d == nil || d.Connection.State != actionDisconnected {
		t.Fatalf("projector = %+v", d)
	}
	if device(t, h, "SCI-101", "Mic 1") != nil {
		t.Fatal("a state of another run was applied")
	}
	if h.attention(attentionDeviceDisconnected, "SCI-101", "Projector 1") == nil {
		t.Fatal("no attention item after load")
	}
}

func TestRecordFromNotice(t *testing.T) {
	at := monitorStart
	r := recordFromNotice(v2RecordNotice{ID: 9, ClientName: "A", Run: v2RunA, Seq: 3, RecordType: "event",
		Subject: "help", Label: "Help", Key: "pressed"}, at, at.Add(time.Second))
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":9,"clientname":"A","run":"` + v2RunA + `","seq":3,"at":"2026-11-11T14:00:00.000000Z",` +
		`"received_at":"2026-11-11T14:00:01.000000Z","type":"event","subject":"help","label":"Help","key":"pressed",` +
		`"value":null,"value_label":null,"cause":null}`
	if string(raw) != want {
		t.Fatalf("record =\n%s\nwant\n%s", raw, want)
	}
}

func TestStreamFiltersRecordsByRoom(t *testing.T) {
	c := monitorChange{Type: changeRecord, Data: recordView{ClientName: "SCI-101"}}
	if changeRoom(c) != "SCI-101" {
		t.Fatalf("record change room = %q", changeRoom(c))
	}
}
