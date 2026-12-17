package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	// readerRole reads event data; authRole reads and writes only the
	// avsm_auth schema (users, sessions, API tokens). Both are constants,
	// never taken from input.
	readerRole = "metrics_reader"
	authRole   = "avsm_auth"

	minReaderPasswordLen = 16
	maxReaderPasswordLen = 128

	// provisionLockKey serializes concurrent provisioning runs (pg_advisory_lock).
	provisionLockKey int64 = 0x4156534d_414e4c59 // "AVSMANLY"

	roleAttributes = "NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOREPLICATION NOBYPASSRLS"
)

// Readiness polling for the provisioner; variables so tests can shorten them.
var (
	provisionReadyTimeout  = 60 * time.Second
	provisionReadyInterval = 2 * time.Second
)

// readerColumns are the only metric_events columns metrics_reader may read.
// source_ip and sort_key are deliberately excluded.
var readerColumns = []string{"id", "clientname", "event_timestamp", "metric", "action", "event_id", "received_at"}

// readerV2RecordColumns are the only v2_records columns metrics_reader may
// read; source_ip is deliberately excluded. v2_runs holds no address, so the
// reader may read all of it.
var readerV2RecordColumns = []string{"id", "clientname", "run", "seq", "at", "type", "subject", "key", "value",
	"cause", "received_at", "clock_skew_ms", "record"}

type indexSpec struct {
	name      string
	createSQL string
}

// provisionIndexes are built CONCURRENTLY (never inside a transaction) so
// ingestion keeps running while they build.
var provisionIndexes = []indexSpec{
	{
		name:      "idx_metric_events_activity_ts",
		createSQL: `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_metric_events_activity_ts ON public.metric_events (event_timestamp, event_id) WHERE action <> 'Heartbeat'`,
	},
	{
		name:      "idx_metric_events_heartbeat_client_ts",
		createSQL: `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_metric_events_heartbeat_client_ts ON public.metric_events (clientname, event_timestamp) WHERE action = 'Heartbeat'`,
	},
	{
		// The live status engine reads the latest connection and power
		// report of every room and metric through this index.
		name:      "idx_metric_events_state_client_metric_ts",
		createSQL: `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_metric_events_state_client_metric_ts ON public.metric_events (clientname, metric, event_timestamp DESC) INCLUDE (action, event_id) WHERE action IN ('Connected', 'Disconnected', 'Started', 'Stopped')`,
	},
	{
		// /api/v1/records without a client filter pages through records in
		// time order.
		name:      "idx_v2_records_at",
		createSQL: `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_v2_records_at ON public.v2_records (at, id)`,
	},
	{
		// The live status engine reads recent connection changes of every
		// v2 room for the repeated-changes window.
		name:      "idx_v2_records_comms_at",
		createSQL: `CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_v2_records_comms_at ON public.v2_records (at) WHERE type = 'state' AND key = 'comms'`,
	},
}

const (
	provisionReadySQL = `SELECT to_regclass('public.metric_events') IS NOT NULL
    AND to_regclass('public.heartbeat_purge_status') IS NOT NULL
    AND to_regclass('public.client_status') IS NOT NULL
    AND to_regclass('public.v2_runs') IS NOT NULL
    AND to_regclass('public.v2_records') IS NOT NULL
    AND to_regclass('public.v2_contact') IS NOT NULL`
	roleExistsSQL = `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`
	// Utility statements cannot take bind parameters, so PostgreSQL itself
	// quotes the identifier (%I) and password literal (%L) from bind values.
	// The password is never concatenated into SQL text in Go.
	alterRoleFormatSQL = `SELECT format('ALTER ROLE %I WITH ` + roleAttributes +
		` LOGIN PASSWORD %L CONNECTION LIMIT 10 VALID UNTIL %L', $1::text, $2::text, $3::text)`
	grantConnectFormatSQL = `SELECT format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), $1::text)`
	// PostgreSQL grants TEMPORARY on every database to PUBLIC by default, so
	// revoking it only from metrics_reader would have no effect. The database
	// owner (metrics_user, a superuser) is unaffected.
	databaseRevokeFormatSQL = `SELECT format('REVOKE ALL ON DATABASE %I FROM %I', current_database(), $1::text),
    format('REVOKE TEMPORARY ON DATABASE %I FROM PUBLIC', current_database())`
	memberOfFormatSQL = `SELECT format('REVOKE %I FROM %I GRANTED BY %I', g.rolname, u.rolname, gr.rolname)
FROM pg_auth_members m
JOIN pg_roles g ON g.oid = m.roleid
JOIN pg_roles u ON u.oid = m.member
JOIN pg_roles gr ON gr.oid = m.grantor
WHERE u.rolname = $1
ORDER BY g.rolname, gr.rolname`
	remainingMembershipsSQL = `SELECT count(*) FROM pg_auth_members m JOIN pg_roles u ON u.oid = m.member WHERE u.rolname = $1`
	indexValiditySQL        = `SELECT i.indisvalid
FROM pg_index i
JOIN pg_class c ON c.oid = i.indexrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relname = $1`
)

// protectSessionLogging keeps the password-bearing ALTER ROLE statement out
// of server logs and statement statistics for this transaction only.
var protectSessionLogging = []string{
	`SET LOCAL log_statement = 'none'`,
	`SET LOCAL log_min_error_statement = 'panic'`,
	`SET LOCAL log_min_duration_statement = -1`,
	`SET LOCAL log_min_duration_sample = -1`,
	`SET LOCAL pg_stat_statements.track_utility = off`,
	`SET LOCAL password_encryption = 'scram-sha-256'`,
}

// createRoleSQL creates role (a constant name) without a login; the login
// and password are set by the next statement.
func createRoleSQL(role string) string {
	return `CREATE ROLE ` + role + ` WITH NOLOGIN ` + roleAttributes
}

var roleSettingsSQL = []string{
	`ALTER ROLE ` + readerRole + ` SET default_transaction_read_only = on`,
	`ALTER ROLE ` + readerRole + ` SET statement_timeout = '30s'`,
	`ALTER ROLE ` + readerRole + ` SET idle_in_transaction_session_timeout = '60s'`,
	`ALTER ROLE ` + readerRole + ` SET lock_timeout = '5s'`,
}

var authRoleSettingsSQL = []string{
	`ALTER ROLE ` + authRole + ` SET statement_timeout = '10s'`,
	`ALTER ROLE ` + authRole + ` SET idle_in_transaction_session_timeout = '60s'`,
	`ALTER ROLE ` + authRole + ` SET lock_timeout = '5s'`,
}

// authSchemaSQL creates the avsm_auth schema and tables. The schema is owned
// by the database owner, so the avsm_auth role can change rows but never the
// tables. Every statement is idempotent. Secrets are stored only as hashes:
// passwords as argon2id, session IDs and API tokens as SHA-256 digests.
var authSchemaSQL = []string{
	`CREATE SCHEMA IF NOT EXISTS ` + authSchema,
	`REVOKE ALL ON SCHEMA ` + authSchema + ` FROM PUBLIC`,
	`CREATE TABLE IF NOT EXISTS avsm_auth.users (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    username text NOT NULL UNIQUE CHECK (username ~ '^[a-z0-9][a-z0-9._@-]{0,63}$'),
    password_hash text NOT NULL CHECK (password_hash LIKE '$argon2id$%'),
    disabled boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    password_changed_at timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz
)`,
	`CREATE TABLE IF NOT EXISTS avsm_auth.sessions (
    id_hash bytea PRIMARY KEY CHECK (octet_length(id_hash) = 32),
    user_id bigint NOT NULL REFERENCES avsm_auth.users (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL
)`,
	`CREATE INDEX IF NOT EXISTS sessions_user_id_idx ON avsm_auth.sessions (user_id)`,
	`CREATE INDEX IF NOT EXISTS sessions_expires_at_idx ON avsm_auth.sessions (expires_at)`,
	`CREATE TABLE IF NOT EXISTS avsm_auth.api_tokens (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
    token_hash bytea NOT NULL UNIQUE CHECK (octet_length(token_hash) = 32),
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS api_tokens_name_key ON avsm_auth.api_tokens (lower(name))`,
	`REVOKE ALL ON ALL TABLES IN SCHEMA ` + authSchema + ` FROM PUBLIC`,
}

// lobRevokeSQL removes large-object creation, which no table grant covers;
// PUBLIC may create them by default. Server-side lo_import/lo_export are
// already restricted to superusers.
func lobRevokeSQL(role string) string {
	return `REVOKE EXECUTE ON FUNCTION pg_catalog.lo_create(oid), pg_catalog.lo_creat(integer), ` +
		`pg_catalog.lo_from_bytea(oid, bytea), pg_catalog.lo_put(oid, bigint, bytea) FROM PUBLIC, ` + role
}

// privilegeSQL resets metrics_reader's privileges to exactly what the API needs.
// REVOKE at table level also revokes earlier column-level grants.
func privilegeSQL() []string {
	return []string{
		`REVOKE ALL ON ALL TABLES IN SCHEMA public FROM ` + readerRole,
		`REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM ` + readerRole,
		`REVOKE CREATE ON SCHEMA public FROM PUBLIC`,
		lobRevokeSQL(readerRole),
		`REVOKE ALL ON ALL TABLES IN SCHEMA ` + authSchema + ` FROM ` + readerRole,
		`REVOKE ALL ON SCHEMA ` + authSchema + ` FROM ` + readerRole,
		`GRANT USAGE ON SCHEMA public TO ` + readerRole,
		`GRANT SELECT (` + strings.Join(readerColumns, ", ") + `) ON public.metric_events TO ` + readerRole,
		`GRANT SELECT ON public.heartbeat_purge_status TO ` + readerRole,
		`GRANT SELECT ON public.client_status TO ` + readerRole,
		`GRANT SELECT ON public.v2_runs TO ` + readerRole,
		`GRANT SELECT ON public.v2_contact TO ` + readerRole,
		`GRANT SELECT (` + strings.Join(readerV2RecordColumns, ", ") + `) ON public.v2_records TO ` + readerRole,
	}
}

// authPrivilegeSQL resets avsm_auth's privileges: rows of the avsm_auth
// tables only, and nothing in schema public.
func authPrivilegeSQL() []string {
	return []string{
		`REVOKE ALL ON ALL TABLES IN SCHEMA public FROM ` + authRole,
		`REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM ` + authRole,
		lobRevokeSQL(authRole),
		`REVOKE ALL ON ALL TABLES IN SCHEMA ` + authSchema + ` FROM ` + authRole,
		`GRANT USAGE ON SCHEMA ` + authSchema + ` TO ` + authRole,
		`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA ` + authSchema + ` TO ` + authRole,
		`GRANT USAGE ON ALL SEQUENCES IN SCHEMA ` + authSchema + ` TO ` + authRole,
	}
}

// roleSpec is one database role the provisioner manages.
type roleSpec struct {
	name       string
	setting    string // .env setting that holds the password, for messages
	settings   []string
	privileges func() []string
}

var (
	readerSpec = roleSpec{name: readerRole, setting: "API_DB_PASSWORD", settings: roleSettingsSQL, privileges: privilegeSQL}
	authSpec   = roleSpec{name: authRole, setting: "API_AUTH_DB_PASSWORD", settings: authRoleSettingsSQL, privileges: authPrivilegeSQL}
)

type provisionConfig struct {
	databaseURL    string
	readerPassword string
	authPassword   string
	timeout        time.Duration
}

func loadProvisionConfig() (provisionConfig, error) {
	cfg := provisionConfig{databaseURL: strings.TrimSpace(os.Getenv("PROVISION_DATABASE_URL"))}
	if cfg.databaseURL == "" {
		return cfg, errors.New("PROVISION_DATABASE_URL is required")
	}
	adminConfig, err := pgconn.ParseConfig(cfg.databaseURL)
	if err != nil {
		return cfg, errors.New("PROVISION_DATABASE_URL must be a valid PostgreSQL connection string")
	}
	if adminConfig.Password == examplePostgresPassword {
		return cfg, errors.New("POSTGRES_PASSWORD must be changed from the .env.example value")
	}
	cfg.readerPassword = os.Getenv("API_DB_PASSWORD")
	cfg.authPassword = os.Getenv("API_AUTH_DB_PASSWORD")
	if err := validateRolePasswords(cfg.readerPassword, cfg.authPassword, adminConfig.Password); err != nil {
		return cfg, err
	}
	cfg.timeout = defaultProvision
	if raw := strings.TrimSpace(os.Getenv("API_PROVISION_TIMEOUT")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return cfg, errors.New("API_PROVISION_TIMEOUT must be a positive duration (for example 15m or 1h)")
		}
		cfg.timeout = d
	}
	return cfg, nil
}

// validateRolePasswords applies the password policy to both role passwords
// and requires all three database passwords to differ. Error messages never
// include a password. update.sh repeats these rules.
func validateRolePasswords(readerPassword, authPassword, adminPassword string) error {
	if err := validateRolePassword("API_DB_PASSWORD", exampleAPIDBPassword, readerPassword); err != nil {
		return err
	}
	if err := validateRolePassword("API_AUTH_DB_PASSWORD", exampleAuthDBPassword, authPassword); err != nil {
		return err
	}
	switch {
	case adminPassword != "" && readerPassword == adminPassword:
		return errors.New("API_DB_PASSWORD must be different from POSTGRES_PASSWORD")
	case adminPassword != "" && authPassword == adminPassword:
		return errors.New("API_AUTH_DB_PASSWORD must be different from POSTGRES_PASSWORD")
	case authPassword == readerPassword:
		return errors.New("API_AUTH_DB_PASSWORD must be different from API_DB_PASSWORD")
	}
	return nil
}

func validateRolePassword(setting, example, password string) error {
	switch {
	case password == "":
		return fmt.Errorf("%s is required", setting)
	case password == example:
		return fmt.Errorf("%s must be changed from the .env.example value", setting)
	case len(password) < minReaderPasswordLen:
		return fmt.Errorf("%s must be at least %d characters", setting, minReaderPasswordLen)
	case len(password) > maxReaderPasswordLen:
		return fmt.Errorf("%s must be at most %d characters", setting, maxReaderPasswordLen)
	}
	for i := 0; i < len(password); i++ {
		if !isURLSafePasswordChar(password[i]) {
			return fmt.Errorf("%s may only contain letters, digits, '.', '_', '~', and '-' (it is embedded in a database URL)", setting)
		}
	}
	return nil
}

func isURLSafePasswordChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
		c == '.' || c == '_' || c == '~' || c == '-'
}

type provisionSummary struct {
	roleCreated        bool
	authRoleCreated    bool
	membershipsRevoked int
	indexes            []string // "<name> created|present|rebuilt"
}

func (s provisionSummary) String() string {
	verb := func(created bool) string {
		if created {
			return "created"
		}
		return "updated"
	}
	return fmt.Sprintf("role %s %s (read-only defaults, column-level SELECT); role %s %s (schema %s only); %d stale role memberships revoked; indexes: %s",
		readerRole, verb(s.roleCreated), authRole, verb(s.authRoleCreated), authSchema, s.membershipsRevoked, strings.Join(s.indexes, ", "))
}

// runProvision is the entry point of the "provision" subcommand.
func runProvision(ctx context.Context) error {
	cfg, err := loadProvisionConfig()
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", cfg.databaseURL)
	if err != nil {
		return errors.New("could not configure the database connection")
	}
	defer db.Close()
	db.SetMaxOpenConns(2)

	if err := waitForSchema(ctx, db, provisionReadyTimeout, provisionReadyInterval); err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, cfg.timeout)
	defer cancel()
	summary, err := provision(runCtx, db, cfg.readerPassword, cfg.authPassword)
	if err != nil {
		return err
	}
	log.Printf("api provisioning complete: %s", summary)
	return nil
}

// waitForSchema retries until the database accepts connections and the
// ingest service has created its tables.
func waitForSchema(ctx context.Context, db *sql.DB, timeout, interval time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		var ready bool
		err := db.QueryRowContext(attemptCtx, provisionReadySQL).Scan(&ready)
		cancel()
		switch {
		case err == nil && ready:
			return nil
		case err == nil:
			lastErr = errors.New("the ingest tables do not exist yet (the ingest service creates them on startup)")
		default:
			lastErr = err
		}
		if time.Now().Add(interval).After(deadline) {
			return fmt.Errorf("database not ready after %s: %w", timeout, lastErr)
		}
		log.Printf("api provisioning: waiting for database: %v", lastErr)
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// provision creates or repairs the avsm_auth schema, both roles, and the
// read-path indexes. Every step is idempotent.
func provision(ctx context.Context, db *sql.DB, readerPassword, authPassword string) (provisionSummary, error) {
	var summary provisionSummary
	if err := validateRolePasswords(readerPassword, authPassword, ""); err != nil {
		return summary, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return summary, fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, provisionLockKey); err != nil {
		return summary, fmt.Errorf("acquire provisioning lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock($1)`, provisionLockKey)
	}()

	if err := provisionRoles(ctx, conn, readerPassword, authPassword, &summary); err != nil {
		return summary, err
	}
	if err := provisionIndexesConcurrently(ctx, conn, &summary); err != nil {
		return summary, err
	}
	return summary, nil
}

// provisionRoles applies the auth schema and both roles in one transaction,
// so a failure leaves the previous state intact.
func provisionRoles(ctx context.Context, conn *sql.Conn, readerPassword, authPassword string, summary *provisionSummary) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin role transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, stmt := range protectSessionLogging {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("prepare session: %w", err)
		}
	}
	for _, stmt := range authSchemaSQL {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create schema %s: %w", authSchema, err)
		}
	}
	if summary.roleCreated, err = provisionRole(ctx, tx, readerSpec, readerPassword, summary); err != nil {
		return err
	}
	if summary.authRoleCreated, err = provisionRole(ctx, tx, authSpec, authPassword, summary); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit role changes: %w", err)
	}
	return nil
}

// provisionRole creates or repairs one role inside tx and reports whether it
// was created.
func provisionRole(ctx context.Context, tx *sql.Tx, spec roleSpec, password string, summary *provisionSummary) (bool, error) {
	var exists bool
	if err := tx.QueryRowContext(ctx, roleExistsSQL, spec.name).Scan(&exists); err != nil {
		return false, fmt.Errorf("check role %s: %w", spec.name, err)
	}
	if !exists {
		if _, err := tx.ExecContext(ctx, createRoleSQL(spec.name)); err != nil {
			return false, fmt.Errorf("create role %s: %w", spec.name, err)
		}
	}

	var alterRole string
	if err := tx.QueryRowContext(ctx, alterRoleFormatSQL, spec.name, password, "infinity").Scan(&alterRole); err != nil {
		return false, fmt.Errorf("build %s password statement: %w", spec.name, err)
	}
	if _, err := tx.ExecContext(ctx, alterRole); err != nil {
		// Never include the statement: it contains the password.
		return false, fmt.Errorf("set %s login and password (%s): %w", spec.name, spec.setting, err)
	}

	for _, stmt := range spec.settings {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return false, fmt.Errorf("set %s defaults: %w", spec.name, err)
		}
	}

	revokes, err := queryStrings(ctx, tx, memberOfFormatSQL, spec.name)
	if err != nil {
		return false, fmt.Errorf("list role memberships: %w", err)
	}
	for _, stmt := range revokes {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return false, fmt.Errorf("revoke role membership: %w", err)
		}
	}
	summary.membershipsRevoked += len(revokes)
	var remaining int
	if err := tx.QueryRowContext(ctx, remainingMembershipsSQL, spec.name).Scan(&remaining); err != nil {
		return false, fmt.Errorf("verify role memberships: %w", err)
	}
	if remaining != 0 {
		return false, fmt.Errorf("%s is still a member of %d roles; remove those memberships manually", spec.name, remaining)
	}

	var grantConnect string
	if err := tx.QueryRowContext(ctx, grantConnectFormatSQL, spec.name).Scan(&grantConnect); err != nil {
		return false, fmt.Errorf("build connect grant: %w", err)
	}
	var revokeDatabase, revokeTemporary string
	if err := tx.QueryRowContext(ctx, databaseRevokeFormatSQL, spec.name).Scan(&revokeDatabase, &revokeTemporary); err != nil {
		return false, fmt.Errorf("build database privilege statements: %w", err)
	}
	statements := append([]string{revokeDatabase, revokeTemporary}, spec.privileges()...)
	for _, stmt := range append(statements, grantConnect) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return false, fmt.Errorf("set %s privileges: %w", spec.name, err)
		}
	}
	return !exists, nil
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func queryStrings(ctx context.Context, q queryer, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

// provisionIndexesConcurrently builds each index outside any transaction.
// An index left invalid by an interrupted concurrent build is dropped
// concurrently and rebuilt.
func provisionIndexesConcurrently(ctx context.Context, conn *sql.Conn, summary *provisionSummary) error {
	// Index builds may legitimately run long; the context deadline bounds them.
	for _, stmt := range []string{`SET statement_timeout = 0`, `SET lock_timeout = 0`} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("prepare index session: %w", err)
		}
	}
	for _, idx := range provisionIndexes {
		state, err := indexState(ctx, conn, idx.name)
		if err != nil {
			return err
		}
		outcome := "present"
		switch state {
		case indexValid:
		case indexInvalid:
			log.Printf("api provisioning: index %s is invalid (an earlier build was interrupted); rebuilding", idx.name)
			if _, err := conn.ExecContext(ctx, `DROP INDEX CONCURRENTLY IF EXISTS public.`+idx.name); err != nil {
				return fmt.Errorf("drop invalid index %s: %w", idx.name, err)
			}
			outcome = "rebuilt"
			fallthrough
		case indexMissing:
			if outcome == "present" {
				outcome = "created"
			}
			log.Printf("api provisioning: building index %s concurrently (this can take a while on large tables)", idx.name)
			if _, err := conn.ExecContext(ctx, idx.createSQL); err != nil {
				return fmt.Errorf("create index %s: %w (re-run provisioning to repair)", idx.name, err)
			}
			after, err := indexState(ctx, conn, idx.name)
			if err != nil {
				return err
			}
			if after != indexValid {
				return fmt.Errorf("index %s is not valid after building; a non-index relation may use that name", idx.name)
			}
		}
		summary.indexes = append(summary.indexes, idx.name+" "+outcome)
	}
	return nil
}

type indexStatus int

const (
	indexMissing indexStatus = iota
	indexValid
	indexInvalid
)

func indexState(ctx context.Context, conn *sql.Conn, name string) (indexStatus, error) {
	var valid bool
	err := conn.QueryRowContext(ctx, indexValiditySQL, name).Scan(&valid)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return indexMissing, nil
	case err != nil:
		return indexMissing, fmt.Errorf("check index %s: %w", name, err)
	case valid:
		return indexValid, nil
	default:
		return indexInvalid, nil
	}
}
