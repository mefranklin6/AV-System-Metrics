package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type sseEvent struct {
	id, kind, data string
}

// sseClient reads one stream and reports its events and comments.
type sseClient struct {
	resp     *http.Response
	events   chan sseEvent
	comments chan string
	done     chan struct{}
}

func shortenStreamTimers(t *testing.T, keepAlive, recheck time.Duration) {
	t.Helper()
	savedKeepAlive, savedRecheck := streamKeepAlive, streamRecheck
	streamKeepAlive, streamRecheck = keepAlive, recheck
	t.Cleanup(func() { streamKeepAlive, streamRecheck = savedKeepAlive, savedRecheck })
}

// startStreamServer serves a loaded engine over a real connection with the
// production server's timeouts shortened, to show streams outlive them.
func startStreamServer(t *testing.T) (*server, *fakeAuthStore, *httptest.Server) {
	return startStreamServerWith(t, false)
}

func startStreamServerWith(t *testing.T, http2 bool) (*server, *fakeAuthStore, *httptest.Server) {
	t.Helper()
	auth := newFakeAuthStore()
	auth.addToken("test app", testToken)
	s := newTestServerWithAuth(testConfig(), &fakeStore{}, auth)
	s.monitor.load(monitorSnapshot{Clients: []clientStatusRow{
		{ClientName: "SCI-101", LastSeenAt: fixedNow, LastHeartbeatAt: fixedNow},
		{ClientName: "LIB-210", LastSeenAt: fixedNow, LastHeartbeatAt: fixedNow},
	}})
	ts := httptest.NewUnstartedServer(s)
	ts.Config = newHTTPServer(testConfig(), s)
	ts.Config.ReadTimeout, ts.Config.WriteTimeout = 300*time.Millisecond, 300*time.Millisecond
	ts.Config.RegisterOnShutdown(s.stream.close)
	if http2 {
		// ListenAndServeTLS offers h2 the same way in production.
		ts.Config.TLSConfig.NextProtos = []string{"h2", "http/1.1"}
		ts.EnableHTTP2 = true
		ts.StartTLS()
	} else {
		ts.Start()
	}
	t.Cleanup(ts.Close)
	return s, auth, ts
}

func openStream(t *testing.T, ts *httptest.Server, query string, header ...string) *sseClient {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, ts.URL+streamPath+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	resp, err := ts.Client().Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	c := &sseClient{resp: resp, events: make(chan sseEvent, 100), comments: make(chan string, 100), done: make(chan struct{})}
	if resp.StatusCode != http.StatusOK {
		close(c.done)
		return c
	}
	go func() {
		defer close(c.done)
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		var ev sseEvent
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				if ev.kind != "" {
					c.events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, ":"):
				c.comments <- line
			case strings.HasPrefix(line, "id: "):
				ev.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				ev.kind = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return c
}

func (c *sseClient) next(t *testing.T) sseEvent {
	t.Helper()
	select {
	case ev := <-c.events:
		return ev
	case <-c.done:
		t.Fatal("stream ended")
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5 seconds")
	}
	return sseEvent{}
}

// nextOf skips events of other kinds.
func (c *sseClient) nextOf(t *testing.T, kind string) sseEvent {
	t.Helper()
	for {
		if ev := c.next(t); ev.kind == kind {
			return ev
		}
	}
}

func (c *sseClient) expectEnd(t *testing.T) {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
		t.Fatal("stream still open")
	}
}

func notice(client, metric, action string) eventNotice {
	ts := fixedNow.Format(time.RFC3339Nano)
	return eventNotice{Type: "event", EventID: client + metric + action, ClientName: client, EventTimestamp: ts, ReceivedAt: ts, Metric: metric, Action: action}
}

func TestStreamDeliversChangesAndOutlivesServerTimeouts(t *testing.T) {
	shortenStreamTimers(t, 100*time.Millisecond, time.Hour)
	s, _, ts := startStreamServer(t)
	c := openStream(t, ts, "")
	if c.resp.StatusCode != http.StatusOK || !strings.HasPrefix(c.resp.Header.Get("Content-Type"), "text/event-stream") ||
		c.resp.Header.Get("Cache-Control") != "no-store" || c.resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("response = %d %v", c.resp.StatusCode, c.resp.Header)
	}

	// Longer than the server's read and write timeouts.
	time.Sleep(800 * time.Millisecond)
	if len(c.comments) == 0 {
		t.Fatal("no keep-alive comments")
	}
	s.monitor.applyEvent(notice("SCI-101", "Projector 1", "Disconnected"))
	device := c.next(t)
	if device.kind != changeDevice || !strings.Contains(device.data, `"name":"Projector 1"`) ||
		!strings.HasPrefix(device.id, s.stream.instance+"-") {
		t.Fatalf("first event = %+v", device)
	}
	if ev := c.next(t); ev.kind != changeEvent || !strings.Contains(ev.data, `"action":"Disconnected"`) {
		t.Fatalf("second event = %+v", ev)
	}
	var change attentionChange
	if err := json.Unmarshal([]byte(c.next(t).data), &change); err != nil || change.Op != attentionOpened || change.Item.Kind != attentionDeviceDisconnected {
		t.Fatalf("attention = %+v, %v", change, err)
	}
	if ev := c.next(t); ev.kind != changeClient || !strings.Contains(ev.data, `"disconnected":1`) {
		t.Fatalf("client = %+v", ev)
	}

	s.monitor.setPhase(monitorReconnecting)
	if ev := c.next(t); ev.kind != changeMonitor || !strings.Contains(ev.data, `"state":"reconnecting"`) {
		t.Fatalf("monitor = %+v", ev)
	}
}

// Browsers reach the built-in TLS over HTTP/2, where the server's
// WriteTimeout would reset the stream without the per-write deadline.
func TestStreamOverHTTP2OutlivesTheWriteTimeout(t *testing.T) {
	shortenStreamTimers(t, 100*time.Millisecond, time.Hour)
	s, _, ts := startStreamServerWith(t, true)
	c := openStream(t, ts, "")
	if c.resp.StatusCode != http.StatusOK || c.resp.ProtoMajor != 2 {
		t.Fatalf("response = %d %s", c.resp.StatusCode, c.resp.Proto)
	}
	time.Sleep(800 * time.Millisecond)
	s.monitor.applyEvent(notice("SCI-101", "Btn 1", "Trace"))
	if ev := c.nextOf(t, changeEvent); !strings.Contains(ev.data, "Btn 1") {
		t.Fatalf("event = %+v", ev)
	}
	if len(c.comments) == 0 {
		t.Fatal("no keep-alive comments")
	}
}

func TestStreamClientFilter(t *testing.T) {
	shortenStreamTimers(t, time.Hour, time.Hour)
	s, _, ts := startStreamServer(t)
	c := openStream(t, ts, "?client=LIB-210")
	s.monitor.applyEvent(notice("SCI-101", "Btn 1", "Trace"))
	s.monitor.applyEvent(notice("LIB-210", "Btn 2", "Trace"))
	if ev := c.next(t); ev.kind != changeEvent || !strings.Contains(ev.data, `"clientname":"LIB-210"`) {
		t.Fatalf("event = %+v", ev)
	}
	// Messages for every room still arrive.
	s.monitor.load(monitorSnapshot{})
	if ev := c.next(t); ev.kind != changeReset || ev.data != `{"reason":"reloaded"}` {
		t.Fatalf("reset = %+v", ev)
	}
}

func TestStreamResumes(t *testing.T) {
	shortenStreamTimers(t, time.Hour, time.Hour)
	s, _, ts := startStreamServer(t)

	snapshot := do(t, s, http.MethodGet, "/api/v1/status/attention", withToken(testToken))
	var body struct {
		StreamPosition string `json:"stream_position"`
	}
	if err := json.Unmarshal(snapshot.Body.Bytes(), &body); err != nil || !strings.HasPrefix(body.StreamPosition, s.stream.instance+"-") {
		t.Fatalf("snapshot = %s", snapshot.Body)
	}
	s.monitor.applyEvent(notice("SCI-101", "Btn 1", "Trace"))
	s.monitor.applyEvent(notice("SCI-101", "Btn 2", "Trace"))

	// From the snapshot's position: both changes, in order.
	c := openStream(t, ts, "?last_event_id="+body.StreamPosition)
	first := c.nextOf(t, changeEvent)
	second := c.nextOf(t, changeEvent)
	if !strings.Contains(first.data, "Btn 1") || !strings.Contains(second.data, "Btn 2") {
		t.Fatalf("resumed = %+v, %+v", first, second)
	}

	// The Last-Event-ID header wins over the parameter.
	c2 := openStream(t, ts, "?last_event_id="+body.StreamPosition, "Last-Event-ID", first.id)
	if ev := c2.nextOf(t, changeEvent); !strings.Contains(ev.data, "Btn 2") {
		t.Fatalf("header resume = %+v", ev)
	}

	// A position from another server start, or a malformed one, resets.
	for _, position := range []string{"0123456789ab-1", "garbage", s.stream.instance + "-999999"} {
		c := openStream(t, ts, "?last_event_id="+position)
		if ev := c.next(t); ev.kind != changeReset || ev.data != `{"reason":"resume_unavailable"}` || ev.id != s.stream.position() {
			t.Fatalf("%s: %+v", position, ev)
		}
	}
}

func TestStreamHubKeepsTheNewestChanges(t *testing.T) {
	h := newStreamHub()
	change := []monitorChange{{Type: changeEvent, Data: liveEventView{ClientName: "SCI-101"}}}
	for i := 0; i < streamRingSize+5; i++ {
		h.publish(change)
	}
	if _, ok := h.since(4); ok {
		t.Fatal("resumed from a position no longer kept")
	}
	msgs, ok := h.since(5)
	if !ok || len(msgs) != streamRingSize || msgs[0].seq != 6 || msgs[len(msgs)-1].seq != streamRingSize+5 || msgs[0].client != "SCI-101" {
		t.Fatalf("since(5) = %d messages, %v", len(msgs), ok)
	}
	if _, ok := h.since(streamRingSize + 6); ok {
		t.Fatal("resumed from a future position")
	}
	if seq, ok := h.parsePosition(h.position()); !ok || seq != streamRingSize+5 {
		t.Fatalf("parsePosition = %d, %v", seq, ok)
	}
}

func TestStreamLimits(t *testing.T) {
	shortenStreamTimers(t, time.Hour, time.Hour)
	_, _, ts := startStreamServer(t)
	for i := 0; i < maxStreamsPerKey; i++ {
		if c := openStream(t, ts, ""); c.resp.StatusCode != http.StatusOK {
			t.Fatalf("stream %d: %d", i, c.resp.StatusCode)
		}
	}
	c := openStream(t, ts, "")
	if c.resp.StatusCode != http.StatusTooManyRequests || c.resp.Header.Get("Retry-After") != "5" {
		t.Fatalf("stream over the limit: %d", c.resp.StatusCode)
	}
	// Open streams do not count toward the cap on requests in progress.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/status/clients", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := ts.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("snapshot while streaming: %v %v", resp, err)
	}
	resp.Body.Close()
}

func TestStreamEndsWhenTheTokenIsRevoked(t *testing.T) {
	shortenStreamTimers(t, time.Hour, 50*time.Millisecond)
	s, auth, ts := startStreamServer(t)
	c := openStream(t, ts, "")
	time.Sleep(150 * time.Millisecond)
	select {
	case <-c.done:
		t.Fatal("stream ended while the token was valid")
	default:
	}
	if ok, err := auth.RevokeToken(context.Background(), "test app"); !ok || err != nil {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	// The test clock never moves, so drop the cached lookup by hand.
	s.auth.tokens.removeIf(func([sha256.Size]byte, apiTokenInfo) bool { return true })
	c.expectEnd(t)
}

func TestStreamEndsOnShutdown(t *testing.T) {
	shortenStreamTimers(t, time.Hour, time.Hour)
	_, _, ts := startStreamServer(t)
	c := openStream(t, ts, "")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := ts.Config.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown waited for the stream: %v", err)
	}
	c.expectEnd(t)
}

func TestStreamRequests(t *testing.T) {
	starting := newTestServer(testConfig(), &fakeStore{})
	rec := do(t, starting, http.MethodGet, streamPath, withToken(testToken))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stream while starting: %d", rec.Code)
	}
	if rec := do(t, starting, http.MethodGet, streamPath); rec.Code != http.StatusUnauthorized {
		t.Fatalf("stream without a token: %d", rec.Code)
	}

	s := loadedStatusServer(t, &fakeStore{})
	for _, query := range []string{"?x=1", "?last_event_id=a&last_event_id=b", "?client=" + strings.Repeat("x", 129)} {
		if rec := do(t, s, http.MethodGet, streamPath+query, withToken(testToken)); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", query, rec.Code)
		}
	}
	head := do(t, s, http.MethodHead, streamPath, withToken(testToken))
	if head.Code != http.StatusOK || head.Body.Len() != 0 || !strings.HasPrefix(head.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("HEAD = %d %q", head.Code, head.Body)
	}
	if s.stream.total != 0 {
		t.Fatalf("open streams after HEAD = %d", s.stream.total)
	}
	for _, path := range []string{"/api/v1/status/clients", "/api/v1/status/clients/SCI-101", "/api/v1/status/attention"} {
		rec := do(t, s, http.MethodGet, path, withToken(testToken))
		if !strings.Contains(rec.Body.String(), fmt.Sprintf(`"stream_position":"%s-`, s.stream.instance)) {
			t.Fatalf("%s lacks stream_position: %s", path, rec.Body)
		}
	}
}
