package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// decodeMessage decodes JSON the way parseBody does (numbers as json.Number).
func decodeMessage(t *testing.T, text string) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
	decoder.UseNumber()
	var message map[string]any
	if err := decoder.Decode(&message); err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
	return message
}

func TestStatusFromMessageAcceptsFullSnapshot(t *testing.T) {
	message := decodeMessage(t, `{"status":{"v":1,"interval_s":60,"client":"extron-python/2.2.0",
		"program_start":"2026-12-11T00:00:00-08:00","future_field":true,
		"devices":{"System Power":{"power":"Started"},
		           "Projector 1":{"connection":"Connected","power":"Stopped","extra":"ignored"}}}}`)

	report, warning := statusFromMessage(message, heartbeatAction)
	if warning != "" {
		t.Fatalf("warning = %q, want none", warning)
	}
	if report.V != 1 || report.IntervalSeconds == nil || *report.IntervalSeconds != 60 || report.Client != "extron-python/2.2.0" {
		t.Fatalf("report = %+v", report)
	}
	if got := report.ProgramStart.Format(time.RFC3339); got != "2026-12-11T08:00:00Z" {
		t.Fatalf("program_start = %s, want UTC", got)
	}
	want := map[string]deviceStatus{
		"System Power": {Power: "Started"},
		"Projector 1":  {Connection: "Connected", Power: "Stopped"},
	}
	if len(report.Devices) != len(want) {
		t.Fatalf("devices = %+v", report.Devices)
	}
	for name, device := range want {
		if report.Devices[name] != device {
			t.Fatalf("device %q = %+v, want %+v", name, report.Devices[name], device)
		}
	}

	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "future_field") || strings.Contains(string(encoded), "extra") {
		t.Fatalf("stored status kept unknown fields: %s", encoded)
	}
}

func TestStatusFromMessageWithoutStatus(t *testing.T) {
	for _, text := range []string{`{}`, `{"status":null}`} {
		report, warning := statusFromMessage(decodeMessage(t, text), heartbeatAction)
		if report != nil || warning != "" {
			t.Fatalf("%s: report=%v warning=%q, want neither", text, report, warning)
		}
	}
}

func TestStatusFromMessageMinimalSnapshotHasEmptyDevices(t *testing.T) {
	report, warning := statusFromMessage(decodeMessage(t, `{"status":{"v":1}}`), heartbeatAction)
	if warning != "" || report == nil || report.Devices == nil || len(report.Devices) != 0 {
		t.Fatalf("report=%+v warning=%q", report, warning)
	}
	encoded, _ := json.Marshal(report)
	if string(encoded) != `{"v":1,"devices":{}}` {
		t.Fatalf("encoded = %s", encoded)
	}
}

func TestStatusFromMessageOnlyOnHeartbeats(t *testing.T) {
	report, warning := statusFromMessage(decodeMessage(t, `{"status":{"v":1}}`), "Started")
	if report != nil || !strings.Contains(warning, "only Heartbeat") {
		t.Fatalf("report=%v warning=%q", report, warning)
	}
}

func TestStatusFromMessageRejectsInvalidSnapshots(t *testing.T) {
	manyDevices := make([]string, 0, maxStatusDevices+1)
	for i := 0; i <= maxStatusDevices; i++ {
		manyDevices = append(manyDevices, `"D`+strings.Repeat("x", i%5)+string(rune('A'+i%26))+string(rune('a'+i/26))+`":{"power":"Started"}`)
	}
	tests := []struct {
		name, status, want string
	}{
		{"not an object", `"on"`, "must be an object"},
		{"missing version", `{}`, "status.v must be 1"},
		{"wrong version", `{"v":2}`, "status.v must be 1"},
		{"string version", `{"v":"1"}`, "status.v must be 1"},
		{"interval too short", `{"v":1,"interval_s":5}`, "interval_s"},
		{"interval too long", `{"v":1,"interval_s":3601}`, "interval_s"},
		{"interval not whole", `{"v":1,"interval_s":60.5}`, "interval_s"},
		{"empty client", `{"v":1,"client":""}`, "status.client"},
		{"long client", `{"v":1,"client":"` + strings.Repeat("c", maxClientVersionLen+1) + `"}`, "status.client"},
		{"bad program_start", `{"v":1,"program_start":"yesterday"}`, "program_start"},
		{"devices not object", `{"v":1,"devices":[]}`, "status.devices must be an object"},
		{"device not object", `{"v":1,"devices":{"P1":"on"}}`, "must be an object"},
		{"bad connection", `{"v":1,"devices":{"P1":{"connection":"Up"}}}`, "connection must be"},
		{"bad power", `{"v":1,"devices":{"P1":{"power":"On"}}}`, "power must be"},
		{"empty device", `{"v":1,"devices":{"P1":{}}}`, "needs connection or power"},
		{"empty device name", `{"v":1,"devices":{"":{"power":"Started"}}}`, "names must be"},
		{"long device name", `{"v":1,"devices":{"` + strings.Repeat("n", maxFieldLen+1) + `":{"power":"Started"}}}`, "names must be"},
		{"too many devices", `{"v":1,"devices":{` + strings.Join(manyDevices, ",") + `}}`, "at most 64 devices"},
		{"too large", `{"v":1,"pad":"` + strings.Repeat("p", maxStatusBytes) + `"}`, "at most 4096 bytes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report, warning := statusFromMessage(decodeMessage(t, `{"status":`+tt.status+`}`), heartbeatAction)
			if report != nil {
				t.Fatalf("report = %+v, want nil", report)
			}
			if !strings.HasPrefix(warning, "status ignored: ") || !strings.Contains(warning, tt.want) {
				t.Fatalf("warning = %q, want it to mention %q", warning, tt.want)
			}
		})
	}
}

func TestStatusSizeLimitCountsUnescapedJSON(t *testing.T) {
	// '<' would be escaped to < by default; the limit counts it as one byte.
	padding := strings.Repeat("<", maxStatusBytes-len(`{"pad":"","v":1}`))
	report, warning := statusFromMessage(decodeMessage(t, `{"status":{"v":1,"pad":"`+padding+`"}}`), heartbeatAction)
	if warning != "" || report == nil {
		t.Fatalf("exactly %d bytes was refused: %q", maxStatusBytes, warning)
	}
}

func heartbeatAt(ts string, received time.Time) metricItem {
	eventTime, _ := time.Parse(time.RFC3339, ts)
	return metricItem{ClientName: "SCI-101", Action: heartbeatAction, Metric: "Ok", EventTimestamp: eventTime, ReceivedAt: received}
}

func TestPlanClientItemsStoresNonHeartbeats(t *testing.T) {
	now := time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)
	items := []metricItem{
		{ClientName: "SCI-101", Action: "Started", Metric: "Projector 1", EventTimestamp: now, ReceivedAt: now},
		{ClientName: "SCI-101", Action: "Disconnected", Metric: "Projector 1", EventTimestamp: now, ReceivedAt: now},
	}
	store, update := planClientItems(clientState{}, items, 5*time.Minute)
	if !store[0] || !store[1] {
		t.Fatalf("store = %v, want all", store)
	}
	if !update.lastHeartbeatAt.IsZero() || update.status != nil {
		t.Fatalf("update = %+v, want no heartbeat or status", update)
	}
}

func TestPlanClientItemsThrottlesHeartbeatsByEventTimeBucket(t *testing.T) {
	received := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	// A backlog of one-minute heartbeats uploaded together.
	items := []metricItem{
		heartbeatAt("2026-12-11T14:00:30Z", received),
		heartbeatAt("2026-12-11T14:01:30Z", received.Add(time.Microsecond)),
		heartbeatAt("2026-12-11T14:04:30Z", received.Add(2*time.Microsecond)),
		heartbeatAt("2026-12-11T14:05:30Z", received.Add(3*time.Microsecond)),
		heartbeatAt("2026-12-11T14:09:59Z", received.Add(4*time.Microsecond)),
		heartbeatAt("2026-12-11T14:10:00Z", received.Add(5*time.Microsecond)),
	}
	store, update := planClientItems(clientState{}, items, 5*time.Minute)
	want := []bool{true, false, false, true, false, true}
	for i := range want {
		if store[i] != want[i] {
			t.Fatalf("store = %v, want %v", store, want)
		}
	}
	if !update.heartbeatStoredTS.Equal(items[5].EventTimestamp) {
		t.Fatalf("heartbeatStoredTS = %s, want %s", update.heartbeatStoredTS, items[5].EventTimestamp)
	}
	if !update.lastHeartbeatAt.Equal(items[5].ReceivedAt) {
		t.Fatalf("lastHeartbeatAt = %s, want latest receive time", update.lastHeartbeatAt)
	}
}

func TestPlanClientItemsUsesPreviouslyStoredHeartbeat(t *testing.T) {
	received := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	prev := clientState{lastHeartbeatStoredTS: time.Date(2026, 12, 11, 14, 5, 10, 0, time.UTC)}

	store, update := planClientItems(prev, []metricItem{heartbeatAt("2026-12-11T14:06:10Z", received)}, 5*time.Minute)
	if store[0] || !update.heartbeatStoredTS.IsZero() {
		t.Fatalf("same bucket: store=%v heartbeatStoredTS=%s, want skipped", store, update.heartbeatStoredTS)
	}
	if !update.lastHeartbeatAt.Equal(received) {
		t.Fatal("a skipped heartbeat must still count for presence")
	}

	// A processor clock that jumped back lands in another bucket and is stored.
	store, _ = planClientItems(prev, []metricItem{heartbeatAt("2026-12-10T09:00:00Z", received)}, 5*time.Minute)
	if !store[0] {
		t.Fatal("an older bucket must be stored")
	}
}

func TestPlanClientItemsZeroIntervalStoresEveryHeartbeat(t *testing.T) {
	received := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	items := []metricItem{heartbeatAt("2026-12-11T14:00:30Z", received), heartbeatAt("2026-12-11T14:00:31Z", received)}
	store, _ := planClientItems(clientState{}, items, 0)
	if !store[0] || !store[1] {
		t.Fatalf("store = %v, want all", store)
	}
}

func TestPlanClientItemsKeepsNewestStatus(t *testing.T) {
	received := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	older := heartbeatAt("2026-12-11T14:00:00Z", received)
	older.Status = &statusReport{V: 1, Client: "older"}
	newer := heartbeatAt("2026-12-11T14:01:00Z", received.Add(time.Second))
	newer.Status = &statusReport{V: 1, Client: "newer"}

	_, update := planClientItems(clientState{}, []metricItem{newer, older}, 5*time.Minute)
	if update.status == nil || update.status.Client != "newer" {
		t.Fatalf("status = %+v, want the newer snapshot", update.status)
	}
	if !update.statusEventTimeUTC.Equal(newer.EventTimestamp) || !update.statusReceivedAt.Equal(newer.ReceivedAt) {
		t.Fatalf("update = %+v", update)
	}

	// A late snapshot older than the stored one is ignored.
	prev := clientState{statusEventTimestamp: time.Date(2026, 12, 11, 14, 30, 0, 0, time.UTC)}
	_, update = planClientItems(prev, []metricItem{newer}, 5*time.Minute)
	if update.status != nil {
		t.Fatalf("status = %+v, want nil for a snapshot older than the stored one", update.status)
	}
}

func TestLoadConfigHeartbeatStoreInterval(t *testing.T) {
	t.Setenv("BEARER_TOKEN", "changed-token")
	t.Setenv("DATABASE_URL", "postgres://metrics_user:changed@postgres:5432/metrics")

	t.Setenv("HEARTBEAT_STORE_INTERVAL", "")
	cfg, err := loadConfig()
	if err != nil || cfg.heartbeatStoreInterval != 5*time.Minute {
		t.Fatalf("default: interval=%s err=%v, want 5m", cfg.heartbeatStoreInterval, err)
	}

	for value, want := range map[string]time.Duration{"0": 0, "0s": 0, "1m": time.Minute, "1h": time.Hour} {
		t.Setenv("HEARTBEAT_STORE_INTERVAL", value)
		cfg, err := loadConfig()
		if err != nil || cfg.heartbeatStoreInterval != want {
			t.Fatalf("%q: interval=%s err=%v, want %s", value, cfg.heartbeatStoreInterval, err, want)
		}
	}

	for _, value := range []string{"-1m", "soon", "61m"} {
		t.Setenv("HEARTBEAT_STORE_INTERVAL", value)
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "HEARTBEAT_STORE_INTERVAL") {
			t.Fatalf("%q: err=%v, want HEARTBEAT_STORE_INTERVAL error", value, err)
		}
	}
}
