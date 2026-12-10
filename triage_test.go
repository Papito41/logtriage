package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseLevel(t *testing.T) {
	cases := map[string]Level{
		"error": LevelError, "ERR": LevelError, "Warning": LevelWarn,
		"info": LevelInfo, "debug": LevelDebug, "panic": LevelFatal, "nope": LevelUnknown,
	}
	for in, want := range cases {
		if got := parseLevel(in); got != want {
			t.Errorf("parseLevel(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestParseLineText(t *testing.T) {
	e := ParseLine("2026-03-01 10:15:30 [ERROR] payment failed for order 991")
	if e.Level != LevelError {
		t.Errorf("level = %v, want ERROR", e.Level)
	}
	if e.Message != "payment failed for order 991" {
		t.Errorf("message = %q", e.Message)
	}
	want := time.Date(2026, 3, 1, 10, 15, 30, 0, time.UTC)
	if !e.Time.Equal(want) {
		t.Errorf("time = %v, want %v", e.Time, want)
	}
}

func TestParseLineWarningIsNotWarn(t *testing.T) {
	e := ParseLine("2026-03-01T10:15:30Z WARNING disk almost full")
	if e.Level != LevelWarn || e.Message != "disk almost full" {
		t.Errorf("got %v %q", e.Level, e.Message)
	}
}

func TestParseLineLogfmt(t *testing.T) {
	e := ParseLine(`time=2026-03-01T10:15:30Z level=error msg="db timeout" service=api`)
	if e.Level != LevelError {
		t.Errorf("level = %v, want ERROR", e.Level)
	}
	if e.Time.IsZero() {
		t.Error("expected a timestamp")
	}
	if e.Message != "db timeout" {
		t.Errorf("message = %q, want %q", e.Message, "db timeout")
	}
}

func TestNormalizeUnitsAndPercent(t *testing.T) {
	if a, b := Normalize("cannot allocate 512MB"), Normalize("cannot allocate 2GB"); a != b || a != "cannot allocate <n>" {
		t.Errorf("sizes: %q vs %q", a, b)
	}
	if got := Normalize("cache miss rate 42%"); got != "cache miss rate <n>" {
		t.Errorf("percent: %q", got)
	}
}

func TestParseLineJSON(t *testing.T) {
	e := ParseLine(`{"level":"error","time":"2026-03-01T10:15:30Z","msg":"request failed","error":"connection refused"}`)
	if e.Level != LevelError {
		t.Errorf("level = %v, want ERROR", e.Level)
	}
	if e.Message != "request failed: connection refused" {
		t.Errorf("message = %q", e.Message)
	}
	if e.Time.IsZero() {
		t.Error("expected a timestamp")
	}
}

func TestParseLineJSONUnixTS(t *testing.T) {
	e := ParseLine(`{"level":"warn","ts":1767225600.5,"msg":"slow query"}`)
	if e.Time.Unix() != 1767225600 {
		t.Errorf("time = %v", e.Time)
	}
}

func TestNormalizeGroupsSimilarMessages(t *testing.T) {
	pairs := [][2]string{
		{"user 42 not found", "user 9001 not found"},
		{"timeout after 250ms calling 10.0.0.1:5432", "timeout after 3000ms calling 10.0.0.7:5432"},
		{"order 3f2b1c9a-1111-2222-3333-444455556666 failed", "order 0a0b0c0d-aaaa-bbbb-cccc-ddddeeeeffff failed"},
		{`invalid email "bob@example.com"`, `invalid email "amy@test.org"`},
		{"trace 4bf92f3577b34da6 dropped", "trace 00f067aa0ba902b7 dropped"},
		{"GET https://api.example.com/v1/users/5 returned 502", "GET https://api.example.com/v1/users/77 returned 502"},
	}
	for _, p := range pairs {
		a, b := Normalize(p[0]), Normalize(p[1])
		if a != b {
			t.Errorf("expected same pattern:\n  %q -> %q\n  %q -> %q", p[0], a, p[1], b)
		}
	}
}

func TestNormalizeKeepsWords(t *testing.T) {
	if got := Normalize("database connection refused"); got != "database connection refused" {
		t.Errorf("got %q", got)
	}
}

const sampleLog = `2026-03-01 10:00:00 INFO server started on port 8080
2026-03-01 10:00:05 ERROR user 12 not found
2026-03-01 10:00:07 ERROR user 99 not found
2026-03-01 10:01:00 WARN slow query took 1200ms
{"level":"error","time":"2026-03-01T10:02:00Z","msg":"user 7 not found"}
2026-03-01 10:03:00 FATAL out of memory
    at some.stack.Frame(line 12)
`

func TestAnalyzerGroupsAndRanks(t *testing.T) {
	a := NewAnalyzer(LevelWarn)
	if err := a.AddReader(strings.NewReader(sampleLog)); err != nil {
		t.Fatal(err)
	}
	r := a.Report()

	if r.Lines != 7 {
		t.Errorf("lines = %d, want 7", r.Lines)
	}
	if r.ByLevel[LevelError] != 3 || r.ByLevel[LevelInfo] != 1 || r.ByLevel[LevelUnknown] != 1 {
		t.Errorf("unexpected level counts: %v", r.ByLevel)
	}
	if len(r.Groups) != 3 {
		t.Fatalf("groups = %d, want 3: %+v", len(r.Groups), r.Groups)
	}

	top := r.Groups[0]
	if top.Count != 3 || top.Level != LevelError || top.Pattern != "user <n> not found" {
		t.Errorf("top group = %+v", top)
	}
	if fmtTime(top.First) != "2026-03-01 10:00:05" || fmtTime(top.Last) != "2026-03-01 10:02:00" {
		t.Errorf("first/last = %s / %s", fmtTime(top.First), fmtTime(top.Last))
	}
	// FATAL outranks WARN when counts are equal.
	if r.Groups[1].Level != LevelFatal {
		t.Errorf("second group level = %v, want FATAL", r.Groups[1].Level)
	}
}

func TestRunTriageOutputs(t *testing.T) {
	var text bytes.Buffer
	if err := runTriage(nil, strings.NewReader(sampleLog), &text); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "user <n> not found") {
		t.Errorf("text report missing top pattern:\n%s", text.String())
	}

	var js bytes.Buffer
	if err := runTriage([]string{"-json", "-top", "1"}, strings.NewReader(sampleLog), &js); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Groups []struct {
			Count int `json:"count"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(js.Bytes(), &out); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, js.String())
	}
	if len(out.Groups) != 1 || out.Groups[0].Count != 3 {
		t.Errorf("unexpected JSON groups: %+v", out.Groups)
	}
}

func TestRunTriageRejectsBadLevel(t *testing.T) {
	if err := runTriage([]string{"-min-level", "loud"}, strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Error("expected an error for an unknown level")
	}
}
