package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	testToken  = "test-token-0123456789abcdefghijklmnopqrstuv"
	testToken2 = "rotated-token-ZYXWVUTSRQPONMLKJIHGFEDCBA9876543210"
	testDBURL  = "postgres://metrics_reader:reader_password_1234567@postgres:5432/metrics?sslmode=disable"
	testAuthDB = "postgres://avsm_auth:auth_password_12345678@postgres:5432/metrics?sslmode=disable"
)

func setValidEnv(t *testing.T) {
	t.Helper()
	t.Setenv("ADDR", "")
	t.Setenv("API_DATABASE_URL", testDBURL)
	t.Setenv("API_AUTH_DATABASE_URL", testAuthDB)
	t.Setenv("API_ALLOWED_NET", "")
	t.Setenv("DASHBOARD_ALLOWED_NET", "")
	t.Setenv("TRUSTED_PROXY_NET", "")
	t.Setenv("SESSION_IDLE_TIMEOUT", "")
	t.Setenv("SESSION_MAX_AGE", "")
	t.Setenv("API_CORS_ORIGINS", "")
	t.Setenv("ENABLE_DASHBOARD", "")
	t.Setenv("TLS_MODE", "")
	t.Setenv("TLS_HOSTNAMES", "")
	t.Setenv("TLS_DIR", "")
	t.Setenv("TLS_CERT_FILE", "")
	t.Setenv("TLS_KEY_FILE", "")
	t.Setenv("MONITOR_OFFLINE_MIN", "")
	t.Setenv("MONITOR_FLAP_WINDOW", "")
	t.Setenv("MONITOR_FLAP_MIN_CHANGES", "")
	t.Setenv("STATUS_LOOKBACK_DAYS", "")
}

func TestLoadConfigDefaults(t *testing.T) {
	setValidEnv(t)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.addr != ":8443" {
		t.Fatalf("addr = %q, want :8443", cfg.addr)
	}
	if cfg.tlsMode != tlsModeOff {
		t.Fatalf("tlsMode = %q, want off when TLS_MODE is unset", cfg.tlsMode)
	}
	if cfg.databaseURL != testDBURL || cfg.authDatabaseURL != testAuthDB {
		t.Fatal("database URLs not stored")
	}
	if cfg.sessionIdle != 12*time.Hour || cfg.sessionMaxAge != 7*24*time.Hour {
		t.Fatalf("session defaults = %s, %s", cfg.sessionIdle, cfg.sessionMaxAge)
	}
	if cfg.monitor != (monitorSettings{offlineMin: 3 * time.Minute, flapWindow: 30 * time.Minute, flapMinChanges: 4, lookback: 30 * day}) {
		t.Fatalf("monitor defaults = %+v", cfg.monitor)
	}
	if cfg.allowedNets != nil || cfg.dashboardNets != nil || cfg.trustedProxies != nil || len(cfg.corsOrigins) != 0 || cfg.tlsEnabled() || cfg.dashboard {
		t.Fatalf("unexpected optional settings: %+v", cfg)
	}
}

func TestLoadConfigAcceptsOptionalSettings(t *testing.T) {
	setValidEnv(t)
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	for _, p := range []string{cert, key} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ADDR", "127.0.0.1:9000")
	t.Setenv("API_ALLOWED_NET", "10.20.0.0/16, 192.0.2.10/32,2001:db8::/32")
	t.Setenv("DASHBOARD_ALLOWED_NET", "10.30.0.0/16")
	t.Setenv("TRUSTED_PROXY_NET", "10.0.0.5/32, 10.0.0.6/32")
	t.Setenv("SESSION_IDLE_TIMEOUT", "90m")
	t.Setenv("SESSION_MAX_AGE", "30d")
	t.Setenv("API_CORS_ORIGINS", "https://Viz.Example.edu, http://localhost:5173/")
	t.Setenv("TLS_MODE", "Provided")
	t.Setenv("TLS_HOSTNAMES", "AVSM.example.edu., 10.0.0.5")
	t.Setenv("TLS_CERT_FILE", cert)
	t.Setenv("TLS_KEY_FILE", key)
	t.Setenv("MONITOR_OFFLINE_MIN", "1h30m")
	t.Setenv("MONITOR_FLAP_WINDOW", "1d")
	t.Setenv("MONITOR_FLAP_MIN_CHANGES", "100")
	t.Setenv("STATUS_LOOKBACK_DAYS", "365")

	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.addr != "127.0.0.1:9000" || len(cfg.allowedNets) != 3 || len(cfg.dashboardNets) != 1 || len(cfg.trustedProxies) != 2 || !cfg.tlsEnabled() {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.monitor != (monitorSettings{offlineMin: 90 * time.Minute, flapWindow: day, flapMinChanges: 100, lookback: 365 * day}) {
		t.Fatalf("monitor settings = %+v", cfg.monitor)
	}
	if cfg.sessionIdle != 90*time.Minute || cfg.sessionMaxAge != 30*24*time.Hour {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.tlsMode != tlsModeProvided || cfg.tlsCertFile != cert || cfg.tlsKeyFile != key ||
		strings.Join(cfg.tlsHostnames, ",") != "avsm.example.edu,10.0.0.5" {
		t.Fatalf("unexpected TLS config: %+v", cfg)
	}
	for _, origin := range []string{"https://viz.example.edu", "http://localhost:5173"} {
		if _, ok := cfg.corsOrigins[origin]; !ok {
			t.Fatalf("origin %q not normalized into %v", origin, cfg.corsOrigins)
		}
	}
}

func TestTokenCharset(t *testing.T) {
	for _, ok := range []string{"0123456789abcdefABCDEF", "base64+/token==", "url-safe_token.~"} {
		if !isTokenCharset(ok) {
			t.Fatalf("isTokenCharset(%q) = false", ok)
		}
	}
	for _, bad := range []string{"a b", "a,b", "a$b", "a'b", `a"b`, "a#b", `a\b`, "a`b", "a!b", "a\tb", "é"} {
		if isTokenCharset(bad) {
			t.Fatalf("isTokenCharset(%q) = true", bad)
		}
	}
}

func TestLoadConfigEnablesDashboard(t *testing.T) {
	setValidEnv(t)
	t.Setenv("ENABLE_DASHBOARD", "true")
	cfg, err := loadConfig()
	if err != nil || !cfg.dashboard {
		t.Fatalf("ENABLE_DASHBOARD=true gave dashboard=%v, %v", cfg.dashboard, err)
	}
}

func TestLoadConfigRejectsInvalidSettings(t *testing.T) {
	tests := []struct {
		name, key, value, want string
	}{
		{"missing database url", "API_DATABASE_URL", "", "API_DATABASE_URL is required"},
		{"missing auth database url", "API_AUTH_DATABASE_URL", "", "API_AUTH_DATABASE_URL is required"},
		{"example auth password", "API_AUTH_DATABASE_URL", "postgres://avsm_auth:" + exampleAuthDBPassword + "@postgres/metrics", "change API_AUTH_DB_PASSWORD"},
		{"invalid auth database url", "API_AUTH_DATABASE_URL", "postgres://user:pw@host:notaport/db", "API_AUTH_DATABASE_URL must be a valid PostgreSQL connection string"},
		{"invalid database url", "API_DATABASE_URL", "postgres://user:pw@host:notaport/db", "must be a valid PostgreSQL connection string"},
		{"example reader password", "API_DATABASE_URL", "postgres://metrics_reader:" + exampleAPIDBPassword + "@postgres/metrics", "change API_DB_PASSWORD"},
		{"example postgres password", "API_DATABASE_URL", "postgres://metrics_user:" + examplePostgresPassword + "@postgres/metrics", "change POSTGRES_PASSWORD"},
		{"bad cidr", "API_ALLOWED_NET", "10.0.0.0/8,not-a-cidr", "entry 2 must be a CIDR"},
		{"bare ip", "API_ALLOWED_NET", "10.0.0.5", "entry 1 must be a CIDR"},
		{"bad dashboard cidr", "DASHBOARD_ALLOWED_NET", "10.0.0.0/33", "DASHBOARD_ALLOWED_NET entry 1 must be a CIDR"},
		{"bad proxy cidr", "TRUSTED_PROXY_NET", "proxy.example.edu", "TRUSTED_PROXY_NET entry 1 must be a CIDR"},
		{"idle timeout not a duration", "SESSION_IDLE_TIMEOUT", "12 hours", "SESSION_IDLE_TIMEOUT must be a duration"},
		{"idle timeout too short", "SESSION_IDLE_TIMEOUT", "1m", "SESSION_IDLE_TIMEOUT must be between 5m and 30d"},
		{"idle timeout longer than max age", "SESSION_IDLE_TIMEOUT", "8d", "must not be longer than SESSION_MAX_AGE"},
		{"max age fractional days", "SESSION_MAX_AGE", "1.5d", "SESSION_MAX_AGE must be a duration"},
		{"max age too long", "SESSION_MAX_AGE", "91d", "SESSION_MAX_AGE must be between 1h and 90d"},
		{"max age negative", "SESSION_MAX_AGE", "-1h", "SESSION_MAX_AGE must be between 1h and 90d"},
		{"wildcard origin", "API_CORS_ORIGINS", "*", "wildcards and null are not allowed"},
		{"null origin", "API_CORS_ORIGINS", "null", "wildcards and null are not allowed"},
		{"origin with path", "API_CORS_ORIGINS", "https://viz.example.edu/app", "no path"},
		{"origin with query", "API_CORS_ORIGINS", "https://viz.example.edu?x=1", "no path"},
		{"origin with credentials", "API_CORS_ORIGINS", "https://u:p@viz.example.edu", "no path"},
		{"origin bad scheme", "API_CORS_ORIGINS", "ftp://viz.example.edu", "must use http or https"},
		{"origin without scheme", "API_CORS_ORIGINS", "viz.example.edu", "must look like"},
		{"empty origin entry", "API_CORS_ORIGINS", "https://a.example.edu,", "entry 2 is empty"},
		{"dashboard flag not a boolean", "ENABLE_DASHBOARD", "yes", "ENABLE_DASHBOARD must be either true or false"},
		{"unknown tls mode", "TLS_MODE", "on", "TLS_MODE must be self-signed, provided, or off"},
		{"self-signed without host names", "TLS_MODE", "self-signed", "TLS_HOSTNAMES is required"},
		{"cert file without provided mode", "TLS_CERT_FILE", "cert.pem", "used only with TLS_MODE=provided"},
		{"key file without provided mode", "TLS_KEY_FILE", "key.pem", "used only with TLS_MODE=provided"},
		{"provided without files", "TLS_MODE", "provided", "TLS_CERT_FILE must point to a readable file"},
		{"wildcard host name", "TLS_HOSTNAMES", "*.example.edu", "entry 1 must be a host name"},
		{"host name with underscore", "TLS_HOSTNAMES", "avsm.example.edu,bad_name", "entry 2 must be a host name"},
		{"host name with port", "TLS_HOSTNAMES", "avsm.example.edu:8443", "entry 1 must be a host name"},
		{"malformed ip", "TLS_HOSTNAMES", "10.0.0.300", "entry 1 must be a host name"},
		{"empty host name entry", "TLS_HOSTNAMES", "avsm.example.edu,", "entry 2 is empty"},
		{"offline minimum not a duration", "MONITOR_OFFLINE_MIN", "3 minutes", "MONITOR_OFFLINE_MIN must be a duration"},
		{"offline minimum too short", "MONITOR_OFFLINE_MIN", "30s", "MONITOR_OFFLINE_MIN must be between 1m and 1d"},
		{"flap window too long", "MONITOR_FLAP_WINDOW", "2d", "MONITOR_FLAP_WINDOW must be between 5m and 1d"},
		{"flap changes too few", "MONITOR_FLAP_MIN_CHANGES", "1", "MONITOR_FLAP_MIN_CHANGES must be a whole number from 2 to 100"},
		{"flap changes not a number", "MONITOR_FLAP_MIN_CHANGES", "four", "MONITOR_FLAP_MIN_CHANGES must be a whole number from 2 to 100"},
		{"lookback zero", "STATUS_LOOKBACK_DAYS", "0", "STATUS_LOOKBACK_DAYS must be a whole number from 1 to 365"},
		{"too many host names", "TLS_HOSTNAMES", strings.Repeat("a.example.edu,", maxTLSHostnames) + "b.example.edu", "at most 32 names"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValidEnv(t)
			t.Setenv(tt.key, tt.value)
			_, err := loadConfig()
			if err == nil {
				t.Fatalf("loadConfig accepted %s", tt.name)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %q, want it to contain %q", err.Error(), tt.want)
			}
		})
	}
}

func TestLoadConfigErrorsNeverContainSecrets(t *testing.T) {
	secret := "SuperSecretValueThatMustNotLeak"
	cases := map[string]string{
		"API_DATABASE_URL":      "postgres://metrics_reader:" + secret + "@host:badport/metrics",
		"API_AUTH_DATABASE_URL": "postgres://avsm_auth:" + secret + "@host:badport/metrics",
	}
	for key, value := range cases {
		setValidEnv(t)
		t.Setenv(key, value)
		_, err := loadConfig()
		if err == nil {
			t.Fatalf("%s: expected an error", key)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: error leaks the secret: %q", key, err.Error())
		}
	}
}

func TestLoadConfigRejectsMissingTLSFiles(t *testing.T) {
	setValidEnv(t)
	dir := t.TempDir()
	t.Setenv("TLS_MODE", "provided")
	t.Setenv("TLS_CERT_FILE", filepath.Join(dir, "missing-cert.pem"))
	t.Setenv("TLS_KEY_FILE", filepath.Join(dir, "missing-key.pem"))
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "must point to a readable file") {
		t.Fatalf("err = %v, want readable file error", err)
	}
}
