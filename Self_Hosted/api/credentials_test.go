package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestPasswordHashRoundTrip(t *testing.T) {
	saved := currentArgonParams
	currentArgonParams = productionArgonParams
	defer func() { currentArgonParams = saved }()
	hash, err := hashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=19456,t=2,p=1$") || strings.Count(hash, "$") != 5 {
		t.Fatalf("hash = %q, want a PHC argon2id string", hash)
	}
	if match, rehash := verifyPassword("correct horse battery staple", hash); !match || rehash {
		t.Fatalf("verify = %v, %v", match, rehash)
	}
	if match, _ := verifyPassword("correct horse battery stapler", hash); match {
		t.Fatal("wrong password matched")
	}
	other, _ := hashPassword("correct horse battery staple")
	if other == hash {
		t.Fatal("hashes must be salted")
	}
}

func TestVerifyPasswordUpgradesOtherParameters(t *testing.T) {
	salt := []byte("0123456789abcdef")
	weaker := argonParams{memory: 32, time: 1, threads: 1}
	hash := encodeArgonHash(weaker, salt, deriveArgonKey("a long passphrase", salt, weaker, argonKeyLen))
	if match, rehash := verifyPassword("a long passphrase", hash); !match || !rehash {
		t.Fatalf("verify = %v, %v; want a match that asks for a rehash", match, rehash)
	}
}

func TestVerifyPasswordRejectsMalformedHashes(t *testing.T) {
	salt := []byte("0123456789abcdef")
	good := encodeArgonHash(productionArgonParams, salt, deriveArgonKey("a long passphrase", salt, productionArgonParams, argonKeyLen))
	if match, _ := verifyPassword("a long passphrase", good); !match {
		t.Fatal("well-formed hash did not match")
	}
	parts := strings.Split(good, "$")
	for name, hash := range map[string]string{
		"empty":          "",
		"bcrypt":         "$2b$12$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ01234",
		"argon2i":        strings.Replace(good, "argon2id", "argon2i", 1),
		"old version":    strings.Replace(good, "v=19", "v=16", 1),
		"huge memory":    strings.Replace(good, "m=19456", "m=4194304", 1),
		"many passes":    strings.Replace(good, "t=2", "t=99", 1),
		"unknown field":  strings.Replace(good, "p=1", "p=1,x=2", 1),
		"bad salt":       strings.Join([]string{"", parts[1], parts[2], parts[3], "!!", parts[5]}, "$"),
		"short key":      strings.Join([]string{"", parts[1], parts[2], parts[3], parts[4], "AAAA"}, "$"),
		"missing fields": "$argon2id$v=19$m=19456,t=2,p=1$" + parts[4],
	} {
		if match, _ := verifyPassword("a long passphrase", hash); match {
			t.Fatalf("%s: malformed hash matched", name)
		}
	}
	if match, _ := verifyPassword("anything", dummyPasswordHash()); match {
		t.Fatal("dummy hash matched")
	}
}

func TestHashSlotsLimitConcurrency(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	release := make(chan struct{})
	started := make(chan struct{}, maxConcurrentHashes)
	for i := 0; i < maxConcurrentHashes; i++ {
		go func() { _ = withHashSlot(context.Background(), func() { started <- struct{}{}; <-release }) }()
	}
	for i := 0; i < maxConcurrentHashes; i++ {
		<-started
	}
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	ran := false
	if err := withHashSlot(ctx, func() { ran = true }); err == nil || ran {
		t.Fatal("a third hash ran while both slots were busy")
	}
	close(release)
}

func TestNormalizeUsername(t *testing.T) {
	for raw, want := range map[string]string{
		"alice":                 "alice",
		" Alice.Smith ":         "alice.smith",
		"j-doe_2@csu.edu":       "j-doe_2@csu.edu",
		strings.Repeat("a", 64): strings.Repeat("a", 64),
	} {
		if got, err := normalizeUsername(raw); err != nil || got != want {
			t.Fatalf("normalizeUsername(%q) = %q, %v", raw, got, err)
		}
	}
	for _, bad := range []string{"", "  ", ".alice", "-bob", "al ice", "o'brien", "ü", "a/b", strings.Repeat("a", 65)} {
		if _, err := normalizeUsername(bad); err == nil {
			t.Fatalf("normalizeUsername(%q) accepted", bad)
		}
	}
}

func TestValidateNewPassword(t *testing.T) {
	for _, ok := range []string{"twelve chars", "correct horse battery staple", "ünïcödé-pässwörd"} {
		if err := validateNewPassword(ok, "alice"); err != nil {
			t.Fatalf("%q rejected: %v", ok, err)
		}
	}
	for pw, want := range map[string]string{
		"short":                       "at least 12 characters",
		"            ":                "only spaces",
		"alice.smith.":                "",
		strings.Repeat("x", 257):      "at most 256",
		"Alice.Smith@csuchico.edu.xx": "",
	} {
		err := validateNewPassword(pw, "alice.smith.")
		if want == "" {
			if pw == "alice.smith." && (err == nil || !strings.Contains(err.Error(), "must not be the username")) {
				t.Fatalf("username as password: %v", err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("validateNewPassword(%q) = %v, want %q", pw, err, want)
		}
	}
}

func TestValidateTokenName(t *testing.T) {
	for _, ok := range []string{"Room scheduler", "power-bi_report.2026", "x"} {
		if got, err := validateTokenName("  " + ok + " "); err != nil || got != ok {
			t.Fatalf("validateTokenName(%q) = %q, %v", ok, got, err)
		}
	}
	for _, bad := range []string{"", " ", "-dash", "semi;colon", "quote\"", strings.Repeat("a", 65), "tab\tname"} {
		if _, err := validateTokenName(bad); err == nil {
			t.Fatalf("validateTokenName(%q) accepted", bad)
		}
	}
}

func TestGeneratedTokensAndSessions(t *testing.T) {
	token, digest, err := newAPIToken()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, apiTokenPrefix) || len(token) != 48 || !isTokenCharset(token) || digest != sha256.Sum256([]byte(token)) {
		t.Fatalf("token %q (%d characters) does not have the documented form", token, len(token))
	}
	if other, _, _ := newAPIToken(); other == token {
		t.Fatal("tokens must be random")
	}
	id, idDigest, err := newSessionID()
	if err != nil || !isSessionID(id) || idDigest != sha256.Sum256([]byte(id)) {
		t.Fatalf("session id %q: %v", id, err)
	}
	for _, bad := range []string{"", "short", id + "A", strings.Repeat("!", len(id)), base64.StdEncoding.EncodeToString(make([]byte, 32))} {
		if isSessionID(bad) {
			t.Fatalf("isSessionID(%q) = true", bad)
		}
	}
}
