package main

import (
	"strings"
	"testing"
)

// full snapshot: plan header, progress count, one glyph row per task.
func TestFormatPlanTable(t *testing.T) {
	raw := `{"plan":{"id":"p1","title":"Ship it","status":"active"},` +
		`"tasks":[` +
		`{"id":"t1","title":"first","status":"done"},` +
		`{"id":"t2","title":"second","status":"in_progress","assignee_thread_id":"root.child"},` +
		`{"id":"t3","title":"live","status":"in_progress"},` +
		`{"id":"t4","title":"waiting","status":"pending"},` +
		`{"id":"t5","title":"broken","status":"failed"},` +
		`{"id":"t6","title":"stuck","status":"blocked"},` +
		`{"id":"t7","title":"dropped","status":"cancelled"}` +
		`]}`

	got, err := formatPlanTable(raw)
	if err != nil {
		t.Fatalf("formatPlanTable: %v", err)
	}
	want := "\n[plan] Ship it (active) 1/7 done\n" +
		"  ✓ first\n" +
		"  ⏸ second\n" +
		"  ▶ live\n" +
		"  · waiting\n" +
		"  ✗ broken\n" +
		"  ⊘ stuck\n" +
		"  ⊘ dropped\n"
	if got != want {
		t.Fatalf("formatPlanTable =\n%q\nwant\n%q", got, want)
	}
}

// empty board (null plan, no tasks) renders nothing — not even a header.
func TestFormatPlanTableEmpty(t *testing.T) {
	got, err := formatPlanTable(`{"plan":null,"tasks":[]}`)
	if err != nil {
		t.Fatalf("formatPlanTable: %v", err)
	}
	if got != "" {
		t.Fatalf("expected empty output, got %q", got)
	}
}

// a null plan with tasks still renders the progress line and rows.
func TestFormatPlanTableTasksOnly(t *testing.T) {
	got, err := formatPlanTable(`{"plan":null,"tasks":[{"id":"t1","title":"only","status":"pending"}]}`)
	if err != nil {
		t.Fatalf("formatPlanTable: %v", err)
	}
	want := "\n[plan] 0/1 done\n  · only\n"
	if got != want {
		t.Fatalf("formatPlanTable = %q, want %q", got, want)
	}
}

// malformed payloads surface as errors so the CLI can report them.
func TestFormatPlanTableMalformed(t *testing.T) {
	if _, err := formatPlanTable(`{not json`); err == nil {
		t.Fatal("expected error for malformed snapshot")
	}
}

// unknown statuses fall back to the pending glyph rather than panicking.
func TestTaskGlyphUnknown(t *testing.T) {
	if g := taskGlyph("weird", ""); g != "·" {
		t.Fatalf("unknown status glyph = %q, want ·", g)
	}
}

// a null plan must not leak a formatting artifact into the header.
func TestFormatPlanTableNilPlanNoTitle(t *testing.T) {
	got, err := formatPlanTable(`{"plan":null,"tasks":[]}`)
	if err != nil || got != "" {
		t.Fatalf("got %q, err %v; want empty", got, err)
	}
	if strings.Contains(got, "%!") {
		t.Fatal("formatting artifact in output")
	}
}
