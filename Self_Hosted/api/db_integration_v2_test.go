package main

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// v2TestDatabase checks the reads of contract v2 data against PostgreSQL:
// the record and run endpoints' queries, the client list, and the status
// engine's load and live notifications. It is a subtest of
// TestDatabaseIntegration, which provisions metrics_reader first.
func v2TestDatabase(ctx context.Context, t *testing.T, admin, reader *sql.DB, dsn, prefix string) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	room, oldRoom := prefix+"GCP_101", prefix+"GCP_OLD"
	runOld, runNew := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DELETE FROM v2_records WHERE clientname LIKE $1`, prefix+"%")
		_, _ = admin.ExecContext(context.Background(), `DELETE FROM v2_runs WHERE clientname LIKE $1`, prefix+"%")
		_, _ = admin.ExecContext(context.Background(), `DELETE FROM v2_contact WHERE clientname LIKE $1`, prefix+"%")
	})
	subjects := `{"projector-1":{"id":"projector-1","kind":"device","label":"Projector 1"},
"main-display":{"id":"main-display","kind":"output","label":"Main Display","main":true},
"pc":{"id":"pc","kind":"source","label":"Lectern PC"},
"help":{"id":"help","kind":"control","label":"Help"}}`
	status := `{"interval_s":30,"states":{"room":{"power":"on"},"projector-1":{"comms":"online","power":"on"}}}`
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		// An earlier run whose states must not carry over.
		{`INSERT INTO v2_runs (clientname, run, first_seen_at, last_seen_at, agent, max_seq, subjects)
VALUES ($1, $2, $3, $3, 'GCP 0.3.0', 1, $4::jsonb)`, []any{room, runOld, now.Add(-2 * time.Hour), subjects}},
		{`INSERT INTO v2_runs (clientname, run, first_seen_at, last_seen_at, started_ts, agent, max_seq, program, subjects, status, status_at, clock_skew_ms)
VALUES ($1, $2, $3, $4, $3, 'GCP 0.4.0', 5, '{"name":"Main"}', $5::jsonb, $6::jsonb, $4, -40)`,
			[]any{room, runNew, now.Add(-time.Hour), now.Add(-time.Minute), subjects, status}},
		{`INSERT INTO v2_runs (clientname, run, first_seen_at, last_seen_at, max_seq, subjects)
VALUES ($1, $2, $3, $3, 0, '{}')`, []any{oldRoom, runOld, now.Add(-400 * 24 * time.Hour)}},
		{`INSERT INTO v2_records (clientname, run, seq, at, type, subject, key, value, cause, received_at, clock_skew_ms, source_ip, record) VALUES
($1, $2, 1, $4, 'state', 'projector-1', 'comms', '"offline"', NULL, $4, NULL, '192.0.2.44', '{"t":"state"}'),
($1, $3, 1, $5, 'manifest', NULL, NULL, NULL, NULL, $5, -40, '192.0.2.44', '{"t":"manifest"}'),
($1, $3, 2, $6, 'state', 'projector-1', 'comms', '"offline"', NULL, $6, -40, '192.0.2.44', '{"t":"state"}'),
($1, $3, 3, $7, 'state', 'main-display', 'source', '"pc"', 'user', $7, -40, '192.0.2.44', '{"t":"state"}'),
($1, $3, 4, $8, 'event', 'help', 'pressed', NULL, NULL, $8, -40, '192.0.2.44', '{"t":"event"}'),
($1, $3, 5, $8, 'state', 'projector-1', 'comms', '"online"', NULL, $8, -40, '192.0.2.44', '{"t":"state"}')`,
			[]any{room, runOld, runNew, now.Add(-2 * time.Hour), now.Add(-time.Hour), now.Add(-10 * time.Minute),
				now.Add(-9 * time.Minute), now.Add(-8 * time.Minute)}},
	} {
		if _, err := admin.ExecContext(ctx, stmt.query, stmt.args...); err != nil {
			t.Fatalf("seed v2 data: %v", err)
		}
	}

	st := newPGStore(reader)
	rng := timeRange{From: now.Add(-3 * time.Hour), To: now.Add(time.Minute)}

	// Records page in (at, id) order with labels from their own run.
	var all []storedRecord
	q := recordQuery{Range: rng, Clients: []string{room}, Limit: 2}
	for page := 0; page < 5; page++ {
		records, more, err := st.Records(ctx, q)
		if err != nil {
			t.Fatalf("Records: %v", err)
		}
		all = append(all, records...)
		if !more {
			break
		}
		last := records[len(records)-1]
		c := recordCursor(last.At.Time, last.ID)
		q.After = &c
	}
	if len(all) != 6 || all[0].Run != runOld || all[1].Type != "manifest" || all[1].Subject != nil {
		t.Fatalf("records = %+v", all)
	}
	src := all[3]
	if src.Value != "pc" || src.Label == nil || *src.Label != "Main Display" || src.ValueLabel == nil || *src.ValueLabel != "Lectern PC" ||
		src.Cause == nil || *src.Cause != "user" || src.ClockSkewMS == nil || *src.ClockSkewMS != -40 || string(src.Record) != `{"t": "state"}` {
		t.Fatalf("source record = %+v (record %s)", src, src.Record)
	}
	filtered, _, err := st.Records(ctx, recordQuery{Range: rng, Clients: []string{room}, Types: []string{"state"}, Keys: []string{"comms"},
		Subjects: []string{"projector-1"}, Limit: 10})
	if err != nil || len(filtered) != 3 {
		t.Fatalf("filtered records = %+v, %v", filtered, err)
	}

	runs, truncated, err := st.Runs(ctx, runQuery{Range: rng, Clients: []string{room, oldRoom}})
	if err != nil || truncated || len(runs) != 2 || runs[0].Run != runOld || runs[1].Agent == nil || *runs[1].Agent != "GCP 0.4.0" ||
		runs[1].StartedAt == nil || runs[1].MaxSeq != 5 || len(runs[1].Subjects) != 4 || string(runs[1].Room) != "null" ||
		!strings.Contains(string(runs[1].Program), "Main") {
		t.Fatalf("runs = %+v, %v, %v", runs, truncated, err)
	}

	clients, err := st.Clients(ctx, rng)
	if err != nil {
		t.Fatalf("Clients: %v", err)
	}
	found := false
	for _, c := range clients {
		if c.ClientName == room {
			found = true
			if c.EventCount != 0 || c.RecordCount != 5 || c.FirstRecord == nil || c.LastRecord == nil || c.FirstEvent != nil {
				t.Fatalf("v2 client = %+v", c)
			}
		}
		if c.ClientName == oldRoom {
			t.Fatalf("a room without records in the range is listed: %+v", c)
		}
	}
	// Manifests are not counted.
	if !found {
		t.Fatalf("v2 room missing from clients: %+v", clients)
	}

	// Contact hours are the v2 room's heartbeat buckets: an hour that
	// overlaps the range counts, one that ends before it does not.
	hour := now.Truncate(time.Hour)
	if _, err := admin.ExecContext(ctx, `INSERT INTO v2_contact (clientname, hour, batches) VALUES
($1, $2, 60), ($1, $3, 12), ($1, $4, 5)`, room, hour.Add(-3*time.Hour), hour.Add(-2*time.Hour), hour.Add(-time.Hour)); err != nil {
		t.Fatalf("seed contact: %v", err)
	}
	series, truncated, err := st.Heartbeats(ctx, heartbeatQuery{Range: timeRange{From: hour.Add(-2*time.Hour + time.Minute), To: now},
		Bucket: "hour", Clients: []string{room}})
	if err != nil || truncated || len(series) != 1 || len(series[0].Buckets) != 2 || series[0].Buckets[0].Count != 12 ||
		!series[0].Buckets[0].Start.Equal(hour.Add(-2*time.Hour)) || series[0].Buckets[1].Count != 5 {
		t.Fatalf("v2 heartbeat buckets = %+v, %v", series, err)
	}
	daily, _, err := st.Heartbeats(ctx, heartbeatQuery{Range: timeRange{From: hour.Add(-3 * time.Hour), To: hour}, Bucket: "day",
		Clients: []string{room}})
	if err != nil || len(daily) != 1 {
		t.Fatalf("v2 daily buckets = %+v, %v", daily, err)
	}
	var total int64
	for _, b := range daily[0].Buckets {
		total += b.Count
	}
	if total != 77 {
		t.Fatalf("v2 daily total = %d (%+v)", total, daily)
	}

	recent, err := st.RecentRecords(ctx, room, now.Add(-time.Hour), 3)
	if err != nil || len(recent) != 3 || recent[0].Seq != 5 || recent[2].Key == nil || *recent[2].Key != "source" {
		t.Fatalf("RecentRecords = %+v, %v", recent, err)
	}

	// The status engine loads the current run only, and the snapshot.
	snap, err := st.LoadMonitor(ctx, now, defaultMonitorSettings())
	if err != nil {
		t.Fatalf("LoadMonitor: %v", err)
	}
	m := newMonitor(defaultMonitorSettings(), time.Now)
	m.load(snap)
	if _, ok := m.client(oldRoom); ok {
		t.Fatal("a room outside the lookback was loaded")
	}
	d, ok := m.client(room)
	if !ok || d.Client.Contract != 2 || d.Client.MainSource == nil || d.Client.MainSource.State != "Lectern PC" ||
		len(d.Devices) != 1 || d.Devices[0].Connection.State != actionConnected || !d.Devices[0].InSnapshot ||
		d.Client.Presence.IntervalSource != "declared" {
		t.Fatalf("loaded v2 room = %+v", d)
	}
	rows, err := st.V2RunRows(ctx, []string{room, prefix + "missing"})
	if err != nil || len(rows) != 1 || rows[0].Run != runNew || rows[0].Status == nil {
		t.Fatalf("V2RunRows = %+v, %v", rows, err)
	}

	// The runner follows v2 notices end to end.
	live := newMonitor(defaultMonitorSettings(), time.Now)
	runner := newMonitorRunner(live, st, pgListen(dsn))
	runner.logf = t.Logf
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go runner.run(runCtx)
	deadline := time.Now().Add(30 * time.Second)
	for live.info().State != monitorLive {
		if time.Now().After(deadline) {
			t.Fatal("runner did not load")
		}
		time.Sleep(20 * time.Millisecond)
	}
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	payload := `{"type":"v2_record","id":999,"clientname":"` + room + `","run":"` + runNew + `","seq":6,"at":"` + ts +
		`","received_at":"` + ts + `","record_type":"state","subject":"projector-1","kind":"device","label":"Projector 1","key":"comms","value":"offline"}`
	if _, err := admin.ExecContext(ctx, `SELECT pg_notify($1, $2)`, notifyChannel, payload); err != nil {
		t.Fatal(err)
	}
	for {
		if d, _ := live.client(room); d.Client.Devices.Disconnected == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runner did not apply the v2 notice")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
