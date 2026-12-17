package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	upsertV2RunSQL = `
INSERT INTO v2_runs (clientname, run, first_seen_at, last_seen_at, agent)
VALUES ($1, $2, $3, $3, $4)
ON CONFLICT (clientname, run) DO UPDATE
    SET last_seen_at = GREATEST(v2_runs.last_seen_at, EXCLUDED.last_seen_at),
        agent = COALESCE(EXCLUDED.agent, v2_runs.agent)
RETURNING subjects, started_ts`

	existingV2SeqSQL = `SELECT seq FROM v2_records WHERE clientname = $1 AND run = $2 AND seq = ANY($3)`

	insertV2RecordSQL = `
INSERT INTO v2_records
    (clientname, run, seq, at, type, subject, key, value, cause, received_at, clock_skew_ms, source_ip, record)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11, $12, $13::jsonb)
ON CONFLICT (clientname, run, seq) DO NOTHING
RETURNING id`

	// One row per client and UTC hour of receipt; see schema.sql.
	upsertV2ContactSQL = `
INSERT INTO v2_contact (clientname, hour, batches)
VALUES ($1, date_trunc('hour', $2::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', 1)
ON CONFLICT (clientname, hour) DO UPDATE SET batches = v2_contact.batches + 1`

	updateV2RunSQL = `
UPDATE v2_runs
SET subjects = $3::jsonb,
    program = COALESCE($4::jsonb, program),
    room = COALESCE($5::jsonb, room),
    started_ts = COALESCE(started_ts, $6),
    max_seq = GREATEST(max_seq, $7),
    status = COALESCE($8::jsonb, status),
    status_at = CASE WHEN $8::jsonb IS NULL THEN status_at ELSE $9 END,
    clock_skew_ms = $10
WHERE clientname = $1 AND run = $2`
)

type v2StoreResult struct {
	Accepted   int
	Duplicates int
	Rejected   []v2Issue
	Warnings   []v2Issue
}

// storeV2Batch writes one batch in a transaction. The run's row is locked
// first, so batches of one run are applied one at a time.
func (s *server) storeV2Batch(ctx context.Context, batch *v2Batch, receivedAt time.Time, sourceIP string) (v2StoreResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return v2StoreResult{}, err
	}
	result, err := storeV2(ctx, tx, batch, receivedAt, sourceIP)
	if err != nil {
		_ = tx.Rollback()
		return v2StoreResult{}, err
	}
	return result, tx.Commit()
}

type v2Tx interface {
	queryExecer
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func storeV2(ctx context.Context, tx v2Tx, batch *v2Batch, receivedAt time.Time, sourceIP string) (v2StoreResult, error) {
	var result v2StoreResult
	var agent any
	if batch.Agent != "" {
		agent = batch.Agent
	}
	var subjectsJSON []byte
	var startedTS sql.NullTime
	if err := tx.QueryRowContext(ctx, upsertV2RunSQL, batch.Client, batch.Run, receivedAt, agent).
		Scan(&subjectsJSON, &startedTS); err != nil {
		return result, fmt.Errorf("lock run: %w", err)
	}
	subjects := map[string]v2Subject{}
	if err := json.Unmarshal(subjectsJSON, &subjects); err != nil {
		// Stored subjects are written only here; start over rather than fail.
		subjects = map[string]v2Subject{}
	}

	seqs := make([]int64, 0, len(batch.Records))
	for _, rec := range batch.Records {
		if rec.Reject == nil {
			seqs = append(seqs, rec.Seq)
		}
	}
	existing := map[int64]bool{}
	if len(seqs) > 0 {
		rows, err := tx.QueryContext(ctx, existingV2SeqSQL, batch.Client, batch.Run, seqs)
		if err != nil {
			return result, fmt.Errorf("find duplicates: %w", err)
		}
		for rows.Next() {
			var seq int64
			if err := rows.Scan(&seq); err != nil {
				rows.Close()
				return result, err
			}
			existing[seq] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return result, err
		}
	}

	skewMS := receivedAt.Sub(batch.SentAt).Milliseconds()
	var program, room any
	var maxSeq int64
	var firstManifestAt any
	if startedTS.Valid {
		firstManifestAt = startedTS.Time
	}
	var notices []v2RecordNotice
	manifestChanged := false

	for i := range batch.Records {
		rec := &batch.Records[i]
		if rec.Reject != nil {
			result.Rejected = append(result.Rejected, *rec.Reject)
			continue
		}
		if existing[rec.Seq] {
			result.Duplicates++
			continue
		}
		if rec.Type != "manifest" {
			if issue, warning := checkV2Subjects(rec, subjects); issue != nil {
				result.Rejected = append(result.Rejected, *issue)
				continue
			} else if warning != nil {
				result.Warnings = append(result.Warnings, *warning)
			}
		}

		encodedRecord, err := json.Marshal(rec.Raw)
		if err != nil {
			return result, fmt.Errorf("encode record: %w", err)
		}
		var value, subject, key, cause any
		if rec.Value != nil {
			encoded, err := json.Marshal(rec.Value)
			if err != nil {
				return result, fmt.Errorf("encode value: %w", err)
			}
			value = string(encoded)
		}
		if rec.Subject != "" {
			subject = rec.Subject
		}
		if rec.Key != "" {
			key = rec.Key
		}
		if rec.Cause != "" {
			cause = rec.Cause
		}
		var id int64
		err = tx.QueryRowContext(ctx, insertV2RecordSQL, batch.Client, batch.Run, rec.Seq, rec.At, rec.Type,
			subject, key, value, cause, receivedAt, skewMS, sourceIP, string(encodedRecord)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			result.Duplicates++ // stored by a concurrent request
			continue
		}
		if err != nil {
			return result, fmt.Errorf("insert record: %w", err)
		}
		result.Accepted++
		if rec.Seq > maxSeq {
			maxSeq = rec.Seq
		}

		if rec.Type == "manifest" {
			manifestChanged = true
			if !rec.Partial {
				subjects = map[string]v2Subject{}
				program, room = jsonOrNil(rec.Program), jsonOrNil(rec.Room)
				if firstManifestAt == nil {
					firstManifestAt = rec.At
				}
			}
			for _, sub := range rec.Subjects {
				subjects[sub.ID] = sub
			}
			continue
		}
		notices = append(notices, newV2RecordNotice(id, rec, subjects, batch, receivedAt))
	}

	encodedSubjects, err := json.Marshal(subjects)
	if err != nil {
		return result, fmt.Errorf("encode subjects: %w", err)
	}
	var statusJSON any
	if batch.Status != nil {
		encoded, err := json.Marshal(batch.Status)
		if err != nil {
			return result, fmt.Errorf("encode status: %w", err)
		}
		statusJSON = string(encoded)
	}
	if _, err := tx.ExecContext(ctx, updateV2RunSQL, batch.Client, batch.Run, string(encodedSubjects), program, room,
		firstManifestAt, maxSeq, statusJSON, receivedAt, skewMS); err != nil {
		return result, fmt.Errorf("update run: %w", err)
	}
	if _, err := tx.ExecContext(ctx, upsertV2ContactSQL, batch.Client, receivedAt); err != nil {
		return result, fmt.Errorf("record contact: %w", err)
	}

	for _, notice := range notices {
		if err := notify(ctx, tx, notice); err != nil {
			return result, err
		}
	}
	err = notify(ctx, tx, v2BatchNotice{Type: "v2_batch", ClientName: batch.Client, Run: batch.Run,
		ReceivedAt: receivedAt.UTC().Format(apiTimeLayout), Status: batch.Status != nil, Manifest: manifestChanged})
	return result, err
}

func jsonOrNil(m map[string]string) any {
	if m == nil {
		return nil
	}
	encoded, _ := json.Marshal(m)
	return string(encoded)
}

// checkV2Subjects rejects a record whose attribute does not apply to its
// subject's kind, and warns when the subject was never declared.
func checkV2Subjects(rec *v2Record, subjects map[string]v2Subject) (*v2Issue, *v2Issue) {
	issue := func(code, format string, args ...any) *v2Issue {
		return &v2Issue{Index: intPtr(rec.Index), Seq: int64Ptr(rec.Seq), Code: code, Detail: fmt.Sprintf(format, args...)}
	}
	kind := "room"
	if rec.Subject != "room" {
		sub, declared := subjects[rec.Subject]
		if !declared {
			return nil, issue("undeclared_subject", "subject %q is not in the manifest", rec.Subject)
		}
		kind = sub.Kind
	}
	if kinds, standard := v2AttrKinds[rec.Key]; standard && rec.Type != "measure" && !kinds[kind] {
		return issue("subject_not_allowed", "%s does not apply to a %s", rec.Key, kind), nil
	}
	if rec.Key == "source" && rec.Value != "none" {
		if src, declared := subjects[rec.Value.(string)]; !declared || src.Kind != "source" {
			return nil, issue("undeclared_subject", "source %q is not a source in the manifest", rec.Value)
		}
	}
	return nil, nil
}

// UnmarshalJSON reads a stored subject back, keeping its extra fields.
func (s *v2Subject) UnmarshalJSON(data []byte) error {
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	s.ID, _ = m["id"].(string)
	s.Kind, _ = m["kind"].(string)
	s.Label, _ = m["label"].(string)
	delete(m, "id")
	delete(m, "kind")
	delete(m, "label")
	s.Extra = m
	return nil
}

// ------------------------------------------------------------ notifications
//
// The API server's live status follows v2 rooms through these notices on the
// same channel as v1 events (see store.go). Like v1 notices they never carry
// source_ip. A record notice names its subject's label, so the reader needs
// no manifest lookup; a batch notice marks contact and says when the run's
// status or manifest changed.

// v2RecordNotice is one stored state, event or measure record.
type v2RecordNotice struct {
	Type       string `json:"type"` // v2_record
	ID         int64  `json:"id"`   // v2_records.id
	ClientName string `json:"clientname"`
	Run        string `json:"run"`
	Seq        int64  `json:"seq"`
	At         string `json:"at"`
	ReceivedAt string `json:"received_at"`
	RecordType string `json:"record_type"`
	Subject    string `json:"subject"`
	Kind       string `json:"kind,omitempty"`  // the subject's kind; empty for room or undeclared
	Label      string `json:"label,omitempty"` // the subject's label
	Key        string `json:"key"`             // attr, event or measure name
	Value      any    `json:"value,omitempty"`
	// ValueLabel is the label of the source a source state names.
	ValueLabel string `json:"value_label,omitempty"`
	Cause      string `json:"cause,omitempty"`
	Main       bool   `json:"main,omitempty"` // the subject is the main output
}

// v2BatchNotice marks an accepted batch: contact from the room.
type v2BatchNotice struct {
	Type       string `json:"type"` // v2_batch
	ClientName string `json:"clientname"`
	Run        string `json:"run"`
	ReceivedAt string `json:"received_at"`
	Status     bool   `json:"status"`   // the batch carried a status snapshot
	Manifest   bool   `json:"manifest"` // the batch changed the run's manifest
}

func newV2RecordNotice(id int64, rec *v2Record, subjects map[string]v2Subject, batch *v2Batch, receivedAt time.Time) v2RecordNotice {
	n := v2RecordNotice{
		Type: "v2_record", ID: id, ClientName: batch.Client, Run: batch.Run, Seq: rec.Seq,
		At: rec.At.UTC().Format(apiTimeLayout), ReceivedAt: receivedAt.UTC().Format(apiTimeLayout),
		RecordType: rec.Type, Subject: rec.Subject, Key: rec.Key, Value: rec.Value, Cause: rec.Cause,
	}
	if sub, ok := subjects[rec.Subject]; ok {
		n.Kind, n.Label = sub.Kind, sub.Label
		n.Main = sub.Kind == "output" && sub.Extra["main"] == true
	}
	if value, ok := rec.Value.(string); ok && rec.Key == "source" && value != "none" {
		if src, ok := subjects[value]; ok {
			n.ValueLabel = src.Label
		}
	}
	return n
}
