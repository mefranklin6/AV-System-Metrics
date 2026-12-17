package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The live stream (GET /api/v1/stream) sends the status engine's changes as
// Server-Sent Events. Every change gets a position, "<instance>-<sequence>",
// where the instance is random per server start. The newest streamRingSize
// changes are kept, so a client that reconnects with Last-Event-ID (or the
// last_event_id parameter, or a snapshot's stream_position) receives what it
// missed. When that is not possible it receives a reset and loads the
// snapshot endpoints again.

const (
	streamPath = "/api/v1/stream"
	// streamRingSize is how many changes are kept for resuming.
	streamRingSize = 10_000
	// maxStreamsPerKey caps open streams per token or user and client
	// address; maxStreams caps them per server.
	maxStreamsPerKey = 5
	maxStreams       = 200
	// streamWriteTimeout bounds each write, so a client that stops reading
	// is disconnected instead of holding the stream open.
	streamWriteTimeout = 30 * time.Second
	// streamRetryMillis is the reconnect delay suggested to EventSource.
	streamRetryMillis      = 5000
	eventStreamContentType = "text/event-stream; charset=utf-8"
)

// Variables so tests can shorten them.
var (
	// streamKeepAlive is how often an idle stream sends a comment, so
	// proxies and clients can tell it is alive.
	streamKeepAlive = 15 * time.Second
	// streamRecheck is how often a stream's credentials are checked again:
	// a revoked token or ended session closes it within about a minute
	// (this interval plus the 30-second credential cache).
	streamRecheck = 30 * time.Second
)

type streamMessage struct {
	seq    uint64
	kind   string
	client string // "" for messages every stream receives
	data   []byte
}

type streamHub struct {
	mu       sync.Mutex
	instance string
	seq      uint64
	ring     []streamMessage // circular; ring[(seq-1) % len] holds seq
	count    int
	subs     map[chan struct{}]struct{}
	open     map[limitKey]int
	total    int
	done     chan struct{}
	closed   bool
	logf     func(string, ...any)
}

func newStreamHub() *streamHub {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return &streamHub{
		instance: hex.EncodeToString(b),
		ring:     make([]streamMessage, streamRingSize),
		subs:     map[chan struct{}]struct{}{},
		open:     map[limitKey]int{},
		done:     make(chan struct{}),
		logf:     log.Printf,
	}
}

// publish appends the changes and wakes every stream. It is called with the
// engine locked and never blocks.
func (h *streamHub) publish(changes []monitorChange) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, c := range changes {
		data, err := json.Marshal(c.Data)
		if err != nil {
			h.logf("avsm-api: live stream: could not encode a %s change: %v", c.Type, err)
			continue
		}
		h.seq++
		h.ring[(h.seq-1)%uint64(len(h.ring))] = streamMessage{seq: h.seq, kind: c.Type, client: changeRoom(c), data: data}
		h.count = min(h.count+1, len(h.ring))
	}
	for ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// changeRoom returns the room a change belongs to, or "" for changes
// every stream receives.
func changeRoom(c monitorChange) string {
	switch d := c.Data.(type) {
	case liveEventView:
		return d.ClientName
	case recordView:
		return d.ClientName
	case clientView:
		return d.ClientName
	case deviceChange:
		return d.ClientName
	case attentionChange:
		return d.Item.ClientName
	}
	return ""
}

// position is the position after the newest change.
func (h *streamHub) position() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.formatPosition(h.seq)
}

func (h *streamHub) formatPosition(seq uint64) string {
	return h.instance + "-" + strconv.FormatUint(seq, 10)
}

// parsePosition reads a position from this server instance.
func (h *streamHub) parsePosition(value string) (uint64, bool) {
	instance, seq, found := strings.Cut(value, "-")
	if !found || instance != h.instance {
		return 0, false
	}
	n, err := strconv.ParseUint(seq, 10, 64)
	if err != nil {
		return 0, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return n, n <= h.seq
}

// since returns the changes after position after, and false when some of
// them are no longer kept.
func (h *streamHub) since(after uint64) ([]streamMessage, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if after > h.seq {
		return nil, false
	}
	oldest := h.seq - uint64(h.count) + 1
	if after+1 < oldest {
		return nil, false
	}
	out := make([]streamMessage, 0, h.seq-after)
	for seq := after + 1; seq <= h.seq; seq++ {
		out = append(out, h.ring[(seq-1)%uint64(len(h.ring))])
	}
	return out, true
}

func (h *streamHub) current() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seq
}

// errTooManyStreams is returned when a stream limit is reached.
var errTooManyStreams = errors.New("too many open streams")

// subscribe registers a stream for key, within the stream limits.
func (h *streamHub) subscribe(key limitKey) (chan struct{}, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, http.ErrServerClosed
	}
	if h.total >= maxStreams || h.open[key] >= maxStreamsPerKey {
		return nil, errTooManyStreams
	}
	ch := make(chan struct{}, 1)
	h.subs[ch] = struct{}{}
	h.open[key]++
	h.total++
	return ch, nil
}

func (h *streamHub) unsubscribe(key limitKey, ch chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subs, ch)
	h.total--
	if h.open[key]--; h.open[key] <= 0 {
		delete(h.open, key)
	}
}

// close ends every stream; the HTTP server calls it when shutting down.
func (h *streamHub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.closed = true
		close(h.done)
	}
}

// ---- Handler ----

// streamCaller is the authenticated caller, passed from ServeHTTP.
type streamCaller struct {
	who  principal
	key  limitKey
	cred credential
}

type streamCallerKey struct{}

func (s *server) handleStream(w http.ResponseWriter, r *http.Request) {
	caller, ok := r.Context().Value(streamCallerKey{}).(streamCaller)
	if !ok {
		writeError(w, http.StatusInternalServerError, codeInternal, "Internal server error.")
		return
	}
	values, perr := parseQuery(r, []string{"client", "last_event_id"})
	if perr != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, perr.message)
		return
	}
	clients, perr := parseStringList(values, "client", maxClientFilters)
	if perr != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, perr.message)
		return
	}
	resume, perr := singleValue(values, "last_event_id")
	if perr != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, perr.message)
		return
	}
	// EventSource sends the header when it reconnects; it wins over the
	// parameter from the first connection.
	if header := r.Header.Get("Last-Event-ID"); header != "" {
		resume = header
	}
	if !s.monitorReady(w) {
		return
	}
	notify, err := s.stream.subscribe(caller.key)
	if err != nil {
		if errors.Is(err, errTooManyStreams) {
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusTooManyRequests, codeTooManyRequests,
				"Too many live streams are open. Close a stream you no longer need, then try again.")
			return
		}
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "The server is shutting down. Try again shortly.")
		return
	}
	defer s.stream.unsubscribe(caller.key, notify)

	// The server's WriteTimeout would end the stream (over HTTP/1.1 and
	// HTTP/2 alike), so every flush sets its own write deadline. The read
	// timeout only limits reading a request body, which a stream never does.
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", eventStreamContentType)
	h.Set("X-Accel-Buffering", "no") // nginx: do not buffer the stream
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}

	filter := map[string]bool{}
	for _, c := range clients {
		filter[c] = true
	}
	sw := &sseWriter{w: w, rc: rc}
	sw.printf("retry: %d\n\n", streamRetryMillis)

	after, resumed := s.stream.current(), false
	if resume != "" {
		after, resumed = s.stream.parsePosition(resume)
		if !resumed {
			after = s.writeReset(sw, resetResumeUnavailable)
		}
	}
	if sw.flush() != nil {
		return
	}

	keepAlive := time.NewTicker(streamKeepAlive)
	defer keepAlive.Stop()
	recheck := time.NewTicker(streamRecheck)
	defer recheck.Stop()
	for {
		messages, ok := s.stream.since(after)
		if !ok {
			// The client fell too far behind.
			after = s.writeReset(sw, resetResumeUnavailable)
		}
		for _, msg := range messages {
			if msg.client == "" || len(filter) == 0 || filter[msg.client] {
				sw.event(s.stream.formatPosition(msg.seq), msg.kind, msg.data)
			}
			after = msg.seq
		}
		if sw.flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.stream.done:
			return
		case <-notify:
		case <-keepAlive.C:
			sw.printf(": keep-alive\n\n")
		case <-recheck.C:
			if _, failure := s.authenticate(r, caller.cred); failure != nil && failure.status != http.StatusServiceUnavailable {
				// A revoked token, disabled user, or ended session. The
				// client's next request gets the 401 or 403 that says why.
				return
			}
		}
	}
}

// writeReset sends a reset at the current position and returns it.
func (s *server) writeReset(sw *sseWriter, reason string) uint64 {
	seq := s.stream.current()
	data, _ := json.Marshal(streamReset{Reason: reason})
	sw.event(s.stream.formatPosition(seq), changeReset, data)
	return seq
}

// sseWriter buffers events and writes them with a deadline.
type sseWriter struct {
	w   http.ResponseWriter
	rc  *http.ResponseController
	buf bytes.Buffer
	err error
}

func (sw *sseWriter) printf(format string, args ...any) {
	fmt.Fprintf(&sw.buf, format, args...)
}

// event writes one message. JSON from encoding/json has no raw newlines,
// so data fits on one line.
func (sw *sseWriter) event(id, kind string, data []byte) {
	sw.buf.WriteString("id: ")
	sw.buf.WriteString(id)
	sw.buf.WriteString("\nevent: ")
	sw.buf.WriteString(kind)
	sw.buf.WriteString("\ndata: ")
	sw.buf.Write(data)
	sw.buf.WriteString("\n\n")
}

func (sw *sseWriter) flush() error {
	if sw.err != nil {
		return sw.err
	}
	if sw.buf.Len() == 0 {
		return nil
	}
	_ = sw.rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
	if _, err := sw.w.Write(sw.buf.Bytes()); err != nil {
		sw.err = err
		return err
	}
	sw.buf.Reset()
	if err := sw.rc.Flush(); err != nil {
		sw.err = err
	}
	return sw.err
}

// withStreamCaller passes the authenticated caller to handleStream.
func withStreamCaller(r *http.Request, caller streamCaller) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), streamCallerKey{}, caller))
}
