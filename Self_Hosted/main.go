package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
)

const (
	maxBodyBytes                = int64(10_240)
	maxFieldLen                 = 128
	maxMessages                 = 25
	heartbeatPurgeInterval      = 24 * time.Hour
	heartbeatPurgeRetryInterval = 5 * time.Minute
	heartbeatPurgeBatchDelay    = 100 * time.Millisecond
	maxHeartbeatStoreInterval   = time.Hour

	exampleBearerToken      = "change-me-long-random-token"
	examplePostgresPassword = "change_me_url_safe_database_password"

	// Use id = ANY(ARRAY(...)), not a join or IN: with a parameterized LIMIT,
	// generic plans otherwise hash-join against a full table scan per batch.
	// Each execution commits independently, preserving progress if a later
	// batch times out.
	purgeHeartbeatSQL = `DELETE FROM metric_events
WHERE id = ANY(ARRAY(
    SELECT id FROM metric_events
    WHERE action = 'Heartbeat' AND received_at < $1
    ORDER BY received_at
    LIMIT $2
    FOR UPDATE
))`
	startHeartbeatPurgeSQL = `INSERT INTO heartbeat_purge_status
    (id, status, started_at, cutoff, retention_days, deleted_count)
VALUES (1, 'running', $1, $2, $3, 0)
ON CONFLICT (id) DO UPDATE SET status = 'running', started_at = EXCLUDED.started_at,
    finished_at = NULL, cutoff = EXCLUDED.cutoff,
    retention_days = EXCLUDED.retention_days, deleted_count = 0`
	finishHeartbeatPurgeSQL = `UPDATE heartbeat_purge_status
SET status = $1, finished_at = $2, deleted_count = $3
WHERE id = 1 AND started_at = $4`
)

//go:embed schema.sql
var schemaSQL string

type config struct {
	addr                       string
	bearerToken                string
	databaseURL                string
	allowedNet                 *net.IPNet
	purgeHeartbeat             bool
	heartbeatRetentionDays     int
	heartbeatPurgeBatchSize    int
	heartbeatPurgeBatchTimeout time.Duration
	heartbeatStoreInterval     time.Duration
}

type server struct {
	cfg config
	db  *sql.DB
}

type execContexter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type clientError struct {
	statusCode int
	message    string
}

func (e *clientError) Error() string { return e.message }

type validationError struct {
	Index int    `json:"index"`
	Error string `json:"error"`
}

type metricItem struct {
	ClientName     string
	SortKey        string
	EventTimestamp time.Time
	Metric         string
	Action         string
	EventID        string
	ReceivedAt     time.Time
	SourceIP       string
	Status         *statusReport // optional heartbeat snapshot; never stored in metric_events
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		if err := runHealthcheck(); err != nil {
			log.Printf("healthcheck failed: %v", err)
			os.Exit(1)
		}
		return
	}

	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("configuration error: %v", err)
	}

	db, err := openDB(context.Background(), cfg.databaseURL)
	if err != nil {
		log.Fatalf("database error: %v", err)
	}
	defer db.Close()

	if err := applySchema(context.Background(), db); err != nil {
		log.Fatalf("schema error: %v", err)
	}

	purgeCtx, stopHeartbeatPurge := context.WithCancel(context.Background())
	defer stopHeartbeatPurge()
	if cfg.purgeHeartbeat {
		go runHeartbeatPurge(purgeCtx, db, cfg, heartbeatPurgeInterval, heartbeatPurgeRetryInterval)
	}

	srv := &server{cfg: cfg, db: db}

	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", srv.handleMetrics)
	mux.HandleFunc("/v2/ingest", srv.handleIngestV2)
	mux.HandleFunc("/health", srv.handleHealth)

	httpServer := &http.Server{
		Addr:              cfg.addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("listening on %s", cfg.addr)
		errCh <- httpServer.ListenAndServe()
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	case sig := <-sigCh:
		log.Printf("received %s, shutting down", sig)
		stopHeartbeatPurge()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(ctx); err != nil {
			log.Fatalf("shutdown error: %v", err)
		}
	}
}

func loadConfig() (config, error) {
	cfg := config{
		addr:        getenvDefault("ADDR", ":8080"),
		bearerToken: os.Getenv("BEARER_TOKEN"),
		databaseURL: strings.TrimSpace(os.Getenv("DATABASE_URL")),
	}

	if cfg.bearerToken == "" {
		return cfg, errors.New("BEARER_TOKEN is required")
	}
	if cfg.databaseURL == "" {
		return cfg, errors.New("DATABASE_URL is required")
	}
	if err := rejectExampleSecret("BEARER_TOKEN", cfg.bearerToken, exampleBearerToken); err != nil {
		return cfg, err
	}
	if err := validateDatabaseURL(cfg.databaseURL); err != nil {
		return cfg, err
	}

	purgeHeartbeat, err := parseBoolSetting("PURGE_HEARTBEAT", true)
	if err != nil {
		return cfg, err
	}
	heartbeatRetentionDays, err := parsePositiveIntSetting("HEARTBEAT_RETENTION_DAYS", 30)
	if err != nil {
		return cfg, err
	}
	cfg.purgeHeartbeat = purgeHeartbeat
	cfg.heartbeatRetentionDays = heartbeatRetentionDays
	cfg.heartbeatPurgeBatchSize, err = parsePositiveIntSetting("HEARTBEAT_PURGE_BATCH_SIZE", 1000)
	if err != nil {
		return cfg, err
	}
	cfg.heartbeatPurgeBatchTimeout, err = parsePositiveDurationSetting("HEARTBEAT_PURGE_BATCH_TIMEOUT", 30*time.Second)
	if err != nil {
		return cfg, err
	}

	// At most one heartbeat row per client per interval; 0 stores every one.
	// Capped at an hour so hourly heartbeat coverage stays complete.
	cfg.heartbeatStoreInterval, err = parseNonNegativeDurationSetting("HEARTBEAT_STORE_INTERVAL", 5*time.Minute)
	if err != nil {
		return cfg, err
	}
	if cfg.heartbeatStoreInterval > maxHeartbeatStoreInterval {
		return cfg, errors.New("HEARTBEAT_STORE_INTERVAL must be at most 1h")
	}

	if cidr := os.Getenv("ALLOWED_NET"); cidr != "" {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			return cfg, fmt.Errorf("ALLOWED_NET must be a valid CIDR: %w", err)
		}
		cfg.allowedNet = network
	}

	return cfg, nil
}

func parseBoolSetting(name string, fallback bool) (bool, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}

	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false", name)
	}
	return parsed, nil
}

func parsePositiveIntSetting(name string, fallback int) (int, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}

	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return parsed, nil
}

func parsePositiveDurationSetting(name string, fallback time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration (for example 30s or 2m)", name)
	}
	return parsed, nil
}

func parseNonNegativeDurationSetting(name string, fallback time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed < 0 {
		return 0, fmt.Errorf("%s must be 0 or a positive duration (for example 5m)", name)
	}
	return parsed, nil
}

func rejectExampleSecret(name, value, exampleValue string) error {
	if value == exampleValue {
		return fmt.Errorf("%s must be changed from the .env.example value", name)
	}
	return nil
}

func validateDatabaseURL(databaseURL string) error {
	pgConfig, err := pgconn.ParseConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("DATABASE_URL must be a valid PostgreSQL connection string: %w", err)
	}

	return rejectExampleSecret("POSTGRES_PASSWORD", pgConfig.Password, examplePostgresPassword)
}

func getenvDefault(key, fallback string) string {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	return value
}

func runHealthcheck() error {
	endpoint := os.Getenv("HEALTHCHECK_URL")
	if endpoint == "" {
		endpoint = healthcheckURLFromAddr(getenvDefault("ADDR", ":8080"))
	}

	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %s from %s", resp.Status, endpoint)
	}

	return nil
}

func healthcheckURLFromAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return "http://127.0.0.1:8080/health"
	}

	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}

	return "http://" + net.JoinHostPort(host, port) + "/health"
}

func openDB(ctx context.Context, dsn string) (*sql.DB, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}

	db.SetConnMaxLifetime(3 * time.Minute)
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(10)

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		return nil, err
	}

	return db, nil
}

func applySchema(ctx context.Context, db *sql.DB) error {
	schemaCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	_, err := db.ExecContext(schemaCtx, schemaSQL)
	return err
}

func runHeartbeatPurge(ctx context.Context, db execContexter, cfg config, interval, retryInterval time.Duration) {
	for ctx.Err() == nil {
		started := time.Now()
		log.Printf("heartbeat purge started: retention=%d days, batch_size=%d, batch_timeout=%s", cfg.heartbeatRetentionDays, cfg.heartbeatPurgeBatchSize, cfg.heartbeatPurgeBatchTimeout)
		deleted, err := purgeHeartbeatPass(ctx, db, started, cfg)
		next := interval
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("heartbeat purge failed after deleting %d records in %s; retrying in %s: %v", deleted, time.Since(started).Round(time.Millisecond), retryInterval, err)
			}
			next = retryInterval
		} else {
			log.Printf("heartbeat purge complete: deleted %d records older than %d days in %s", deleted, cfg.heartbeatRetentionDays, time.Since(started).Round(time.Millisecond))
		}

		// Schedule from completion so a slow pass cannot queue another pass.
		timer := time.NewTimer(next)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func purgeHeartbeatPass(ctx context.Context, db execContexter, started time.Time, cfg config) (int64, error) {
	cutoff := started.UTC().AddDate(0, 0, -cfg.heartbeatRetentionDays)
	startCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_, err := db.ExecContext(startCtx, startHeartbeatPurgeSQL, started, cutoff, cfg.heartbeatRetentionDays)
	cancel()
	if err != nil {
		return 0, fmt.Errorf("record heartbeat purge start: %w", err)
	}

	deleted, purgeErr := purgeHeartbeatRecords(ctx, db, started, cfg.heartbeatRetentionDays, cfg.heartbeatPurgeBatchSize, cfg.heartbeatPurgeBatchTimeout)
	status := "succeeded"
	if purgeErr != nil {
		status = "failed"
	}
	// Record cancellation during graceful shutdown too. If this write fails or
	// the process crashes, the running state deliberately blocks maintenance.
	finishCtx, finishCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer finishCancel()
	result, err := db.ExecContext(finishCtx, finishHeartbeatPurgeSQL, status, time.Now(), deleted, started)
	if err == nil {
		var affected int64
		affected, err = result.RowsAffected()
		if err == nil && affected != 1 {
			err = errors.New("purge status was replaced by another attempt")
		}
	}
	if err != nil {
		return deleted, errors.Join(purgeErr, fmt.Errorf("record heartbeat purge result: %w", err))
	}
	return deleted, purgeErr
}

func purgeHeartbeatRecords(ctx context.Context, db execContexter, now time.Time, retentionDays, batchSize int, batchTimeout time.Duration) (int64, error) {
	if retentionDays <= 0 || batchSize <= 0 || batchTimeout <= 0 {
		return 0, errors.New("heartbeat purge retention, batch size, and batch timeout must be positive")
	}
	// Fix the cutoff for this pass, even if clearing the backlog takes hours.
	cutoff := now.UTC().AddDate(0, 0, -retentionDays)
	var deleted int64
	lastProgress := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
		batchCtx, cancel := context.WithTimeout(ctx, batchTimeout)
		result, err := db.ExecContext(batchCtx, purgeHeartbeatSQL, cutoff, batchSize)
		cancel()
		if err != nil {
			return deleted, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return deleted, err
		}
		deleted += count
		if count < int64(batchSize) {
			return deleted, nil
		}
		if time.Since(lastProgress) >= time.Minute {
			log.Printf("heartbeat purge progress: deleted %d records so far", deleted)
			lastProgress = time.Now()
		}

		// Yield between commits to limit pressure on ingestion and autovacuum.
		timer := time.NewTimer(heartbeatPurgeBatchDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return deleted, ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "Method not allowed"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.db.PingContext(ctx); err != nil {
		log.Printf("health check failed: %v", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	sourceIP, clientErr := s.sourceIP(r)
	if clientErr != nil {
		writeClientError(w, clientErr)
		return
	}

	if clientErr := s.validateSourceIP(sourceIP); clientErr != nil {
		writeClientError(w, clientErr)
		return
	}

	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "Method not allowed"})
		return
	}

	if clientErr := s.validateAuth(r); clientErr != nil {
		writeClientError(w, clientErr)
		return
	}

	body, clientErr := parseBody(w, r)
	if clientErr != nil {
		writeClientError(w, clientErr)
		return
	}

	messages, clientErr := normalizeMessages(body)
	if clientErr != nil {
		writeClientError(w, clientErr)
		return
	}

	if len(messages) > maxMessages {
		writeClientError(w, &clientError{
			statusCode: http.StatusBadRequest,
			message:    fmt.Sprintf("Too many messages. Maximum allowed is %d", maxMessages),
		})
		return
	}

	items := make([]metricItem, 0, len(messages))
	validationErrors := make([]validationError, 0)
	warnings := make([]messageWarning, 0)

	for i, message := range messages {
		item, validationMessage, err := buildItem(message, sourceIP.String())
		if err != nil {
			log.Printf("could not build metric item: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Internal Server Error"})
			return
		}

		if validationMessage != "" {
			validationErrors = append(validationErrors, validationError{Index: i, Error: validationMessage})
			continue
		}

		status, warning := statusFromMessage(message, item.Action)
		if warning != "" {
			warnings = append(warnings, messageWarning{Index: i, Warning: warning})
		}
		item.Status = status

		items = append(items, item)
	}

	if len(validationErrors) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error":  "One or more messages failed validation",
			"errors": validationErrors,
		})
		return
	}

	if err := s.insertItems(r.Context(), items); err != nil {
		log.Printf("database insert failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Internal Server Error"})
		return
	}

	response := map[string]any{
		"ok":    true,
		"count": len(items),
	}
	if len(warnings) > 0 {
		log.Printf("accepted %d messages with %d warnings; first: %s", len(items), len(warnings), warnings[0].Warning)
		response["warnings"] = warnings
	}
	writeJSON(w, http.StatusCreated, response)
}

func (s *server) sourceIP(r *http.Request) (net.IP, *clientError) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}

	ip := net.ParseIP(host)
	if ip == nil {
		log.Printf("invalid remote address: %q", r.RemoteAddr)
		return nil, &clientError{statusCode: http.StatusForbidden, message: "Forbidden"}
	}

	return ip, nil
}

func (s *server) validateSourceIP(sourceIP net.IP) *clientError {
	if s.cfg.allowedNet == nil {
		return nil
	}

	if !s.cfg.allowedNet.Contains(sourceIP) {
		log.Printf("unauthorized IP: %s", sourceIP.String())
		return &clientError{statusCode: http.StatusForbidden, message: "Forbidden"}
	}

	return nil
}

func (s *server) validateAuth(r *http.Request) *clientError {
	const prefix = "Bearer "

	authHeader := r.Header.Get("Authorization")
	if !strings.HasPrefix(authHeader, prefix) {
		return &clientError{statusCode: http.StatusUnauthorized, message: "Missing or invalid Authorization header"}
	}

	token := strings.TrimPrefix(authHeader, prefix)
	if subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.bearerToken)) != 1 {
		return &clientError{statusCode: http.StatusForbidden, message: "Invalid token"}
	}

	return nil
}

func parseBody(w http.ResponseWriter, r *http.Request) (any, *clientError) {
	defer r.Body.Close()

	limitedBody := http.MaxBytesReader(w, r.Body, maxBodyBytes)
	rawBody, err := io.ReadAll(limitedBody)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, &clientError{statusCode: http.StatusRequestEntityTooLarge, message: "Request body too large"}
		}
		return nil, &clientError{statusCode: http.StatusBadRequest, message: "Could not read request body"}
	}

	if len(bytes.TrimSpace(rawBody)) == 0 {
		rawBody = []byte("{}")
	}

	decoder := json.NewDecoder(bytes.NewReader(rawBody))
	decoder.UseNumber()

	var body any
	if err := decoder.Decode(&body); err != nil {
		return nil, &clientError{statusCode: http.StatusBadRequest, message: "Invalid JSON body"}
	}

	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, &clientError{statusCode: http.StatusBadRequest, message: "Invalid JSON body"}
	}

	return body, nil
}

func normalizeMessages(body any) ([]map[string]any, *clientError) {
	switch value := body.(type) {
	case []any:
		return normalizeMessageList(value)
	case map[string]any:
		if messages, ok := value["messages"].([]any); ok {
			return normalizeMessageList(messages)
		}
		return []map[string]any{value}, nil
	default:
		return nil, &clientError{statusCode: http.StatusBadRequest, message: "Request body must be an object or list of objects"}
	}
}

func normalizeMessageList(values []any) ([]map[string]any, *clientError) {
	if len(values) == 0 {
		return nil, &clientError{statusCode: http.StatusBadRequest, message: "Request body must contain at least one message"}
	}

	messages := make([]map[string]any, 0, len(values))
	for _, value := range values {
		message, ok := value.(map[string]any)
		if !ok {
			return nil, &clientError{statusCode: http.StatusBadRequest, message: "Each message must be an object"}
		}
		messages = append(messages, message)
	}

	return messages, nil
}

func buildItem(message map[string]any, sourceIP string) (metricItem, string, error) {
	clientNameValue, hasClientName := message["clientname"]
	metricValue, hasMetric := message["metric"]
	actionValue, hasAction := message["action"]
	timestampValue, hasTimestamp := message["timestamp"]

	if isMissing(clientNameValue, hasClientName) || isMissing(metricValue, hasMetric) || isMissing(actionValue, hasAction) || isMissing(timestampValue, hasTimestamp) {
		return metricItem{}, "Missing required fields: clientname, metric, action, timestamp", nil
	}

	clientName, ok := clientNameValue.(string)
	if !ok || utf8.RuneCountInString(clientName) > maxFieldLen {
		return metricItem{}, fieldLengthError("clientname"), nil
	}

	metric, ok := metricValue.(string)
	if !ok || utf8.RuneCountInString(metric) > maxFieldLen {
		return metricItem{}, fieldLengthError("metric"), nil
	}

	action, ok := actionValue.(string)
	if !ok || utf8.RuneCountInString(action) > maxFieldLen {
		return metricItem{}, fieldLengthError("action"), nil
	}

	timestamp, ok := timestampValue.(string)
	if !ok {
		return metricItem{}, "Field 'timestamp' must be a string in ISO 8601 format", nil
	}

	eventTimestamp, ok := parseTimestamp(timestamp)
	if !ok {
		log.Printf("invalid timestamp format: %s", timestamp)
		return metricItem{}, "Invalid timestamp format, expected ISO 8601", nil
	}

	eventID, err := newUUIDv4()
	if err != nil {
		return metricItem{}, "", err
	}

	eventTimestamp = eventTimestamp.UTC()

	return metricItem{
		ClientName:     clientName,
		SortKey:        formatSortTimestamp(eventTimestamp) + "#" + eventID,
		EventTimestamp: eventTimestamp,
		Metric:         metric,
		Action:         action,
		EventID:        eventID,
		ReceivedAt:     time.Now().UTC(),
		SourceIP:       sourceIP,
	}, "", nil
}

func isMissing(value any, exists bool) bool {
	if !exists || value == nil {
		return true
	}
	stringValue, ok := value.(string)
	return ok && stringValue == ""
}

func fieldLengthError(fieldName string) string {
	return fmt.Sprintf("Field '%s' must be a string of at most %d characters", fieldName, maxFieldLen)
}

func parseTimestamp(value string) (time.Time, bool) {
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04:05.999999999",
	}

	for i, layout := range layouts {
		var (
			t   time.Time
			err error
		)
		if i == 0 {
			t, err = time.Parse(layout, value)
		} else {
			t, err = time.ParseInLocation(layout, value, time.UTC)
		}
		if err == nil {
			return t.UTC(), true
		}
	}

	return time.Time{}, false
}

func formatSortTimestamp(value time.Time) string {
	return value.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		return "", err
	}

	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80

	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func writeClientError(w http.ResponseWriter, err *clientError) {
	log.Printf("client error: %s", err.message)
	writeJSON(w, err.statusCode, map[string]any{"error": err.message})
}

func writeJSON(w http.ResponseWriter, statusCode int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Printf("could not write response: %v", err)
	}
}
