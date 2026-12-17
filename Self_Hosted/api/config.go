package main

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	defaultAddr = ":8443"

	// Example values shipped in .env.example. The service refuses to run with them.
	exampleAPIDBPassword    = "change_me_url_safe_api_password"
	exampleAuthDBPassword   = "change_me_url_safe_auth_password"
	examplePostgresPassword = "change_me_url_safe_database_password"

	// maxTokenLength bounds the bearer value read from a request.
	maxTokenLength   = 512
	maxAllowedNets   = 256
	maxCORSOrigins   = 32
	defaultProvision = 15 * time.Minute

	defaultSessionIdle   = 12 * time.Hour
	defaultSessionMaxAge = 7 * 24 * time.Hour
	day                  = 24 * time.Hour
)

// config is the validated runtime configuration of the API server.
type config struct {
	addr            string
	databaseURL     string // metrics_reader: event data, read-only
	authDatabaseURL string // avsm_auth: users, sessions, API tokens
	// allowedNets applies to requests with a bearer token; dashboardNets to
	// sign-in and session requests. Empty means any address.
	allowedNets    []netip.Prefix
	dashboardNets  []netip.Prefix
	trustedProxies []netip.Prefix
	corsOrigins    map[string]struct{}
	sessionIdle    time.Duration
	sessionMaxAge  time.Duration
	tlsMode        string
	tlsHostnames   []string
	tlsDir         string
	tlsCertFile    string
	tlsKeyFile     string
	monitor        monitorSettings
	// dashboard serves the Monitoring Dashboard's build at /. Off unless
	// ENABLE_DASHBOARD=true; the visualizer and the API do not depend on it.
	dashboard bool
}

func (c config) tlsEnabled() bool { return c.tlsMode != tlsModeOff }

// loadConfig reads and validates the API server configuration from the environment.
func loadConfig() (config, error) {
	cfg := config{addr: getenvDefault("ADDR", defaultAddr)}
	var err error

	for _, db := range []struct {
		name string
		dst  *string
	}{{"API_DATABASE_URL", &cfg.databaseURL}, {"API_AUTH_DATABASE_URL", &cfg.authDatabaseURL}} {
		*db.dst = strings.TrimSpace(os.Getenv(db.name))
		if *db.dst == "" {
			return cfg, fmt.Errorf("%s is required", db.name)
		}
		if err := validateDatabaseURL(db.name, *db.dst); err != nil {
			return cfg, err
		}
	}

	if cfg.allowedNets, err = parseNetList("API_ALLOWED_NET", os.Getenv("API_ALLOWED_NET")); err != nil {
		return cfg, err
	}
	if cfg.dashboardNets, err = parseNetList("DASHBOARD_ALLOWED_NET", os.Getenv("DASHBOARD_ALLOWED_NET")); err != nil {
		return cfg, err
	}
	if cfg.trustedProxies, err = parseNetList("TRUSTED_PROXY_NET", os.Getenv("TRUSTED_PROXY_NET")); err != nil {
		return cfg, err
	}
	if cfg.corsOrigins, err = parseCORSOrigins(os.Getenv("API_CORS_ORIGINS")); err != nil {
		return cfg, err
	}
	if cfg.dashboard, err = parseFlagSetting("ENABLE_DASHBOARD"); err != nil {
		return cfg, err
	}

	if cfg.sessionIdle, err = parseLongDuration("SESSION_IDLE_TIMEOUT", os.Getenv("SESSION_IDLE_TIMEOUT"), defaultSessionIdle, 5*time.Minute, 30*day); err != nil {
		return cfg, err
	}
	if cfg.sessionMaxAge, err = parseLongDuration("SESSION_MAX_AGE", os.Getenv("SESSION_MAX_AGE"), defaultSessionMaxAge, time.Hour, 90*day); err != nil {
		return cfg, err
	}
	if cfg.sessionIdle > cfg.sessionMaxAge {
		return cfg, errors.New("SESSION_IDLE_TIMEOUT must not be longer than SESSION_MAX_AGE")
	}

	if err := loadTLSConfig(&cfg); err != nil {
		return cfg, err
	}
	if cfg.monitor, err = loadMonitorSettings(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// Live status defaults and limits. update.sh repeats these checks.
const (
	defaultMonitorOfflineMin  = 3 * time.Minute
	defaultMonitorFlapWindow  = 30 * time.Minute
	defaultMonitorFlapChanges = 4
	defaultStatusLookbackDays = 30
)

// defaultMonitorSettings are the settings with nothing set in .env.
func defaultMonitorSettings() monitorSettings {
	return monitorSettings{
		offlineMin:     defaultMonitorOfflineMin,
		flapWindow:     defaultMonitorFlapWindow,
		flapMinChanges: defaultMonitorFlapChanges,
		lookback:       defaultStatusLookbackDays * day,
	}
}

// loadMonitorSettings reads the live status rules.
func loadMonitorSettings() (monitorSettings, error) {
	s := defaultMonitorSettings()
	var err error
	if s.offlineMin, err = parseLongDuration("MONITOR_OFFLINE_MIN", os.Getenv("MONITOR_OFFLINE_MIN"), defaultMonitorOfflineMin, time.Minute, day); err != nil {
		return s, err
	}
	if s.flapWindow, err = parseLongDuration("MONITOR_FLAP_WINDOW", os.Getenv("MONITOR_FLAP_WINDOW"), defaultMonitorFlapWindow, 5*time.Minute, day); err != nil {
		return s, err
	}
	if s.flapMinChanges, err = parseIntSetting("MONITOR_FLAP_MIN_CHANGES", defaultMonitorFlapChanges, 2, 100); err != nil {
		return s, err
	}
	days, err := parseIntSetting("STATUS_LOOKBACK_DAYS", defaultStatusLookbackDays, 1, 365)
	if err != nil {
		return s, err
	}
	s.lookback = time.Duration(days) * day
	return s, nil
}

// parseFlagSetting reads true or false; empty is false. update.sh repeats
// this check.
func parseFlagSetting(name string) (bool, error) {
	switch strings.TrimSpace(os.Getenv(name)) {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	}
	return false, fmt.Errorf("%s must be either true or false", name)
}

// parseIntSetting reads a whole number within [min, max].
func parseIntSetting(name string, fallback, min, max int) (int, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < min || n > max {
		return 0, fmt.Errorf("%s must be a whole number from %d to %d", name, min, max)
	}
	return n, nil
}

// parseLongDuration accepts whole days ("7d") or a Go duration ("12h",
// "90m", "1h30m") within [min, max]. update.sh applies the same rules.
func parseLongDuration(name, raw string, fallback, min, max time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return fallback, nil
	}
	var d time.Duration
	if days, ok := strings.CutSuffix(value, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 || n > 3650 {
			return 0, fmt.Errorf("%s must be a duration such as 12h, 90m, or 7d", name)
		}
		d = time.Duration(n) * day
	} else {
		parsed, err := time.ParseDuration(value)
		if err != nil {
			return 0, fmt.Errorf("%s must be a duration such as 12h, 90m, or 7d", name)
		}
		d = parsed
	}
	if d < min || d > max {
		return 0, fmt.Errorf("%s must be between %s and %s", name, formatLongDuration(min), formatLongDuration(max))
	}
	return d, nil
}

func formatLongDuration(d time.Duration) string {
	switch {
	case d%day == 0:
		return strconv.Itoa(int(d/day)) + "d"
	case d%time.Hour == 0:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	default:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	}
}

// loadTLSConfig reads TLS_MODE and the settings of the selected mode.
// update.sh repeats these checks; change both together.
func loadTLSConfig(cfg *config) error {
	cfg.tlsMode = strings.ToLower(strings.TrimSpace(os.Getenv("TLS_MODE")))
	if cfg.tlsMode == "" {
		cfg.tlsMode = tlsModeOff
	}
	var err error
	if cfg.tlsHostnames, err = parseTLSHostnames(os.Getenv("TLS_HOSTNAMES")); err != nil {
		return err
	}
	certFile := strings.TrimSpace(os.Getenv("TLS_CERT_FILE"))
	keyFile := strings.TrimSpace(os.Getenv("TLS_KEY_FILE"))
	switch cfg.tlsMode {
	case tlsModeOff, tlsModeSelfSigned:
		if certFile != "" || keyFile != "" {
			return errors.New("TLS_CERT_FILE and TLS_KEY_FILE are used only with TLS_MODE=provided")
		}
		if cfg.tlsMode == tlsModeSelfSigned {
			if len(cfg.tlsHostnames) == 0 {
				return errors.New("TLS_HOSTNAMES is required when TLS_MODE=self-signed: list the host names and IP addresses clients use to reach the server")
			}
			cfg.tlsDir = getenvDefault("TLS_DIR", defaultTLSDir)
		}
	case tlsModeProvided:
		cfg.tlsCertFile = certFile
		if cfg.tlsCertFile == "" {
			cfg.tlsCertFile = defaultTLSCertFile
		}
		cfg.tlsKeyFile = keyFile
		if cfg.tlsKeyFile == "" {
			cfg.tlsKeyFile = defaultTLSKeyFile
		}
		// A slice, not a map, so the first missing file is always reported the same way.
		for _, file := range []struct{ name, path string }{{"TLS_CERT_FILE", cfg.tlsCertFile}, {"TLS_KEY_FILE", cfg.tlsKeyFile}} {
			info, err := os.Stat(file.path)
			if err != nil || info.IsDir() {
				return fmt.Errorf("%s must point to a readable file (TLS_MODE=provided)", file.name)
			}
		}
	default:
		return errors.New("TLS_MODE must be self-signed, provided, or off")
	}
	return nil
}

// isTokenCharset accepts letters, digits, and the URL-safe and base64
// punctuation . _ ~ + / = -. Characters such as $, quotes, backslash, and #
// are rejected because Docker Compose interpolates or strips them in .env, so
// a token kept in .env or a shell variable would silently change. Generated
// tokens use only letters, digits, '_' and '-'.
func isTokenCharset(token string) bool {
	for i := 0; i < len(token); i++ {
		c := token[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == '~', c == '+', c == '/', c == '=', c == '-':
		default:
			return false
		}
	}
	return true
}

// validateDatabaseURL checks that the value parses as a PostgreSQL connection
// string and does not carry an example password. The underlying parse error
// is intentionally not wrapped because it could quote the connection string.
func validateDatabaseURL(name, databaseURL string) error {
	pgConfig, err := pgconn.ParseConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("%s must be a valid PostgreSQL connection string", name)
	}
	switch pgConfig.Password {
	case exampleAPIDBPassword:
		return fmt.Errorf("%s uses the .env.example API_DB_PASSWORD; change API_DB_PASSWORD", name)
	case exampleAuthDBPassword:
		return fmt.Errorf("%s uses the .env.example API_AUTH_DB_PASSWORD; change API_AUTH_DB_PASSWORD", name)
	case examplePostgresPassword:
		return fmt.Errorf("%s uses the .env.example POSTGRES_PASSWORD; change POSTGRES_PASSWORD", name)
	}
	return nil
}

// parseNetList reads a comma-separated list of CIDR networks.
func parseNetList(name, raw string) ([]netip.Prefix, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > maxAllowedNets {
		return nil, fmt.Errorf("%s may list at most %d networks", name, maxAllowedNets)
	}
	nets := make([]netip.Prefix, 0, len(parts))
	for i, part := range parts {
		value := strings.TrimSpace(part)
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("%s entry %d must be a CIDR such as 10.20.0.0/16 or 192.0.2.10/32", name, i+1)
		}
		nets = append(nets, prefix.Masked())
	}
	return nets, nil
}

func parseCORSOrigins(raw string) (map[string]struct{}, error) {
	origins := map[string]struct{}{}
	if strings.TrimSpace(raw) == "" {
		return origins, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > maxCORSOrigins {
		return nil, fmt.Errorf("API_CORS_ORIGINS may list at most %d origins", maxCORSOrigins)
	}
	for i, part := range parts {
		origin, err := normalizeOrigin(strings.TrimSpace(part))
		if err != nil {
			return nil, fmt.Errorf("API_CORS_ORIGINS entry %d %s", i+1, err.Error())
		}
		origins[origin] = struct{}{}
	}
	return origins, nil
}

// normalizeOrigin accepts only exact http(s) origins (scheme://host[:port]).
func normalizeOrigin(value string) (string, error) {
	if value == "" {
		return "", errors.New("is empty (remove extra commas)")
	}
	if strings.Contains(value, "*") || strings.EqualFold(value, "null") {
		return "", errors.New("must be an exact origin; wildcards and null are not allowed")
	}
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return "", errors.New("must look like https://viz.example.edu")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", errors.New("must use http or https")
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return "", errors.New("must be only scheme://host[:port] with no path, query, or credentials")
	}
	return scheme + "://" + strings.ToLower(u.Host), nil
}

func getenvDefault(key, fallback string) string {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	return value
}
