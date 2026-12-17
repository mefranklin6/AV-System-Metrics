package main

// Ingest contract version 2 (draft): POST /v2/ingest. See
// Ingest_Contract_v2.md and Ingest_Contract_v2.schema.json at the repo
// root. This file checks requests; ingest_v2_store.go stores them.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	v2MaxBodyBytes      = int64(64 * 1024)
	v2MaxRecords        = 50
	v2MaxManifestBytes  = 32 * 1024
	v2MaxSubjects       = 256
	v2MaxStatusBytes    = 8 * 1024
	v2MaxLabel          = 64
	v2MaxSeq            = int64(1)<<53 - 1
	v2ClockSkewWarning  = 120 * time.Second
	v2MinStatusInterval = 10
	v2MaxStatusInterval = 3600
)

var (
	v2VersionRE = regexp.MustCompile(`^2\.(0|[1-9][0-9]{0,5})$`)
	v2ClientRE  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	v2RunRE     = regexp.MustCompile(`^([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{32})$`)
	v2IDRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
	v2XIDRE     = regexp.MustCompile(`^x-[a-z0-9][a-z0-9_.-]{0,61}$`)

	v2Kinds       = set("device", "output", "source", "audio", "panel", "control", "sensor")
	v2DeviceTypes = set("projector", "display", "camera", "microphone", "speaker", "dsp", "switcher", "codec",
		"wireless-presentation", "lighting", "screen", "shade", "other")
	v2SourceTypes = set("pc", "laptop", "hdmi", "usb-c", "doc-cam", "wireless", "camera", "codec", "streaming",
		"tv", "disc", "other")
	v2Roles    = set("help", "navigation", "repeat")
	v2Causes   = set("user", "schedule", "inactivity", "remote", "restore", "program", "device")
	v2Events   = set("pressed", "held", "released")
	v2Measures = set("lamp_hours", "laser_hours", "filter_hours", "power_hours", "temperature_c")

	// Which kinds of subject each standard attribute and event applies to.
	v2AttrKinds = map[string]map[string]bool{
		"power":     set("room", "device"),
		"comms":     set("device", "panel"),
		"source":    set("output"),
		"mute":      set("audio", "device"),
		"level":     set("audio"),
		"page":      set("panel"),
		"occupancy": set("room", "sensor"),
		"sharing":   set("source"),
		"fault":     set("device"),
		"pressed":   set("control"),
		"held":      set("control"),
		"released":  set("control"),
	}
)

func set(values ...string) map[string]bool {
	m := make(map[string]bool, len(values))
	for _, v := range values {
		m[v] = true
	}
	return m
}

// v2Problem is an RFC 9457 error answer for the whole request.
type v2Problem struct {
	status int
	code   string
	detail string
}

func (p *v2Problem) Error() string { return p.code + ": " + p.detail }

// v2Issue is one rejected record or one warning in a 200 answer.
type v2Issue struct {
	Index  *int   `json:"index,omitempty"`
	Seq    *int64 `json:"seq,omitempty"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

type v2Batch struct {
	Client  string
	Run     string
	SentAt  time.Time
	Agent   string
	Records []v2Record
	Status  *v2Status
	// Warnings found while reading the request, such as an ignored status.
	Warnings []v2Issue
}

type v2Record struct {
	Index int
	Seq   int64
	At    time.Time
	Type  string // manifest, state, event or measure
	// Reject is set when the record cannot be stored.
	Reject *v2Issue

	Subject string
	Key     string // attr, event or measure name
	Value   any    // string, float64, bool or nil
	Cause   string
	Via     string
	DB      *float64

	Partial  bool
	Program  map[string]string
	Room     map[string]string
	Subjects []v2Subject

	Raw map[string]any // the record as sent, stored as JSON
}

type v2Subject struct {
	ID    string         `json:"id"`
	Kind  string         `json:"kind"`
	Label string         `json:"label"`
	Extra map[string]any `json:"-"`
}

func (s v2Subject) MarshalJSON() ([]byte, error) {
	m := map[string]any{"id": s.ID, "kind": s.Kind, "label": s.Label}
	for k, v := range s.Extra {
		m[k] = v
	}
	return json.Marshal(m)
}

type v2Status struct {
	IntervalS int                       `json:"interval_s"`
	Dropped   int64                     `json:"dropped"`
	Queued    *int64                    `json:"queued,omitempty"`
	States    map[string]map[string]any `json:"states"`
}

// handleIngestV2 serves POST /v2/ingest.
func (s *server) handleIngestV2(w http.ResponseWriter, r *http.Request) {
	sourceIP, clientErr := s.sourceIP(r)
	if clientErr == nil {
		clientErr = s.validateSourceIP(sourceIP)
	}
	if clientErr != nil {
		writeV2Problem(w, &v2Problem{http.StatusForbidden, "network_not_allowed", "requests from this address are not allowed"})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeV2Problem(w, &v2Problem{http.StatusMethodNotAllowed, "method_not_allowed", "use POST"})
		return
	}
	if s.validateAuth(r) != nil {
		writeV2Problem(w, &v2Problem{http.StatusUnauthorized, "unauthorized", "missing or wrong bearer token"})
		return
	}
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		writeV2Problem(w, &v2Problem{http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json"})
		return
	}

	defer r.Body.Close()
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, v2MaxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeV2Problem(w, &v2Problem{http.StatusRequestEntityTooLarge, "body_too_large", "the body must be at most 64 KB"})
			return
		}
		writeV2Problem(w, &v2Problem{http.StatusBadRequest, "invalid_json", "could not read the body"})
		return
	}

	receivedAt := time.Now().UTC()
	batch, problem := parseV2Batch(raw)
	if problem != nil {
		writeV2Problem(w, problem)
		return
	}
	if skew := receivedAt.Sub(batch.SentAt); skew > v2ClockSkewWarning || skew < -v2ClockSkewWarning {
		direction := "behind"
		if skew < 0 {
			direction, skew = "ahead of", -skew
		}
		batch.Warnings = append(batch.Warnings, v2Issue{Code: "clock_skew",
			Detail: fmt.Sprintf("client clock is %d s %s the server", int64(skew.Seconds()), direction)})
	}

	result, err := s.storeV2Batch(r.Context(), batch, receivedAt, sourceIP.String())
	if err != nil {
		log.Printf("v2 ingest: store failed for %s: %v", batch.Client, err)
		writeV2Problem(w, &v2Problem{http.StatusInternalServerError, "internal_error", "the batch could not be stored; retry later"})
		return
	}
	warnings := append(batch.Warnings, result.Warnings...)
	if len(result.Rejected) > 0 || len(warnings) > 0 {
		log.Printf("v2 ingest: %s run %s: %d accepted, %d duplicates, %d rejected, %d warnings",
			batch.Client, batch.Run, result.Accepted, result.Duplicates, len(result.Rejected), len(warnings))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"accepted":   result.Accepted,
		"duplicates": result.Duplicates,
		"rejected":   nonNil(result.Rejected),
		"warnings":   nonNil(warnings),
	})
}

func nonNil(issues []v2Issue) []v2Issue {
	if issues == nil {
		return []v2Issue{}
	}
	return issues
}

func writeV2Problem(w http.ResponseWriter, p *v2Problem) {
	log.Printf("v2 ingest: %d %s: %s", p.status, p.code, p.detail)
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":   "about:blank",
		"title":  http.StatusText(p.status),
		"status": p.status,
		"code":   p.code,
		"detail": p.detail,
	})
}

// parseV2Batch checks the envelope and every record. Envelope problems reject
// the request; record problems are recorded on the record.
func parseV2Batch(raw []byte) (*v2Batch, *v2Problem) {
	bad := func(code, format string, args ...any) *v2Problem {
		return &v2Problem{http.StatusBadRequest, code, fmt.Sprintf(format, args...)}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var body map[string]any
	if err := decoder.Decode(&body); err != nil {
		return nil, bad("invalid_json", "the body must be one JSON object")
	}
	if decoder.More() {
		return nil, bad("invalid_json", "the body must be one JSON object")
	}

	version, _ := body["v"].(string)
	if version == "" {
		return nil, bad("invalid_envelope", "v is required")
	}
	if !v2VersionRE.MatchString(version) {
		return nil, bad("unsupported_version", "v must be 2.<minor>")
	}
	client, _ := body["client"].(string)
	if !v2ClientRE.MatchString(client) {
		return nil, bad("invalid_envelope", "client must be 1 to 64 letters, digits, dots, dashes or underscores")
	}
	client = strings.ToUpper(client)
	if strings.HasPrefix(client, "AVSM-") {
		return nil, bad("invalid_envelope", "client names starting with AVSM- are reserved")
	}
	run, _ := body["run"].(string)
	if !v2RunRE.MatchString(run) {
		return nil, bad("invalid_envelope", "run must be a UUID or 32 lowercase hex digits")
	}
	sentAt, ok := v2Time(body["sent_at"])
	if !ok {
		return nil, bad("invalid_envelope", "sent_at must be an RFC 3339 UTC time ending in Z")
	}
	batch := &v2Batch{Client: client, Run: run, SentAt: sentAt}
	if agent, present := body["agent"]; present {
		text, ok := agent.(string)
		if !ok || v2LabelProblem(text) != "" {
			return nil, bad("invalid_envelope", "agent must be 1 to 64 printable characters")
		}
		batch.Agent = text
	}

	records, ok := body["records"].([]any)
	if !ok {
		return nil, bad("invalid_envelope", "records must be a list")
	}
	if len(records) > v2MaxRecords {
		return nil, bad("too_many_records", "at most %d records per batch", v2MaxRecords)
	}
	if rawStatus, present := body["status"]; present {
		status, problem := parseV2Status(rawStatus)
		if problem != "" {
			batch.Warnings = append(batch.Warnings, v2Issue{Code: "status_ignored", Detail: problem})
		}
		batch.Status = status
	}
	if len(records) == 0 && body["status"] == nil {
		return nil, bad("empty_batch", "a batch without records must carry a status")
	}

	var lastSeq int64
	for i, value := range records {
		rec := parseV2Record(i, value)
		if rec.Seq != 0 {
			if rec.Seq <= lastSeq {
				return nil, bad("invalid_envelope", "records must be in increasing seq order (index %d)", i)
			}
			lastSeq = rec.Seq
		}
		batch.Records = append(batch.Records, rec)
	}
	return batch, nil
}

func v2Time(value any) (time.Time, bool) {
	text, ok := value.(string)
	if !ok || !strings.HasSuffix(text, "Z") {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func v2LabelProblem(text string) string {
	if text == "" {
		return "is empty"
	}
	if utf8.RuneCountInString(text) > v2MaxLabel {
		return fmt.Sprintf("is longer than %d characters", v2MaxLabel)
	}
	for _, c := range text {
		if c < 32 || c == 127 {
			return "contains a control character"
		}
	}
	return ""
}

func v2IsID(value any) bool {
	text, ok := value.(string)
	return ok && v2IDRE.MatchString(text)
}

// v2Scalar returns a string, float64 or bool value, or ok=false.
func v2Scalar(value any) (any, bool) {
	switch v := value.(type) {
	case string:
		return v, v2LabelProblem(v) == ""
	case bool:
		return v, true
	case json.Number:
		f, err := v.Float64()
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, false
		}
		return f, true
	}
	return nil, false
}

func parseV2Record(index int, value any) v2Record {
	rec := v2Record{Index: index}
	reject := func(code, format string, args ...any) v2Record {
		issue := v2Issue{Index: intPtr(index), Code: code, Detail: fmt.Sprintf(format, args...)}
		if rec.Seq != 0 {
			issue.Seq = int64Ptr(rec.Seq)
		}
		rec.Reject = &issue
		return rec
	}
	object, ok := value.(map[string]any)
	if !ok {
		return reject("invalid_type", "a record must be an object")
	}
	rec.Raw = object
	seqNumber, ok := object["seq"].(json.Number)
	if !ok {
		return reject("missing_field", "seq is required")
	}
	seq, err := seqNumber.Int64()
	if err != nil || seq < 1 || seq > v2MaxSeq {
		return reject("invalid_value", "seq must be a whole number from 1 to 2^53-1")
	}
	rec.Seq = seq
	at, ok := v2Time(object["at"])
	if !ok {
		if object["at"] == nil {
			return reject("missing_field", "at is required")
		}
		return reject("invalid_time", "at must be an RFC 3339 UTC time ending in Z")
	}
	rec.At = at
	rec.Type, _ = object["type"].(string)

	switch rec.Type {
	case "manifest":
		return parseV2Manifest(rec, object, reject)
	case "state", "event", "measure":
	case "":
		return reject("missing_field", "type is required")
	default:
		return reject("invalid_value", "type must be manifest, state, event or measure")
	}

	subject, present := object["subject"]
	if !present {
		return reject("missing_field", "subject is required")
	}
	if !v2IsID(subject) {
		return reject("invalid_id", "subject must be an ID")
	}
	rec.Subject = subject.(string)

	switch rec.Type {
	case "state":
		return parseV2State(rec, object, reject)
	case "event":
		name, _ := object["event"].(string)
		if name == "" {
			return reject("missing_field", "event is required")
		}
		if !v2Events[name] && !v2XIDRE.MatchString(name) {
			return reject("unknown_event", "event %q is not standard and has no x- prefix", name)
		}
		rec.Key = name
		if v, present := object["value"]; present {
			if !strings.HasPrefix(name, "x-") {
				return reject("invalid_value", "only x- events carry a value")
			}
			scalar, ok := v2Scalar(v)
			if !ok {
				return reject("invalid_value", "value must be text of 1 to 64 characters, a number or a boolean")
			}
			rec.Value = scalar
		}
		if v2Events[name] && rec.Subject == "room" {
			return reject("subject_not_allowed", "%s applies to controls, not the room", name)
		}
	case "measure":
		name, _ := object["name"].(string)
		if name == "" {
			return reject("missing_field", "name is required")
		}
		if !v2Measures[name] && !v2XIDRE.MatchString(name) {
			return reject("unknown_measure", "measure %q is not standard and has no x- prefix", name)
		}
		rec.Key = name
		number, ok := object["value"].(json.Number)
		f, err := number.Float64()
		if !ok || err != nil || math.IsInf(f, 0) {
			return reject("invalid_value", "value must be a number")
		}
		rec.Value = f
		if rec.Subject == "room" {
			return reject("subject_not_allowed", "measures apply to declared subjects, not the room")
		}
	}
	return rec
}

func parseV2State(rec v2Record, object map[string]any, reject func(string, string, ...any) v2Record) v2Record {
	attr, _ := object["attr"].(string)
	if attr == "" {
		return reject("missing_field", "attr is required")
	}
	if _, standard := v2AttrKinds[attr]; (!standard || v2Events[attr]) && !v2XIDRE.MatchString(attr) {
		return reject("unknown_attribute", "attribute %q is not standard and has no x- prefix", attr)
	}
	rec.Key = attr
	value, present := object["value"]
	if !present {
		return reject("missing_field", "value is required")
	}
	text, isText := value.(string)
	boolean, isBool := value.(bool)
	number, isNumber := value.(json.Number)
	oneOf := func(options ...string) bool {
		return isText && set(options...)[text]
	}
	switch attr {
	case "power":
		if !oneOf("off", "warming", "on", "cooling") {
			return reject("invalid_value", "power must be off, warming, on or cooling")
		}
		rec.Value = text
	case "comms":
		if !oneOf("online", "offline") {
			return reject("invalid_value", "comms must be online or offline")
		}
		rec.Value = text
	case "occupancy":
		if !oneOf("occupied", "vacant") {
			return reject("invalid_value", "occupancy must be occupied or vacant")
		}
		rec.Value = text
	case "source", "page":
		if !v2IsID(value) {
			return reject("invalid_value", "%s must be an ID", attr)
		}
		rec.Value = text
	case "mute", "sharing":
		if !isBool {
			return reject("invalid_value", "%s must be true or false", attr)
		}
		rec.Value = boolean
	case "level":
		f, err := number.Float64()
		if !isNumber || err != nil || f < 0 || f > 100 {
			return reject("invalid_value", "level must be a number from 0 to 100")
		}
		rec.Value = f
	case "fault":
		if !isText || v2LabelProblem(text) != "" {
			return reject("invalid_value", "fault must be none or a code of 1 to 64 characters")
		}
		rec.Value = text
	default: // x- attribute
		scalar, ok := v2Scalar(value)
		if !ok {
			return reject("invalid_value", "value must be text of 1 to 64 characters, a number or a boolean")
		}
		rec.Value = scalar
	}
	if db, present := object["db"]; present {
		number, ok := db.(json.Number)
		f, err := number.Float64()
		if attr != "level" || !ok || err != nil {
			return reject("invalid_value", "db is a number and only allowed with level")
		}
		rec.DB = &f
	}
	if cause, present := object["cause"]; present {
		text, _ := cause.(string)
		if !v2Causes[text] {
			return reject("unknown_cause", "cause must be user, schedule, inactivity, remote, restore, program or device")
		}
		rec.Cause = text
	}
	if via, present := object["via"]; present {
		if !v2IsID(via) {
			return reject("invalid_id", "via must be an ID")
		}
		rec.Via = via.(string)
	}
	if kinds, standard := v2AttrKinds[attr]; standard && rec.Subject == "room" && !kinds["room"] {
		return reject("subject_not_allowed", "%s does not apply to the room", attr)
	}
	return rec
}

func parseV2Manifest(rec v2Record, object map[string]any, reject func(string, string, ...any) v2Record) v2Record {
	if size, err := encodedSize(object); err != nil || size > v2MaxManifestBytes {
		return reject("manifest_too_large", "a manifest must be at most 32 KB of JSON")
	}
	if partial, present := object["partial"]; present {
		b, ok := partial.(bool)
		if !ok {
			return reject("invalid_type", "partial must be true or false")
		}
		rec.Partial = b
	}
	labels := func(field string, required []string, optional []string) (map[string]string, string) {
		raw, present := object[field]
		if !present {
			if rec.Partial {
				return nil, ""
			}
			return nil, field + " is required"
		}
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, field + " must be an object"
		}
		out := map[string]string{}
		for _, key := range append(append([]string{}, required...), optional...) {
			v, present := m[key]
			if !present {
				continue
			}
			text, _ := v.(string)
			if problem := v2LabelProblem(text); problem != "" {
				return nil, field + "." + key + " " + problem
			}
			out[key] = text
		}
		for _, key := range required {
			if out[key] == "" {
				return nil, field + "." + key + " is required"
			}
		}
		return out, ""
	}
	var problem string
	if rec.Program, problem = labels("program", []string{"name"}, []string{"version", "config"}); problem != "" {
		return reject("missing_field", "%s", problem)
	}
	if rec.Room, problem = labels("room", []string{"label"}, []string{"building"}); problem != "" {
		return reject("missing_field", "%s", problem)
	}

	list, ok := object["subjects"].([]any)
	if !ok {
		return reject("missing_field", "subjects must be a list")
	}
	if len(list) > v2MaxSubjects {
		return reject("manifest_too_large", "at most %d subjects", v2MaxSubjects)
	}
	seen := map[string]bool{}
	mains := 0
	for i, item := range list {
		subject, problem := parseV2Subject(item)
		if problem != "" {
			return reject("invalid_value", "subjects[%d]: %s", i, problem)
		}
		if seen[subject.ID] {
			return reject("invalid_value", "subjects[%d]: ID %s appears twice", i, subject.ID)
		}
		seen[subject.ID] = true
		if subject.Extra["main"] == true {
			mains++
		}
		rec.Subjects = append(rec.Subjects, subject)
	}
	if mains > 1 {
		return reject("invalid_value", "at most one output can be main")
	}
	return rec
}

func parseV2Subject(item any) (v2Subject, string) {
	m, ok := item.(map[string]any)
	if !ok {
		return v2Subject{}, "must be an object"
	}
	id, _ := m["id"].(string)
	if !v2IDRE.MatchString(id) || id == "room" {
		return v2Subject{}, "id must be an ID other than room"
	}
	kind, _ := m["kind"].(string)
	if !v2Kinds[kind] {
		return v2Subject{}, "kind must be device, output, source, audio, panel, control or sensor"
	}
	label, _ := m["label"].(string)
	if problem := v2LabelProblem(label); problem != "" {
		return v2Subject{}, "label " + problem
	}
	s := v2Subject{ID: id, Kind: kind, Label: label, Extra: map[string]any{}}

	typed := func(allowed map[string]bool) string {
		t, _ := m["type"].(string)
		if !allowed[t] && !v2XIDRE.MatchString(t) {
			return "type is missing or not a known type"
		}
		s.Extra["type"] = t
		return ""
	}
	optionalLabel := func(key string) string {
		if v, present := m[key]; present {
			text, _ := v.(string)
			if problem := v2LabelProblem(text); problem != "" {
				return key + " " + problem
			}
			s.Extra[key] = text
		}
		return ""
	}
	optionalID := func(key string) string {
		if v, present := m[key]; present {
			if !v2IsID(v) {
				return key + " must be an ID"
			}
			s.Extra[key] = v
		}
		return ""
	}
	var problem string
	switch kind {
	case "device":
		if problem = typed(v2DeviceTypes); problem == "" {
			if problem = optionalLabel("make"); problem == "" {
				problem = optionalLabel("model")
			}
		}
		if v, present := m["rated_hours"]; present && problem == "" {
			n, ok := v.(json.Number)
			f, err := n.Float64()
			if !ok || err != nil || f <= 0 {
				problem = "rated_hours must be a positive number"
			} else {
				s.Extra["rated_hours"] = f
			}
		}
	case "source":
		problem = typed(v2SourceTypes)
	case "sensor":
		problem = typed(set("occupancy"))
	case "output":
		if v, present := m["main"]; present {
			b, ok := v.(bool)
			if !ok {
				problem = "main must be true or false"
			} else {
				s.Extra["main"] = b
			}
		}
		if problem == "" {
			problem = optionalID("device")
		}
	case "control":
		if problem = optionalID("panel"); problem == "" {
			if v, present := m["role"]; present {
				role, _ := v.(string)
				if !v2Roles[role] {
					problem = "role must be help, navigation or repeat"
				} else {
					s.Extra["role"] = role
				}
			}
		}
	}
	return s, problem
}

// parseV2Status returns the snapshot, or a reason it is ignored.
func parseV2Status(raw any) (*v2Status, string) {
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, "status must be an object"
	}
	if size, err := encodedSize(object); err != nil || size > v2MaxStatusBytes {
		return nil, "status must be at most 8 KB of JSON"
	}
	count := func(key string, min, max int64) (int64, bool) {
		n, ok := object[key].(json.Number)
		v, err := n.Int64()
		return v, ok && err == nil && v >= min && v <= max
	}
	interval, ok := count("interval_s", v2MinStatusInterval, v2MaxStatusInterval)
	if !ok {
		return nil, "status.interval_s must be a whole number from 10 to 3600"
	}
	dropped, ok := count("dropped", 0, v2MaxSeq)
	if !ok {
		return nil, "status.dropped must be a whole number of at least 0"
	}
	status := &v2Status{IntervalS: int(interval), Dropped: dropped, States: map[string]map[string]any{}}
	if _, present := object["queued"]; present {
		queued, ok := count("queued", 0, v2MaxSeq)
		if !ok {
			return nil, "status.queued must be a whole number of at least 0"
		}
		status.Queued = &queued
	}
	states, ok := object["states"].(map[string]any)
	if !ok {
		return nil, "status.states must be an object"
	}
	for subject, attrs := range states {
		if !v2IDRE.MatchString(subject) {
			return nil, fmt.Sprintf("status.states key %q is not an ID", subject)
		}
		m, ok := attrs.(map[string]any)
		if !ok {
			return nil, fmt.Sprintf("status.states.%s must be an object", subject)
		}
		out := map[string]any{}
		for attr, value := range m {
			if _, standard := v2AttrKinds[attr]; (!standard || v2Events[attr]) && !v2XIDRE.MatchString(attr) {
				return nil, fmt.Sprintf("status.states.%s.%s is not an attribute", subject, attr)
			}
			scalar, ok := v2Scalar(value)
			if !ok {
				return nil, fmt.Sprintf("status.states.%s.%s must be text, a number or a boolean", subject, attr)
			}
			out[attr] = scalar
		}
		status.States[subject] = out
	}
	return status, ""
}

func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }
