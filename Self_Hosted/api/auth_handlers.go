package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	authPathPrefix  = "/auth/"
	maxAuthBodySize = 4 << 10
	// codeInvalidCredentials is returned for a wrong username or password.
	codeInvalidCredentials = "invalid_credentials"
)

// authHandler serves a /auth route; peer is the resolved client address.
type authHandler func(w http.ResponseWriter, r *http.Request, peer netip.Addr)

type authRoute struct {
	handler authHandler
	methods string // value of the Allow header
}

// sessionInfo is the body of a successful sign-in and of GET /auth/session.
type sessionInfo struct {
	Username           string  `json:"username"`
	ExpiresAt          apiTime `json:"expires_at"`
	IdleTimeoutSeconds int64   `json:"idle_timeout_seconds"`
}

func (s *server) sessionInfo(p principal) sessionInfo {
	return sessionInfo{Username: p.name, ExpiresAt: newAPITime(p.expiresAt), IdleTimeoutSeconds: int64(s.cfg.sessionIdle / time.Second)}
}

// serveAuth handles /auth/*. These routes are for the dashboard in a browser:
// no CORS, state changes only by same-origin POST with a JSON body.
func (s *server) serveAuth(w http.ResponseWriter, r *http.Request, peer netip.Addr) {
	if !s.allowRequest(w, peerKey(peer)) {
		return
	}
	route, known := s.authRoutes[r.URL.Path]
	if !known {
		writeError(w, http.StatusNotFound, codeNotFound, "Not found.")
		return
	}
	if !strings.Contains(route.methods, r.Method) {
		w.Header().Set("Allow", route.methods)
		writeError(w, http.StatusMethodNotAllowed, codeMethodNotAllowed, "Use "+route.methods+" for this path.")
		return
	}
	if r.Method == http.MethodPost {
		if !s.sameOrigin(r) {
			s.denyLog.printf("avsm-api: rejected cross-site %s %s from %s", r.Method, r.URL.Path, peer)
			writeError(w, http.StatusForbidden, codeForbidden, "Sign-in requests must come from a page served by this server.")
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			writeError(w, http.StatusBadRequest, codeBadRequest, "Send the request body as JSON with Content-Type: application/json.")
			return
		}
	}
	route.handler(w, r, peer)
}

// sameOrigin rejects browser requests sent by another site. Requests without
// Origin or Sec-Fetch-Site headers (scripts, curl) are not browser
// cross-site requests and pass.
func (s *server) sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, s.requestHost(r))
}

// readJSONBody decodes one JSON object of at most maxAuthBodySize bytes.
func readJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	body := http.MaxBytesReader(w, r.Body, maxAuthBodySize)
	dec := json.NewDecoder(body)
	err := dec.Decode(dst)
	if err == nil {
		if _, extra := dec.Token(); extra != io.EOF {
			err = errors.New("trailing data")
		}
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusBadRequest, codeBadRequest, "The request body is too large.")
		} else {
			writeError(w, http.StatusBadRequest, codeBadRequest, "The request body must be one JSON object.")
		}
		return false
	}
	return true
}

func (s *server) writeAuthUnavailable(w http.ResponseWriter, err error) {
	s.denyLog.printf("avsm-api: sign-in database unavailable: %v", err)
	writeError(w, http.StatusServiceUnavailable, codeUnavailable, "Sign-in is temporarily unavailable. Try again shortly.")
}

// requireSession authenticates the session cookie for /auth routes. On
// failure it writes the response and clears a stale cookie.
func (s *server) requireSession(w http.ResponseWriter, r *http.Request) (principal, bool) {
	cookie, present := sessionCookie(r)
	if !present {
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "You are not signed in.")
		return principal{}, false
	}
	p, ok, err := s.auth.session(r.Context(), cookie)
	if err != nil {
		s.writeAuthUnavailable(w, err)
		return principal{}, false
	}
	if !ok {
		clearSessionCookie(w)
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "Your session has ended. Sign in again.")
		return principal{}, false
	}
	return p, true
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// handleLogin signs a user in and sets the session cookie. Every failure
// gives the same answer, takes about the same time, and counts toward both
// the address lockout and the username lockout.
func (s *server) handleLogin(w http.ResponseWriter, r *http.Request, peer netip.Addr) {
	now := s.now()
	if locked, wait := s.limiter.lockedOut(peer, now); locked {
		s.writeTooManyRequests(w, wait)
		return
	}
	var body loginRequest
	if !readJSONBody(w, r, &body) {
		return
	}
	username, nameErr := normalizeUsername(body.Username)
	validName := nameErr == nil
	if validName {
		if locked, wait := s.auth.users.locked(username, now); locked {
			w.Header().Set("Retry-After", itoa(retryAfterSeconds(wait)))
			writeError(w, http.StatusTooManyRequests, codeTooManyRequests,
				"Too many failed sign-ins for this username. Wait for the number of seconds in the Retry-After header, then try again.")
			return
		}
	}

	var user userRecord
	var found bool
	if validName {
		var err error
		if user, found, err = s.auth.store.UserByName(r.Context(), username); err != nil {
			s.writeAuthUnavailable(w, err)
			return
		}
	}
	usable := found && !user.Disabled && body.Password != "" && len(body.Password) <= maxPasswordLength
	hash := dummyPasswordHash()
	if usable {
		hash = user.PasswordHash
	}
	password := body.Password
	if len(password) > maxPasswordLength {
		password = password[:maxPasswordLength]
	}
	var match, rehash bool
	if err := withHashSlot(r.Context(), func() { match, rehash = verifyPassword(password, hash) }); err != nil {
		return // the client went away
	}
	if !usable || !match {
		s.limiter.recordAuthFailure(peer, now)
		if validName {
			s.auth.users.recordFailure(username, now)
		}
		// The response never says which part was wrong; the log does, for
		// the administrator. Each address is locked out after a few
		// failures, so these lines cannot flood the log.
		s.authLog("avsm-api: failed sign-in %s from %s", loginFailureReason(validName, username, found, user.Disabled, usable), peer)
		writeError(w, http.StatusUnauthorized, codeInvalidCredentials, "The username or password is incorrect.")
		return
	}
	s.auth.users.reset(username)

	newHash := ""
	if rehash {
		_ = withHashSlot(r.Context(), func() { newHash, _ = hashPassword(password) })
	}
	if err := s.auth.store.RecordLogin(r.Context(), user.ID, now, newHash); err != nil {
		s.writeAuthUnavailable(w, err)
		return
	}
	id, digest, err := newSessionID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, codeInternal, "Internal server error.")
		return
	}
	expires := now.Add(s.cfg.sessionMaxAge)
	if err := s.auth.store.CreateSession(r.Context(), digest, user.ID, now, expires); err != nil {
		s.writeAuthUnavailable(w, err)
		return
	}
	s.authLog("avsm-api: %s signed in from %s", user.Username, peer)
	if insecurePageOrigin(r.Header.Get("Origin")) {
		s.authLog("avsm-api: %s signed in from a page loaded over plain HTTP (%s); browsers keep the session cookie only on HTTPS pages, so the dashboard will return to sign-in. Open it with an https:// address",
			user.Username, r.Header.Get("Origin"))
	}
	setSessionCookie(w, id, s.cfg.sessionMaxAge)
	writeJSON(w, http.StatusOK, s.sessionInfo(principal{name: user.Username, expiresAt: expires}))
}

// loginFailureReason describes a failed sign-in for the server log. A name
// that is not a valid username is not echoed: it may be a mistyped password.
func loginFailureReason(validName bool, username string, found, disabled, usable bool) string {
	switch {
	case !validName:
		return "with an invalid username"
	case !found:
		return fmt.Sprintf("for unknown username %q", username)
	case disabled:
		return fmt.Sprintf("for disabled user %q", username)
	case !usable:
		return fmt.Sprintf("for %q (empty or too long password)", username)
	default:
		return fmt.Sprintf("for %q (wrong password)", username)
	}
}

// insecurePageOrigin reports whether a browser request came from a page
// loaded over plain HTTP from a host other than localhost. Browsers discard
// the session cookie there, because it requires Secure.
func insecurePageOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil && addr.IsLoopback() {
		return false
	}
	return true
}

// handleLogout ends the current session, if any, and clears the cookie.
func (s *server) handleLogout(w http.ResponseWriter, r *http.Request, _ netip.Addr) {
	clearSessionCookie(w)
	if cookie, present := sessionCookie(r); present && isSessionID(cookie) {
		p, ok, err := s.auth.session(r.Context(), cookie)
		if err != nil {
			s.writeAuthUnavailable(w, err)
			return
		}
		if ok {
			if err := s.auth.store.DeleteSession(r.Context(), p.session); err != nil {
				s.writeAuthUnavailable(w, err)
				return
			}
			s.auth.forgetSession(p.session)
			s.authLog("avsm-api: %s signed out", p.name)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSession reports the signed-in user, so the dashboard can tell whether
// to show the sign-in page.
func (s *server) handleSession(w http.ResponseWriter, r *http.Request, _ netip.Addr) {
	p, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.sessionInfo(p))
}

type passwordChangeRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// handlePasswordChange lets a signed-in user change their own password. It
// ends the user's other sessions; the current one stays signed in.
func (s *server) handlePasswordChange(w http.ResponseWriter, r *http.Request, peer netip.Addr) {
	p, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	now := s.now()
	if locked, wait := s.auth.users.locked(p.name, now); locked {
		w.Header().Set("Retry-After", itoa(retryAfterSeconds(wait)))
		writeError(w, http.StatusTooManyRequests, codeTooManyRequests,
			"Too many wrong passwords for this username. Wait for the number of seconds in the Retry-After header, then try again.")
		return
	}
	var body passwordChangeRequest
	if !readJSONBody(w, r, &body) {
		return
	}
	user, found, err := s.auth.store.UserByName(r.Context(), p.name)
	if err != nil {
		s.writeAuthUnavailable(w, err)
		return
	}
	if !found || user.Disabled {
		clearSessionCookie(w)
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "Your session has ended. Sign in again.")
		return
	}
	current := body.CurrentPassword
	if len(current) > maxPasswordLength {
		current = current[:maxPasswordLength]
	}
	var match bool
	if err := withHashSlot(r.Context(), func() { match, _ = verifyPassword(current, user.PasswordHash) }); err != nil {
		return
	}
	if !match {
		s.limiter.recordAuthFailure(peer, now)
		s.auth.users.recordFailure(p.name, now)
		writeError(w, http.StatusForbidden, codeInvalidCredentials, "The current password is incorrect.")
		return
	}
	if err := validateNewPassword(body.NewPassword, user.Username); err != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, capitalize(err.Error())+".")
		return
	}
	if body.NewPassword == body.CurrentPassword {
		writeError(w, http.StatusBadRequest, codeBadRequest, "The new password must be different from the current password.")
		return
	}
	var hash string
	var hashErr error
	if err := withHashSlot(r.Context(), func() { hash, hashErr = hashPassword(body.NewPassword) }); err != nil {
		return
	}
	if hashErr != nil {
		writeError(w, http.StatusInternalServerError, codeInternal, "Internal server error.")
		return
	}
	keep := p.session
	if _, err := s.auth.store.SetPassword(r.Context(), user.ID, hash, &keep); err != nil {
		s.writeAuthUnavailable(w, err)
		return
	}
	s.auth.forgetUserSessions(user.ID, keep)
	s.authLog("avsm-api: %s changed their password; their other sessions were ended", user.Username)
	w.WriteHeader(http.StatusNoContent)
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
