package main

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	statusClientPrefix = "/api/v1/status/clients/"
	// A room's detail lists its newest events from this period.
	recentEventsWindow = 24 * time.Hour
	recentEventsLimit  = 100
)

// Every snapshot carries stream_position: pass it as last_event_id to
// /api/v1/stream to receive every change after the snapshot.
type statusClientsResponse struct {
	ServerTime     apiTime      `json:"server_time"`
	StreamPosition string       `json:"stream_position"`
	Monitor        monitorInfo  `json:"monitor"`
	Clients        []clientView `json:"clients"`
}

type statusClientResponse struct {
	ServerTime     apiTime         `json:"server_time"`
	StreamPosition string          `json:"stream_position"`
	Monitor        monitorInfo     `json:"monitor"`
	Client         clientView      `json:"client"`
	Devices        []deviceView    `json:"devices"`
	Attention      []attentionItem `json:"attention"`
	RecentEvents   []event         `json:"recent_events"`
	RecentRecords  []recordView    `json:"recent_records"`
}

type statusAttentionResponse struct {
	ServerTime     apiTime         `json:"server_time"`
	StreamPosition string          `json:"stream_position"`
	Monitor        monitorInfo     `json:"monitor"`
	Attention      []attentionItem `json:"attention"`
}

// monitorReady writes a 503 while the status engine has not loaded its
// first snapshot.
func (s *server) monitorReady(w http.ResponseWriter) bool {
	if s.monitor.ready() {
		return true
	}
	w.Header().Set("Retry-After", "5")
	writeError(w, http.StatusServiceUnavailable, codeUnavailable, "Live status is starting. Try again in a few seconds.")
	return false
}

func (s *server) handleStatusClients(w http.ResponseWriter, r *http.Request) {
	if _, perr := parseQuery(r, nil); perr != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, perr.message)
		return
	}
	if !s.monitorReady(w) {
		return
	}
	var resp statusClientsResponse
	resp.StreamPosition = s.monitor.snapshot(func(now time.Time) {
		resp.ServerTime, resp.Monitor, resp.Clients = newAPITime(now), s.monitor.infoLocked(), s.monitor.clientsLocked(now)
	})
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) handleStatusClient(w http.ResponseWriter, r *http.Request) {
	name, ok := statusClientName(r)
	if !ok {
		writeError(w, http.StatusNotFound, codeNotFound, "Not found.")
		return
	}
	if _, perr := parseQuery(r, nil); perr != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, perr.message)
		return
	}
	if !s.monitorReady(w) {
		return
	}
	var detail clientDetail
	var found bool
	var info monitorInfo
	position := s.monitor.snapshot(func(now time.Time) {
		detail, found = s.monitor.clientLocked(name, now)
		info = s.monitor.infoLocked()
	})
	if !found {
		writeError(w, http.StatusNotFound, codeNotFound, "No live status for that client. It has not reported recently or is not monitored.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()
	// A room's recent activity is in the version it reports with now.
	events, records := []event{}, []recordView{}
	var err error
	if detail.Client.Contract == 2 {
		records, err = s.store.RecentRecords(ctx, name, s.now().Add(-recentEventsWindow), recentEventsLimit)
	} else {
		events, err = s.store.RecentEvents(ctx, name, s.now().Add(-recentEventsWindow), recentEventsLimit)
	}
	if err != nil {
		s.writeStoreError(w, r, "status client", err)
		return
	}
	writeJSON(w, http.StatusOK, statusClientResponse{
		ServerTime:     newAPITime(s.now()),
		StreamPosition: position,
		Monitor:        info,
		Client:         detail.Client,
		Devices:        detail.Devices,
		Attention:      detail.Attention,
		RecentEvents:   events,
		RecentRecords:  records,
	})
}

func (s *server) handleStatusAttention(w http.ResponseWriter, r *http.Request) {
	if _, perr := parseQuery(r, nil); perr != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, perr.message)
		return
	}
	if !s.monitorReady(w) {
		return
	}
	var resp statusAttentionResponse
	resp.StreamPosition = s.monitor.snapshot(func(now time.Time) {
		resp.ServerTime, resp.Monitor, resp.Attention = newAPITime(now), s.monitor.infoLocked(), s.monitor.attentionLocked()
	})
	writeJSON(w, http.StatusOK, resp)
}

// statusClientName reads the client name from the escaped path, so a name
// containing "/" (sent as %2F) is still one path segment.
func statusClientName(r *http.Request) (string, bool) {
	escaped, ok := strings.CutPrefix(r.URL.EscapedPath(), statusClientPrefix)
	if !ok || escaped == "" || strings.Contains(escaped, "/") {
		return "", false
	}
	name, err := url.PathUnescape(escaped)
	if err != nil || name == "" || utf8.RuneCountInString(name) > maxFilterValueLen || !utf8.ValidString(name) {
		return "", false
	}
	return name, true
}
