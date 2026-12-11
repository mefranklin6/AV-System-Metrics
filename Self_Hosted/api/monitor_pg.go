package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

// notifyChannel is the ingest service's notification channel (see
// Self_Hosted/store.go).
const notifyChannel = "avsm_events"

const (
	// statusFetchInterval batches the client_status reads that follow
	// status notifications.
	statusFetchInterval = 500 * time.Millisecond
	listenerMaxBackoff  = 30 * time.Second
	// loadStatementTimeout replaces metrics_reader's 30 s statement timeout
	// for the startup load, which reads the latest state of every room.
	loadStatementTimeout = "5min"
	// maxWindowReports bounds the connection reports loaded for the
	// repeated-changes window.
	maxWindowReports = 200_000
	// notificationBuffer is how many notifications wait for the engine.
	notificationBuffer = 4096
)

const (
	monitorClientsSQL = `SELECT clientname, last_seen_at, last_heartbeat_at, status, status_at,
    status_event_timestamp, heartbeat_interval_s, client_version, program_start
FROM client_status
WHERE last_seen_at >= $1 AND clientname <> '` + monitorExcludedClient + `'`
	monitorStatusRowsSQL = `SELECT clientname, last_seen_at, last_heartbeat_at, status, status_at,
    status_event_timestamp, heartbeat_interval_s, client_version, program_start
FROM client_status
WHERE clientname = ANY($1::text[])`
	// The literal IN lists let the planner use the partial index
	// idx_metric_events_state_client_metric_ts.
	monitorLatestConnectionSQL = `SELECT DISTINCT ON (clientname, metric) clientname, metric, action, event_timestamp, event_id::text
FROM metric_events
WHERE action IN ('Connected', 'Disconnected') AND event_timestamp >= $1
ORDER BY clientname, metric, event_timestamp DESC`
	monitorLatestPowerSQL = `SELECT DISTINCT ON (clientname, metric) clientname, metric, action, event_timestamp, event_id::text
FROM metric_events
WHERE action IN ('Started', 'Stopped') AND event_timestamp >= $1
ORDER BY clientname, metric, event_timestamp DESC`
	monitorWindowSQL = `SELECT clientname, metric, action, event_timestamp, event_id::text
FROM metric_events
WHERE action IN ('Connected', 'Disconnected') AND event_timestamp >= $1
ORDER BY event_timestamp, event_id
LIMIT $2`
	recentEventsSQL = `SELECT id, clientname, event_timestamp, metric, action, event_id::text AS event_id_text, received_at
FROM metric_events
WHERE clientname = $1 AND event_timestamp >= $2 AND action <> 'Heartbeat'
ORDER BY event_timestamp DESC, event_id DESC
LIMIT $3`
)

// LoadMonitor reads everything the status engine starts from.
func (s *pgStore) LoadMonitor(ctx context.Context, now time.Time, settings monitorSettings) (monitorSnapshot, error) {
	var snap monitorSnapshot
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SET LOCAL statement_timeout = '`+loadStatementTimeout+`'`); err != nil {
			return err
		}
		lookback := now.Add(-settings.lookback)
		var err error
		if snap.Clients, err = queryStatusRows(ctx, tx, monitorClientsSQL, lookback); err != nil {
			return fmt.Errorf("read client_status: %w", err)
		}
		for _, query := range []string{monitorLatestConnectionSQL, monitorLatestPowerSQL} {
			rows, err := queryStateReports(ctx, tx, query, lookback)
			if err != nil {
				return fmt.Errorf("read latest device states: %w", err)
			}
			snap.Latest = append(snap.Latest, rows...)
		}
		if snap.Window, err = queryStateReports(ctx, tx, monitorWindowSQL, now.Add(-settings.flapWindow), maxWindowReports); err != nil {
			return fmt.Errorf("read recent connection reports: %w", err)
		}
		return nil
	})
	return snap, err
}

// StatusRows reads the client_status rows of the named clients.
func (s *pgStore) StatusRows(ctx context.Context, clients []string) ([]clientStatusRow, error) {
	var rows []clientStatusRow
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		var err error
		rows, err = queryStatusRows(ctx, tx, monitorStatusRowsSQL, clients)
		return err
	})
	return rows, err
}

// RecentEvents returns a room's newest non-heartbeat events since a time.
func (s *pgStore) RecentEvents(ctx context.Context, client string, since time.Time, limit int) ([]event, error) {
	events := make([]event, 0)
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, recentEventsSQL, client, since, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e event
			var ts, received time.Time
			if err := rows.Scan(&e.ID, &e.ClientName, &ts, &e.Metric, &e.Action, &e.EventID, &received); err != nil {
				return err
			}
			e.EventTimestamp, e.ReceivedAt = newAPITime(ts), newAPITime(received)
			events = append(events, e)
		}
		return rows.Err()
	})
	return events, err
}

func queryStatusRows(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]clientStatusRow, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []clientStatusRow
	for rows.Next() {
		var row clientStatusRow
		var heartbeat, statusAt, statusTS, programStart sql.NullTime
		var status []byte
		var interval sql.NullInt64
		var version sql.NullString
		if err := rows.Scan(&row.ClientName, &row.LastSeenAt, &heartbeat, &status, &statusAt, &statusTS, &interval, &version, &programStart); err != nil {
			return nil, err
		}
		row.LastHeartbeatAt, row.StatusAt = heartbeat.Time, statusAt.Time
		row.StatusEventTimestamp, row.ProgramStart = statusTS.Time, programStart.Time
		row.Status, row.IntervalSeconds, row.ClientVersion = status, interval.Int64, version.String
		out = append(out, row)
	}
	return out, rows.Err()
}

func queryStateReports(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]stateReportRow, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []stateReportRow
	for rows.Next() {
		var row stateReportRow
		if err := rows.Scan(&row.ClientName, &row.Metric, &row.Action, &row.EventTimestamp, &row.EventID); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// listenerPingInterval is how often an idle listener connection is checked,
// so a dead connection is noticed within about a minute. A variable so tests
// can shorten it.
var listenerPingInterval = 20 * time.Second

// monitorSource is what the engine runner needs from the database.
type monitorSource interface {
	LoadMonitor(ctx context.Context, now time.Time, settings monitorSettings) (monitorSnapshot, error)
	StatusRows(ctx context.Context, clients []string) ([]clientStatusRow, error)
}

// notificationConn is a connection listening on the ingest channel.
type notificationConn interface {
	// wait returns the next payload, or "" when timeout passed without one.
	wait(ctx context.Context, timeout time.Duration) (string, error)
	ping(ctx context.Context) error
	close()
}

// listenFunc opens a connection and starts listening.
type listenFunc func(ctx context.Context) (notificationConn, error)

type pgxListener struct{ conn *pgx.Conn }

// pgListen connects with the metrics_reader connection string, which can
// LISTEN even though its sessions are read-only.
func pgListen(dsn string) listenFunc {
	return func(ctx context.Context) (notificationConn, error) {
		connectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		conn, err := pgx.Connect(connectCtx, dsn)
		if err != nil {
			return nil, err
		}
		if _, err := conn.Exec(connectCtx, `LISTEN `+notifyChannel); err != nil {
			_ = conn.Close(context.Background())
			return nil, err
		}
		return &pgxListener{conn: conn}, nil
	}
}

func (l *pgxListener) wait(ctx context.Context, timeout time.Duration) (string, error) {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	n, err := l.conn.WaitForNotification(waitCtx)
	if err != nil {
		// pgx uses a deadline (not a cancel request) for an expired wait,
		// and the connection stays usable after it.
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return "", nil
		}
		return "", err
	}
	return n.Payload, nil
}

func (l *pgxListener) ping(ctx context.Context) error {
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return l.conn.Ping(pingCtx)
}

func (l *pgxListener) close() {
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = l.conn.Close(closeCtx)
}

// monitorRunner keeps the engine in step with the database: it listens for
// ingest notifications, reloads the full state after every (re)connect, and
// re-evaluates time-based rules on a timer.
type monitorRunner struct {
	m        *monitor
	source   monitorSource
	listen   listenFunc
	logf     func(string, ...any)
	waitStep time.Duration // the longest single wait for a notification
	backoff  time.Duration // the first reconnect delay; it doubles up to listenerMaxBackoff
}

func newMonitorRunner(m *monitor, source monitorSource, listen listenFunc) *monitorRunner {
	return &monitorRunner{m: m, source: source, listen: listen, logf: log.Printf, waitStep: time.Second, backoff: time.Second}
}

func (r *monitorRunner) run(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(monitorTickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.m.tick()
			}
		}
	}()
	backoff := r.backoff
	for ctx.Err() == nil {
		started := time.Now()
		err := r.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if r.m.ready() {
			r.m.setPhase(monitorReconnecting)
		}
		if time.Since(started) > time.Minute {
			backoff = r.backoff
		}
		r.logf("avsm-api: live status: %v; reconnecting in %s", err, backoff)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, listenerMaxBackoff)
	}
}

// session listens on one connection until it fails. It starts listening
// before loading the state, so no change committed during the load is lost.
func (r *monitorRunner) session(ctx context.Context) error {
	conn, err := r.listen(ctx)
	if err != nil {
		return fmt.Errorf("could not listen for changes: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	notes := make(chan string, notificationBuffer)
	waitErr := make(chan error, 1)
	go func() {
		defer conn.close()
		waitErr <- r.receive(ctx, conn, notes)
	}()

	snap, err := r.source.LoadMonitor(ctx, time.Now(), r.m.settings)
	if err != nil {
		return fmt.Errorf("could not load the current state: %w", err)
	}
	r.m.load(snap)
	r.logf("avsm-api: live status: following changes (%d rooms)", r.m.info().Rooms)

	pending := map[string]bool{}
	fetch := time.NewTicker(statusFetchInterval)
	defer fetch.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-waitErr:
			return fmt.Errorf("lost the change listener: %w", err)
		case payload := <-notes:
			r.handle(payload, pending)
		case <-fetch.C:
			if len(pending) == 0 {
				continue
			}
			clients := make([]string, 0, len(pending))
			for name := range pending {
				clients = append(clients, name)
			}
			clear(pending)
			fetchCtx, cancelFetch := context.WithTimeout(ctx, requestTimeout)
			rows, err := r.source.StatusRows(fetchCtx, clients)
			cancelFetch()
			if err != nil {
				return fmt.Errorf("could not read status snapshots: %w", err)
			}
			r.m.applyStatusRows(rows)
		}
	}
}

// receive forwards notifications and checks an idle connection.
func (r *monitorRunner) receive(ctx context.Context, conn notificationConn, notes chan<- string) error {
	lastActivity := time.Now()
	for {
		payload, err := conn.wait(ctx, r.waitStep)
		if err != nil {
			return err
		}
		if payload == "" {
			if time.Since(lastActivity) >= listenerPingInterval {
				if err := conn.ping(ctx); err != nil {
					return err
				}
				lastActivity = time.Now()
			}
			continue
		}
		lastActivity = time.Now()
		select {
		case notes <- payload:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (r *monitorRunner) handle(payload string, pending map[string]bool) {
	var kind struct {
		Type       string `json:"type"`
		ClientName string `json:"clientname"`
	}
	if err := json.Unmarshal([]byte(payload), &kind); err != nil {
		return
	}
	switch kind.Type {
	case "event":
		var n eventNotice
		if err := json.Unmarshal([]byte(payload), &n); err == nil {
			r.m.applyEvent(n)
		}
	case "status":
		if kind.ClientName != "" && kind.ClientName != monitorExcludedClient {
			pending[kind.ClientName] = true
		}
	}
}
