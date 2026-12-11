package main

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	// sessionCookieName uses the __Host- prefix, so browsers accept the
	// cookie only with Secure, Path=/ and no Domain: another host or path
	// cannot set or overwrite it.
	sessionCookieName = "__Host-avsm_session"

	// authCacheTTL bounds how long a revoked token, a disabled user, or a
	// session ended by the CLI keeps working on a server that already saw it.
	authCacheTTL        = 30 * time.Second
	maxAuthCacheEntries = 4096

	sessionPurgeInterval = time.Hour

	// Per-username sign-in lockout, on top of the per-address lockout in
	// limiter. Unknown usernames are tracked too, so a lockout does not
	// reveal whether an account exists.
	userFailureLimit    = 5
	userFailureWindow   = 15 * time.Minute
	userLockoutDuration = 15 * time.Minute
	maxTrackedUsernames = 10_000

	maxForwardedHops = 32
)

type principalKind uint8

const (
	principalToken principalKind = iota + 1
	principalSession
)

// principal is who a request is authenticated as.
type principal struct {
	kind      principalKind
	id        int64  // API token ID or user ID
	name      string // token name or username
	session   [sha256.Size]byte
	expiresAt time.Time // sessions only
}

// limitKey returns the rate-limit bucket for this principal at addr.
func (p principal) limitKey(addr netip.Addr) limitKey {
	if p.kind == principalToken {
		return principalKey(addr, "t", p.id)
	}
	return principalKey(addr, "u", p.id)
}

// ttlCache keeps positive lookups for authCacheTTL, keyed by SHA-256 digest.
type ttlCache[V any] struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]ttlEntry[V]
}

type ttlEntry[V any] struct {
	value   V
	expires time.Time
}

func newTTLCache[V any]() *ttlCache[V] {
	return &ttlCache[V]{entries: make(map[[sha256.Size]byte]ttlEntry[V])}
}

func (c *ttlCache[V]) get(key [sha256.Size]byte, now time.Time) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || !now.Before(entry.expires) {
		delete(c.entries, key)
		var zero V
		return zero, false
	}
	return entry.value, true
}

func (c *ttlCache[V]) put(key [sha256.Size]byte, value V, expires time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= maxAuthCacheEntries {
		// Rare: dropping the cache only costs one database lookup per entry.
		clear(c.entries)
	}
	c.entries[key] = ttlEntry[V]{value: value, expires: expires}
}

func (c *ttlCache[V]) remove(key [sha256.Size]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

func (c *ttlCache[V]) removeIf(match func(key [sha256.Size]byte, value V) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, entry := range c.entries {
		if match(key, entry.value) {
			delete(c.entries, key)
		}
	}
}

// authenticator verifies API tokens and dashboard sessions.
type authenticator struct {
	store    authStore
	now      func() time.Time
	idle     time.Duration
	maxAge   time.Duration
	tokens   *ttlCache[apiTokenInfo]
	sessions *ttlCache[sessionRecord]
	users    *usernameLimiter
	logf     func(format string, args ...any)
}

func newAuthenticator(cfg config, store authStore, now func() time.Time, logf func(string, ...any)) *authenticator {
	return &authenticator{
		store:    store,
		now:      now,
		idle:     cfg.sessionIdle,
		maxAge:   cfg.sessionMaxAge,
		tokens:   newTTLCache[apiTokenInfo](),
		sessions: newTTLCache[sessionRecord](),
		users:    newUsernameLimiter(logf),
		logf:     logf,
	}
}

// token looks up a bearer token. Only its SHA-256 digest is compared, so the
// lookup time reveals nothing useful about stored tokens.
func (a *authenticator) token(ctx context.Context, raw string) (principal, bool, error) {
	digest := sha256.Sum256([]byte(raw))
	now := a.now()
	info, ok := a.tokens.get(digest, now)
	if !ok {
		var err error
		info, ok, err = a.store.UseToken(ctx, digest, now)
		if err != nil || !ok {
			return principal{}, false, err
		}
		a.tokens.put(digest, info, now.Add(authCacheTTL))
	}
	return principal{kind: principalToken, id: info.ID, name: info.Name}, true, nil
}

// session looks up a session cookie value. A session ends at its absolute
// expiry, after the idle timeout, or when its user is disabled.
func (a *authenticator) session(ctx context.Context, cookie string) (principal, bool, error) {
	if !isSessionID(cookie) {
		return principal{}, false, nil
	}
	digest := sha256.Sum256([]byte(cookie))
	now := a.now()
	record, ok := a.sessions.get(digest, now)
	if !ok || !now.Before(record.ExpiresAt) {
		var err error
		record, ok, err = a.store.UseSession(ctx, digest, now, now.Add(-a.idle))
		if err != nil || !ok {
			return principal{}, false, err
		}
		cacheUntil := now.Add(authCacheTTL)
		if record.ExpiresAt.Before(cacheUntil) {
			cacheUntil = record.ExpiresAt
		}
		a.sessions.put(digest, record, cacheUntil)
	}
	return principal{kind: principalSession, id: record.UserID, name: record.Username, session: digest, expiresAt: record.ExpiresAt}, true, nil
}

// forgetSession drops a session from the cache after logout.
func (a *authenticator) forgetSession(digest [sha256.Size]byte) { a.sessions.remove(digest) }

// forgetUserSessions drops every cached session of userID except keep.
func (a *authenticator) forgetUserSessions(userID int64, keep [sha256.Size]byte) {
	a.sessions.removeIf(func(key [sha256.Size]byte, r sessionRecord) bool { return r.UserID == userID && key != keep })
}

// run deletes expired and idle sessions every hour until ctx ends.
func (a *authenticator) run(ctx context.Context) {
	ticker := time.NewTicker(sessionPurgeInterval)
	defer ticker.Stop()
	for {
		now := a.now()
		if n, err := a.store.PurgeSessions(ctx, now, now.Add(-a.idle)); err != nil {
			if ctx.Err() == nil {
				a.logf("avsm-api: could not delete expired sessions: %v", err)
			}
		} else if n > 0 {
			a.logf("avsm-api: deleted %d expired sessions", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// usernameLimiter locks a username after userFailureLimit failed sign-ins
// within userFailureWindow. The map is bounded; locked entries are kept in
// preference to others.
type usernameLimiter struct {
	mu      sync.Mutex
	entries map[string]*userFailures
	max     int
	logf    func(format string, args ...any)
}

type userFailures struct {
	times       []time.Time
	lockedUntil time.Time
}

func newUsernameLimiter(logf func(string, ...any)) *usernameLimiter {
	return &usernameLimiter{entries: make(map[string]*userFailures), max: maxTrackedUsernames, logf: logf}
}

func (l *usernameLimiter) locked(username string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[username]
	if !ok || !now.Before(entry.lockedUntil) {
		return false, 0
	}
	return true, entry.lockedUntil.Sub(now)
}

func (l *usernameLimiter) recordFailure(username string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[username]
	if !ok {
		if len(l.entries) >= l.max {
			l.evictLocked(now)
		}
		entry = &userFailures{}
		l.entries[username] = entry
	}
	recent := entry.times[:0]
	for _, t := range entry.times {
		if now.Sub(t) < userFailureWindow {
			recent = append(recent, t)
		}
	}
	entry.times = append(recent, now)
	if len(entry.times) >= userFailureLimit {
		entry.lockedUntil = now.Add(userLockoutDuration)
		entry.times = nil
		l.logf("avsm-api: sign-in for username %q locked for %s after %d failed attempts within %s",
			username, userLockoutDuration, userFailureLimit, userFailureWindow)
	}
}

func (l *usernameLimiter) reset(username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, username)
}

// evictLocked frees room: first stale entries, then any entry that is not
// locked, and only then a locked one.
func (l *usernameLimiter) evictLocked(now time.Time) {
	for name, entry := range l.entries {
		stale := now.After(entry.lockedUntil) && (len(entry.times) == 0 || now.Sub(entry.times[len(entry.times)-1]) >= userFailureWindow)
		if stale {
			delete(l.entries, name)
		}
	}
	if len(l.entries) < l.max {
		return
	}
	var fallback string
	for name, entry := range l.entries {
		if now.After(entry.lockedUntil) {
			delete(l.entries, name)
			return
		}
		fallback = name
	}
	delete(l.entries, fallback)
}

// ---- Client address ----

// clientAddr returns the address used for allow-lists and rate limits. When
// the connection comes from TRUSTED_PROXY_NET, it is the rightmost
// X-Forwarded-For entry that is not itself a trusted proxy: entries to the
// left of it are supplied by the client and cannot be trusted.
func (s *server) clientAddr(r *http.Request) (netip.Addr, bool) {
	peer, ok := peerAddr(r.RemoteAddr)
	if !ok || !inNets(peer, s.cfg.trustedProxies, false) {
		return peer, ok
	}
	values := r.Header.Values("X-Forwarded-For")
	if len(values) == 0 {
		return peer, true
	}
	hops := strings.Split(strings.Join(values, ","), ",")
	if len(hops) > maxForwardedHops {
		return netip.Addr{}, false
	}
	client := peer
	for i := len(hops) - 1; i >= 0; i-- {
		addr, ok := peerAddr(strings.Trim(strings.TrimSpace(hops[i]), "[]"))
		if !ok {
			addr, ok = peerAddr(strings.TrimSpace(hops[i]))
		}
		if !ok {
			return netip.Addr{}, false
		}
		client = addr
		if !inNets(addr, s.cfg.trustedProxies, false) {
			return addr, true
		}
	}
	return client, true
}

// inNets reports whether addr is in nets; an empty list returns emptyMeans.
func inNets(addr netip.Addr, nets []netip.Prefix, emptyMeans bool) bool {
	if len(nets) == 0 {
		return emptyMeans
	}
	for _, prefix := range nets {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// requestHost is the host the client addressed: X-Forwarded-Host from a
// trusted proxy, otherwise the Host header.
func (s *server) requestHost(r *http.Request) string {
	if peer, ok := peerAddr(r.RemoteAddr); ok && inNets(peer, s.cfg.trustedProxies, false) {
		if forwarded := r.Header.Values("X-Forwarded-Host"); len(forwarded) > 0 {
			// The last proxy appends its value last.
			hosts := strings.Split(forwarded[len(forwarded)-1], ",")
			return strings.TrimSpace(hosts[len(hosts)-1])
		}
	}
	return r.Host
}

// ---- Session cookie ----

func setSessionCookie(w http.ResponseWriter, value string, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   int(maxAge / time.Second),
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// sessionCookie returns the session cookie value, if the request has one.
func sessionCookie(r *http.Request) (string, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return "", false
	}
	return c.Value, true
}
