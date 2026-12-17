package main

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestBuildRecordsQueryIsParameterized(t *testing.T) {
	after := recordCursor(rangeFrom.Add(time.Hour), 42)
	q := recordQuery{
		Range:    timeRange{From: rangeFrom, To: rangeTo},
		Clients:  []string{"SCI-101", "x'; DROP TABLE v2_records; --"},
		Types:    []string{"state"},
		Subjects: []string{"projector-1"},
		Keys:     []string{"comms"},
		Limit:    100,
		After:    &after,
	}
	query, args := buildRecordsQuery(q)
	for _, want := range []string{
		"r.at >= $1", "r.at < $2", "r.clientname = ANY($3::text[])", "r.type = ANY($4::text[])",
		"r.subject = ANY($5::text[])", "r.key = ANY($6::text[])", "(r.at, r.id) > ($7, $8)",
		"ORDER BY r.at, r.id", "LIMIT $9",
	} {
		if !strings.Contains(query, want) {
			t.Fatalf("query lacks %q:\n%s", want, query)
		}
	}
	if strings.Contains(query, "DROP TABLE") || strings.Contains(query, "source_ip") {
		t.Fatalf("query contains values or forbidden columns:\n%s", query)
	}
	if len(args) != 9 || args[7] != int64(42) || args[8] != 101 {
		t.Fatalf("args = %#v", args)
	}

	query, args = buildRunsQuery(runQuery{Range: timeRange{From: rangeFrom, To: rangeTo}, Clients: []string{"A"}})
	if !strings.Contains(query, "first_seen_at < $1") || !strings.Contains(query, "last_seen_at >= $2") ||
		strings.Contains(query, "status,") || len(args) != 4 || args[3] != maxRunRows+1 {
		t.Fatalf("runs query:\n%s\nargs %v", query, args)
	}
}

func TestRecordCursorRoundTrip(t *testing.T) {
	at := time.Date(2026, 11, 10, 23, 47, 27, 225600000, time.UTC)
	c, err := decodeCursor(encodeCursor(recordCursor(at, 1234567890123)))
	if err != nil || !c.Timestamp.Equal(at) || recordCursorID(c) != 1234567890123 {
		t.Fatalf("cursor = %+v, %v", c, err)
	}
}

func TestRecordsResponseAndNextCursor(t *testing.T) {
	label, key, value := "Projector 1", "comms", "online"
	skew := int64(-120)
	st := &fakeStore{more: true, recordsMore: true, records: []storedRecord{
		{recordView: recordView{ID: 7, ClientName: "SCI-101", Run: v2RunA, Seq: 3, At: ts("2026-11-10T23:47:27.2256Z"),
			ReceivedAt: ts("2026-11-10T23:47:37Z"), Type: "state", Subject: &value, Label: &label, Key: &key, Value: "online"},
			ClockSkewMS: &skew, Record: json.RawMessage(`{"t":"state","seq":3}`)},
	}}
	s := newTestServer(testConfig(), st)
	rec := do(t, s, http.MethodGet, "/api/v1/records?client=SCI-101&type=state&subject=projector-1&key=comms&limit=1", withToken(testToken))
	var body struct {
		Records    []map[string]json.RawMessage `json:"records"`
		NextCursor *string                      `json:"next_cursor"`
	}
	mustJSON(t, rec, &body)
	if len(body.Records) != 1 || body.NextCursor == nil {
		t.Fatalf("records body = %s", rec.Body.String())
	}
	r := body.Records[0]
	if len(r) != 15 || string(r["at"]) != `"2026-11-10T23:47:27.225600Z"` || string(r["value"]) != `"online"` ||
		string(r["value_label"]) != "null" || string(r["clock_skew_ms"]) != "-120" || string(r["record"]) != `{"t":"state","seq":3}` {
		t.Fatalf("record = %v", r)
	}
	if _, leaked := r["source_ip"]; leaked {
		t.Fatal("source_ip must never be returned")
	}
	c, err := decodeCursor(*body.NextCursor)
	if err != nil || recordCursorID(c) != 7 || !c.Timestamp.Equal(st.records[0].At.Time) {
		t.Fatalf("next cursor = %+v, %v", c, err)
	}
	if q := st.lastRecords; q.Limit != 1 || q.Clients[0] != "SCI-101" || q.Types[0] != "state" || q.Subjects[0] != "projector-1" || q.Keys[0] != "comms" {
		t.Fatalf("query = %+v", q)
	}

	// The cursor is accepted back; an empty result is an empty array.
	empty := &fakeStore{records: nil}
	rec = do(t, newTestServer(testConfig(), empty), http.MethodGet, "/api/v1/records?cursor="+*body.NextCursor, withToken(testToken))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"records":[]`) || !strings.Contains(rec.Body.String(), `"next_cursor":null`) ||
		empty.lastRecords.After == nil || recordCursorID(*empty.lastRecords.After) != 7 {
		t.Fatalf("empty records = %d %s", rec.Code, rec.Body.String())
	}

	for _, target := range []string{
		"/api/v1/records?type=heartbeat",
		"/api/v1/records?cursor=nope",
		"/api/v1/records?metric=x",
		"/api/v1/records?limit=0",
	} {
		if rec := do(t, s, http.MethodGet, target, withToken(testToken)); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d %s", target, rec.Code, rec.Body.String())
		}
	}
	if rec := do(t, s, http.MethodGet, "/api/v1/records"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("records without a token = %d", rec.Code)
	}
}

func TestRunsResponse(t *testing.T) {
	agent := "ECS 2.0.0"
	st := &fakeStore{runsTruncated: true, runs: []runView{{
		ClientName: "SCI-101", Run: v2RunA, FirstSeenAt: ts("2026-11-10T08:00:00Z"), LastSeenAt: ts("2026-11-10T18:00:00Z"),
		StartedAt: tsPtr("2026-11-10T07:59:58Z"), Agent: &agent, MaxSeq: 420, Program: json.RawMessage(`{"name":"Main"}`),
		Room: json.RawMessage("null"), Subjects: sortedSubjects([]byte(`{"pc":{"id":"pc","kind":"source","label":"PC"},"main-display":{"id":"main-display","kind":"output","label":"Main Display","main":true}}`)),
	}}}
	s := newTestServer(testConfig(), st)
	rec := do(t, s, http.MethodGet, "/api/v1/runs?client=SCI-101", withToken(testToken))
	var body struct {
		Truncated bool                         `json:"truncated"`
		Runs      []map[string]json.RawMessage `json:"runs"`
	}
	mustJSON(t, rec, &body)
	if !body.Truncated || len(body.Runs) != 1 || st.lastRuns.Clients[0] != "SCI-101" {
		t.Fatalf("runs = %s", rec.Body.String())
	}
	r := body.Runs[0]
	if len(r) != 12 || string(r["max_seq"]) != "420" || string(r["room"]) != "null" || string(r["status_at"]) != "null" ||
		!strings.HasPrefix(string(r["subjects"]), `[{"id":"main-display"`) {
		t.Fatalf("run = %v", r)
	}
	if rec := do(t, s, http.MethodGet, "/api/v1/runs?type=state", withToken(testToken)); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown parameter = %d", rec.Code)
	}
	rec = do(t, newTestServer(testConfig(), &fakeStore{}), http.MethodGet, "/api/v1/runs", withToken(testToken))
	if !strings.Contains(rec.Body.String(), `"runs":[]`) {
		t.Fatalf("empty runs = %s", rec.Body.String())
	}
}

func TestPGStoreRecordsAndRuns(t *testing.T) {
	ts1 := time.Date(2026, 11, 10, 23, 47, 27, 225600000, time.UTC)
	ts2 := ts1.Add(time.Second)
	db, _ := newFakeDB(t, func(c fakeCall) fakeResult {
		switch {
		case strings.Contains(c.query, "FROM v2_records r"):
			return fakeResult{cols: make([]string, 15), rows: [][]driver.Value{
				{int64(1), "SCI-101", v2RunA, int64(1), ts1, ts2, "state", "main-display", "source", []byte(`"pc"`), "user",
					"Main Display", "PC", int64(5), []byte(`{"t":"state"}`)},
				{int64(2), "SCI-101", v2RunA, int64(2), ts2, ts2, "event", "help", "pressed", nil, nil, nil, nil, nil, []byte(`{"t":"event"}`)},
				{int64(3), "SCI-101", v2RunA, int64(3), ts2, ts2, "event", "help", "pressed", nil, nil, nil, nil, nil, []byte(`{}`)},
			}}
		case strings.Contains(c.query, "FROM v2_runs"):
			return fakeResult{cols: make([]string, 12), rows: [][]driver.Value{
				{"SCI-101", v2RunA, ts1, ts2, nil, nil, int64(3), nil, []byte(`{"name":"R"}`), []byte(`{"b":{"id":"b"},"a":{"id":"a"}}`), nil, nil},
			}}
		}
		return fakeResult{}
	})
	s := newPGStore(db)
	ctx := context.Background()
	records, more, err := s.Records(ctx, recordQuery{Range: timeRange{From: rangeFrom, To: rangeTo}, Limit: 2})
	if err != nil || !more || len(records) != 2 {
		t.Fatalf("Records = %+v, %v, %v", records, more, err)
	}
	r := records[0]
	if r.Value != "pc" || *r.ValueLabel != "PC" || *r.Label != "Main Display" || *r.Cause != "user" || *r.ClockSkewMS != 5 ||
		records[1].Value != nil || records[1].Cause != nil || records[1].ClockSkewMS != nil {
		t.Fatalf("records = %+v", records)
	}
	runs, truncated, err := s.Runs(ctx, runQuery{Range: timeRange{From: rangeFrom, To: rangeTo}})
	if err != nil || truncated || len(runs) != 1 || runs[0].StartedAt != nil || runs[0].Agent != nil ||
		string(runs[0].Program) != "null" || len(runs[0].Subjects) != 2 {
		t.Fatalf("Runs = %+v, %v, %v", runs, truncated, err)
	}
	if raw, _ := json.Marshal(runs[0].Subjects); string(raw) != `[{"id":"a"},{"id":"b"}]` {
		t.Fatalf("subjects = %s", raw)
	}
}
