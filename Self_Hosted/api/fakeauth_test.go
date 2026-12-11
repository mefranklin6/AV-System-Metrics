package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"sort"
	"strings"
	"sync"
	"time"
)

// fakeAuthStore is an in-memory authStore with the same semantics as
// pgAuthStore.
type fakeAuthStore struct {
	mu       sync.Mutex
	err      error // returned by every call when set
	nextID   int64
	tokens   map[[sha256.Size]byte]*apiTokenInfo
	users    map[string]*userRecord
	sessions map[[sha256.Size]byte]*fakeSession
	lookups  int // UseToken and UseSession calls
}

type fakeSession struct {
	userID   int64
	created  time.Time
	lastSeen time.Time
	expires  time.Time
}

func newFakeAuthStore() *fakeAuthStore {
	return &fakeAuthStore{
		tokens:   map[[sha256.Size]byte]*apiTokenInfo{},
		users:    map[string]*userRecord{},
		sessions: map[[sha256.Size]byte]*fakeSession{},
	}
}

func (f *fakeAuthStore) id() int64 { f.nextID++; return f.nextID }

// addToken stores a token as the CLI would and returns its ID.
func (f *fakeAuthStore) addToken(name, token string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.id()
	f.tokens[sha256.Sum256([]byte(token))] = &apiTokenInfo{ID: id, Name: name, CreatedAt: fixedNow}
	return id
}

// addUser stores a user with a real argon2id hash and returns the user ID.
func (f *fakeAuthStore) addUser(username, password string) int64 {
	hash, err := hashPassword(password)
	if err != nil {
		panic(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.id()
	f.users[username] = &userRecord{ID: id, Username: username, PasswordHash: hash, CreatedAt: fixedNow}
	return id
}

func (f *fakeAuthStore) sessionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sessions)
}

func (f *fakeAuthStore) userByID(id int64) *userRecord {
	for _, u := range f.users {
		if u.ID == id {
			return u
		}
	}
	return nil
}

func (f *fakeAuthStore) Ping(context.Context) error { return f.err }

func (f *fakeAuthStore) UseToken(_ context.Context, digest [sha256.Size]byte, now time.Time) (apiTokenInfo, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	if f.err != nil {
		return apiTokenInfo{}, false, f.err
	}
	t, ok := f.tokens[digest]
	if !ok {
		return apiTokenInfo{}, false, nil
	}
	t.LastUsedAt = sql.NullTime{Time: now, Valid: true}
	return *t, true, nil
}

func (f *fakeAuthStore) CreateToken(_ context.Context, name string, digest [sha256.Size]byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	for _, t := range f.tokens {
		if strings.EqualFold(t.Name, name) {
			return errDuplicate
		}
	}
	f.tokens[digest] = &apiTokenInfo{ID: f.id(), Name: name, CreatedAt: fixedNow}
	return nil
}

func (f *fakeAuthStore) RevokeToken(_ context.Context, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return false, f.err
	}
	for digest, t := range f.tokens {
		if strings.EqualFold(t.Name, name) {
			delete(f.tokens, digest)
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeAuthStore) ListTokens(context.Context) ([]apiTokenInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []apiTokenInfo
	for _, t := range f.tokens {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, f.err
}

func (f *fakeAuthStore) UserByName(_ context.Context, username string) (userRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return userRecord{}, false, f.err
	}
	u, ok := f.users[username]
	if !ok {
		return userRecord{}, false, nil
	}
	return *u, true, nil
}

func (f *fakeAuthStore) CreateUser(_ context.Context, username, passwordHash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if _, ok := f.users[username]; ok {
		return errDuplicate
	}
	f.users[username] = &userRecord{ID: f.id(), Username: username, PasswordHash: passwordHash, CreatedAt: fixedNow}
	return nil
}

func (f *fakeAuthStore) SetPassword(_ context.Context, userID int64, passwordHash string, keep *[sha256.Size]byte) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return 0, f.err
	}
	u := f.userByID(userID)
	if u == nil {
		return 0, errDuplicate
	}
	u.PasswordHash = passwordHash
	var ended int64
	for digest, s := range f.sessions {
		if s.userID == userID && (keep == nil || digest != *keep) {
			delete(f.sessions, digest)
			ended++
		}
	}
	return ended, nil
}

func (f *fakeAuthStore) RecordLogin(_ context.Context, userID int64, now time.Time, newHash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if u := f.userByID(userID); u != nil {
		u.LastLoginAt = sql.NullTime{Time: now, Valid: true}
		if newHash != "" {
			u.PasswordHash = newHash
		}
	}
	return nil
}

func (f *fakeAuthStore) SetDisabled(_ context.Context, username string, disabled bool) (bool, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return false, 0, f.err
	}
	u, ok := f.users[username]
	if !ok {
		return false, 0, nil
	}
	u.Disabled = disabled
	var ended int64
	if disabled {
		for digest, s := range f.sessions {
			if s.userID == u.ID {
				delete(f.sessions, digest)
				ended++
			}
		}
	}
	return true, ended, nil
}

func (f *fakeAuthStore) ListUsers(context.Context) ([]userRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []userRecord
	for _, u := range f.users {
		copy := *u
		copy.PasswordHash = ""
		out = append(out, copy)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, f.err
}

func (f *fakeAuthStore) CreateSession(_ context.Context, digest [sha256.Size]byte, userID int64, now, expires time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.sessions[digest] = &fakeSession{userID: userID, created: now, lastSeen: now, expires: expires}
	return nil
}

func (f *fakeAuthStore) UseSession(_ context.Context, digest [sha256.Size]byte, now, idleCutoff time.Time) (sessionRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	if f.err != nil {
		return sessionRecord{}, false, f.err
	}
	s, ok := f.sessions[digest]
	if !ok || !s.expires.After(now) || !s.lastSeen.After(idleCutoff) {
		return sessionRecord{}, false, nil
	}
	u := f.userByID(s.userID)
	if u == nil || u.Disabled {
		return sessionRecord{}, false, nil
	}
	s.lastSeen = now
	return sessionRecord{UserID: u.ID, Username: u.Username, CreatedAt: s.created, ExpiresAt: s.expires}, true, nil
}

func (f *fakeAuthStore) DeleteSession(_ context.Context, digest [sha256.Size]byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	delete(f.sessions, digest)
	return nil
}

func (f *fakeAuthStore) PurgeSessions(_ context.Context, now, idleCutoff time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for digest, s := range f.sessions {
		if !s.expires.After(now) || !s.lastSeen.After(idleCutoff) {
			delete(f.sessions, digest)
			n++
		}
	}
	return n, f.err
}
