package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// notifyChannel carries one notification per accepted message, and one per
// stored status snapshot, to listeners such as the API server's status
// engine. PostgreSQL delivers them only when the transaction commits.
// Payloads never contain source_ip.
const notifyChannel = "avsm_events"

const (
	insertMetricSQL = `
INSERT INTO metric_events
    (clientname, sort_key, event_timestamp, metric, action, event_id, received_at, source_ip)
VALUES
    ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id`

	// Creates the client's row or locks it for this transaction, and returns
	// what the heartbeat and status planning needs.
	upsertClientSeenSQL = `
INSERT INTO client_status (clientname, last_seen_at)
VALUES ($1, $2)
ON CONFLICT (clientname) DO UPDATE
    SET last_seen_at = GREATEST(client_status.last_seen_at, EXCLUDED.last_seen_at)
RETURNING last_heartbeat_stored_ts, status_event_timestamp`

	// GREATEST ignores NULL, so the first heartbeat sets last_heartbeat_at.
	updateClientHeartbeatSQL = `
UPDATE client_status
SET last_heartbeat_at = GREATEST(last_heartbeat_at, $2),
    last_heartbeat_stored_ts = COALESCE($3, last_heartbeat_stored_ts)
WHERE clientname = $1`

	updateClientStatusSQL = `
UPDATE client_status
SET status = $2::jsonb, status_at = $3, status_event_timestamp = $4,
    heartbeat_interval_s = $5, client_version = $6, program_start = $7
WHERE clientname = $1`

	notifySQL = `SELECT pg_notify($1, $2)`
)

// apiTimeLayout matches the timestamps the API server returns.
const apiTimeLayout = "2006-01-02T15:04:05.000000Z"

type eventNotice struct {
	Type           string `json:"type"`
	ID             *int64 `json:"id"` // metric_events.id; null for a heartbeat that was not stored
	EventID        string `json:"event_id"`
	ClientName     string `json:"clientname"`
	EventTimestamp string `json:"event_timestamp"`
	ReceivedAt     string `json:"received_at"`
	Metric         string `json:"metric"`
	Action         string `json:"action"`
}

type statusNotice struct {
	Type       string `json:"type"`
	ClientName string `json:"clientname"`
	ReceivedAt string `json:"received_at"`
}

// queryExecer is the part of *sql.Tx that storeItems uses.
type queryExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *server) insertItems(ctx context.Context, items []metricItem) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := storeItems(ctx, tx, items, s.cfg.heartbeatStoreInterval); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// storeItems writes one accepted request inside a transaction: client_status
// rows (locked in name order, so concurrent requests cannot deadlock), the
// metric_events rows to keep, and the notifications.
func storeItems(ctx context.Context, tx queryExecer, items []metricItem, storeInterval time.Duration) error {
	byClient := make(map[string][]int)
	for i, item := range items {
		byClient[item.ClientName] = append(byClient[item.ClientName], i)
	}
	clients := make([]string, 0, len(byClient))
	for name := range byClient {
		clients = append(clients, name)
	}
	sort.Strings(clients)

	store := make([]bool, len(items))
	updates := make(map[string]clientUpdate, len(clients))
	for _, name := range clients {
		indexes := byClient[name]
		clientItems := make([]metricItem, len(indexes))
		var lastSeen time.Time
		for j, index := range indexes {
			clientItems[j] = items[index]
			if items[index].ReceivedAt.After(lastSeen) {
				lastSeen = items[index].ReceivedAt
			}
		}

		var storedTS, statusTS sql.NullTime
		if err := tx.QueryRowContext(ctx, upsertClientSeenSQL, name, lastSeen).Scan(&storedTS, &statusTS); err != nil {
			return fmt.Errorf("update client_status: %w", err)
		}
		prev := clientState{}
		if storedTS.Valid {
			prev.lastHeartbeatStoredTS = storedTS.Time.UTC()
		}
		if statusTS.Valid {
			prev.statusEventTimestamp = statusTS.Time.UTC()
		}

		clientStore, update := planClientItems(prev, clientItems, storeInterval)
		for j, index := range indexes {
			store[index] = clientStore[j]
		}
		updates[name] = update
	}

	ids := make([]*int64, len(items))
	for i, item := range items {
		if !store[i] {
			continue
		}
		var id int64
		err := tx.QueryRowContext(ctx, insertMetricSQL,
			item.ClientName, item.SortKey, item.EventTimestamp, item.Metric, item.Action,
			item.EventID, item.ReceivedAt, item.SourceIP,
		).Scan(&id)
		if err != nil {
			return fmt.Errorf("insert metric event: %w", err)
		}
		ids[i] = &id
	}

	for _, name := range clients {
		update := updates[name]
		if !update.lastHeartbeatAt.IsZero() {
			var storedTS any
			if !update.heartbeatStoredTS.IsZero() {
				storedTS = update.heartbeatStoredTS
			}
			if _, err := tx.ExecContext(ctx, updateClientHeartbeatSQL, name, update.lastHeartbeatAt, storedTS); err != nil {
				return fmt.Errorf("update client heartbeat: %w", err)
			}
		}
		if update.status != nil {
			if err := storeStatus(ctx, tx, name, update); err != nil {
				return err
			}
		}
	}

	for i, item := range items {
		if err := notify(ctx, tx, eventNotice{
			Type:           "event",
			ID:             ids[i],
			EventID:        item.EventID,
			ClientName:     item.ClientName,
			EventTimestamp: item.EventTimestamp.UTC().Format(apiTimeLayout),
			ReceivedAt:     item.ReceivedAt.UTC().Format(apiTimeLayout),
			Metric:         item.Metric,
			Action:         item.Action,
		}); err != nil {
			return err
		}
	}
	for _, name := range clients {
		update := updates[name]
		if update.status == nil {
			continue
		}
		if err := notify(ctx, tx, statusNotice{
			Type:       "status",
			ClientName: name,
			ReceivedAt: update.statusReceivedAt.UTC().Format(apiTimeLayout),
		}); err != nil {
			return err
		}
	}
	return nil
}

func storeStatus(ctx context.Context, tx queryExecer, name string, update clientUpdate) error {
	report := update.status
	encoded, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("encode status: %w", err)
	}
	var interval, client, programStart any
	if report.IntervalSeconds != nil {
		interval = *report.IntervalSeconds
	}
	if report.Client != "" {
		client = report.Client
	}
	if report.ProgramStart != nil {
		programStart = *report.ProgramStart
	}
	if _, err := tx.ExecContext(ctx, updateClientStatusSQL, name, string(encoded),
		update.statusReceivedAt, update.statusEventTimeUTC, interval, client, programStart); err != nil {
		return fmt.Errorf("update client status: %w", err)
	}
	return nil
}

func notify(ctx context.Context, tx queryExecer, notice any) error {
	payload, err := json.Marshal(notice)
	if err != nil {
		return fmt.Errorf("encode notification: %w", err)
	}
	if _, err := tx.ExecContext(ctx, notifySQL, notifyChannel, string(payload)); err != nil {
		return fmt.Errorf("notify: %w", err)
	}
	return nil
}
