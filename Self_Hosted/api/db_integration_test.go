package main

// Database-backed tests. They run only when API_TEST_DATABASE_URL points
// at a disposable PostgreSQL database and an ADMIN (superuser) account, for
// example the throwaway container started by api_integration_test.sh:
//
//	API_TEST_DATABASE_URL=postgres://metrics_user:pw@127.0.0.1:5432/metrics?sslmode=disable go test ./...
//
// The ingest schema (../schema.sql, or API_TEST_SCHEMA_FILE) is applied
// first. The tests provision metrics_reader and avsm_auth, then prove what
// each role can and cannot do.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func integrationAdminDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	dsn := os.Getenv("API_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set API_TEST_DATABASE_URL (admin connection to a disposable database) to run database tests")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("open admin database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("ping admin database: %v", err)
	}
	schemaPath := os.Getenv("API_TEST_SCHEMA_FILE")
	if schemaPath == "" {
		schemaPath = "../schema.sql"
	}
	schema, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read ingest schema: %v", err)
	}
	if _, err := db.ExecContext(ctx, string(schema)); err != nil {
		t.Fatalf("apply ingest schema: %v", err)
	}
	return db, dsn
}

func randomSuffix(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func readerDSN(t *testing.T, adminDSN, password string) string {
	t.Helper()
	return roleDSN(t, adminDSN, readerRole, password)
}

func roleDSN(t *testing.T, adminDSN, role, password string) string {
	t.Helper()
	u, err := url.Parse(adminDSN)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatalf("API_TEST_DATABASE_URL must be a postgres:// URL")
	}
	u.User = url.UserPassword(role, password)
	return u.String()
}

func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

type seededEvent struct {
	client, metric, action string
	at                     time.Time
}

func TestDatabaseIntegration(t *testing.T) {
	admin, adminDSN := integrationAdminDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	prefix := "IT" + randomSuffix(t, 4) + "_"
	roomA, roomB, roomC := prefix+"BSS_245", prefix+"HOLT_155", prefix+"ARTS_107"
	base := time.Now().UTC().Truncate(time.Hour).Add(-48 * time.Hour)
	tie := base.Add(30 * time.Minute)
	seed := []seededEvent{
		{roomA, "Ok", "Heartbeat", base},
		{roomA, "Ok", "Heartbeat", base.Add(5 * time.Minute)},
		{roomA, "Ok", "Heartbeat", base.Add(65 * time.Minute)},
		{roomA, "System - User", "Started", base.Add(10 * time.Minute)},
		{roomA, "hdmi", "Started", base.Add(11 * time.Minute)},
		{roomA, "Projector_1", "Started", base.Add(12 * time.Minute)},
		{roomA, "pc", "Started", base.Add(20 * time.Minute)},
		{roomA, "Btn_Volume_Up Pressed", "Trace", tie},
		{roomA, "Btn_Volume_Up Tapped", "Trace", tie}, // same timestamp: ordered by event_id
		{roomA, "Projector_1", "Stopped", base.Add(50 * time.Minute)},
		{roomA, "System - Inactivity", "Stopped", base.Add(55 * time.Minute)},
		{roomB, "Ok", "Heartbeat", base.Add(2 * time.Hour)},
		{roomB, "Ok", "Heartbeat", base.Add(2*time.Hour + 5*time.Minute)},
		{roomB, "Ok", "Heartbeat", base.Add(2*time.Hour + 10*time.Minute)},
		{roomC, "Projector_1", "Disconnected", base.Add(3 * time.Hour)},
		{roomC, "Projector_1", "Connected", base.Add(3*time.Hour + time.Minute)},
	}
	for i, e := range seed {
		_, err := admin.ExecContext(ctx, `INSERT INTO metric_events
    (clientname, sort_key, event_timestamp, metric, action, event_id, received_at, source_ip)
VALUES ($1, $2, $3, $4, $5, gen_random_uuid(), $6, '192.0.2.44')`,
			e.client, fmt.Sprintf("%s#%03d", e.at.Format(time.RFC3339Nano), i), e.at, e.metric, e.action, e.at.Add(10*time.Second))
		if err != nil {
			t.Fatalf("seed row %d: %v", i, err)
		}
	}
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DELETE FROM metric_events WHERE clientname LIKE $1`, prefix+"%")
	})

	password := "It-" + randomSuffix(t, 16)
	authPassword := "Auth-" + randomSuffix(t, 16)

	t.Run("provision is idempotent and repairs invalid indexes", func(t *testing.T) {
		first, err := provision(ctx, admin, password, authPassword)
		if err != nil {
			t.Fatalf("first provision: %v", err)
		}
		second, err := provision(ctx, admin, password, authPassword)
		if err != nil {
			t.Fatalf("second provision: %v", err)
		}
		if second.roleCreated || second.authRoleCreated || strings.Join(second.indexes, ",") != "idx_metric_events_activity_ts present,idx_metric_events_heartbeat_client_ts present,idx_metric_events_state_client_metric_ts present,idx_v2_records_at present,idx_v2_records_comms_at present" {
			t.Fatalf("second run summary = %s (first %s)", second, first)
		}
		// Simulate an interrupted CREATE INDEX CONCURRENTLY.
		if _, err := admin.ExecContext(ctx, `UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'public.idx_metric_events_activity_ts'::regclass`); err != nil {
			t.Fatalf("mark index invalid: %v", err)
		}
		third, err := provision(ctx, admin, password, authPassword)
		if err != nil {
			t.Fatalf("repair provision: %v", err)
		}
		if !strings.Contains(strings.Join(third.indexes, ","), "idx_metric_events_activity_ts rebuilt") {
			t.Fatalf("invalid index not rebuilt: %s", third)
		}
		var valid bool
		if err := admin.QueryRowContext(ctx, indexValiditySQL, "idx_metric_events_activity_ts").Scan(&valid); err != nil || !valid {
			t.Fatalf("index valid=%v err=%v", valid, err)
		}
		// A stale membership granted by an administrator is removed.
		if _, err := admin.ExecContext(ctx, `GRANT pg_read_all_data TO metrics_reader`); err != nil {
			t.Fatalf("grant membership: %v", err)
		}
		fourth, err := provision(ctx, admin, password, authPassword)
		if err != nil || fourth.membershipsRevoked != 1 {
			t.Fatalf("membership not revoked: %s %v", fourth, err)
		}
	})

	reader, err := sql.Open("pgx", readerDSN(t, adminDSN, password))
	if err != nil {
		t.Fatal(err)
	}
	configurePool(reader)
	t.Cleanup(func() { _ = reader.Close() })

	t.Run("self-check accepts metrics_reader and rejects the admin role", func(t *testing.T) {
		res, err := runSelfCheck(ctx, reader)
		if err != nil {
			t.Fatalf("metrics_reader rejected: %v", err)
		}
		if res.User != readerRole || res.CanReadSourceAddress || res.CanReadSortKey || res.CanCreateInDatabase || res.CanCreateLargeObjects {
			t.Fatalf("self-check result = %+v", res)
		}
		if _, err := runSelfCheck(ctx, admin); err == nil || !strings.Contains(err.Error(), "superuser") {
			t.Fatalf("admin role accepted: %v", err)
		}
	})

	t.Run("metrics_reader cannot write or read sensitive columns", func(t *testing.T) {
		conn, err := reader.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			// Return the pooled session to its role defaults.
			_, _ = conn.ExecContext(context.Background(), `RESET default_transaction_read_only`)
			_ = conn.Close()
		}()

		var timeout string
		if err := conn.QueryRowContext(ctx, `SHOW statement_timeout`).Scan(&timeout); err != nil || timeout != "30s" {
			t.Fatalf("statement_timeout = %q, %v", timeout, err)
		}
		// Layer 1: sessions are read-only by default.
		_, err = conn.ExecContext(ctx, `DELETE FROM metric_events WHERE clientname = $1`, roomA)
		if code := sqlState(err); code != "25006" {
			t.Fatalf("DELETE in default session: SQLSTATE %q (%v), want 25006 read_only_sql_transaction", code, err)
		}
		// Layer 2: even after opting out of read-only mode, privileges deny writes.
		if _, err := conn.ExecContext(ctx, `SET default_transaction_read_only = off`); err != nil {
			t.Fatalf("set read-write: %v", err)
		}
		denied := []string{
			`INSERT INTO metric_events (clientname, sort_key, event_timestamp, metric, action, event_id, received_at, source_ip)
VALUES ('x', 'x', now(), 'x', 'x', gen_random_uuid(), now(), '127.0.0.1')`,
			`UPDATE metric_events SET metric = 'x' WHERE clientname = '` + roomA + `'`,
			`DELETE FROM metric_events WHERE clientname = '` + roomA + `'`,
			`TRUNCATE metric_events`,
			`UPDATE heartbeat_purge_status SET status = 'failed'`,
			`DELETE FROM heartbeat_purge_status`,
			`UPDATE client_status SET last_seen_at = now()`,
			`DELETE FROM client_status`,
			`INSERT INTO client_status (clientname, last_seen_at) VALUES ('x', now())`,
			`SELECT source_ip FROM metric_events LIMIT 1`,
			`SELECT sort_key FROM metric_events LIMIT 1`,
			`SELECT * FROM metric_events LIMIT 1`,
			`SELECT source_ip FROM v2_records LIMIT 1`,
			`SELECT * FROM v2_records LIMIT 1`,
			`DELETE FROM v2_records`,
			`UPDATE v2_runs SET agent = 'x'`,
			`DELETE FROM v2_contact`,
			`INSERT INTO v2_contact VALUES ('x', now(), 1)`,
			`CREATE TABLE public.api_should_not_exist (id int)`,
			`CREATE TEMP TABLE api_should_not_exist (id int)`,
			`CREATE SCHEMA api_should_not_exist`,
			`SELECT lo_from_bytea(0, '\x00'::bytea)`,
			`SELECT lo_create(0)`,
			`SET ROLE metrics_user`,
			`SELECT username FROM avsm_auth.users LIMIT 1`,
			`SELECT token_hash FROM avsm_auth.api_tokens LIMIT 1`,
		}
		for _, stmt := range denied {
			_, err := conn.ExecContext(ctx, stmt)
			if code := sqlState(err); code != "42501" {
				t.Fatalf("%s\n=> SQLSTATE %q (%v), want 42501 insufficient_privilege", stmt, code, err)
			}
		}
		var count int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM metric_events WHERE clientname = $1`, roomA).Scan(&count); err != nil || count != 11 {
			t.Fatalf("permitted read failed: count=%d err=%v", count, err)
		}

		wrong, err := sql.Open("pgx", readerDSN(t, adminDSN, "wrong-"+password))
		if err != nil {
			t.Fatal(err)
		}
		defer wrong.Close()
		if err := wrong.PingContext(ctx); err == nil {
			t.Fatal("metrics_reader logged in with a wrong password")
		}
	})

	t.Run("store queries return seeded data", func(t *testing.T) {
		st := newPGStore(reader)
		rng := timeRange{From: base.Add(-time.Hour), To: base.Add(4 * time.Hour)}

		info, err := st.Info(ctx)
		if err != nil || info.ActivityRange.FirstEvent == nil || info.ActivityRange.LastEvent == nil {
			t.Fatalf("Info = %+v, %v", info, err)
		}

		clients, err := st.Clients(ctx, rng)
		if err != nil {
			t.Fatal(err)
		}
		byName := map[string]clientSummary{}
		for _, c := range clients {
			byName[c.ClientName] = c
		}
		a, b, c := byName[roomA], byName[roomB], byName[roomC]
		if a.EventCount != 8 || a.HeartbeatCount != 3 || a.FirstEvent == nil || a.LastHeartbeat == nil ||
			!a.FirstEvent.Equal(base.Add(10*time.Minute)) || !a.LastHeartbeat.Equal(base.Add(65*time.Minute)) {
			t.Fatalf("room A = %+v", a)
		}
		if b.EventCount != 0 || b.HeartbeatCount != 3 || b.FirstEvent != nil || b.LastEvent != nil {
			t.Fatalf("heartbeat-only room B = %+v", b)
		}
		if c.EventCount != 2 || c.HeartbeatCount != 0 || c.LastHeartbeat != nil {
			t.Fatalf("room C = %+v", c)
		}

		rows, truncated, err := st.Summary(ctx, summaryQuery{Range: rng, Clients: []string{roomA}})
		if err != nil || truncated || len(rows) != 8 {
			t.Fatalf("summary rows=%d truncated=%v err=%v", len(rows), truncated, err)
		}
		withHB, _, err := st.Summary(ctx, summaryQuery{Range: rng, Clients: []string{roomA}, IncludeHeartbeats: true})
		if err != nil || len(withHB) != 9 {
			t.Fatalf("summary with heartbeats = %d, %v", len(withHB), err)
		}

		series, truncated, err := st.Heartbeats(ctx, heartbeatQuery{Range: rng, Bucket: "hour", Clients: []string{roomA, roomB}})
		if err != nil || truncated || len(series) != 2 {
			t.Fatalf("heartbeat series = %+v, %v", series, err)
		}
		for _, s := range series {
			if s.ClientName == roomA {
				if len(s.Buckets) != 2 || s.Buckets[0].Count != 2 || !s.Buckets[0].Start.Equal(base) || s.Buckets[1].Count != 1 {
					t.Fatalf("room A buckets = %+v", s.Buckets)
				}
			}
		}
		daily, _, err := st.Heartbeats(ctx, heartbeatQuery{Range: rng, Bucket: "day", Clients: []string{roomB}})
		if err != nil || len(daily) != 1 || len(daily[0].Buckets) != 1 || daily[0].Buckets[0].Count != 3 ||
			!daily[0].Buckets[0].Start.Equal(base.Add(2*time.Hour).Truncate(24*time.Hour)) {
			t.Fatalf("daily buckets = %+v, %v", daily, err)
		}
	})

	t.Run("live status loads, listens, and uses the state index", func(t *testing.T) {
		liveTestDatabase(ctx, t, admin, reader, readerDSN(t, adminDSN, password), prefix, roomA, roomC, base)
	})

	t.Run("v2 records, runs and live status", func(t *testing.T) {
		v2TestDatabase(ctx, t, admin, reader, readerDSN(t, adminDSN, password), prefix)
	})

	t.Run("HTTP pagination walks every event exactly once", func(t *testing.T) {
		cfg := testConfig()
		auth := newFakeAuthStore()
		auth.addToken("pagination", testToken)
		srv := httptest.NewServer(newServer(cfg, newPGStore(reader), auth))
		defer srv.Close()

		var want []string
		rows, err := admin.QueryContext(ctx, `SELECT event_id::text FROM metric_events
WHERE clientname = ANY($1::text[]) AND action <> 'Heartbeat' ORDER BY event_timestamp, event_id`, []string{roomA, roomC})
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			want = append(want, id)
		}
		rows.Close()

		params := url.Values{}
		params.Set("from", base.Add(-time.Hour).Format(time.RFC3339))
		params.Set("to", base.Add(4*time.Hour).Format(time.RFC3339))
		params.Add("client", roomA)
		params.Add("client", roomC)
		params.Set("limit", "1")
		var got []string
		cursor := ""
		for page := 0; page < 50; page++ {
			q := url.Values{}
			for k, v := range params {
				q[k] = v
			}
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/events?"+q.Encode(), nil)
			req.Header.Set("Authorization", "Bearer "+testToken)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				Events []struct {
					EventID string `json:"event_id"`
					Action  string `json:"action"`
				} `json:"events"`
				NextCursor *string `json:"next_cursor"`
			}
			err = json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("page %d: status %d err %v", page, resp.StatusCode, err)
			}
			for _, e := range body.Events {
				got = append(got, e.EventID)
				if e.Action == "Heartbeat" {
					t.Fatal("heartbeat returned without include_heartbeats")
				}
			}
			if body.NextCursor == nil {
				break
			}
			cursor = *body.NextCursor
		}
		if strings.Join(got, ",") != strings.Join(want, ",") || len(want) != 10 {
			t.Fatalf("paged event ids\n got %v\nwant %v", got, want)
		}

		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/info", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("info status %d", resp.StatusCode)
		}
	})

	authDB, err := sql.Open("pgx", roleDSN(t, adminDSN, authRole, authPassword))
	if err != nil {
		t.Fatal(err)
	}
	configureAuthPool(authDB)
	t.Cleanup(func() { _ = authDB.Close() })
	userPrefix := "it" + randomSuffix(t, 4)
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DELETE FROM avsm_auth.users WHERE username LIKE $1`, userPrefix+"%")
		_, _ = admin.ExecContext(context.Background(), `DELETE FROM avsm_auth.api_tokens WHERE name LIKE $1`, userPrefix+"%")
	})

	t.Run("avsm_auth reaches only its own schema", func(t *testing.T) {
		res, err := runAuthSelfCheck(ctx, authDB)
		if err != nil || res.User != authRole {
			t.Fatalf("avsm_auth rejected: %+v %v", res, err)
		}
		if _, err := runAuthSelfCheck(ctx, admin); err == nil || !strings.Contains(err.Error(), "superuser") {
			t.Fatalf("admin role accepted for sign-in data: %v", err)
		}
		if _, err := runAuthSelfCheck(ctx, reader); err == nil || !strings.Contains(err.Error(), "metric_events") {
			t.Fatalf("metrics_reader accepted for sign-in data: %v", err)
		}
		denied := []string{
			`SELECT clientname FROM metric_events LIMIT 1`,
			`SELECT * FROM client_status LIMIT 1`,
			`SELECT * FROM heartbeat_purge_status`,
			`INSERT INTO metric_events (clientname, sort_key, event_timestamp, metric, action, event_id, received_at, source_ip)
VALUES ('x', 'x', now(), 'x', 'x', gen_random_uuid(), now(), '127.0.0.1')`,
			`CREATE TABLE avsm_auth.should_not_exist (id int)`,
			`DROP TABLE avsm_auth.sessions`,
			`ALTER TABLE avsm_auth.users ADD COLUMN x int`,
			`CREATE TEMP TABLE should_not_exist (id int)`,
			`SELECT lo_create(0)`,
			`SET ROLE metrics_user`,
		}
		for _, stmt := range denied {
			_, err := authDB.ExecContext(ctx, stmt)
			if code := sqlState(err); code != "42501" {
				t.Fatalf("%s\n=> SQLSTATE %q (%v), want 42501 insufficient_privilege", stmt, code, err)
			}
		}
	})

	t.Run("auth store keeps users, sessions and tokens", func(t *testing.T) {
		st := newPGAuthStore(authDB)
		now := time.Now().UTC().Truncate(time.Microsecond)
		name := userPrefix + "alice"
		hash, err := hashPassword("correct horse battery staple")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.CreateUser(ctx, name, hash); err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		if err := st.CreateUser(ctx, name, hash); !errors.Is(err, errDuplicate) {
			t.Fatalf("duplicate user: %v", err)
		}
		if err := st.CreateUser(ctx, "Upper", hash); err == nil {
			t.Fatal("database accepted an un-normalized username")
		}
		user, found, err := st.UserByName(ctx, name)
		if err != nil || !found || user.PasswordHash != hash || user.Disabled {
			t.Fatalf("UserByName = %+v %v %v", user, found, err)
		}

		_, first, _ := newSessionID()
		_, second, _ := newSessionID()
		for _, d := range [][32]byte{first, second} {
			if err := st.CreateSession(ctx, d, user.ID, now, now.Add(time.Hour)); err != nil {
				t.Fatalf("CreateSession: %v", err)
			}
		}
		if s, ok, err := st.UseSession(ctx, first, now.Add(time.Minute), now.Add(-time.Hour)); err != nil || !ok || s.Username != name {
			t.Fatalf("UseSession = %+v %v %v", s, ok, err)
		}
		if _, ok, _ := st.UseSession(ctx, first, now.Add(2*time.Hour), now); ok {
			t.Fatal("expired session accepted")
		}
		if _, ok, _ := st.UseSession(ctx, second, now.Add(2*time.Minute), now.Add(time.Minute)); ok {
			t.Fatal("idle session accepted")
		}
		ended, err := st.SetPassword(ctx, user.ID, hash, &first)
		if err != nil || ended != 1 {
			t.Fatalf("SetPassword ended %d sessions, %v", ended, err)
		}
		found, ended, err = st.SetDisabled(ctx, name, true)
		if err != nil || !found || ended != 1 {
			t.Fatalf("SetDisabled = %v %d %v", found, ended, err)
		}
		if _, _, err := st.SetDisabled(ctx, name, false); err != nil {
			t.Fatal(err)
		}
		if err := st.RecordLogin(ctx, user.ID, now, ""); err != nil {
			t.Fatal(err)
		}
		users, err := st.ListUsers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		listed := false
		for _, u := range users {
			if u.Username == name {
				listed = u.LastLoginAt.Valid && u.PasswordHash == "" && !u.Disabled
			}
		}
		if !listed {
			t.Fatalf("ListUsers = %+v", users)
		}

		token, digest, err := newAPIToken()
		if err != nil {
			t.Fatal(err)
		}
		tokenName := userPrefix + " Room scheduler"
		if err := st.CreateToken(ctx, tokenName, digest); err != nil {
			t.Fatalf("CreateToken: %v", err)
		}
		if err := st.CreateToken(ctx, strings.ToUpper(tokenName), sha256.Sum256([]byte("other"))); !errors.Is(err, errDuplicate) {
			t.Fatalf("names must be unique regardless of case: %v", err)
		}
		info, ok, err := st.UseToken(ctx, sha256.Sum256([]byte(token)), now)
		if err != nil || !ok || info.Name != tokenName || !info.LastUsedAt.Valid {
			t.Fatalf("UseToken = %+v %v %v", info, ok, err)
		}
		if removed, err := st.RevokeToken(ctx, strings.ToLower(tokenName)); err != nil || !removed {
			t.Fatalf("RevokeToken = %v %v", removed, err)
		}
		if _, ok, _ := st.UseToken(ctx, digest, now); ok {
			t.Fatal("revoked token accepted")
		}
		if _, err := st.PurgeSessions(ctx, now.Add(2*time.Hour), now); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("HTTP sign-in with the database stores", func(t *testing.T) {
		st := newPGAuthStore(authDB)
		name := userPrefix + "bob"
		hash, err := hashPassword("another long passphrase")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.CreateUser(ctx, name, hash); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(newServer(testConfig(), newPGStore(reader), st))
		defer srv.Close()

		post := func(path, body, cookie string) *http.Response {
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if cookie != "" {
				req.Header.Set("Cookie", cookie)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			return resp
		}
		resp := post("/auth/login", `{"username":"`+strings.ToUpper(name)+`","password":"another long passphrase"}`, "")
		if resp.StatusCode != http.StatusOK || len(resp.Cookies()) != 1 {
			t.Fatalf("login status %d cookies %v", resp.StatusCode, resp.Cookies())
		}
		cookie := sessionCookieName + "=" + resp.Cookies()[0].Value

		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/info", nil)
		req.Header.Set("Cookie", cookie)
		info, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		info.Body.Close()
		if info.StatusCode != http.StatusOK {
			t.Fatalf("info with session: %d", info.StatusCode)
		}
		if resp := post("/auth/logout", `{}`, cookie); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("logout status %d", resp.StatusCode)
		}
		var left int
		if err := admin.QueryRowContext(ctx, `SELECT count(*) FROM avsm_auth.sessions s JOIN avsm_auth.users u ON u.id = s.user_id WHERE u.username = $1`, name).Scan(&left); err != nil || left != 0 {
			t.Fatalf("sessions after logout = %d, %v", left, err)
		}
		if resp := post("/auth/login", `{"username":"`+name+`","password":"wrong password here"}`, ""); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("wrong password status %d", resp.StatusCode)
		}
	})
}

func liveTestDatabase(ctx context.Context, t *testing.T, admin, reader *sql.DB, dsn, prefix, roomA, roomC string, base time.Time) {
	now := time.Now().UTC()
	// Later subtests count the seeded events, so remove the ones added here.
	defer func() {
		_, _ = admin.ExecContext(context.Background(), `DELETE FROM client_status WHERE clientname LIKE $1`, prefix+"%")
		_, _ = admin.ExecContext(context.Background(), `DELETE FROM metric_events WHERE clientname = $1 AND sort_key IN ('w1', 'w2')`, roomC)
	}()
	status := `{"v":1,"interval_s":60,"devices":{"Display 2":{"connection":"Connected"}}}`
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO client_status (clientname, last_seen_at, last_heartbeat_at) VALUES ($1, $2, $2)`, []any{roomA, now.Add(-time.Minute)}},
		{`INSERT INTO client_status (clientname, last_seen_at, last_heartbeat_at, status, status_at, status_event_timestamp, heartbeat_interval_s, client_version)
VALUES ($1, $2, $2, $3::jsonb, $2, $2, 60, 'it/1.0')`, []any{roomC, now.Add(-time.Minute), status}},
		{`INSERT INTO metric_events (clientname, sort_key, event_timestamp, metric, action, event_id, received_at, source_ip)
VALUES ($1, 'w1', $2, 'Projector_1', 'Disconnected', gen_random_uuid(), $2, '192.0.2.44'),
       ($1, 'w2', $3, 'Projector_1', 'Connected', gen_random_uuid(), $3, '192.0.2.44')`, []any{roomC, now.Add(-5 * time.Minute), now.Add(-4 * time.Minute)}},
	} {
		if _, err := admin.ExecContext(ctx, stmt.query, stmt.args...); err != nil {
			t.Fatalf("seed live status: %v", err)
		}
	}

	st := newPGStore(reader)
	snap, err := st.LoadMonitor(ctx, now, defaultMonitorSettings())
	if err != nil {
		t.Fatalf("LoadMonitor: %v", err)
	}
	latest := map[string]string{}
	for _, r := range snap.Latest {
		if strings.HasPrefix(r.ClientName, prefix) {
			latest[strings.TrimPrefix(r.ClientName, prefix)+"/"+r.Metric] = r.Action
		}
	}
	want := map[string]string{
		"ARTS_107/Projector_1": "Connected", "BSS_245/Projector_1": "Stopped", "BSS_245/System - User": "Started",
		"BSS_245/System - Inactivity": "Stopped", "BSS_245/hdmi": "Started", "BSS_245/pc": "Started",
	}
	if fmt.Sprint(latest) != fmt.Sprint(want) {
		t.Fatalf("latest = %v", latest)
	}
	window := 0
	for _, r := range snap.Window {
		if r.ClientName == roomC {
			window++
		}
	}
	clients := map[string]clientStatusRow{}
	for _, c := range snap.Clients {
		clients[c.ClientName] = c
	}
	if window != 2 || clients[roomA].LastHeartbeatAt.IsZero() || clients[roomC].IntervalSeconds != 60 ||
		clients[roomC].ClientVersion != "it/1.0" || !strings.Contains(string(clients[roomC].Status), "Display 2") {
		t.Fatalf("window=%d clients=%+v", window, clients)
	}
	rows, err := st.StatusRows(ctx, []string{roomC, prefix + "missing"})
	if err != nil || len(rows) != 1 || rows[0].ClientName != roomC {
		t.Fatalf("StatusRows = %+v, %v", rows, err)
	}
	recent, err := st.RecentEvents(ctx, roomA, base.Add(-time.Hour), 3)
	if err != nil || len(recent) != 3 || recent[0].Metric != "System - Inactivity" || recent[2].Action != "Trace" {
		t.Fatalf("RecentEvents = %+v, %v", recent, err)
	}

	// The startup queries can use the state index: the planner proves that
	// the IN-list subset implies the index predicate. With little data it may
	// prefer another plan, so sequential scans and sorts are turned off; only
	// the state index then gives the DISTINCT ON order.
	for _, query := range []string{monitorLatestConnectionSQL, monitorLatestPowerSQL} {
		tx, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `SET LOCAL enable_seqscan = off; SET LOCAL enable_sort = off`); err != nil {
			t.Fatal(err)
		}
		var plan string
		err = tx.QueryRowContext(ctx, `EXPLAIN (FORMAT JSON) `+strings.Replace(query, "$1", "now() - interval '30 days'", 1)).Scan(&plan)
		_ = tx.Rollback()
		if err != nil || !strings.Contains(plan, "idx_metric_events_state_client_metric_ts") {
			t.Fatalf("plan does not use the state index (%v):\n%s", err, plan)
		}
	}

	// metrics_reader can LISTEN; an expired wait leaves the connection usable.
	conn, err := pgListen(dsn)(ctx)
	if err != nil {
		t.Fatalf("LISTEN as metrics_reader: %v", err)
	}
	defer conn.close()
	if payload, err := conn.wait(ctx, 50*time.Millisecond); err != nil || payload != "" {
		t.Fatalf("idle wait = %q, %v", payload, err)
	}
	if err := conn.ping(ctx); err != nil {
		t.Fatalf("ping after an idle wait: %v", err)
	}
	if _, err := admin.ExecContext(ctx, `SELECT pg_notify($1, $2)`, notifyChannel, `{"type":"test"}`); err != nil {
		t.Fatal(err)
	}
	if payload, err := conn.wait(ctx, 5*time.Second); err != nil || payload != `{"type":"test"}` {
		t.Fatalf("notification = %q, %v", payload, err)
	}

	// The runner follows a notification end to end.
	m := newMonitor(defaultMonitorSettings(), time.Now)
	runner := newMonitorRunner(m, st, pgListen(dsn))
	runner.logf = t.Logf
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go runner.run(runCtx)
	deadline := time.Now().Add(30 * time.Second)
	for m.info().State != monitorLive {
		if time.Now().After(deadline) {
			t.Fatal("runner did not load")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if d, ok := m.client(roomC); !ok || len(d.Devices) != 2 {
		t.Fatalf("loaded room = %+v", d)
	}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	payload := `{"type":"event","id":1,"event_id":"x","clientname":"` + roomC + `","event_timestamp":"` + ts +
		`","received_at":"` + ts + `","metric":"Projector_1","action":"Disconnected"}`
	if _, err := admin.ExecContext(ctx, `SELECT pg_notify($1, $2)`, notifyChannel, payload); err != nil {
		t.Fatal(err)
	}
	for {
		if d, _ := m.client(roomC); d.Client.Devices.Disconnected == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runner did not apply the notification")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
