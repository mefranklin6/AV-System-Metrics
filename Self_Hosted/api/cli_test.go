package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"
)

type cliRun struct {
	stdout, stderr bytes.Buffer
	code           int
}

// runTestCLI runs an admin command against store. stdin feeds
// --password-stdin; prompts answer terminal prompts in order (nil means no
// terminal).
func runTestCLI(t *testing.T, store authStore, stdin string, prompts []string, args ...string) *cliRun {
	t.Helper()
	run := &cliRun{}
	cio := cliIO{stdin: strings.NewReader(stdin), stdout: &run.stdout, stderr: &run.stderr}
	if prompts != nil {
		answers := append([]string(nil), prompts...)
		cio.readSecret = func(string) (string, error) {
			if len(answers) == 0 {
				return "", errors.New("no more input")
			}
			next := answers[0]
			answers = answers[1:]
			return next, nil
		}
	}
	run.code = reportCLI(cio, runCLI(context.Background(), append([]string{"avsm-api"}, args...), store, cio))
	return run
}

func TestCLIUserLifecycle(t *testing.T) {
	store := newFakeAuthStore()
	run := runTestCLI(t, store, "a long dashboard passphrase\n", nil, "user", "add", "Alice", "--password-stdin")
	if run.code != 0 || !strings.Contains(run.stdout.String(), "User alice added") {
		t.Fatalf("add: %d %q %q", run.code, run.stdout.String(), run.stderr.String())
	}
	u := store.users["alice"]
	if u == nil || !strings.HasPrefix(u.PasswordHash, "$argon2id$") {
		t.Fatalf("stored user = %+v", u)
	}
	if match, _ := verifyPassword("a long dashboard passphrase", u.PasswordHash); !match {
		t.Fatal("stored hash does not match the password")
	}
	if run := runTestCLI(t, store, "another passphrase!\n", nil, "user", "add", "alice", "--password-stdin"); run.code != 1 || !strings.Contains(run.stderr.String(), "already exists") {
		t.Fatalf("duplicate add: %d %q", run.code, run.stderr.String())
	}

	// passwd from a terminal: prompted twice, ends open sessions.
	_, digest, _ := newSessionID()
	_ = store.CreateSession(context.Background(), digest, u.ID, fixedNow, fixedNow.Add(time.Hour))
	run = runTestCLI(t, store, "", []string{"a different passphrase", "a different passphrase"}, "user", "passwd", "alice")
	if run.code != 0 || !strings.Contains(run.stdout.String(), "Their 1 open session was ended") || store.sessionCount() != 0 {
		t.Fatalf("passwd: %d %q %q", run.code, run.stdout.String(), run.stderr.String())
	}
	if match, _ := verifyPassword("a different passphrase", store.users["alice"].PasswordHash); !match {
		t.Fatal("password not changed")
	}
	if run := runTestCLI(t, store, "", []string{"one passphrase here", "another passphrase"}, "user", "passwd", "alice"); run.code != 1 || !strings.Contains(run.stderr.String(), "do not match") {
		t.Fatalf("mismatch: %d %q", run.code, run.stderr.String())
	}
	if run := runTestCLI(t, store, "short\n", nil, "user", "passwd", "alice", "--password-stdin"); run.code != 1 || !strings.Contains(run.stderr.String(), "at least 12 characters") {
		t.Fatalf("weak password: %d %q", run.code, run.stderr.String())
	}
	if run := runTestCLI(t, store, "", nil, "user", "passwd", "alice"); run.code != 2 || !strings.Contains(run.stderr.String(), "--password-stdin") {
		t.Fatalf("no terminal: %d %q", run.code, run.stderr.String())
	}
	if run := runTestCLI(t, store, "a long dashboard passphrase\n", nil, "user", "passwd", "bob", "--password-stdin"); run.code != 1 || !strings.Contains(run.stderr.String(), `no user "bob"`) {
		t.Fatalf("unknown user: %d %q", run.code, run.stderr.String())
	}

	run = runTestCLI(t, store, "", nil, "user", "disable", "alice")
	if run.code != 0 || !store.users["alice"].Disabled || !strings.Contains(run.stdout.String(), "User alice disabled") {
		t.Fatalf("disable: %d %q", run.code, run.stdout.String())
	}
	run = runTestCLI(t, store, "", nil, "user", "list")
	if run.code != 0 || !strings.Contains(run.stdout.String(), "USERNAME") || !strings.Contains(run.stdout.String(), "alice") ||
		!strings.Contains(run.stdout.String(), "disabled") || !strings.Contains(run.stdout.String(), "never") {
		t.Fatalf("list: %q", run.stdout.String())
	}
	if run := runTestCLI(t, store, "", nil, "user", "enable", "alice"); run.code != 0 || store.users["alice"].Disabled {
		t.Fatalf("enable: %d", run.code)
	}
	if strings.Contains(run.stdout.String()+run.stderr.String(), "passphrase") {
		t.Fatal("CLI output contains a password")
	}
}

func TestCLITokens(t *testing.T) {
	store := newFakeAuthStore()
	run := runTestCLI(t, store, "", nil, "token", "create", "--name", "Room scheduler")
	token := strings.TrimSpace(run.stdout.String())
	if run.code != 0 || !strings.HasPrefix(token, apiTokenPrefix) || strings.Count(run.stdout.String(), "\n") != 1 {
		t.Fatalf("create: %d stdout %q stderr %q", run.code, run.stdout.String(), run.stderr.String())
	}
	if !strings.Contains(run.stderr.String(), "cannot be shown again") {
		t.Fatalf("stderr = %q", run.stderr.String())
	}
	if _, ok := store.tokens[sha256.Sum256([]byte(token))]; !ok {
		t.Fatal("only the token's SHA-256 digest should be stored, under that digest")
	}
	if run := runTestCLI(t, store, "", nil, "token", "create", "--name=room SCHEDULER"); run.code != 1 || !strings.Contains(run.stderr.String(), "already exists") {
		t.Fatalf("duplicate: %d %q", run.code, run.stderr.String())
	}
	run = runTestCLI(t, store, "", nil, "token", "list")
	if run.code != 0 || !strings.Contains(run.stdout.String(), "Room scheduler") || strings.Contains(run.stdout.String(), token) {
		t.Fatalf("list: %q", run.stdout.String())
	}
	if run := runTestCLI(t, store, "", nil, "token", "revoke", "room scheduler"); run.code != 0 || len(store.tokens) != 0 {
		t.Fatalf("revoke: %d %q", run.code, run.stderr.String())
	}
	if run := runTestCLI(t, store, "", nil, "token", "revoke", "room scheduler"); run.code != 1 {
		t.Fatalf("revoking twice: %d", run.code)
	}
	if run := runTestCLI(t, store, "", nil, "token", "list"); !strings.Contains(run.stdout.String(), "No API tokens yet") {
		t.Fatalf("empty list: %q", run.stdout.String())
	}
}

func TestCLIUsageErrors(t *testing.T) {
	store := newFakeAuthStore()
	for _, args := range [][]string{
		{"user"},
		{"user", "remove", "alice"},
		{"user", "add"},
		{"user", "add", "alice", "bob"},
		{"user", "add", "bad name!"},
		{"user", "list", "extra"},
		{"user", "disable", "alice", "--password-stdin"},
		{"token", "create"},
		{"token", "create", "--name"},
		{"token", "create", "--name", ";bad"},
		{"token", "create", "--name", "ok", "positional"},
		{"token", "revoke"},
		{"token", "list", "--name", "x"},
		{"token", "create", "--verbose", "--name", "x"},
	} {
		run := runTestCLI(t, store, "", nil, args...)
		if run.code != 2 || !strings.Contains(run.stderr.String(), "usage:") {
			t.Fatalf("%v: code %d stderr %q", args, run.code, run.stderr.String())
		}
	}
	store.err = errors.New("connection refused")
	if run := runTestCLI(t, store, "", nil, "token", "list"); run.code != 1 || !strings.Contains(run.stderr.String(), "connection refused") {
		t.Fatalf("store error: %d %q", run.code, run.stderr.String())
	}
}
