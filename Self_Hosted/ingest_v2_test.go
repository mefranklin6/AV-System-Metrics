package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const v2TestToken = "test-token-0123456789abcdef"

func v2Stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func v2Manifest(seq int, at time.Time) map[string]any {
	return map[string]any{
		"seq": seq, "at": v2Stamp(at), "type": "manifest",
		"program": map[string]any{"name": "Standard Classroom"},
		"room":    map[string]any{"label": "Science 101", "building": "SCI"},
		"subjects": []any{
			map[string]any{"id": "projector-1", "kind": "device", "label": "Projector 1", "type": "projector"},
			map[string]any{"id": "main-display", "kind": "output", "label": "Main Display", "main": true,
				"device": "projector-1"},
			map[string]any{"id": "hdmi-1", "kind": "source", "label": "HDMI 1", "type": "hdmi"},
			map[string]any{"id": "help", "kind": "control", "label": "Help", "role": "help"},
			map[string]any{"id": "program-audio", "kind": "audio", "label": "Program Audio"},
		},
	}
}

func v2State(seq int, at time.Time, subject, attr string, value any) map[string]any {
	return map[string]any{"seq": seq, "at": v2Stamp(at), "type": "state", "subject": subject, "attr": attr,
		"value": value}
}

func v2Body(client, run string, records []any, status map[string]any) map[string]any {
	body := map[string]any{"v": "2.0", "client": client, "run": run, "sent_at": v2Stamp(time.Now()),
		"agent": "test/1", "records": records}
	if status != nil {
		body["status"] = status
	}
	return body
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func parseForTest(t *testing.T, body map[string]any) (*v2Batch, *v2Problem) {
	t.Helper()
	return parseV2Batch(mustJSON(t, body))
}

func TestV2EnvelopeProblems(t *testing.T) {
	run := strings.Repeat("a", 32)
	now := time.Now()
	good := func() map[string]any {
		return v2Body("SCI-101", run, []any{v2Manifest(1, now)}, nil)
	}
	cases := []struct {
		name   string
		change func(map[string]any)
		code   string
	}{
		{"v1 version", func(b map[string]any) { b["v"] = "1.0" }, "unsupported_version"},
		{"no version", func(b map[string]any) { delete(b, "v") }, "invalid_envelope"},
		{"client with space", func(b map[string]any) { b["client"] = "SCI 101" }, "invalid_envelope"},
		{"reserved client", func(b map[string]any) { b["client"] = "avsm-x" }, "invalid_envelope"},
		{"bad run", func(b map[string]any) { b["run"] = "abc" }, "invalid_envelope"},
		{"offset time", func(b map[string]any) { b["sent_at"] = "2026-12-15T10:00:00+00:00" }, "invalid_envelope"},
		{"records not a list", func(b map[string]any) { b["records"] = "x" }, "invalid_envelope"},
		{"empty without status", func(b map[string]any) { b["records"] = []any{} }, "empty_batch"},
		{"51 records", func(b map[string]any) {
			list := []any{}
			for i := 1; i <= 51; i++ {
				list = append(list, v2State(i, now, "room", "power", "on"))
			}
			b["records"] = list
		}, "too_many_records"},
		{"seq out of order", func(b map[string]any) {
			b["records"] = []any{v2State(2, now, "room", "power", "on"), v2State(2, now, "room", "power", "off")}
		}, "invalid_envelope"},
	}
	for _, c := range cases {
		body := good()
		c.change(body)
		_, problem := parseForTest(t, body)
		if problem == nil || problem.code != c.code || problem.status != http.StatusBadRequest {
			t.Errorf("%s: got %v, want %s", c.name, problem, c.code)
		}
	}
	if _, problem := parseV2Batch([]byte(`{"v":"2.0"} {}`)); problem == nil || problem.code != "invalid_json" {
		t.Errorf("two objects: got %v", problem)
	}
	batch, problem := parseForTest(t, good())
	if problem != nil || batch.Client != "SCI-101" || len(batch.Records) != 1 || batch.Records[0].Reject != nil {
		t.Fatalf("good batch: %v %+v", problem, batch)
	}
	lower := good()
	lower["client"] = "sci-101"
	if batch, _ := parseForTest(t, lower); batch.Client != "SCI-101" {
		t.Errorf("client not upper-cased: %s", batch.Client)
	}
}

func TestV2RecordChecks(t *testing.T) {
	now := time.Now()
	run := strings.Repeat("b", 32)
	valid := []map[string]any{
		v2State(1, now, "room", "power", "warming"),
		v2State(1, now, "projector-1", "comms", "online"),
		v2State(1, now, "main-display", "source", "none"),
		v2State(1, now, "program-audio", "mute", true),
		v2State(1, now, "program-audio", "level", 40.5),
		v2State(1, now, "tp1", "page", "camera"),
		v2State(1, now, "room", "occupancy", "vacant"),
		v2State(1, now, "projector-1", "fault", "E-101"),
		v2State(1, now, "lift", "x-position", "down"),
		{"seq": 1, "at": v2Stamp(now), "type": "event", "subject": "help", "event": "pressed"},
		{"seq": 1, "at": v2Stamp(now), "type": "event", "subject": "room", "event": "x-preset", "value": 2},
		{"seq": 1, "at": v2Stamp(now), "type": "measure", "subject": "projector-1", "name": "lamp_hours", "value": 12},
		{"seq": 1, "at": v2Stamp(now), "type": "manifest", "partial": true,
			"subjects": []any{map[string]any{"id": "mic-1", "kind": "audio", "label": "Mic 1"}}},
		v2Manifest(1, now),
	}
	withLevelDB := v2State(1, now, "program-audio", "level", 40)
	withLevelDB["db"] = -18.8
	withCause := v2State(1, now, "room", "power", "on")
	withCause["cause"], withCause["via"] = "user", "tp1"
	valid = append(valid, withLevelDB, withCause)
	for i, rec := range valid {
		batch, problem := parseForTest(t, v2Body("R1", run, []any{rec}, nil))
		if problem != nil || batch.Records[0].Reject != nil {
			t.Errorf("valid record %d rejected: %v %+v", i, problem, batch.Records[0].Reject)
		}
	}

	bad := func(change func(map[string]any), base map[string]any) map[string]any {
		copy := map[string]any{}
		for k, v := range base {
			copy[k] = v
		}
		change(copy)
		return copy
	}
	power := v2State(5, now, "room", "power", "on")
	cases := []struct {
		name   string
		record any
		code   string
	}{
		{"not an object", "x", "invalid_type"},
		{"no seq", bad(func(r map[string]any) { delete(r, "seq") }, power), "missing_field"},
		{"seq 0", bad(func(r map[string]any) { r["seq"] = 0 }, power), "invalid_value"},
		{"no at", bad(func(r map[string]any) { delete(r, "at") }, power), "missing_field"},
		{"bad at", bad(func(r map[string]any) { r["at"] = "yesterday" }, power), "invalid_time"},
		{"bad type", bad(func(r map[string]any) { r["type"] = "trace" }, power), "invalid_value"},
		{"no subject", bad(func(r map[string]any) { delete(r, "subject") }, power), "missing_field"},
		{"subject not id", bad(func(r map[string]any) { r["subject"] = "Projector 1" }, power), "invalid_id"},
		{"unknown attr", bad(func(r map[string]any) { r["attr"] = "volume" }, power), "unknown_attribute"},
		{"event as attr", bad(func(r map[string]any) { r["attr"] = "pressed" }, power), "unknown_attribute"},
		{"v1 power value", bad(func(r map[string]any) { r["value"] = "Started" }, power), "invalid_value"},
		{"unknown cause", bad(func(r map[string]any) { r["cause"] = "helpdesk" }, power), "unknown_cause"},
		{"db on power", bad(func(r map[string]any) { r["db"] = -3 }, power), "invalid_value"},
		{"comms on room", v2State(5, now, "room", "comms", "online"), "subject_not_allowed"},
		{"level 101", v2State(5, now, "program-audio", "level", 101), "invalid_value"},
		{"mute text", v2State(5, now, "program-audio", "mute", "true"), "invalid_value"},
		{"source label", v2State(5, now, "main-display", "source", "HDMI 1"), "invalid_value"},
		{"fault too long", v2State(5, now, "p", "fault", strings.Repeat("x", 65)), "invalid_value"},
		{"press on room", map[string]any{"seq": 5, "at": v2Stamp(now), "type": "event", "subject": "room",
			"event": "pressed"}, "subject_not_allowed"},
		{"tapped", map[string]any{"seq": 5, "at": v2Stamp(now), "type": "event", "subject": "b",
			"event": "tapped"}, "unknown_event"},
		{"value on pressed", map[string]any{"seq": 5, "at": v2Stamp(now), "type": "event", "subject": "b",
			"event": "pressed", "value": 1}, "invalid_value"},
		{"measure on room", map[string]any{"seq": 5, "at": v2Stamp(now), "type": "measure", "subject": "room",
			"name": "lamp_hours", "value": 1}, "subject_not_allowed"},
		{"unknown measure", map[string]any{"seq": 5, "at": v2Stamp(now), "type": "measure", "subject": "p",
			"name": "hours", "value": 1}, "unknown_measure"},
		{"manifest without room", bad(func(r map[string]any) { delete(r, "room") }, v2Manifest(5, now)), "missing_field"},
		{"device without type", map[string]any{"seq": 5, "at": v2Stamp(now), "type": "manifest", "partial": true,
			"subjects": []any{map[string]any{"id": "p", "kind": "device", "label": "P"}}}, "invalid_value"},
		{"subject id room", map[string]any{"seq": 5, "at": v2Stamp(now), "type": "manifest", "partial": true,
			"subjects": []any{map[string]any{"id": "room", "kind": "audio", "label": "R"}}}, "invalid_value"},
		{"duplicate subject", map[string]any{"seq": 5, "at": v2Stamp(now), "type": "manifest", "partial": true,
			"subjects": []any{map[string]any{"id": "a", "kind": "audio", "label": "A"},
				map[string]any{"id": "a", "kind": "audio", "label": "A"}}}, "invalid_value"},
	}
	for _, c := range cases {
		batch, problem := parseForTest(t, v2Body("R1", run, []any{c.record}, nil))
		if problem != nil {
			t.Errorf("%s: envelope problem %v", c.name, problem)
			continue
		}
		reject := batch.Records[0].Reject
		if reject == nil || reject.Code != c.code {
			t.Errorf("%s: got %+v, want %s", c.name, reject, c.code)
		}
	}
}

func TestV2StatusIsIgnoredWithWarning(t *testing.T) {
	run := strings.Repeat("c", 32)
	good := map[string]any{"interval_s": 60, "dropped": 0, "queued": 2,
		"states": map[string]any{"room": map[string]any{"power": "on"}}}
	batch, problem := parseForTest(t, v2Body("R1", run, []any{}, good))
	if problem != nil || batch.Status == nil || len(batch.Warnings) != 0 || *batch.Status.Queued != 2 {
		t.Fatalf("good status: %v %+v", problem, batch)
	}
	for _, status := range []map[string]any{
		{"interval_s": 5, "dropped": 0, "states": map[string]any{}},
		{"interval_s": 60, "states": map[string]any{}},
		{"interval_s": 60, "dropped": 0, "states": map[string]any{"Room": map[string]any{}}},
		{"interval_s": 60, "dropped": 0, "states": map[string]any{"room": map[string]any{"Power": "on"}}},
	} {
		batch, problem := parseForTest(t, v2Body("R1", run, []any{}, status))
		if problem != nil || batch.Status != nil || len(batch.Warnings) != 1 || batch.Warnings[0].Code != "status_ignored" {
			t.Errorf("status %v: %v %+v", status, problem, batch)
		}
	}
}

func v2Request(t *testing.T, srv *server, body []byte, mutate func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v2/ingest", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+v2TestToken)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.RemoteAddr = "192.0.2.10:5000"
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	srv.handleIngestV2(rec, req)
	return rec
}

func TestV2HandlerRefusals(t *testing.T) {
	_, allowed, _ := net.ParseCIDR("198.51.100.0/24")
	srv := &server{cfg: config{bearerToken: v2TestToken}}
	body := mustJSON(t, v2Body("R1", strings.Repeat("d", 32), []any{v2Manifest(1, time.Now())}, nil))
	cases := []struct {
		name   string
		srv    *server
		body   []byte
		mutate func(*http.Request)
		status int
		code   string
	}{
		{"wrong token", srv, body, func(r *http.Request) { r.Header.Set("Authorization", "Bearer nope") }, 401, "unauthorized"},
		{"no token", srv, body, func(r *http.Request) { r.Header.Del("Authorization") }, 401, "unauthorized"},
		{"get", srv, body, func(r *http.Request) { r.Method = http.MethodGet }, 405, "method_not_allowed"},
		{"text body", srv, body, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415, "unsupported_media_type"},
		{"too large", srv, bytes.Repeat([]byte(" "), 65*1024), nil, 413, "body_too_large"},
		{"not json", srv, []byte("{"), nil, 400, "invalid_json"},
		{"network", &server{cfg: config{bearerToken: v2TestToken, allowedNet: allowed}}, body, nil, 403, "network_not_allowed"},
	}
	for _, c := range cases {
		rec := v2Request(t, c.srv, c.body, c.mutate)
		var problem map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &problem)
		if rec.Code != c.status || problem["code"] != c.code ||
			rec.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s: %d %v", c.name, rec.Code, problem)
		}
	}
}

func TestV2RecordNotice(t *testing.T) {
	subjects := map[string]v2Subject{
		"main-display": {ID: "main-display", Kind: "output", Label: "Main Display", Extra: map[string]any{"main": true}},
		"left-display": {ID: "left-display", Kind: "output", Label: "Left Display"},
		"lectern-pc":   {ID: "lectern-pc", Kind: "source", Label: "Lectern PC"},
		"projector-1":  {ID: "projector-1", Kind: "device", Label: "Projector 1"},
	}
	batch := &v2Batch{Client: "SCI-101", Run: "r1"}
	at := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	n := newV2RecordNotice(7, &v2Record{Seq: 3, Type: "state", Subject: "main-display", Key: "source",
		Value: "lectern-pc", Cause: "user", At: at}, subjects, batch, at)
	if n.Type != "v2_record" || n.ID != 7 || n.Label != "Main Display" || n.Kind != "output" || !n.Main ||
		n.ValueLabel != "Lectern PC" || n.Cause != "user" || n.At != "2026-12-15T08:00:00.000000Z" {
		t.Errorf("source notice = %+v", n)
	}
	n = newV2RecordNotice(8, &v2Record{Seq: 4, Type: "state", Subject: "left-display", Key: "source", Value: "none",
		At: at}, subjects, batch, at)
	if n.Main || n.ValueLabel != "" || n.Label != "Left Display" {
		t.Errorf("none notice = %+v", n)
	}
	n = newV2RecordNotice(9, &v2Record{Seq: 5, Type: "state", Subject: "camera-9", Key: "power", Value: "on",
		At: at}, subjects, batch, at)
	if n.Label != "" || n.Kind != "" || n.Subject != "camera-9" {
		t.Errorf("undeclared notice = %+v", n)
	}
	encoded, _ := json.Marshal(n)
	if strings.Contains(string(encoded), "source_ip") {
		t.Errorf("notice carries source_ip: %s", encoded)
	}
}

// ------------------------------------------------------------ with Postgres

func v2Post(t *testing.T, srv *server, body map[string]any) map[string]any {
	t.Helper()
	rec := v2Request(t, srv, mustJSON(t, body), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func counts(out map[string]any) string {
	return fmt.Sprintf("accepted=%v duplicates=%v rejected=%d warnings=%d", out["accepted"], out["duplicates"],
		len(out["rejected"].([]any)), len(out["warnings"].([]any)))
}

func TestV2IngestWithPostgres(t *testing.T) {
	db, dsn := testDatabase(t)
	ctx := context.Background()
	srv := &server{cfg: config{bearerToken: v2TestToken}, db: db}
	client := uniqueClient(t)
	run := fmt.Sprintf("%032x", time.Now().UnixNano())
	now := time.Now().UTC()

	listener, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close(ctx)
	if _, err := listener.Exec(ctx, "LISTEN "+notifyChannel); err != nil {
		t.Fatal(err)
	}

	first := []any{
		v2Manifest(1, now),
		v2State(2, now, "room", "power", "warming"),
		v2State(3, now, "projector-1", "comms", "online"),
		v2State(4, now, "main-display", "source", "hdmi-1"),
		v2State(5, now, "program-audio", "comms", "online"), // comms does not apply to audio
		v2State(6, now, "camera-9", "power", "on"),          // never declared
		map[string]any{"seq": 7, "at": v2Stamp(now), "type": "event", "subject": "help", "event": "pressed"},
	}
	status := map[string]any{"interval_s": 60, "dropped": 0, "queued": 0, "states": map[string]any{
		"room": map[string]any{"power": "warming"}, "projector-1": map[string]any{"comms": "online"},
		"main-display": map[string]any{"source": "hdmi-1"}}}
	out := v2Post(t, srv, v2Body(strings.ToLower(client), run, first, status))
	if got := counts(out); got != "accepted=6 duplicates=0 rejected=1 warnings=1" {
		t.Fatalf("first batch: %s %v", got, out)
	}
	rejected := out["rejected"].([]any)[0].(map[string]any)
	warning := out["warnings"].([]any)[0].(map[string]any)
	if rejected["code"] != "subject_not_allowed" || rejected["seq"] != float64(5) ||
		warning["code"] != "undeclared_subject" || warning["seq"] != float64(6) {
		t.Errorf("issues: %v %v", rejected, warning)
	}

	// A retry of the same batch is all duplicates (the rejected record again rejected).
	out = v2Post(t, srv, v2Body(client, run, first, nil))
	if got := counts(out); got != "accepted=0 duplicates=6 rejected=1 warnings=0" {
		t.Errorf("retry: %s", got)
	}

	// A partial manifest declares a new subject; a later record may use it.
	partial := map[string]any{"seq": 8, "at": v2Stamp(now), "type": "manifest", "partial": true,
		"subjects": []any{map[string]any{"id": "mic-1", "kind": "audio", "label": "Mic 1"}}}
	out = v2Post(t, srv, v2Body(client, run, []any{partial, v2State(9, now, "mic-1", "mute", true)}, nil))
	if got := counts(out); got != "accepted=2 duplicates=0 rejected=0 warnings=0" {
		t.Errorf("partial manifest: %s %v", got, out)
	}

	var records, maxSeq int
	var subjects, program []byte
	var started time.Time
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM v2_records WHERE clientname = $1 AND run = $2),
        max_seq, subjects, program, started_ts FROM v2_runs WHERE clientname = $1 AND run = $2`, client, run).
		Scan(&records, &maxSeq, &subjects, &program, &started); err != nil {
		t.Fatal(err)
	}
	if records != 8 || maxSeq != 9 || !strings.Contains(string(subjects), `"mic-1"`) ||
		!strings.Contains(string(subjects), `"role": "help"`) || !strings.Contains(string(program), "Standard") ||
		started.IsZero() {
		t.Errorf("run row: records=%d max=%d subjects=%s program=%s started=%v", records, maxSeq, subjects, program, started)
	}
	var value, record []byte
	if err := db.QueryRowContext(ctx, `SELECT value, record FROM v2_records WHERE clientname = $1 AND run = $2 AND seq = 9`,
		client, run).Scan(&value, &record); err != nil || string(value) != "true" || !strings.Contains(string(record), `"attr": "mute"`) {
		t.Errorf("stored record: %s %s %v", value, record, err)
	}

	// Each of the three batches, the retry included, is contact in this hour.
	var contactRows, batches int
	var hour time.Time
	if err := db.QueryRowContext(ctx, `SELECT count(*), max(batches), max(hour) FROM v2_contact WHERE clientname = $1`, client).
		Scan(&contactRows, &batches, &hour); err != nil || contactRows != 1 || batches != 3 ||
		!hour.Equal(time.Now().UTC().Truncate(time.Hour)) && !hour.Equal(now.Truncate(time.Hour)) {
		t.Errorf("contact: rows=%d batches=%d hour=%v %v", contactRows, batches, hour, err)
	}

	// v2 rooms do not touch the v1 client_status table.
	var statusRows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM client_status WHERE clientname = $1`, client).
		Scan(&statusRows); err != nil || statusRows != 0 {
		t.Errorf("client_status rows = %d, %v", statusRows, err)
	}

	// Notifications: one per stored state, event or measure (with the
	// subject's label; an undeclared subject has none), then one per batch.
	// The retried batch stored nothing new, so it sends only its batch notice.
	var got []string
	deadline, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for len(got) < 10 {
		n, err := listener.WaitForNotification(deadline)
		if err != nil {
			break
		}
		var notice map[string]any
		_ = json.Unmarshal([]byte(n.Payload), &notice)
		if notice["clientname"] != client {
			continue
		}
		if _, ok := notice["source_ip"]; ok {
			t.Errorf("notice carries source_ip: %s", n.Payload)
		}
		if notice["type"] == "v2_batch" {
			got = append(got, fmt.Sprintf("batch status=%v manifest=%v", notice["status"], notice["manifest"]))
			continue
		}
		got = append(got, fmt.Sprintf("%v %v %v %v %v", notice["seq"], notice["label"], notice["key"], notice["value"],
			notice["value_label"]))
	}
	want := []string{"2 <nil> power warming <nil>", "3 Projector 1 comms online <nil>",
		"4 Main Display source hdmi-1 HDMI 1", "6 <nil> power on <nil>", "7 Help pressed <nil> <nil>",
		"batch status=true manifest=true", "batch status=false manifest=false",
		"9 Mic 1 mute true <nil>", "batch status=false manifest=true"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("notifications: %v", got)
	}
}
