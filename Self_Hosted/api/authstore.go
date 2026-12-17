package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	authQueryTimeout  = 5 * time.Second
	maxAuthOpenConns  = 4
	authSchema        = "avsm_auth"
	uniqueViolationPG = "23505"
)

// errDuplicate reports that a user or token name is already taken.
var errDuplicate = errors.New("already exists")

type apiTokenInfo struct {
	ID         int64
	Name       string
	CreatedAt  time.Time
	LastUsedAt sql.NullTime
}

type userRecord struct {
	ID           int64
	Username     string
	PasswordHash string
	Disabled     bool
	CreatedAt    time.Time
	LastLoginAt  sql.NullTime
}

type sessionRecord struct {
	UserID    int64
	Username  string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// authStore is the identity data the server and the admin CLI use. It is
// backed by the avsm_auth role, which can reach only the avsm_auth schema.
// Secrets are never stored: tokens and session IDs are kept as SHA-256
// digests, passwords as argon2id hashes.
type authStore interface {
	Ping(ctx context.Context) error

	// UseToken looks up a token digest and records that it was used.
	UseToken(ctx context.Context, digest [sha256.Size]byte, now time.Time) (apiTokenInfo, bool, error)
	CreateToken(ctx context.Context, name string, digest [sha256.Size]byte) error
	RevokeToken(ctx context.Context, name string) (bool, error)
	ListTokens(ctx context.Context) ([]apiTokenInfo, error)

	UserByName(ctx context.Context, username string) (userRecord, bool, error)
	CreateUser(ctx context.Context, username, passwordHash string) error
	// SetPassword replaces a user's password hash and ends every session of
	// that user except keep (when not nil). It returns the sessions ended.
	SetPassword(ctx context.Context, userID int64, passwordHash string, keep *[sha256.Size]byte) (int64, error)
	// RecordLogin stores the sign-in time and, when newHash is not empty, an
	// upgraded password hash.
	RecordLogin(ctx context.Context, userID int64, now time.Time, newHash string) error
	// SetDisabled disables or enables a user; disabling ends their sessions.
	SetDisabled(ctx context.Context, username string, disabled bool) (found bool, sessionsEnded int64, err error)
	ListUsers(ctx context.Context) ([]userRecord, error)

	CreateSession(ctx context.Context, digest [sha256.Size]byte, userID int64, now, expires time.Time) error
	// UseSession returns the session when it exists, has not expired, has
	// been used after idleCutoff, and its user is enabled; it also records
	// the use.
	UseSession(ctx context.Context, digest [sha256.Size]byte, now, idleCutoff time.Time) (sessionRecord, bool, error)
	DeleteSession(ctx context.Context, digest [sha256.Size]byte) error
	PurgeSessions(ctx context.Context, now, idleCutoff time.Time) (int64, error)
}

type pgAuthStore struct {
	db *sql.DB
}

func newPGAuthStore(db *sql.DB) *pgAuthStore { return &pgAuthStore{db: db} }

func configureAuthPool(db *sql.DB) {
	db.SetMaxOpenConns(maxAuthOpenConns)
	db.SetMaxIdleConns(maxAuthOpenConns)
	db.SetConnMaxLifetime(5 * time.Minute)
	db.SetConnMaxIdleTime(time.Minute)
}

func withAuthTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, authQueryTimeout)
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == uniqueViolationPG
}

const (
	useTokenSQL = `UPDATE avsm_auth.api_tokens SET last_used_at = $2
WHERE token_hash = $1
RETURNING id, name, created_at, last_used_at`
	createTokenSQL = `INSERT INTO avsm_auth.api_tokens (name, token_hash) VALUES ($1, $2)`
	revokeTokenSQL = `DELETE FROM avsm_auth.api_tokens WHERE lower(name) = lower($1)`
	listTokensSQL  = `SELECT id, name, created_at, last_used_at FROM avsm_auth.api_tokens ORDER BY lower(name)`

	userByNameSQL = `SELECT id, username, password_hash, disabled, created_at, last_login_at
FROM avsm_auth.users WHERE username = $1`
	createUserSQL  = `INSERT INTO avsm_auth.users (username, password_hash) VALUES ($1, $2)`
	setPasswordSQL = `UPDATE avsm_auth.users
SET password_hash = $2, password_changed_at = now(), updated_at = now()
WHERE id = $1`
	endOtherSessionsSQL = `DELETE FROM avsm_auth.sessions WHERE user_id = $1 AND ($2::bytea IS NULL OR id_hash <> $2::bytea)`
	recordLoginSQL      = `UPDATE avsm_auth.users
SET last_login_at = $2,
    password_hash = CASE WHEN $3 = '' THEN password_hash ELSE $3 END
WHERE id = $1`
	setDisabledSQL = `UPDATE avsm_auth.users SET disabled = $2, updated_at = now()
WHERE username = $1 RETURNING id`
	endUserSessionsSQL = `DELETE FROM avsm_auth.sessions WHERE user_id = $1`
	listUsersSQL       = `SELECT id, username, '', disabled, created_at, last_login_at FROM avsm_auth.users ORDER BY username`

	createSessionSQL = `INSERT INTO avsm_auth.sessions (id_hash, user_id, created_at, last_seen_at, expires_at)
VALUES ($1, $2, $3, $3, $4)`
	useSessionSQL = `UPDATE avsm_auth.sessions AS s SET last_seen_at = $2
FROM avsm_auth.users AS u
WHERE s.id_hash = $1 AND u.id = s.user_id AND NOT u.disabled
  AND s.expires_at > $2 AND s.last_seen_at > $3
RETURNING s.user_id, u.username, s.created_at, s.expires_at`
	deleteSessionSQL = `DELETE FROM avsm_auth.sessions WHERE id_hash = $1`
	purgeSessionsSQL = `DELETE FROM avsm_auth.sessions WHERE expires_at <= $1 OR last_seen_at <= $2`
)

func (s *pgAuthStore) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func (s *pgAuthStore) UseToken(ctx context.Context, digest [sha256.Size]byte, now time.Time) (apiTokenInfo, bool, error) {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	var t apiTokenInfo
	err := s.db.QueryRowContext(ctx, useTokenSQL, digest[:], now).Scan(&t.ID, &t.Name, &t.CreatedAt, &t.LastUsedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return t, false, nil
	}
	return t, err == nil, err
}

func (s *pgAuthStore) CreateToken(ctx context.Context, name string, digest [sha256.Size]byte) error {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	_, err := s.db.ExecContext(ctx, createTokenSQL, name, digest[:])
	if isUniqueViolation(err) {
		return errDuplicate
	}
	return err
}

func (s *pgAuthStore) RevokeToken(ctx context.Context, name string) (bool, error) {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	res, err := s.db.ExecContext(ctx, revokeTokenSQL, name)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *pgAuthStore) ListTokens(ctx context.Context) ([]apiTokenInfo, error) {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, listTokensSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []apiTokenInfo
	for rows.Next() {
		var t apiTokenInfo
		if err := rows.Scan(&t.ID, &t.Name, &t.CreatedAt, &t.LastUsedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func scanUser(row interface{ Scan(...any) error }) (userRecord, error) {
	var u userRecord
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Disabled, &u.CreatedAt, &u.LastLoginAt)
	return u, err
}

func (s *pgAuthStore) UserByName(ctx context.Context, username string) (userRecord, bool, error) {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	u, err := scanUser(s.db.QueryRowContext(ctx, userByNameSQL, username))
	if errors.Is(err, sql.ErrNoRows) {
		return u, false, nil
	}
	return u, err == nil, err
}

func (s *pgAuthStore) CreateUser(ctx context.Context, username, passwordHash string) error {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	_, err := s.db.ExecContext(ctx, createUserSQL, username, passwordHash)
	if isUniqueViolation(err) {
		return errDuplicate
	}
	return err
}

func (s *pgAuthStore) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *pgAuthStore) SetPassword(ctx context.Context, userID int64, passwordHash string, keep *[sha256.Size]byte) (int64, error) {
	var ended int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, setPasswordSQL, userID, passwordHash)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("user %d not found", userID)
		}
		var keepArg any
		if keep != nil {
			keepArg = keep[:]
		}
		res, err = tx.ExecContext(ctx, endOtherSessionsSQL, userID, keepArg)
		if err != nil {
			return err
		}
		ended, err = res.RowsAffected()
		return err
	})
	return ended, err
}

func (s *pgAuthStore) RecordLogin(ctx context.Context, userID int64, now time.Time, newHash string) error {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	_, err := s.db.ExecContext(ctx, recordLoginSQL, userID, now, newHash)
	return err
}

func (s *pgAuthStore) SetDisabled(ctx context.Context, username string, disabled bool) (bool, int64, error) {
	var found bool
	var ended int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var id int64
		err := tx.QueryRowContext(ctx, setDisabledSQL, username, disabled).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		if !disabled {
			return nil
		}
		res, err := tx.ExecContext(ctx, endUserSessionsSQL, id)
		if err != nil {
			return err
		}
		ended, err = res.RowsAffected()
		return err
	})
	return found, ended, err
}

func (s *pgAuthStore) ListUsers(ctx context.Context) ([]userRecord, error) {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, listUsersSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []userRecord
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *pgAuthStore) CreateSession(ctx context.Context, digest [sha256.Size]byte, userID int64, now, expires time.Time) error {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	_, err := s.db.ExecContext(ctx, createSessionSQL, digest[:], userID, now, expires)
	return err
}

func (s *pgAuthStore) UseSession(ctx context.Context, digest [sha256.Size]byte, now, idleCutoff time.Time) (sessionRecord, bool, error) {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	var r sessionRecord
	err := s.db.QueryRowContext(ctx, useSessionSQL, digest[:], now, idleCutoff).Scan(&r.UserID, &r.Username, &r.CreatedAt, &r.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

func (s *pgAuthStore) DeleteSession(ctx context.Context, digest [sha256.Size]byte) error {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	_, err := s.db.ExecContext(ctx, deleteSessionSQL, digest[:])
	return err
}

func (s *pgAuthStore) PurgeSessions(ctx context.Context, now, idleCutoff time.Time) (int64, error) {
	ctx, cancel := withAuthTimeout(ctx)
	defer cancel()
	res, err := s.db.ExecContext(ctx, purgeSessionsSQL, now, idleCutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---- Startup self-check of the avsm_auth role ----

// authSelfCheckSQL confirms the identity role cannot read or change event
// data and has no elevated attributes.
const authSelfCheckSQL = `SELECT
    current_user,
    r.rolsuper, r.rolcreaterole, r.rolcreatedb, r.rolbypassrls, r.rolreplication,
    EXISTS (SELECT 1 FROM pg_auth_members m WHERE m.member = r.oid),
    has_any_column_privilege(current_user, 'public.metric_events', 'SELECT, INSERT, UPDATE, REFERENCES')
        OR has_table_privilege(current_user, 'public.metric_events', 'DELETE, TRUNCATE')
        OR has_any_column_privilege(current_user, 'public.v2_records', 'SELECT, INSERT, UPDATE, REFERENCES')
        OR has_table_privilege(current_user, 'public.v2_records', 'DELETE, TRUNCATE')
        OR has_any_column_privilege(current_user, 'public.v2_runs', 'SELECT, INSERT, UPDATE, REFERENCES')
        OR has_table_privilege(current_user, 'public.v2_runs', 'DELETE, TRUNCATE')
        OR has_any_column_privilege(current_user, 'public.v2_contact', 'SELECT, INSERT, UPDATE, REFERENCES')
        OR has_table_privilege(current_user, 'public.v2_contact', 'DELETE, TRUNCATE'),
    has_any_column_privilege(current_user, 'public.client_status', 'SELECT, INSERT, UPDATE, REFERENCES')
        OR has_table_privilege(current_user, 'public.client_status', 'DELETE, TRUNCATE'),
    has_schema_privilege(current_user, 'public', 'CREATE'),
    has_database_privilege(current_user, current_database(), 'CREATE, TEMPORARY'),
    -- to_regclass raises an error, rather than returning NULL, for a schema
    -- the role cannot use, so check USAGE first.
    CASE WHEN EXISTS (SELECT 1 FROM pg_namespace n
                      WHERE n.nspname = 'avsm_auth' AND has_schema_privilege(n.oid, 'USAGE'))
         THEN to_regclass('avsm_auth.users') IS NOT NULL
              AND to_regclass('avsm_auth.sessions') IS NOT NULL
              AND to_regclass('avsm_auth.api_tokens') IS NOT NULL
         ELSE false
    END
FROM pg_roles r
WHERE r.rolname = current_user`

type authSelfCheckResult struct {
	User               string
	Superuser          bool
	CreateRole         bool
	CreateDB           bool
	BypassRLS          bool
	Replication        bool
	MemberOfRoles      bool
	CanUseEvents       bool
	CanUseClientStatus bool
	CanCreateInPublic  bool
	CanCreateInDB      bool
	TablesExist        bool
}

func (r authSelfCheckResult) problems() []string {
	var problems []string
	add := func(bad bool, msg string) {
		if bad {
			problems = append(problems, msg)
		}
	}
	add(r.User != authRole, "the role is not "+authRole)
	add(r.Superuser, "role is a superuser")
	add(r.CreateRole, "role can create roles")
	add(r.CreateDB, "role can create databases")
	add(r.BypassRLS, "role bypasses row-level security")
	add(r.Replication, "role has the replication attribute")
	add(r.MemberOfRoles, "role is a member of other roles (it could SET ROLE to gain privileges)")
	add(r.CanUseEvents, "role has privileges on metric_events, v2_records, v2_runs or v2_contact")
	add(r.CanUseClientStatus, "role has privileges on client_status")
	add(r.CanCreateInPublic, "role can CREATE objects in schema public")
	add(r.CanCreateInDB, "role can create schemas or temporary tables in the database (CREATE or TEMPORARY)")
	add(!r.TablesExist, "the avsm_auth tables do not exist or the role cannot use schema avsm_auth")
	return problems
}

// runAuthSelfCheck refuses to let the server start with an identity role
// that could reach event data.
func runAuthSelfCheck(ctx context.Context, db *sql.DB) (authSelfCheckResult, error) {
	var r authSelfCheckResult
	err := db.QueryRowContext(ctx, authSelfCheckSQL).Scan(
		&r.User, &r.Superuser, &r.CreateRole, &r.CreateDB, &r.BypassRLS, &r.Replication,
		&r.MemberOfRoles, &r.CanUseEvents, &r.CanUseClientStatus, &r.CanCreateInPublic, &r.CanCreateInDB,
		&r.TablesExist,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return r, errors.New("could not find the current role in pg_roles")
	}
	if err != nil {
		return r, err
	}
	if problems := r.problems(); len(problems) > 0 {
		return r, fmt.Errorf("database role %q is not safe for sign-in data: %s; run the provision command and use the %s role",
			r.User, strings.Join(problems, "; "), authRole)
	}
	return r, nil
}
