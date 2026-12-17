package main

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"time"
)

// Read endpoints for rooms that report with ingest contract v2
// (Ingest_Contract_v2.md): /api/v1/records pages through stored records and
// /api/v1/runs lists program runs with their manifests. Labels come from
// each record's run, as its current manifest names the subject.

const maxRunRows = 5_000

// recordValidTypes are the values of the type filter.
var recordValidTypes = map[string]bool{"manifest": true, "state": true, "event": true, "measure": true}

type recordQuery struct {
	Range    timeRange
	Clients  []string
	Types    []string
	Subjects []string
	Keys     []string
	Limit    int
	After    *pageCursor
}

// storedRecord is a record with the record as sent.
type storedRecord struct {
	recordView
	ClockSkewMS *int64          `json:"clock_skew_ms"`
	Record      json.RawMessage `json:"record"`
}

type recordsResponse struct {
	From       apiTime        `json:"from"`
	To         apiTime        `json:"to"`
	Records    []storedRecord `json:"records"`
	NextCursor *string        `json:"next_cursor"`
}

type runQuery struct {
	Range   timeRange
	Clients []string
}

type runView struct {
	ClientName  string          `json:"clientname"`
	Run         string          `json:"run"`
	FirstSeenAt apiTime         `json:"first_seen_at"`
	LastSeenAt  apiTime         `json:"last_seen_at"`
	StartedAt   *apiTime        `json:"started_at"`
	Agent       *string         `json:"agent"`
	MaxSeq      int64           `json:"max_seq"`
	Program     json.RawMessage `json:"program"`
	Room        json.RawMessage `json:"room"`
	Subjects    []any           `json:"subjects"`
	StatusAt    *apiTime        `json:"status_at"`
	ClockSkewMS *int64          `json:"clock_skew_ms"`
}

type runsResponse struct {
	From      apiTime   `json:"from"`
	To        apiTime   `json:"to"`
	Truncated bool      `json:"truncated"`
	Runs      []runView `json:"runs"`
}

// recordCursor reuses the opaque page cursor: the record's time, and its ID
// in the last 8 bytes.
func recordCursor(at time.Time, id int64) pageCursor {
	c := pageCursor{Timestamp: at}
	binary.BigEndian.PutUint64(c.EventID[8:], uint64(id))
	return c
}

func recordCursorID(c pageCursor) int64 { return int64(binary.BigEndian.Uint64(c.EventID[8:])) }

func parseRecordQuery(values url.Values, now time.Time) (recordQuery, *paramError) {
	var q recordQuery
	var perr *paramError
	if q.Range, perr = parseTimeRange(values, now, maxRangeSpan); perr != nil {
		return q, perr
	}
	if q.Clients, perr = parseStringList(values, "client", maxClientFilters); perr != nil {
		return q, perr
	}
	if q.Types, perr = parseStringList(values, "type", maxValueFilters); perr != nil {
		return q, perr
	}
	for _, t := range q.Types {
		if !recordValidTypes[t] {
			return q, badParam("Parameter 'type' must be manifest, state, event or measure.")
		}
	}
	if q.Subjects, perr = parseStringList(values, "subject", maxValueFilters); perr != nil {
		return q, perr
	}
	if q.Keys, perr = parseStringList(values, "key", maxValueFilters); perr != nil {
		return q, perr
	}
	if q.Limit, perr = parseLimit(values); perr != nil {
		return q, perr
	}
	raw, perr := singleValue(values, "cursor")
	if perr != nil {
		return q, perr
	}
	if values.Has("cursor") {
		if len(raw) > maxCursorParamLen {
			return q, badParam("Parameter 'cursor' is not valid. Use the next_cursor value from a previous response unchanged.")
		}
		c, err := decodeCursor(raw)
		if err != nil {
			return q, badParam("Parameter 'cursor' is not valid. Use the next_cursor value from a previous response unchanged.")
		}
		q.After = &c
	}
	return q, nil
}

func (s *server) handleRecords(w http.ResponseWriter, r *http.Request) {
	values, perr := parseQuery(r, []string{"from", "to", "client", "type", "subject", "key", "limit", "cursor"})
	if perr != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, perr.message)
		return
	}
	q, perr := parseRecordQuery(values, s.now())
	if perr != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, perr.message)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()
	records, more, err := s.store.Records(ctx, q)
	if err != nil {
		s.writeStoreError(w, r, "records", err)
		return
	}
	if records == nil {
		records = []storedRecord{}
	}
	resp := recordsResponse{From: newAPITime(q.Range.From), To: newAPITime(q.Range.To), Records: records}
	if more && len(records) > 0 {
		last := records[len(records)-1]
		next := encodeCursor(recordCursor(last.At.Time, last.ID))
		resp.NextCursor = &next
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) handleRuns(w http.ResponseWriter, r *http.Request) {
	values, perr := parseQuery(r, []string{"from", "to", "client"})
	if perr != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, perr.message)
		return
	}
	var q runQuery
	if q.Range, perr = parseTimeRange(values, s.now(), maxRangeSpan); perr == nil {
		q.Clients, perr = parseStringList(values, "client", maxClientFilters)
	}
	if perr != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, perr.message)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()
	runs, truncated, err := s.store.Runs(ctx, q)
	if err != nil {
		s.writeStoreError(w, r, "runs", err)
		return
	}
	if runs == nil {
		runs = []runView{}
	}
	writeJSON(w, http.StatusOK, runsResponse{From: newAPITime(q.Range.From), To: newAPITime(q.Range.To),
		Truncated: truncated, Runs: runs})
}

func buildRecordsQuery(q recordQuery) (string, []any) {
	var b sqlBuilder
	b.where("r.at >= " + b.param(q.Range.From))
	b.where("r.at < " + b.param(q.Range.To))
	b.anyOf("r.clientname", q.Clients)
	b.anyOf("r.type", q.Types)
	b.anyOf("r.subject", q.Subjects)
	b.anyOf("r.key", q.Keys)
	if q.After != nil {
		b.where("(r.at, r.id) > (" + b.param(q.After.Timestamp) + ", " + b.param(recordCursorID(*q.After)) + ")")
	}
	query := `SELECT r.id, r.clientname, r.run, r.seq, r.at, r.received_at, r.type, r.subject, r.key, r.value, r.cause,
    run.subjects -> r.subject ->> 'label',
    CASE WHEN r.key = 'source' THEN run.subjects -> (r.value #>> '{}') ->> 'label' END,
    r.clock_skew_ms, r.record
FROM v2_records r
JOIN v2_runs run ON run.clientname = r.clientname AND run.run = r.run
` + b.whereSQL() + `
ORDER BY r.at, r.id
LIMIT ` + b.param(q.Limit+1)
	return query, b.args
}

func (s *pgStore) Records(ctx context.Context, q recordQuery) ([]storedRecord, bool, error) {
	query, args := buildRecordsQuery(q)
	records := make([]storedRecord, 0, min(q.Limit, 1024))
	more := false
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if len(records) == q.Limit {
				more = true
				break
			}
			var rec storedRecord
			var at, received time.Time
			var subject, key, cause, label, valueLabel sql.NullString
			var skew sql.NullInt64
			var value, raw []byte
			if err := rows.Scan(&rec.ID, &rec.ClientName, &rec.Run, &rec.Seq, &at, &received, &rec.Type, &subject,
				&key, &value, &cause, &label, &valueLabel, &skew, &raw); err != nil {
				return err
			}
			rec.At, rec.ReceivedAt = newAPITime(at), newAPITime(received)
			rec.Subject, rec.Key, rec.Cause = nullString(subject), nullString(key), nullString(cause)
			rec.Label, rec.ValueLabel = nullString(label), nullString(valueLabel)
			if skew.Valid {
				rec.ClockSkewMS = &skew.Int64
			}
			if len(value) > 0 {
				if err := json.Unmarshal(value, &rec.Value); err != nil {
					return err
				}
			}
			rec.Record = json.RawMessage(raw)
			records = append(records, rec)
		}
		return rows.Err()
	})
	return records, more, err
}

func buildRunsQuery(q runQuery) (string, []any) {
	var b sqlBuilder
	// Runs active at any time in the range.
	b.where("first_seen_at < " + b.param(q.Range.To))
	b.where("last_seen_at >= " + b.param(q.Range.From))
	b.anyOf("clientname", q.Clients)
	query := `SELECT clientname, run, first_seen_at, last_seen_at, started_ts, agent, max_seq, program, room, subjects,
    status_at, clock_skew_ms
FROM v2_runs
` + b.whereSQL() + `
ORDER BY clientname COLLATE "C", first_seen_at, run
LIMIT ` + b.param(maxRunRows+1)
	return query, b.args
}

func (s *pgStore) Runs(ctx context.Context, q runQuery) ([]runView, bool, error) {
	query, args := buildRunsQuery(q)
	runs := make([]runView, 0)
	truncated := false
	err := s.readOnly(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if len(runs) == maxRunRows {
				truncated = true
				break
			}
			var run runView
			var first, last time.Time
			var started, statusAt sql.NullTime
			var agent sql.NullString
			var skew sql.NullInt64
			var program, room, subjects []byte
			if err := rows.Scan(&run.ClientName, &run.Run, &first, &last, &started, &agent, &run.MaxSeq, &program,
				&room, &subjects, &statusAt, &skew); err != nil {
				return err
			}
			run.FirstSeenAt, run.LastSeenAt = newAPITime(first), newAPITime(last)
			run.StartedAt, run.StatusAt = nullableTime(started), nullableTime(statusAt)
			run.Agent = nullString(agent)
			if skew.Valid {
				run.ClockSkewMS = &skew.Int64
			}
			run.Program, run.Room = jsonOrNull(program), jsonOrNull(room)
			run.Subjects = sortedSubjects(subjects)
			runs = append(runs, run)
		}
		return rows.Err()
	})
	return runs, truncated, err
}

func jsonOrNull(data []byte) json.RawMessage {
	if len(data) == 0 {
		return json.RawMessage("null")
	}
	return json.RawMessage(data)
}

// sortedSubjects turns the stored {"<id>": subject} map into a list ordered
// by ID.
func sortedSubjects(data []byte) []any {
	var byID map[string]json.RawMessage
	out := make([]any, 0)
	if json.Unmarshal(data, &byID) != nil {
		return out
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		out = append(out, byID[id])
	}
	return out
}
