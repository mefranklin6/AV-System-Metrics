package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func loadedStatusServer(t *testing.T, st *fakeStore) *server {
	t.Helper()
	s := newTestServer(testConfig(), st)
	now := fixedNow
	s.monitor.load(monitorSnapshot{
		Clients: []clientStatusRow{
			{ClientName: "SCI-101", LastSeenAt: now.Add(-time.Minute), LastHeartbeatAt: now.Add(-time.Minute)},
			{ClientName: "BLDG/ROOM 2", LastSeenAt: now.Add(-time.Hour), LastHeartbeatAt: now.Add(-time.Hour)},
		},
		Latest: []stateReportRow{
			{ClientName: "SCI-101", Metric: "Projector 1", Action: "Disconnected", EventTimestamp: now.Add(-2 * time.Minute), EventID: "a"},
		},
	})
	return s
}

func TestStatusEndpointsWaitForTheFirstLoad(t *testing.T) {
	s := newTestServer(testConfig(), &fakeStore{})
	for _, path := range []string{"/api/v1/status/clients", "/api/v1/status/attention", "/api/v1/status/clients/SCI-101"} {
		rec := do(t, s, http.MethodGet, path, withToken(testToken))
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		if d := decodeError(t, rec); d.Code != codeUnavailable {
			t.Fatalf("%s: %+v", path, d)
		}
	}
}

func TestStatusClients(t *testing.T) {
	s := loadedStatusServer(t, &fakeStore{})
	rec := do(t, s, http.MethodGet, "/api/v1/status/clients", withToken(testToken))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var body statusClientsResponseJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Monitor.State != monitorLive || body.Monitor.Rooms != 2 || len(body.Clients) != 2 {
		t.Fatalf("body = %s", rec.Body)
	}
	// Binary order: "B" sorts before "S".
	if body.Clients[0].ClientName != "BLDG/ROOM 2" || body.Clients[0].Presence.State != presenceOffline {
		t.Fatalf("first client = %+v", body.Clients[0])
	}
	sci := body.Clients[1]
	if sci.Devices.Disconnected != 1 || sci.AttentionCount != 1 || sci.Presence.OfflineAfterSeconds != 900 {
		t.Fatalf("SCI-101 = %+v", sci)
	}
	for _, needle := range []string{`"system_power":null`, `"client_version":null`, `"interval_source":"assumed"`} {
		if !strings.Contains(rec.Body.String(), needle) {
			t.Fatalf("body lacks %s: %s", needle, rec.Body)
		}
	}

	if rec := do(t, s, http.MethodGet, "/api/v1/status/clients?x=1", withToken(testToken)); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown parameter: %d", rec.Code)
	}
	if rec := do(t, s, http.MethodGet, "/api/v1/status/clients"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
}

// statusClientsResponseJSON mirrors the response for decoding in tests.
type statusClientsResponseJSON struct {
	Monitor struct {
		State string `json:"state"`
		Rooms int    `json:"rooms"`
	} `json:"monitor"`
	Clients []struct {
		ClientName string `json:"clientname"`
		Presence   struct {
			State               string `json:"state"`
			OfflineAfterSeconds int    `json:"offline_after_seconds"`
		} `json:"presence"`
		Devices        deviceCounts `json:"devices"`
		AttentionCount int          `json:"attention_count"`
	} `json:"clients"`
}

func TestStatusClientDetail(t *testing.T) {
	st := &fakeStore{recent: []event{{ID: 7, ClientName: "SCI-101", Metric: "Projector 1", Action: "Disconnected"}}}
	s := loadedStatusServer(t, st)
	rec := do(t, s, http.MethodGet, "/api/v1/status/clients/SCI-101", withToken(testToken))
	if rec.Code != http.StatusOK || st.lastRecent != "SCI-101" {
		t.Fatalf("status %d (%s): %s", rec.Code, st.lastRecent, rec.Body)
	}
	var body struct {
		Client struct {
			ClientName string `json:"clientname"`
		} `json:"client"`
		Devices []struct {
			Name       string `json:"name"`
			Connection struct {
				State string `json:"state"`
			} `json:"connection"`
		} `json:"devices"`
		Attention    []attentionItemJSON `json:"attention"`
		RecentEvents []struct {
			ID int64 `json:"id"`
		} `json:"recent_events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Client.ClientName != "SCI-101" || len(body.Devices) != 1 || body.Devices[0].Connection.State != actionDisconnected ||
		len(body.Attention) != 1 || body.Attention[0].ID != "device_disconnected/SCI-101/Projector%201" ||
		len(body.RecentEvents) != 1 || body.RecentEvents[0].ID != 7 {
		t.Fatalf("body = %s", rec.Body)
	}

	// A name with "/" and a space is one encoded path segment.
	rec = do(t, s, http.MethodGet, "/api/v1/status/clients/BLDG%2FROOM%202", withToken(testToken))
	if rec.Code != http.StatusOK || st.lastRecent != "BLDG/ROOM 2" {
		t.Fatalf("encoded name: %d (%s) %s", rec.Code, st.lastRecent, rec.Body)
	}

	for _, path := range []string{
		"/api/v1/status/clients/NOPE",
		"/api/v1/status/clients/AVSM-System",
		"/api/v1/status/clients/SCI-101/devices",
		"/api/v1/status/clients/" + strings.Repeat("x", 129),
	} {
		if rec := do(t, s, http.MethodGet, path, withToken(testToken)); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	if rec := do(t, s, http.MethodGet, "/api/v1/status/clients/SCI-101?limit=5", withToken(testToken)); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown parameter: %d", rec.Code)
	}
	if rec := do(t, s, http.MethodPost, "/api/v1/status/clients/SCI-101", withToken(testToken)); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", rec.Code)
	}

	st.err = errors.New("boom")
	if rec := do(t, s, http.MethodGet, "/api/v1/status/clients/SCI-101", withToken(testToken)); rec.Code != http.StatusInternalServerError {
		t.Fatalf("store error: %d", rec.Code)
	}
}

type attentionItemJSON struct {
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Device  *string         `json:"device"`
	Summary string          `json:"summary"`
	Facts   json.RawMessage `json:"facts"`
}

func TestStatusAttention(t *testing.T) {
	s := loadedStatusServer(t, &fakeStore{})
	rec := do(t, s, http.MethodGet, "/api/v1/status/attention", withToken(testToken))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var body struct {
		Attention []attentionItemJSON `json:"attention"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Attention) != 2 || body.Attention[0].Kind != attentionRoomOffline || body.Attention[0].Device != nil ||
		body.Attention[0].ID != "room_offline/BLDG%2FROOM%202" || body.Attention[1].Kind != attentionDeviceDisconnected {
		t.Fatalf("body = %s", rec.Body)
	}
	if !strings.Contains(string(body.Attention[0].Facts), `"offline_after_seconds":900`) {
		t.Fatalf("facts = %s", body.Attention[0].Facts)
	}
}

// ---- Runner ----

type fakeMonitorSource struct {
	mu        sync.Mutex
	snap      monitorSnapshot
	loadErr   error
	loads     int
	rows      map[string]clientStatusRow
	fetched   [][]string
	fetchErr  error
	v2Rows    map[string]v2RunRow
	fetchedV2 [][]string
}

func (f *fakeMonitorSource) LoadMonitor(context.Context, time.Time, monitorSettings) (monitorSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loads++
	return f.snap, f.loadErr
}

func (f *fakeMonitorSource) StatusRows(_ context.Context, clients []string) ([]clientStatusRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetched = append(f.fetched, clients)
	var rows []clientStatusRow
	for _, name := range clients {
		if row, ok := f.rows[name]; ok {
			rows = append(rows, row)
		}
	}
	return rows, f.fetchErr
}

func (f *fakeMonitorSource) V2RunRows(_ context.Context, clients []string) ([]v2RunRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetchedV2 = append(f.fetchedV2, clients)
	var rows []v2RunRow
	for _, name := range clients {
		if row, ok := f.v2Rows[name]; ok {
			rows = append(rows, row)
		}
	}
	return rows, f.fetchErr
}

type fakeNotificationConn struct {
	payloads chan string
	fail     chan error
	pings    int
	closed   chan struct{}
}

func newFakeNotificationConn() *fakeNotificationConn {
	return &fakeNotificationConn{payloads: make(chan string, 16), fail: make(chan error, 1), closed: make(chan struct{})}
}

func (c *fakeNotificationConn) wait(ctx context.Context, timeout time.Duration) (string, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case p := <-c.payloads:
		return p, nil
	case err := <-c.fail:
		return "", err
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
		return "", nil
	}
}

func (c *fakeNotificationConn) ping(context.Context) error { c.pings++; return nil }
func (c *fakeNotificationConn) close()                     { close(c.closed) }

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestMonitorRunnerSession(t *testing.T) {
	m := newMonitor(defaultMonitorSettings(), time.Now)
	now := time.Now().UTC()
	source := &fakeMonitorSource{
		snap: monitorSnapshot{Clients: []clientStatusRow{{ClientName: "SCI-101", LastSeenAt: now, LastHeartbeatAt: now}}},
		rows: map[string]clientStatusRow{"LIB-210": {ClientName: "LIB-210", LastSeenAt: now, LastHeartbeatAt: now, IntervalSeconds: 60}},
	}
	conn := newFakeNotificationConn()
	r := newMonitorRunner(m, source, func(context.Context) (notificationConn, error) { return conn, nil })
	r.logf = func(string, ...any) {}
	r.waitStep = 10 * time.Millisecond

	done := make(chan error, 1)
	go func() { done <- r.session(context.Background()) }()
	waitFor(t, "the first load", m.ready)

	ts := now.Format(time.RFC3339Nano)
	conn.payloads <- `{"type":"event","id":5,"event_id":"e1","clientname":"SCI-101","event_timestamp":"` + ts + `","received_at":"` + ts + `","metric":"Projector 1","action":"Disconnected"}`
	conn.payloads <- `{"type":"status","clientname":"LIB-210","received_at":"` + ts + `"}`
	conn.payloads <- `{"type":"status","clientname":"AVSM-System","received_at":"` + ts + `"}`
	conn.payloads <- `not json`
	waitFor(t, "the event", func() bool { d, ok := m.client("SCI-101"); return ok && d.Client.Devices.Disconnected == 1 })
	waitFor(t, "the status fetch", func() bool { _, ok := m.client("LIB-210"); return ok })
	source.mu.Lock()
	fetched := source.fetched
	source.mu.Unlock()
	if len(fetched) != 1 || len(fetched[0]) != 1 || fetched[0][0] != "LIB-210" {
		t.Fatalf("fetched = %v", fetched)
	}

	conn.fail <- errors.New("connection reset")
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "lost the change listener") {
			t.Fatalf("session error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("session did not end")
	}
	<-conn.closed
}

func TestMonitorRunnerReconnects(t *testing.T) {
	m := newMonitor(defaultMonitorSettings(), time.Now)
	source := &fakeMonitorSource{}
	var mu sync.Mutex
	attempts := 0
	conns := make(chan *fakeNotificationConn, 4)
	listen := func(context.Context) (notificationConn, error) {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		if attempts == 2 {
			return nil, errors.New("connection refused")
		}
		c := newFakeNotificationConn()
		conns <- c
		return c, nil
	}
	r := newMonitorRunner(m, source, listen)
	var logs []string
	var logMu sync.Mutex
	r.logf = func(f string, a ...any) { logMu.Lock(); logs = append(logs, f); logMu.Unlock() }
	r.waitStep = 10 * time.Millisecond
	r.backoff = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { r.run(ctx); close(stopped) }()

	first := <-conns
	waitFor(t, "live", func() bool { return m.info().State == monitorLive })
	first.fail <- errors.New("connection reset")
	waitFor(t, "reconnecting", func() bool { return m.info().State == monitorReconnecting })
	// The second attempt fails; the third (after backoff) loads again.
	select {
	case <-conns:
	case <-time.After(10 * time.Second):
		t.Fatal("no reconnect")
	}
	waitFor(t, "live again", func() bool { return m.info().State == monitorLive })
	source.mu.Lock()
	loads := source.loads
	source.mu.Unlock()
	if loads != 2 {
		t.Fatalf("loads = %d", loads)
	}
	cancel()
	<-stopped
}

func TestMonitorRunnerPingsAnIdleConnection(t *testing.T) {
	conn := newFakeNotificationConn()
	r := newMonitorRunner(newMonitor(defaultMonitorSettings(), time.Now), &fakeMonitorSource{}, nil)
	r.waitStep = time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	saved := listenerPingInterval
	listenerPingInterval = 5 * time.Millisecond
	defer func() { listenerPingInterval = saved }()
	_ = r.receive(ctx, conn, make(chan string, 1))
	if conn.pings == 0 {
		t.Fatal("idle connection was not pinged")
	}
}

func TestStatusClientDetailV2(t *testing.T) {
	label, key := "Help", "pressed"
	st := &fakeStore{recent: []event{{ID: 7}}, recentRecords: []recordView{{ID: 9, ClientName: "GCP-1", Run: v2RunA, Seq: 4,
		Type: "event", Label: &label, Key: &key}}}
	s := loadedStatusServer(t, st)
	now := fixedNow
	s.monitor.load(monitorSnapshot{V2Runs: []v2RunRow{{ClientName: "GCP-1", Run: v2RunA, LastSeenAt: now.Add(-time.Minute),
		Subjects: []byte(`{}`)}}})
	rec := do(t, s, http.MethodGet, "/api/v1/status/clients/GCP-1", withToken(testToken))
	var body struct {
		Client struct {
			Contract int `json:"contract"`
		} `json:"client"`
		RecentEvents  []json.RawMessage `json:"recent_events"`
		RecentRecords []recordView      `json:"recent_records"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if body.Client.Contract != 2 || len(body.RecentEvents) != 0 || body.RecentEvents == nil || len(body.RecentRecords) != 1 ||
		body.RecentRecords[0].ID != 9 || st.lastRecent != "GCP-1" {
		t.Fatalf("body = %s", rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"recent_events":[]`) {
		t.Fatalf("recent_events is not an empty array: %s", rec.Body)
	}
}

func TestMonitorRunnerV2Notices(t *testing.T) {
	m := newMonitor(defaultMonitorSettings(), time.Now)
	now := time.Now().UTC()
	source := &fakeMonitorSource{v2Rows: map[string]v2RunRow{"GCP-1": {ClientName: "GCP-1", Run: v2RunA, LastSeenAt: now,
		Agent: "GCP 0.4.0", Subjects: []byte(`{"display":{"id":"display","kind":"device","label":"Display"}}`),
		Status: []byte(`{"interval_s":30,"states":{"display":{"comms":"online"}}}`), StatusAt: now}}}
	conn := newFakeNotificationConn()
	r := newMonitorRunner(m, source, func(context.Context) (notificationConn, error) { return conn, nil })
	r.logf = func(string, ...any) {}
	r.waitStep = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = r.session(ctx) }()
	waitFor(t, "the first load", m.ready)

	ts := now.Format(time.RFC3339Nano)
	conn.payloads <- `{"type":"v2_record","id":3,"clientname":"SCI-101","run":"` + v2RunA + `","seq":3,"at":"` + ts +
		`","received_at":"` + ts + `","record_type":"state","subject":"projector-1","kind":"device","label":"Projector 1","key":"comms","value":"offline"}`
	conn.payloads <- `{"type":"v2_batch","clientname":"SCI-101","run":"` + v2RunA + `","received_at":"` + ts + `","status":false,"manifest":false}`
	conn.payloads <- `{"type":"v2_batch","clientname":"GCP-1","run":"` + v2RunA + `","received_at":"` + ts + `","status":true,"manifest":false}`
	waitFor(t, "the record", func() bool { d, ok := m.client("SCI-101"); return ok && d.Client.Devices.Disconnected == 1 })
	waitFor(t, "the run fetch", func() bool { d, ok := m.client("GCP-1"); return ok && d.Client.Devices.Connected == 1 })
	source.mu.Lock()
	fetched := source.fetchedV2
	source.mu.Unlock()
	if len(fetched) != 1 || len(fetched[0]) != 1 || fetched[0][0] != "GCP-1" {
		t.Fatalf("fetched = %v", fetched)
	}
	if d, _ := m.client("GCP-1"); d.Client.ClientVersion == nil || *d.Client.ClientVersion != "GCP 0.4.0" || d.Client.Contract != 2 {
		t.Fatalf("GCP-1 = %+v", d.Client)
	}
}
