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

type statusClientsResponse struct {
	ServerTime apiTime      `json:"server_time"`
	Monitor    monitorInfo  `json:"monitor"`
	Clients    []clientView `json:"clients"`
}

type statusClientResponse struct {
	ServerTime   apiTime         `json:"server_time"`
	Monitor      monitorInfo     `json:"monitor"`
	Client       clientView      `json:"client"`
	Devices      []deviceView    `json:"devices"`
	Attention    []attentionItem `json:"attention"`
	RecentEvents []event         `json:"recent_events"`
}

type statusAttentionResponse struct {
	ServerTime apiTime         `json:"server_time"`
	Monitor    monitorInfo     `json:"monitor"`
	Attention  []attentionItem `json:"attention"`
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
	writeJSON(w, http.StatusOK, statusClientsResponse{
		ServerTime: newAPITime(s.now()),
		Monitor:    s.monitor.info(),
		Clients:    s.monitor.clients(),
	})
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
	detail, found := s.monitor.client(name)
	if !found {
		writeError(w, http.StatusNotFound, codeNotFound, "No live status for that client. It has not reported recently or is not monitored.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()
	events, err := s.store.RecentEvents(ctx, name, s.now().Add(-recentEventsWindow), recentEventsLimit)
	if err != nil {
		s.writeStoreError(w, r, "status client", err)
		return
	}
	writeJSON(w, http.StatusOK, statusClientResponse{
		ServerTime:   newAPITime(s.now()),
		Monitor:      s.monitor.info(),
		Client:       detail.Client,
		Devices:      detail.Devices,
		Attention:    detail.Attention,
		RecentEvents: events,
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
	writeJSON(w, http.StatusOK, statusAttentionResponse{
		ServerTime: newAPITime(s.now()),
		Monitor:    s.monitor.info(),
		Attention:  s.monitor.attentionItems(),
	})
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
