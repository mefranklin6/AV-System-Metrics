package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

// Password hashing uses argon2id with the OWASP minimum parameters
// (19 MiB, two passes, one lane). Hashes are stored as PHC strings, so the
// parameters can be raised later; older hashes are upgraded at sign-in.
const (
	argonMemoryKiB = 19 * 1024
	argonTime      = 2
	argonThreads   = 1
	argonSaltLen   = 16
	argonKeyLen    = 32

	// Upper bounds for parameters read from stored hashes.
	maxArgonMemoryKiB = 256 * 1024
	maxArgonTime      = 10
	maxArgonThreads   = 8

	minPasswordLength = 12
	maxPasswordLength = 256
	maxUsernameLength = 64
	maxTokenNameLen   = 64

	// API tokens are "avsm_" plus 32 random bytes in unpadded base64url.
	apiTokenPrefix    = "avsm_"
	apiTokenRandBytes = 32
	sessionIDBytes    = 32

	// maxConcurrentHashes bounds argon2id memory use (19 MiB each).
	maxConcurrentHashes = 2
)

// hashSlots limits how many argon2id computations run at once.
var hashSlots = make(chan struct{}, maxConcurrentHashes)

// withHashSlot runs fn while holding one of the argon2id slots, or returns
// ctx's error if the request ends while waiting.
func withHashSlot(ctx context.Context, fn func()) error {
	select {
	case hashSlots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-hashSlots }()
	fn()
	return nil
}

type argonParams struct {
	memory  uint32
	time    uint32
	threads uint8
}

var (
	productionArgonParams = argonParams{memory: argonMemoryKiB, time: argonTime, threads: argonThreads}
	// currentArgonParams is used for new hashes; tests lower it for speed.
	currentArgonParams = productionArgonParams
)

// hashPassword returns an argon2id PHC string such as
// $argon2id$v=19$m=19456,t=2,p=1$<salt>$<key>.
func hashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	return encodeArgonHash(currentArgonParams, salt, deriveArgonKey(password, salt, currentArgonParams, argonKeyLen)), nil
}

func deriveArgonKey(password string, salt []byte, p argonParams, keyLen uint32) []byte {
	return argon2.IDKey([]byte(password), salt, p.time, p.memory, p.threads, keyLen)
}

func encodeArgonHash(p argonParams, salt, key []byte) string {
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, p.memory, p.time, p.threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}

var errMalformedHash = errors.New("malformed password hash")

func parseArgonHash(encoded string) (argonParams, []byte, []byte, error) {
	var p argonParams
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return p, nil, nil, errMalformedHash
	}
	var memory, passes, threads uint64
	for _, field := range strings.Split(parts[3], ",") {
		name, value, ok := strings.Cut(field, "=")
		if !ok {
			return p, nil, nil, errMalformedHash
		}
		n, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			return p, nil, nil, errMalformedHash
		}
		switch name {
		case "m":
			memory = n
		case "t":
			passes = n
		case "p":
			threads = n
		default:
			return p, nil, nil, errMalformedHash
		}
	}
	if memory < 8 || memory > maxArgonMemoryKiB || passes < 1 || passes > maxArgonTime || threads < 1 || threads > maxArgonThreads {
		return p, nil, nil, errMalformedHash
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 8 || len(salt) > 64 {
		return p, nil, nil, errMalformedHash
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(key) < 16 || len(key) > 64 {
		return p, nil, nil, errMalformedHash
	}
	p = argonParams{memory: uint32(memory), time: uint32(passes), threads: uint8(threads)}
	return p, salt, key, nil
}

// verifyPassword reports whether password matches the PHC hash, and whether
// the hash should be replaced because it uses other parameters than
// currentArgonParams. A malformed hash never matches.
func verifyPassword(password, encoded string) (match, rehash bool) {
	p, salt, key, err := parseArgonHash(encoded)
	if err != nil {
		return false, false
	}
	derived := deriveArgonKey(password, salt, p, uint32(len(key)))
	if subtle.ConstantTimeCompare(derived, key) != 1 {
		return false, false
	}
	return true, p != currentArgonParams || len(key) != argonKeyLen || len(salt) != argonSaltLen
}

var (
	dummyHashOnce sync.Once
	dummyHash     string
)

// dummyPasswordHash is verified for unknown or disabled users so that a
// failed sign-in takes the same time whether or not the username exists.
func dummyPasswordHash() string {
	dummyHashOnce.Do(func() {
		secret := make([]byte, 24)
		_, _ = rand.Read(secret)
		hash, err := hashPassword(base64.RawStdEncoding.EncodeToString(secret))
		if err != nil {
			// Never matches, and still costs one parse.
			hash = "$argon2id$v=19$m=19456,t=2,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		}
		dummyHash = hash
	})
	return dummyHash
}

// normalizeUsername lowercases and validates a username: 1 to 64 characters
// from a-z 0-9 . _ - @, starting with a letter or digit.
func normalizeUsername(raw string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if name == "" {
		return "", errors.New("the username is empty")
	}
	if len(name) > maxUsernameLength {
		return "", fmt.Errorf("the username must be at most %d characters", maxUsernameLength)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !alnum {
			return "", errors.New("the username must start with a letter or digit")
		}
		if !alnum && c != '.' && c != '_' && c != '-' && c != '@' {
			return "", errors.New("the username may only contain letters, digits, and . _ - @")
		}
	}
	return name, nil
}

// validateNewPassword applies the password policy: 12 to 256 characters and
// not the username. Composition rules are deliberately not required
// (NIST SP 800-63B); a long passphrase is encouraged instead.
func validateNewPassword(password, username string) error {
	length := len([]rune(password))
	switch {
	case length < minPasswordLength:
		return fmt.Errorf("the password must be at least %d characters; a passphrase of several words works well", minPasswordLength)
	case len(password) > maxPasswordLength:
		return fmt.Errorf("the password must be at most %d bytes", maxPasswordLength)
	case strings.EqualFold(strings.TrimSpace(password), username):
		return errors.New("the password must not be the username")
	case strings.TrimSpace(password) == "":
		return errors.New("the password must not be only spaces")
	}
	return nil
}

// validateTokenName checks an API token's display name: 1 to 64 characters
// from letters, digits, space, and . _ -, starting with a letter or digit.
func validateTokenName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("the token name is empty; name it after the app or person that will use it")
	}
	if len(name) > maxTokenNameLen {
		return "", fmt.Errorf("the token name must be at most %d characters", maxTokenNameLen)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !alnum {
			return "", errors.New("the token name must start with a letter or digit")
		}
		if !alnum && c != ' ' && c != '.' && c != '_' && c != '-' {
			return "", errors.New("the token name may only contain letters, digits, spaces, and . _ -")
		}
	}
	return name, nil
}

// newAPIToken returns a new random API token and its SHA-256 digest, which is
// all the database stores.
func newAPIToken() (string, [sha256.Size]byte, error) {
	raw := make([]byte, apiTokenRandBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", [sha256.Size]byte{}, fmt.Errorf("generate token: %w", err)
	}
	token := apiTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	return token, sha256.Sum256([]byte(token)), nil
}

// newSessionID returns a new random session identifier (the cookie value)
// and its SHA-256 digest, which is all the database stores.
func newSessionID() (string, [sha256.Size]byte, error) {
	raw := make([]byte, sessionIDBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", [sha256.Size]byte{}, fmt.Errorf("generate session: %w", err)
	}
	id := base64.RawURLEncoding.EncodeToString(raw)
	return id, sha256.Sum256([]byte(id)), nil
}

// isSessionID checks the shape of a session cookie value before it is hashed.
func isSessionID(value string) bool {
	if len(value) != base64.RawURLEncoding.EncodedLen(sessionIDBytes) {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil
}
