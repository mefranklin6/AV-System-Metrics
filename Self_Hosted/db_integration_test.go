package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// These tests need a disposable PostgreSQL database:
//
//	INGEST_TEST_DATABASE_URL=postgres://user:pw@127.0.0.1:5432/db?sslmode=disable go test ./...
//
// CI runs them against a postgres service container.
func testDatabase(t *testing.T) (*sql.DB, string) {
	t.Helper()
	dsn := os.Getenv("INGEST_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("INGEST_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	db, err := openDB(ctx, dsn)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	// Applying twice proves schema.sql stays idempotent.
	for i := 0; i < 2; i++ {
		if err := applySchema(ctx, db); err != nil {
			t.Fatalf("apply schema (pass %d): %v", i+1, err)
		}
	}
	return db, dsn
}

func storeForTest(t *testing.T, db *sql.DB, items []metricItem, interval time.Duration) {
	t.Helper()
	srv := &server{cfg: config{heartbeatStoreInterval: interval}, db: db}
	if err := srv.insertItems(context.Background(), items); err != nil {
		t.Fatalf("insertItems: %v", err)
	}
}

func newTestItem(t *testing.T, client, metric, action string, eventTime time.Time) metricItem {
	t.Helper()
	item, problem, err := buildItem(map[string]any{
		"clientname": client, "metric": metric, "action": action,
		"timestamp": eventTime.Format(time.RFC3339Nano),
	}, "192.0.2.10")
	if err != nil || problem != "" {
		t.Fatalf("buildItem: %v %q", err, problem)
	}
	return item
}

func uniqueClient(t *testing.T) string {
	return fmt.Sprintf("IT-%d", time.Now().UnixNano())
}

func TestStoreItemsWithPostgres(t *testing.T) {
	db, dsn := testDatabase(t)
	ctx := context.Background()
	client := uniqueClient(t)

	listener, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("listener connect: %v", err)
	}
	defer listener.Close(ctx)
	if _, err := listener.Exec(ctx, "LISTEN "+notifyChannel); err != nil {
		t.Fatalf("LISTEN: %v", err)
	}

	base := time.Date(2026, 12, 11, 14, 0, 30, 0, time.UTC)
	interval := 60
	status := &statusReport{
		V: 1, IntervalSeconds: &interval, Client: "test/1.0",
		Devices: map[string]deviceStatus{"Projector 1": {Connection: "Disconnected"}},
	}
	items := []metricItem{
		newTestItem(t, client, "Projector 1", "Disconnected", base),
		newTestItem(t, client, "Ok", heartbeatAction, base),
		newTestItem(t, client, "Ok", heartbeatAction, base.Add(time.Minute)), // same 5-minute bucket
	}
	items[2].Status = status
	storeForTest(t, db, items, 5*time.Minute)

	var events, heartbeats int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FILTER (WHERE action <> 'Heartbeat'), count(*) FILTER (WHERE action = 'Heartbeat')
		 FROM metric_events WHERE clientname = $1`, client).Scan(&events, &heartbeats); err != nil {
		t.Fatal(err)
	}
	if events != 1 || heartbeats != 1 {
		t.Fatalf("stored %d events and %d heartbeats, want 1 and 1", events, heartbeats)
	}

	var (
		lastSeen, lastHeartbeat, storedTS, statusAt, statusEventTS time.Time
		storedStatus                                               []byte
		intervalSeconds                                            int
		clientVersion                                              string
	)
	if err := db.QueryRowContext(ctx, `SELECT last_seen_at, last_heartbeat_at, last_heartbeat_stored_ts,
		status, status_at, status_event_timestamp, heartbeat_interval_s, client_version
		FROM client_status WHERE clientname = $1`, client).Scan(
		&lastSeen, &lastHeartbeat, &storedTS, &storedStatus, &statusAt, &statusEventTS, &intervalSeconds, &clientVersion,
	); err != nil {
		t.Fatalf("read client_status: %v", err)
	}
	if !storedTS.Equal(base) || !statusEventTS.Equal(base.Add(time.Minute)) || intervalSeconds != 60 || clientVersion != "test/1.0" {
		t.Fatalf("client_status: stored_ts=%s status_ts=%s interval=%d version=%q", storedTS, statusEventTS, intervalSeconds, clientVersion)
	}
	if lastHeartbeat.Before(lastSeen.Add(-time.Second)) || statusAt.IsZero() {
		t.Fatalf("client_status: last_seen=%s last_heartbeat=%s status_at=%s", lastSeen, lastHeartbeat, statusAt)
	}
	var decoded statusReport
	if err := json.Unmarshal(storedStatus, &decoded); err != nil || decoded.Devices["Projector 1"].Connection != "Disconnected" {
		t.Fatalf("status = %s (%v)", storedStatus, err)
	}

	// Three event notifications (one per accepted message) and one status notification.
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var stored, unstored, statusNotices int
	for i := 0; i < 4; i++ {
		notification, err := listener.WaitForNotification(waitCtx)
		if err != nil {
			t.Fatalf("notification %d: %v", i+1, err)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(notification.Payload), &payload); err != nil {
			t.Fatalf("payload %q: %v", notification.Payload, err)
		}
		if _, leaked := payload["source_ip"]; leaked {
			t.Fatalf("notification leaks source_ip: %s", notification.Payload)
		}
		if payload["clientname"] != client {
			t.Fatalf("notification for another client: %s", notification.Payload)
		}
		switch {
		case payload["type"] == "status":
			statusNotices++
		case payload["id"] == nil:
			unstored++
		default:
			stored++
		}
	}
	if stored != 2 || unstored != 1 || statusNotices != 1 {
		t.Fatalf("notifications: %d stored, %d unstored, %d status; want 2, 1, 1", stored, unstored, statusNotices)
	}

	// A later request in the next bucket stores a heartbeat; an older snapshot is ignored.
	late := newTestItem(t, client, "Ok", heartbeatAction, base.Add(5*time.Minute))
	stale := newTestItem(t, client, "Ok", heartbeatAction, base.Add(-time.Hour))
	stale.Status = &statusReport{V: 1, Client: "stale", Devices: map[string]deviceStatus{}}
	storeForTest(t, db, []metricItem{late, stale}, 5*time.Minute)
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM metric_events WHERE clientname = $1 AND action = 'Heartbeat'`, client).Scan(&heartbeats); err != nil {
		t.Fatal(err)
	}
	if heartbeats != 3 {
		t.Fatalf("heartbeat rows = %d, want 3 (next bucket and the older bucket)", heartbeats)
	}
	if err := db.QueryRowContext(ctx, `SELECT client_version FROM client_status WHERE clientname = $1`, client).Scan(&clientVersion); err != nil {
		t.Fatal(err)
	}
	if clientVersion != "test/1.0" {
		t.Fatalf("client_version = %q, a stale snapshot replaced a newer one", clientVersion)
	}
}

func TestStoreItemsRollsBackOnFailure(t *testing.T) {
	db, _ := testDatabase(t)
	ctx := context.Background()
	client := uniqueClient(t)

	good := newTestItem(t, client, "Projector 1", "Started", time.Now())
	duplicate := good // same event_id violates uq_metric_events_event_id
	srv := &server{cfg: config{heartbeatStoreInterval: 5 * time.Minute}, db: db}
	if err := srv.insertItems(ctx, []metricItem{good, duplicate}); err == nil {
		t.Fatal("insertItems succeeded with a duplicate event_id")
	}
	var rows int
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM metric_events WHERE clientname = $1) +
		(SELECT count(*) FROM client_status WHERE clientname = $1)`, client).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("%d rows remain after a failed request, want 0", rows)
	}
}
