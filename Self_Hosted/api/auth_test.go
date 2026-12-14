package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testUser     = "alice"
	testPassword = "correct horse battery staple"
)

// authHarness is a server with one user and a clock tests can move.
type authHarness struct {
	t     *testing.T
	s     *server
	store *fakeAuthStore
	mu    sync.Mutex
	clock time.Time
}

func newAuthHarness(t *testing.T, cfg config) *authHarness {
	t.Helper()
	store := newFakeAuthStore()
	store.addToken("test app", testToken)
	store.addUser(testUser, testPassword)
	h := &authHarness{t: t, store: store, clock: fixedNow}
	h.s = newTestServerWithAuth(cfg, &fakeStore{}, store)
	h.s.now = h.now
	return h
}

func (h *authHarness) now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.clock
}

func (h *authHarness) advance(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clock = h.clock.Add(d)
}

func withJSON(body string) reqOpt {
	return func(r *http.Request) {
		r.Body = io.NopCloser(strings.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Set("Content-Type", "application/json")
	}
}

func withCookie(value string) reqOpt {
	return func(r *http.Request) { r.Header.Add("Cookie", sessionCookieName+"="+value) }
}

func loginBody(user, password string) string {
	b, _ := json.Marshal(loginRequest{Username: user, Password: password})
	return string(b)
}

// login signs in and returns the session cookie value.
func (h *authHarness) login(opts ...reqOpt) string {
	h.t.Helper()
	rec := do(h.t, h.s, http.MethodPost, "/auth/login", append([]reqOpt{withJSON(loginBody(testUser, testPassword))}, opts...)...)
	if rec.Code != http.StatusOK {
		h.t.Fatalf("login status %d: %s", rec.Code, rec.Body.String())
	}
	cookie := sessionCookieFrom(h.t, rec)
	if cookie.Value == "" {
		h.t.Fatal("login set an empty session cookie")
	}
	return cookie.Value
}

func sessionCookieFrom(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	t.Fatalf("no %s cookie in %v", sessionCookieName, rec.Header().Values("Set-Cookie"))
	return nil
}

func TestLoginSetsHardenedSessionCookie(t *testing.T) {
	h := newAuthHarness(t, testConfig())
	rec := do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody("  ALICE ", testPassword)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	raw := rec.Header().Get("Set-Cookie")
	for _, attr := range []string{sessionCookieName + "=", "Path=/", "Max-Age=604800", "HttpOnly", "Secure", "SameSite=Strict"} {
		if !strings.Contains(raw, attr) {
			t.Fatalf("Set-Cookie %q lacks %s", raw, attr)
		}
	}
	if strings.Contains(strings.ToLower(raw), "domain=") {
		t.Fatalf("a __Host- cookie must not set Domain: %q", raw)
	}
	var body map[string]any
	mustJSON(t, rec, &body)
	if body["username"] != testUser || body["idle_timeout_seconds"] != float64(12*3600) ||
		body["expires_at"] != fixedNow.Add(7*24*time.Hour).UTC().Truncate(time.Microsecond).Format(apiTimeLayout) {
		t.Fatalf("body = %v", body)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" || rec.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatal("/auth responses must never be shared cross-origin")
	}
	if h.store.sessionCount() != 1 || !h.store.users[testUser].LastLoginAt.Valid {
		t.Fatal("session or sign-in time not stored")
	}
	value := sessionCookieFrom(t, rec).Value
	for digest := range h.store.sessions {
		if digest != sha256Sum(value) {
			t.Fatal("the store must hold the SHA-256 digest of the cookie value, never the value")
		}
	}
}

func TestSessionCookieAuthenticatesAPIRequests(t *testing.T) {
	h := newAuthHarness(t, testConfig())
	cookie := h.login()
	if rec := do(t, h.s, http.MethodGet, "/api/v1/info", withCookie(cookie)); rec.Code != http.StatusOK {
		t.Fatalf("info with session: %d %s", rec.Code, rec.Body.String())
	}
	rec := do(t, h.s, http.MethodGet, "/auth/session", withCookie(cookie))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"username":"alice"`) {
		t.Fatalf("session body = %s", rec.Body.String())
	}
	// Repeated requests within authCacheTTL do not query the store again.
	before := h.store.lookups
	for i := 0; i < 5; i++ {
		do(t, h.s, http.MethodGet, "/api/v1/info", withCookie(cookie))
	}
	if h.store.lookups != before {
		t.Fatalf("session looked up %d more times within the cache window", h.store.lookups-before)
	}
	// A bad session cookie gets 401 without a Bearer challenge and is cleared.
	rec = do(t, h.s, http.MethodGet, "/api/v1/info", withCookie(strings.Repeat("A", 43)))
	expectError(t, rec, http.StatusUnauthorized, codeUnauthorized)
	if rec.Header().Get("WWW-Authenticate") != "" || !strings.Contains(rec.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("headers = %v", rec.Header())
	}
	// A bearer token wins over a cookie.
	if rec := do(t, h.s, http.MethodGet, "/api/v1/info", withCookie("garbage"), withToken(testToken)); rec.Code != http.StatusOK {
		t.Fatalf("token with stray cookie: %d", rec.Code)
	}
}

func TestLoginFailuresAreIndistinguishable(t *testing.T) {
	h := newAuthHarness(t, testConfig())
	h.store.addUser("disabled.user", testPassword)
	h.store.users["disabled.user"].Disabled = true
	for name, body := range map[string]string{
		"wrong password":   loginBody(testUser, "not the password at all"),
		"unknown user":     loginBody("mallory", testPassword),
		"disabled user":    loginBody("disabled.user", testPassword),
		"invalid username": loginBody("bad name!", testPassword),
		"empty password":   loginBody(testUser, ""),
		"huge password":    loginBody(testUser, strings.Repeat("p", 3000)),
	} {
		rec := do(t, h.s, http.MethodPost, "/auth/login", withJSON(body), withRemote("192.0.2."+itoa(len(name))+":1"))
		detail := expectError(t, rec, http.StatusUnauthorized, codeInvalidCredentials)
		if detail.Message != "The username or password is incorrect." || rec.Header().Get("Set-Cookie") != "" {
			t.Fatalf("%s: %+v", name, detail)
		}
	}
	if h.store.sessionCount() != 0 {
		t.Fatal("a failed sign-in created a session")
	}
}

func TestLoginOutcomesAreLogged(t *testing.T) {
	h := newAuthHarness(t, testConfig())
	h.store.addUser("disabled.user", testPassword)
	h.store.users["disabled.user"].Disabled = true
	var lines []string
	h.s.auth.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	for i, c := range []struct{ body, want string }{
		{loginBody(testUser, "not the password at all"), `failed sign-in for "alice" (wrong password) from 192.0.2.10`},
		{loginBody("mallory", testPassword), `failed sign-in for unknown username "mallory" from 192.0.2.11`},
		{loginBody("disabled.user", testPassword), `failed sign-in for disabled user "disabled.user" from 192.0.2.12`},
		{loginBody(testUser, ""), `failed sign-in for "alice" (empty or too long password) from 192.0.2.13`},
		{loginBody("my secret pw!", testPassword), `failed sign-in with an invalid username from 192.0.2.14`},
		{loginBody(testUser, testPassword), `alice signed in from 192.0.2.15`},
	} {
		lines = nil
		do(t, h.s, http.MethodPost, "/auth/login", withJSON(c.body), withRemote("192.0.2."+itoa(10+i)+":1"))
		if len(lines) != 1 || !strings.HasSuffix(lines[0], c.want) {
			t.Fatalf("log = %q, want one line ending %q", lines, c.want)
		}
		if strings.Contains(lines[0], "secret") {
			t.Fatalf("an invalid username was logged: %q", lines[0])
		}
	}

	lines = nil
	do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody(testUser, testPassword)),
		withHeader("Origin", "http://avsm.example.edu:8443"), func(r *http.Request) { r.Host = "avsm.example.edu:8443" })
	if len(lines) != 2 || !strings.Contains(lines[1], "plain HTTP (http://avsm.example.edu:8443)") {
		t.Fatalf("no plain-HTTP warning: %q", lines)
	}
}

func TestInsecurePageOrigin(t *testing.T) {
	for origin, want := range map[string]bool{
		"http://avsm.example.edu:8443":  true,
		"http://10.0.0.5":               true,
		"HTTP://avsm.example.edu":       true,
		"https://avsm.example.edu:8443": false,
		"http://localhost:18081":        false,
		"http://app.localhost":          false,
		"http://127.0.0.1:8081":         false,
		"http://[::1]:8081":             false,
		"":                              false,
		"null":                          false,
	} {
		if got := insecurePageOrigin(origin); got != want {
			t.Errorf("insecurePageOrigin(%q) = %v, want %v", origin, got, want)
		}
	}
}

func TestAuthRequestValidation(t *testing.T) {
	h := newAuthHarness(t, testConfig())
	rec := do(t, h.s, http.MethodGet, "/auth/login")
	expectError(t, rec, http.StatusMethodNotAllowed, codeMethodNotAllowed)
	if rec.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("Allow = %q", rec.Header().Get("Allow"))
	}
	expectError(t, do(t, h.s, http.MethodGet, "/auth/nope"), http.StatusNotFound, codeNotFound)
	expectError(t, do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody(testUser, testPassword)), withHeader("Content-Type", "text/plain")), http.StatusBadRequest, codeBadRequest)
	expectError(t, do(t, h.s, http.MethodPost, "/auth/login", withJSON(`{"username":"alice"`)), http.StatusBadRequest, codeBadRequest)
	expectError(t, do(t, h.s, http.MethodPost, "/auth/login", withJSON(`{"username":"alice"} {}`)), http.StatusBadRequest, codeBadRequest)
	detail := expectError(t, do(t, h.s, http.MethodPost, "/auth/login", withJSON(`{"username":"`+strings.Repeat("a", 5000)+`"}`)), http.StatusBadRequest, codeBadRequest)
	if !strings.Contains(detail.Message, "too large") {
		t.Fatalf("detail = %q", detail.Message)
	}
	expectError(t, do(t, h.s, http.MethodGet, "/auth/session"), http.StatusUnauthorized, codeUnauthorized)
}

func TestAuthRejectsCrossSiteRequests(t *testing.T) {
	cfg := testConfig()
	cfg.trustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.5/32")}
	h := newAuthHarness(t, cfg)
	body := withJSON(loginBody(testUser, testPassword))
	for name, opts := range map[string][]reqOpt{
		"other origin":                       {withHeader("Origin", "https://evil.example.edu")},
		"cross-site fetch":                   {withHeader("Sec-Fetch-Site", "cross-site")},
		"same-site subdomain":                {withHeader("Sec-Fetch-Site", "same-site"), withHeader("Origin", "https://viz.example.com")},
		"null origin":                        {withHeader("Origin", "null")},
		"forwarded host from untrusted peer": {withHeader("Origin", "https://avsm.example.edu"), withHeader("X-Forwarded-Host", "avsm.example.edu")},
	} {
		rec := do(t, h.s, http.MethodPost, "/auth/login", append([]reqOpt{body}, opts...)...)
		if rec.Code != http.StatusForbidden || h.store.sessionCount() != 0 {
			t.Fatalf("%s: status %d, %d sessions", name, rec.Code, h.store.sessionCount())
		}
		expectError(t, rec, http.StatusForbidden, codeForbidden)
	}
	// httptest requests use Host example.com.
	h.login(withHeader("Origin", "http://example.com"), withHeader("Sec-Fetch-Site", "same-origin"))
	// Behind a trusted proxy the forwarded host is the one the browser used.
	h.login(withRemote("10.0.0.5:1"), withHeader("X-Forwarded-For", "192.0.2.50"),
		withHeader("X-Forwarded-Host", "avsm.example.edu"), withHeader("Origin", "https://avsm.example.edu"))
}

func TestUsernameLockout(t *testing.T) {
	h := newAuthHarness(t, testConfig())
	for i := 0; i < userFailureLimit; i++ {
		// Different addresses, so only the username lockout applies.
		rec := do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody(testUser, "wrong password "+itoa(i))), withRemote("198.51.100."+itoa(i+1)+":1"))
		expectError(t, rec, http.StatusUnauthorized, codeInvalidCredentials)
	}
	rec := do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody(testUser, testPassword)), withRemote("203.0.113.9:1"))
	expectError(t, rec, http.StatusTooManyRequests, codeTooManyRequests)
	if rec.Header().Get("Retry-After") != itoa(int(userLockoutDuration/time.Second)) {
		t.Fatalf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}
	// Unknown usernames lock the same way, so lockouts do not reveal accounts.
	for i := 0; i <= userFailureLimit; i++ {
		rec = do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody("nobody", "wrong password")), withRemote("198.51.100."+itoa(50+i)+":1"))
	}
	expectError(t, rec, http.StatusTooManyRequests, codeTooManyRequests)

	h.advance(userLockoutDuration + time.Second)
	h.login(withRemote("203.0.113.9:1"))
}

func TestAddressLockoutCoversSignIn(t *testing.T) {
	h := newAuthHarness(t, testConfig())
	for i := 0; i < authFailureLimit; i++ {
		do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody("user"+itoa(i), "wrong password here")))
	}
	rec := do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody(testUser, testPassword)))
	expectError(t, rec, http.StatusTooManyRequests, codeTooManyRequests)
	// Another address is unaffected.
	h.login(withRemote("192.0.2.200:1"))
}

func TestLogoutEndsTheSession(t *testing.T) {
	h := newAuthHarness(t, testConfig())
	cookie := h.login()
	rec := do(t, h.s, http.MethodPost, "/auth/logout", withJSON("{}"), withCookie(cookie))
	if rec.Code != http.StatusNoContent || !strings.Contains(rec.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("logout status %d, Set-Cookie %q", rec.Code, rec.Header().Get("Set-Cookie"))
	}
	if h.store.sessionCount() != 0 {
		t.Fatal("logout left the session in the store")
	}
	expectError(t, do(t, h.s, http.MethodGet, "/api/v1/info", withCookie(cookie)), http.StatusUnauthorized, codeUnauthorized)
	// Logging out without a session still clears the cookie.
	if rec := do(t, h.s, http.MethodPost, "/auth/logout", withJSON("{}")); rec.Code != http.StatusNoContent {
		t.Fatalf("logout without session: %d", rec.Code)
	}
}

func TestSessionTimeouts(t *testing.T) {
	cfg := testConfig()
	cfg.sessionIdle = time.Hour
	cfg.sessionMaxAge = 3 * time.Hour
	h := newAuthHarness(t, cfg)

	idle := h.login()
	h.advance(time.Hour + time.Minute)
	expectError(t, do(t, h.s, http.MethodGet, "/api/v1/info", withCookie(idle)), http.StatusUnauthorized, codeUnauthorized)

	active := h.login()
	for i := 0; i < 5; i++ {
		h.advance(40 * time.Minute)
		if rec := do(t, h.s, http.MethodGet, "/api/v1/info", withCookie(active)); i < 4 && rec.Code != http.StatusOK {
			t.Fatalf("active session refused after %d minutes: %d", (i+1)*40, rec.Code)
		} else if i == 4 {
			// 200 minutes: past the 3-hour absolute limit even though active.
			expectError(t, rec, http.StatusUnauthorized, codeUnauthorized)
		}
	}
}

func TestDisabledUserAndRevokedTokenStopWithinCacheWindow(t *testing.T) {
	h := newAuthHarness(t, testConfig())
	cookie := h.login()
	if rec := do(t, h.s, http.MethodGet, "/api/v1/info", withToken(testToken)); rec.Code != http.StatusOK {
		t.Fatalf("token: %d", rec.Code)
	}
	// The CLI changes the database directly; the server notices within authCacheTTL.
	if _, _, err := h.store.SetDisabled(t.Context(), testUser, true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.RevokeToken(t.Context(), "test app"); err != nil {
		t.Fatal(err)
	}
	h.advance(authCacheTTL)
	expectError(t, do(t, h.s, http.MethodGet, "/api/v1/info", withCookie(cookie)), http.StatusUnauthorized, codeUnauthorized)
	expectError(t, do(t, h.s, http.MethodGet, "/api/v1/info", withToken(testToken)), http.StatusForbidden, codeForbidden)
	expectError(t, do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody(testUser, testPassword))), http.StatusUnauthorized, codeInvalidCredentials)
}

func TestAuthDatabaseOutageIsNotAnAuthFailure(t *testing.T) {
	h := newAuthHarness(t, testConfig())
	h.store.err = errors.New("connection refused")
	for i := 0; i < authFailureLimit+2; i++ {
		rec := do(t, h.s, http.MethodGet, "/api/v1/info", withToken(testToken))
		expectError(t, rec, http.StatusServiceUnavailable, codeUnavailable)
	}
	expectError(t, do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody(testUser, testPassword))), http.StatusServiceUnavailable, codeUnavailable)
	if rec := do(t, h.s, http.MethodGet, "/health"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("health with the sign-in database down: %d", rec.Code)
	}
	h.store.err = nil
	if rec := do(t, h.s, http.MethodGet, "/api/v1/info", withToken(testToken)); rec.Code != http.StatusOK {
		t.Fatalf("outage counted toward the lockout: %d", rec.Code)
	}
}

func TestPasswordChange(t *testing.T) {
	h := newAuthHarness(t, testConfig())
	current := h.login()
	other := h.login(withRemote("192.0.2.77:1"))
	change := func(body string) *httptest.ResponseRecorder {
		return do(t, h.s, http.MethodPost, "/auth/password", withJSON(body), withCookie(current))
	}
	expectError(t, do(t, h.s, http.MethodPost, "/auth/password", withJSON(`{}`)), http.StatusUnauthorized, codeUnauthorized)
	expectError(t, change(`{"current_password":"wrong password!!","new_password":"a brand new passphrase"}`), http.StatusForbidden, codeInvalidCredentials)
	detail := expectError(t, change(`{"current_password":"`+testPassword+`","new_password":"short"}`), http.StatusBadRequest, codeBadRequest)
	if !strings.Contains(detail.Message, "at least 12 characters") {
		t.Fatalf("detail = %q", detail.Message)
	}
	expectError(t, change(`{"current_password":"`+testPassword+`","new_password":"`+testPassword+`"}`), http.StatusBadRequest, codeBadRequest)

	if rec := change(`{"current_password":"` + testPassword + `","new_password":"a brand new passphrase"}`); rec.Code != http.StatusNoContent {
		t.Fatalf("change status %d: %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, h.s, http.MethodGet, "/api/v1/info", withCookie(current)); rec.Code != http.StatusOK {
		t.Fatal("the session that changed the password was signed out")
	}
	expectError(t, do(t, h.s, http.MethodGet, "/api/v1/info", withCookie(other)), http.StatusUnauthorized, codeUnauthorized)
	expectError(t, do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody(testUser, testPassword)), withRemote("192.0.2.88:1")), http.StatusUnauthorized, codeInvalidCredentials)
	if rec := do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody(testUser, "a brand new passphrase")), withRemote("192.0.2.89:1")); rec.Code != http.StatusOK {
		t.Fatalf("new password refused: %d", rec.Code)
	}
}

func TestDashboardAndAPIAllowLists(t *testing.T) {
	cfg := testConfig()
	cfg.allowedNets = []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16")}
	cfg.dashboardNets = []netip.Prefix{netip.MustParsePrefix("10.30.0.0/16")}
	h := newAuthHarness(t, cfg)

	cookie := h.login(withRemote("10.30.1.1:1"))
	expectError(t, do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody(testUser, testPassword)), withRemote("10.20.1.1:1")), http.StatusForbidden, codeForbidden)
	if rec := do(t, h.s, http.MethodGet, "/api/v1/info", withCookie(cookie), withRemote("10.30.1.1:1")); rec.Code != http.StatusOK {
		t.Fatalf("session from dashboard network: %d", rec.Code)
	}
	expectError(t, do(t, h.s, http.MethodGet, "/api/v1/info", withCookie(cookie), withRemote("10.20.1.1:1")), http.StatusForbidden, codeForbidden)
	if rec := do(t, h.s, http.MethodGet, "/api/v1/info", withToken(testToken), withRemote("10.20.1.1:1")); rec.Code != http.StatusOK {
		t.Fatalf("token from API network: %d", rec.Code)
	}
	expectError(t, do(t, h.s, http.MethodGet, "/api/v1/info", withToken(testToken), withRemote("10.30.1.1:1")), http.StatusForbidden, codeForbidden)
	// Requests without credentials are allowed from either list.
	for _, remote := range []string{"10.20.1.1:1", "10.30.1.1:1"} {
		if rec := do(t, h.s, http.MethodGet, "/openapi.yaml", withRemote(remote)); rec.Code != http.StatusOK {
			t.Fatalf("openapi from %s: %d", remote, rec.Code)
		}
	}
	expectError(t, do(t, h.s, http.MethodGet, "/openapi.yaml", withRemote("192.0.2.1:1")), http.StatusForbidden, codeForbidden)

	// Without DASHBOARD_ALLOWED_NET, sign-in follows API_ALLOWED_NET.
	cfg.dashboardNets = nil
	h = newAuthHarness(t, cfg)
	h.login(withRemote("10.20.1.1:1"))
	expectError(t, do(t, h.s, http.MethodPost, "/auth/login", withJSON(loginBody(testUser, testPassword)), withRemote("10.30.1.1:1")), http.StatusForbidden, codeForbidden)
}

func TestTrustedProxyForwardedFor(t *testing.T) {
	cfg := testConfig()
	cfg.trustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/29")}
	cfg.allowedNets = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	s := newTestServer(cfg, &fakeStore{})
	r := func(remote string, xff ...string) (netip.Addr, bool) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = remote
		for _, v := range xff {
			req.Header.Add("X-Forwarded-For", v)
		}
		return s.clientAddr(req)
	}
	cases := []struct {
		remote string
		xff    []string
		want   string
	}{
		{"10.0.0.2:4000", []string{"192.0.2.7"}, "192.0.2.7"},
		{"10.0.0.2:4000", []string{"192.0.2.7:51234"}, "192.0.2.7"},                // IIS ARR adds the port
		{"10.0.0.2:4000", []string{"[2001:db8::7]:443"}, "2001:db8::7"},            // bracketed IPv6 with port
		{"10.0.0.2:4000", []string{"6.6.6.6, 192.0.2.7"}, "192.0.2.7"},             // client-supplied left entry ignored
		{"10.0.0.2:4000", []string{"6.6.6.6", "192.0.2.7, 10.0.0.3"}, "192.0.2.7"}, // chained trusted proxies
		{"10.0.0.2:4000", nil, "10.0.0.2"},                                         // the proxy's own probe
		{"198.51.100.4:4000", []string{"192.0.2.7"}, "198.51.100.4"},               // untrusted peer: header ignored
	}
	for _, tc := range cases {
		got, ok := r(tc.remote, tc.xff...)
		if !ok || got.String() != tc.want {
			t.Fatalf("clientAddr(%s, %v) = %v, %v; want %s", tc.remote, tc.xff, got, ok, tc.want)
		}
	}
	if _, ok := r("10.0.0.2:4000", "not-an-address"); ok {
		t.Fatal("malformed X-Forwarded-For accepted")
	}
	if _, ok := r("10.0.0.2:4000", strings.Repeat("192.0.2.1,", maxForwardedHops)+"192.0.2.2"); ok {
		t.Fatal("too many hops accepted")
	}
	// End to end: the allow-list sees the forwarded client.
	if rec := do(t, s, http.MethodGet, "/api/v1/info", withToken(testToken), withRemote("10.0.0.2:4000"), withHeader("X-Forwarded-For", "192.0.2.9")); rec.Code != http.StatusOK {
		t.Fatalf("forwarded allowed client: %d", rec.Code)
	}
	expectError(t, do(t, s, http.MethodGet, "/api/v1/info", withToken(testToken), withRemote("10.0.0.2:4000"), withHeader("X-Forwarded-For", "192.0.2.9, 203.0.113.5")), http.StatusForbidden, codeForbidden)
}

func TestSessionPurgeLoop(t *testing.T) {
	h := newAuthHarness(t, testConfig())
	h.login()
	h.advance(8 * 24 * time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.s.auth.run(ctx); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for h.store.sessionCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if h.store.sessionCount() != 0 {
		t.Fatal("expired session not purged")
	}
}

func sha256Sum(s string) [32]byte { return sha256.Sum256([]byte(s)) }
