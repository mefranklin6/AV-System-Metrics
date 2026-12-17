package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	requestTimeout  = 20 * time.Second
	healthTimeout   = 2 * time.Second
	corsMaxAgeSecs  = "600"
	allowedMethods  = "GET, HEAD, OPTIONS"
	wwwAuthenticate = `Bearer realm="avsm-api"`
	apiPathPrefix   = "/api/"
	jsonContentType = "application/json; charset=utf-8"
	// RFC 9457 problem details, used for every error the API writes.
	problemContentType = "application/problem+json"
	yamlContentType    = "application/yaml"
	maxHeaderBytes     = 16 << 10
	logThrottleEvery   = 10 * time.Second
)

// Error codes returned in the "code" member of every problem response.
const (
	codeBadRequest       = "bad_request"
	codeUnauthorized     = "unauthorized"
	codeForbidden        = "forbidden"
	codeNotFound         = "not_found"
	codeMethodNotAllowed = "method_not_allowed"
	codeTooManyRequests  = "too_many_requests"
	codeInternal         = "internal"
	codeUnavailable      = "unavailable"
)

type routeHandler func(w http.ResponseWriter, r *http.Request)

type server struct {
	cfg        config
	certs      *certSource // nil when TLS_MODE=off
	web        *webApp     // nil when the image has no web app builds
	store      store
	auth       *authenticator
	monitor    *monitor
	stream     *streamHub
	limiter    *limiter
	now        func() time.Time
	routes     map[string]routeHandler
	authRoutes map[string]authRoute
	denyLog    *throttledLogger
}

func newServer(cfg config, st store, as authStore) *server {
	s := &server{
		cfg:     cfg,
		store:   st,
		limiter: newLimiter(),
		now:     time.Now,
		denyLog: &throttledLogger{every: logThrottleEvery, logf: log.Printf},
	}
	s.auth = newAuthenticator(cfg, as, func() time.Time { return s.now() }, log.Printf)
	s.monitor = newMonitor(cfg.monitor, func() time.Time { return s.now() })
	s.stream = newStreamHub()
	s.monitor.publish, s.monitor.position = s.stream.publish, s.stream.position
	s.authRoutes = map[string]authRoute{
		"/auth/login":    {handler: s.handleLogin, methods: http.MethodPost},
		"/auth/logout":   {handler: s.handleLogout, methods: http.MethodPost},
		"/auth/session":  {handler: s.handleSession, methods: http.MethodGet + ", " + http.MethodHead},
		"/auth/password": {handler: s.handlePasswordChange, methods: http.MethodPost},
	}
	s.routes = map[string]routeHandler{
		"/health":                  s.handleHealth,
		"/openapi.yaml":            s.handleOpenAPI,
		"/api/v1/info":             s.handleInfo,
		"/api/v1/clients":          s.handleClients,
		"/api/v1/events":           s.handleEvents,
		"/api/v1/summary":          s.handleSummary,
		"/api/v1/heartbeats":       s.handleHeartbeats,
		"/api/v1/records":          s.handleRecords,
		"/api/v1/runs":             s.handleRuns,
		"/api/v1/status/clients":   s.handleStatusClients,
		"/api/v1/status/attention": s.handleStatusAttention,
		streamPath:                 s.handleStream,
	}
	return s
}

// setCertSource attaches the TLS certificate source; in self-signed mode it
// also serves the CA certificate at /ca.crt.
func (s *server) setCertSource(certs *certSource) {
	s.certs = certs
	if certs != nil && certs.mode == tlsModeSelfSigned {
		s.routes["/ca.crt"] = s.handleCACert
	}
}

// setWebApp serves the web app builds: the dashboard at / (main.go drops it
// unless ENABLE_DASHBOARD=true) and the visualizer at /visualizer/ (nil
// serves none).
func (s *server) setWebApp(web *webApp) { s.web = web }

// ServeHTTP enforces, in order: the allow-list for the client address and
// credential, method, authentication with its rate limits, then the route
// handler (parameters, query).
//
// Authentication runs before the failed-authentication lockout so that a
// valid token or session is never refused because someone else behind the
// same address (for example a shared reverse proxy) sent wrong credentials.
// Requests without valid credentials are charged to the client address and
// are subject to the lockout; authenticated requests are charged to the token
// or user plus the client address.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	setSecurityHeaders(header, s.cfg.tlsMode == tlsModeProvided)
	path := r.URL.Path
	isAPI := strings.HasPrefix(path, apiPathPrefix)
	isAuth := strings.HasPrefix(path, authPathPrefix)
	origin := r.Header.Get("Origin")
	corsAllowed := false
	if isAuth {
		header.Set("Cross-Origin-Resource-Policy", "same-origin")
	} else {
		corsAllowed = s.applyCORS(header, origin)
	}
	handler, known := s.route(path)
	isApp := false
	if !known && !isAPI && !isAuth && s.web.has(path) {
		handler, known, isApp = s.web.serve, true, true
	}

	peer, ok := s.clientAddr(r)
	if !ok {
		writeError(w, http.StatusForbidden, codeForbidden, "Forbidden.")
		return
	}
	cred := credentialOf(r)
	// /health stays reachable for container and load-balancer probes; it only
	// reports whether the database is reachable.
	if path != "/health" {
		if allowed, lists := s.addressAllowed(peer, isAuth || isApp, isAPI, cred); !allowed {
			s.denyLog.printf("avsm-api: rejected request from address outside %s: %s", lists, peer)
			writeError(w, http.StatusForbidden, codeForbidden, "Your network address is not allowed to use this server.")
			return
		}
	}
	if isAuth {
		s.serveAuth(w, r, peer)
		return
	}

	authenticated := isAPI && (r.Method == http.MethodGet || r.Method == http.MethodHead)
	if !authenticated {
		// Unauthenticated routes, preflights, unknown paths, and unsupported
		// methods only cost the client address.
		if !s.allowRequest(w, peerKey(peer)) {
			return
		}
		switch {
		case !known && !isAPI:
			writeError(w, http.StatusNotFound, codeNotFound, "Not found.")
		case r.Method == http.MethodOptions:
			s.handleOptions(w, r, origin, corsAllowed)
		case r.Method != http.MethodGet && r.Method != http.MethodHead:
			header.Set("Allow", allowedMethods)
			writeError(w, http.StatusMethodNotAllowed, codeMethodNotAllowed, "Only GET, HEAD, and OPTIONS are supported.")
		default:
			handler(w, r)
		}
		return
	}

	who, failure := s.authenticate(r, cred)
	if failure != nil {
		if failure.status == http.StatusServiceUnavailable {
			s.writeAuthUnavailable(w, failure.err)
			return
		}
		now := s.now()
		if locked, wait := s.limiter.lockedOut(peer, now); locked {
			s.writeTooManyRequests(w, wait)
			return
		}
		if !s.allowRequest(w, peerKey(peer)) {
			return
		}
		s.limiter.recordAuthFailure(peer, now)
		if failure.status == http.StatusUnauthorized && cred != credSession {
			header.Set("WWW-Authenticate", wwwAuthenticate)
		}
		if cred == credSession {
			clearSessionCookie(w)
		}
		writeError(w, failure.status, failure.code, failure.message)
		return
	}

	key := who.limitKey(peer)
	if !s.allowRequest(w, key) {
		return
	}
	if !known {
		writeError(w, http.StatusNotFound, codeNotFound, "Not found.")
		return
	}
	if path == streamPath {
		// Streams stay open, so they have their own limits instead of the
		// cap on requests in progress.
		handler(w, withStreamCaller(r, streamCaller{who: who, key: key, cred: cred}))
		return
	}
	if !s.limiter.acquire(key, s.now()) {
		s.writeTooManyRequests(w, time.Second)
		return
	}
	defer s.limiter.release(key)
	handler(w, r)
}

// route finds the handler for a path. A room's live status is the only
// route with a variable segment.
func (s *server) route(path string) (routeHandler, bool) {
	if handler, ok := s.routes[path]; ok {
		return handler, true
	}
	if strings.HasPrefix(path, statusClientPrefix) {
		return s.handleStatusClient, true
	}
	return nil, false
}

// allowRequest charges one request to key's bucket, writing a 429 response
// when the bucket is empty.
func (s *server) allowRequest(w http.ResponseWriter, key limitKey) bool {
	if ok, wait := s.limiter.allow(key, s.now()); !ok {
		s.writeTooManyRequests(w, wait)
		return false
	}
	return true
}

func (s *server) writeTooManyRequests(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
	writeError(w, http.StatusTooManyRequests, codeTooManyRequests, "Too many requests. Wait for the number of seconds in the Retry-After header, then try again.")
}

// setSecurityHeaders sets the headers every response carries. HSTS is sent
// only with a provided certificate: after a browser has seen it, a
// self-signed certificate's warning could no longer be clicked through.
func setSecurityHeaders(h http.Header, hsts bool) {
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	h.Set("X-Frame-Options", "DENY")
	if hsts {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
}

// applyCORS adds CORS response headers for exactly-allowed origins and
// reports whether the origin is allowed.
func (s *server) applyCORS(h http.Header, origin string) bool {
	if len(s.cfg.corsOrigins) > 0 {
		h.Add("Vary", "Origin")
	}
	allowed := false
	if origin != "" {
		_, allowed = s.cfg.corsOrigins[origin]
	}
	if !allowed {
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		return false
	}
	h.Set("Access-Control-Allow-Origin", origin)
	h.Set("Access-Control-Expose-Headers", "Retry-After, WWW-Authenticate")
	return true
}

func (s *server) handleOptions(w http.ResponseWriter, r *http.Request, origin string, corsAllowed bool) {
	h := w.Header()
	h.Set("Allow", allowedMethods)
	if origin == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !corsAllowed {
		writeError(w, http.StatusForbidden, codeForbidden, "This origin is not allowed. Add it to API_CORS_ORIGINS on the server.")
		return
	}
	if r.Header.Get("Access-Control-Request-Method") != "" {
		h.Set("Access-Control-Allow-Methods", allowedMethods)
		h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		h.Set("Access-Control-Max-Age", corsMaxAgeSecs)
	}
	w.WriteHeader(http.StatusNoContent)
}

// credential is the kind of credential a request carries. A bearer token
// takes precedence over a session cookie.
type credential uint8

const (
	credNone credential = iota
	credBearer
	credSession
)

func credentialOf(r *http.Request) credential {
	if len(r.Header.Values("Authorization")) > 0 {
		return credBearer
	}
	if _, ok := sessionCookie(r); ok {
		return credSession
	}
	return credNone
}

// addressAllowed applies API_ALLOWED_NET to bearer-token requests and
// DASHBOARD_ALLOWED_NET to the dashboard, sign-in and session requests
// (isDashboard covers the first two). Other requests (the
// OpenAPI document, the CA certificate, requests without credentials) are
// allowed from either list. It also returns the list names for logging.
func (s *server) addressAllowed(peer netip.Addr, isDashboard, isAPI bool, cred credential) (bool, string) {
	dashboard, dashboardName := s.cfg.dashboardNets, "DASHBOARD_ALLOWED_NET"
	if len(dashboard) == 0 {
		// Unset: sign-in is limited like the API, so enabling sign-in never
		// widens who can reach the server.
		dashboard, dashboardName = s.cfg.allowedNets, "API_ALLOWED_NET"
	}
	switch {
	case isDashboard || (isAPI && cred == credSession):
		return inNets(peer, dashboard, true), dashboardName
	case isAPI && cred == credBearer:
		return inNets(peer, s.cfg.allowedNets, true), "API_ALLOWED_NET"
	default:
		return inNets(peer, s.cfg.allowedNets, true) || inNets(peer, dashboard, true), "API_ALLOWED_NET and " + dashboardName
	}
}

func peerAddr(remoteAddr string) (netip.Addr, bool) {
	if addrPort, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return addrPort.Addr().Unmap().WithZone(""), true
	}
	if addr, err := netip.ParseAddr(remoteAddr); err == nil {
		return addr.Unmap().WithZone(""), true
	}
	return netip.Addr{}, false
}

// authFailure describes why a request could not be authenticated.
type authFailure struct {
	status  int
	code    string
	message string
	err     error // set for 503: the sign-in database could not be reached
}

// authenticate checks the bearer token or, without one, the session cookie.
// Only the SHA-256 digest of a presented token is looked up.
func (s *server) authenticate(r *http.Request, cred credential) (principal, *authFailure) {
	switch cred {
	case credBearer:
		values := r.Header.Values("Authorization")
		if len(values) > 1 {
			return principal{}, &authFailure{status: http.StatusUnauthorized, code: codeUnauthorized, message: "Send exactly one Authorization header."}
		}
		scheme, token, found := strings.Cut(values[0], " ")
		if !found || !strings.EqualFold(scheme, "Bearer") || token == "" || len(token) > maxTokenLength || !isTokenCharset(token) {
			return principal{}, &authFailure{status: http.StatusUnauthorized, code: codeUnauthorized, message: "Malformed Authorization header. Send: Authorization: Bearer <token>."}
		}
		p, ok, err := s.auth.token(r.Context(), token)
		switch {
		case err != nil:
			return principal{}, &authFailure{status: http.StatusServiceUnavailable, err: err}
		case !ok:
			return principal{}, &authFailure{status: http.StatusForbidden, code: codeForbidden, message: "The API token is not valid. Ask the server administrator for a token."}
		}
		return p, nil
	case credSession:
		cookie, _ := sessionCookie(r)
		p, ok, err := s.auth.session(r.Context(), cookie)
		switch {
		case err != nil:
			return principal{}, &authFailure{status: http.StatusServiceUnavailable, err: err}
		case !ok:
			return principal{}, &authFailure{status: http.StatusUnauthorized, code: codeUnauthorized, message: "Your session has ended. Sign in again."}
		}
		return p, nil
	default:
		return principal{}, &authFailure{status: http.StatusUnauthorized, code: codeUnauthorized, message: "Missing Authorization header. Send: Authorization: Bearer <token>."}
	}
}

func (s *server) authLog(format string, args ...any) { s.auth.logf(format, args...) }

func itoa(n int) string { return strconv.Itoa(n) }

// ---- Responses ----

// problem is an RFC 9457 problem details object. "type" is always
// about:blank, so "title" is the HTTP status text; "code" is an extension
// member with a stable, machine-readable error code, and "detail" explains
// the problem with a suggested fix without echoing request values.
type problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
	Code   string `json:"code"`
}

func newProblem(status int, code, detail string) problem {
	return problem{Type: "about:blank", Title: http.StatusText(status), Status: status, Detail: detail, Code: code}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeBody(w, status, problemContentType, newProblem(status, code, message))
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	writeBody(w, status, jsonContentType, body)
}

func writeBody(w http.ResponseWriter, status int, contentType string, body any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(body); err != nil {
		log.Printf("avsm-api: could not encode response: %v", err)
		buf.Reset()
		status = http.StatusInternalServerError
		contentType = problemContentType
		_ = json.NewEncoder(&buf).Encode(newProblem(status, codeInternal, "Internal server error."))
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// writeStoreError maps database failures to generic API errors. Details are
// logged server-side only; responses never echo database errors.
func (s *server) writeStoreError(w http.ResponseWriter, r *http.Request, route string, err error) {
	if r.Context().Err() != nil {
		// The client went away; nobody is listening for the response.
		return
	}
	var pgErr *pgconn.PgError
	isPG := errors.As(err, &pgErr)
	code := ""
	if isPG {
		code = pgErr.Code
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded), code == "57014", code == "55P03":
		// 57014 query_canceled (statement_timeout), 55P03 lock_not_available (lock_timeout).
		log.Printf("avsm-api: %s query timed out: %v", route, err)
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "The query took too long. Narrow the date range or filter by fewer rooms and try again.")
	case strings.HasPrefix(code, "08"), code == "53300", code == "57P01", code == "57P03",
		!isPG && isConnectionError(err):
		log.Printf("avsm-api: %s database unavailable: %v", route, err)
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "The database is temporarily unavailable. Try again shortly.")
	default:
		log.Printf("avsm-api: %s query failed: %v", route, err)
		writeError(w, http.StatusInternalServerError, codeInternal, "Internal server error.")
	}
}

func isConnectionError(err error) bool {
	var connectErr *pgconn.ConnectError
	return errors.As(err, &connectErr) || pgconn.SafeToRetry(err)
}

// throttledLogger prints at most one line per interval and reports how many
// lines were suppressed, so floods of denied requests cannot flood the logs.
type throttledLogger struct {
	mu         sync.Mutex
	every      time.Duration
	last       time.Time
	suppressed int
	logf       func(format string, args ...any)
}

func (t *throttledLogger) printf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if !t.last.IsZero() && now.Sub(t.last) < t.every {
		t.suppressed++
		return
	}
	if t.suppressed > 0 {
		format += " (%d similar messages suppressed)"
		args = append(args, t.suppressed)
	}
	t.last = now
	t.suppressed = 0
	t.logf(format, args...)
}
