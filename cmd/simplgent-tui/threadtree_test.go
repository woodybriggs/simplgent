package main

import (
	"strings"
	"testing"

	"simplgent"
)

// --- Left THREADS sidebar: thread tree tests ---
//
// threadtree.go is pure (rows in, lines out), so these tests run without
// a live TUI. joinLines comes from sections_test.go — same package.

func TestShareStatus(t *testing.T) {
	threads := []*simplgent.ManagedThread{
		nil, // a nil entry must not panic
		{ID: "a", Status: simplgent.StatusRunning},
		{ID: "b", Status: simplgent.StatusStopped},
		{ID: "c", Status: simplgent.StatusRunning},
	}
	got := shareStatus(threads)
	if !got["a"] || !got["c"] {
		t.Errorf("running threads missing from set: %+v", got)
	}
	if got["b"] {
		t.Errorf("stopped thread must not be running: %+v", got)
	}
}

// The tree orders roots by ID with the viewed root leading, nests children
// under their parent one level per hop, keeps orphans visible at root
// level, and keeps the first entry on a duplicate ID.
func TestBuildThreadRows(t *testing.T) {
	const (
		rootB  = "root-b"
		rootA  = "root-a"
		kid1   = "root-a.k1"
		kid2   = "root-a.k2"
		orphan = "orphan.1"
	)
	threads := []*simplgent.ManagedThread{
		{ID: rootA, Agent: "worker"},
		{ID: rootB, Agent: "main"},
		{ID: kid1, Agent: "scout", ParentID: rootA},
		{ID: kid2, Agent: "reviewer", ParentID: rootA},
		// Parent missing from the store: stays visible as a root-level row.
		{ID: orphan, Agent: "lost", ParentID: "gone-root"},
		// Duplicate ID: the first entry wins, so a synthesized row can
		// never mask the store's.
		{ID: rootA, Agent: "impostor"},
		nil,
	}
	titles := map[string]string{
		rootB: "The project", // only roots carry titles; children look up as ""
	}
	rows := buildThreadRows(threads, rootB, titles, nil)
	want := []threadRow{
		{ID: rootB, Agent: "main", Title: "The project", Depth: 0},
		{ID: orphan, Agent: "lost", Depth: 0},
		{ID: rootA, Agent: "worker", Depth: 0},
		{ID: kid1, Agent: "scout", Depth: 1},
		{ID: kid2, Agent: "reviewer", Depth: 1},
	}
	if len(rows) != len(want) {
		t.Fatalf("want %d rows, got %+v", len(want), rows)
	}
	for i, w := range want {
		if rows[i] != w {
			t.Errorf("row %d: want %+v, got %+v", i, w, rows[i])
		}
	}

	// A nil titles map (nothing loaded yet) must not panic and leaves every
	// row untitled.
	for _, r := range buildThreadRows(threads, rootB, nil, nil) {
		if r.Title != "" {
			t.Errorf("nil titles map: row %s unexpectedly titled %q", r.ID, r.Title)
		}
	}
}

func TestBuildThreadTreeLinesEmpty(t *testing.T) {
	joined := joinLines(buildThreadTreeLines(nil, threadTreeMarks{}, 0, 40))
	if !strings.Contains(joined, "no threads yet") {
		t.Fatalf("empty state missing: %q", joined)
	}
}

// Marks: sel is the navigation anchor (▸ prefix), current is the viewed
// thread, attached is the streamed turn's thread (· live suffix when it
// differs from current). Running rows spin, idle rows dim, depth indents,
// and an empty agent reads as "main".
func TestBuildThreadTreeLines(t *testing.T) {
	rows := []threadRow{
		{ID: "root-a", Agent: "main", Title: "Ship the feature", Running: true, Depth: 0},
		{ID: "root-a.k1", Agent: "worker", Running: false, Depth: 1},
		{ID: "root-b", Agent: "", Running: false, Depth: 0},
		// Short IDs must not panic on the 6-char suffix.
		{ID: "ab", Agent: "tiny", Running: false, Depth: 0},
	}
	marks := threadTreeMarks{sel: "root-a.k1", current: "root-a", attached: "root-b"}
	lines := buildThreadTreeLines(rows, marks, 1, 40)
	if len(lines) != len(rows) {
		t.Fatalf("want %d lines, got %d: %q", len(rows), len(lines), joinLines(lines))
	}

	// Running row: the spinner frame for (frame+i) is its dot.
	wantDot := spinnerFrames[(1+0)%len(spinnerFrames)]
	if !strings.Contains(lines[0], wantDot) {
		t.Errorf("running row dot: want frame %q in %q", wantDot, lines[0])
	}
	// Current row: the title is the display name (agent name is only the
	// fallback), ID-suffixed, but not selected and not live.
	for _, want := range []string{"Ship the feature", "root-a"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("current row missing %q: %q", want, lines[0])
		}
	}
	if strings.Contains(lines[0], "main") {
		t.Errorf("titled row must not fall back to the agent name: %q", lines[0])
	}

	// Selected child: ▸ prefix, depth-1 indent, name and ID suffix.
	if !strings.HasPrefix(lines[1], "  ") {
		t.Errorf("depth-1 row must indent: %q", lines[1])
	}
	for _, want := range []string{"▸ ", "worker", "root-a"} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("selected row missing %q: %q", want, lines[1])
		}
	}

	// Attached row: · live suffix because attached differs from current;
	// empty agent reads as "main".
	if !strings.Contains(lines[2], "· live") || !strings.Contains(lines[2], "main") {
		t.Errorf("attached row missing live suffix or default name: %q", lines[2])
	}

	// Exactly one selection marker in the whole panel.
	if got := strings.Count(joinLines(lines), "▸ "); got != 1 {
		t.Errorf("want exactly one selection marker, got %d", got)
	}

	// attached == current means no live suffix on the current row.
	marks.attached = marks.current
	lines = buildThreadTreeLines(rows, marks, 1, 40)
	if strings.Contains(lines[0], "· live") {
		t.Errorf("current row must not be live-marked: %q", lines[0])
	}

	// A long title truncates to fit the panel width on one line: the row
	// must stay a single line and the visible width must not exceed innerW.
	long := []threadRow{{ID: "root-long", Agent: "main", Title: strings.Repeat("verylongtitle ", 20)}}
	got := buildThreadTreeLines(long, threadTreeMarks{}, 0, 40)
	if len(got) != 1 {
		t.Fatalf("titled row must stay one line, got %d: %q", len(got), got)
	}
	if w := ansiWidth(got[0]); w > 40 {
		t.Errorf("row width %d exceeds panel width 40: %q", w, got[0])
	}
	if !strings.Contains(got[0], "…") {
		t.Errorf("overlong title must truncate with an ellipsis: %q", got[0])
	}
}

// ansiWidth counts printable cells, skipping ANSI escape sequences so the
func ansiWidth(s string) int {
	w, inEsc := 0, false
	for _, r := range s {
		switch {
		case inEsc:
			if r == 'm' {
				inEsc = false
			}
		case r == '\x1b':
			inEsc = true
		default:
			w++
		}
	}
	return w
}

// Hidden threads drop out of the rows: a finished delegated child is
// gone, its children fall back to root-level rows, and the viewed root
// stays visible even when hidden.
func TestBuildThreadRowsHidden(t *testing.T) {
	const (
		rootA = "root-a"
		rootB = "root-b"
		kid1  = "root-a.k1"
		kid2  = "root-a.k1.k2"
	)
	threads := []*simplgent.ManagedThread{
		{ID: rootA, Agent: "worker"},
		{ID: rootB, Agent: "main"},
		{ID: kid1, Agent: "scout", ParentID: rootA},
		{ID: kid2, Agent: "deep", ParentID: kid1},
	}
	hidden := map[string]bool{kid1: true, rootB: true}
	rows := buildThreadRows(threads, rootB, nil, hidden)
	want := []threadRow{
		{ID: rootB, Agent: "main", Depth: 0}, // hidden, but it is the viewed root
		{ID: rootA, Agent: "worker", Depth: 0},
		{ID: kid2, Agent: "deep", Depth: 0}, // parent hidden → root-level row
	}
	if len(rows) != len(want) {
		t.Fatalf("want %d rows, got %+v", len(want), rows)
	}
	for i, w := range want {
		if rows[i] != w {
			t.Errorf("row %d: want %+v, got %+v", i, w, rows[i])
		}
	}
}
