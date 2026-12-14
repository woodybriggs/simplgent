package main

import (
	"slices"
	"strings"
	"testing"
	"time"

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
	rows := buildThreadRows(threads, nil, rootB, titles, nil)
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
	for _, r := range buildThreadRows(threads, nil, rootB, nil, nil) {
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
// thread (· current suffix), attached is the streamed turn's thread
// (· live suffix when it differs from current). Running rows spin, idle
// rows dim, depth indents, and an empty agent reads as "main".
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

	// attached == current: the viewed row reads · current, never · live.
	marks.attached = marks.current
	lines = buildThreadTreeLines(rows, marks, 1, 40)
	if strings.Contains(lines[0], "· live") {
		t.Errorf("current row must not be live-marked: %q", lines[0])
	}
	if !strings.Contains(lines[0], "· current") {
		t.Errorf("current row must read · current: %q", lines[0])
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

// The marker vocabulary, pinned at a glance: running rows spin, idle live
// rows carry a filled dot, dormant (store-only) rows a hollow one, the
// viewed row reads "· current", and an attached row that is not the
// viewed one reads "· live".
func TestBuildThreadTreeLinesMarkers(t *testing.T) {
	rows := []threadRow{
		{ID: "run-1", Agent: "main", Running: true},
		{ID: "idle-1", Agent: "main"},
		{ID: "dorm-1", Agent: "main", Dormant: true},
		{ID: "view-1", Agent: "main"},
	}
	marks := threadTreeMarks{current: "view-1", attached: "idle-1"}
	lines := buildThreadTreeLines(rows, marks, 0, 40)
	if len(lines) != len(rows) {
		t.Fatalf("want %d lines, got %q", len(rows), joinLines(lines))
	}
	if !strings.Contains(lines[0], spinnerFrames[0]) {
		t.Errorf("running row must spin: %q", lines[0])
	}
	if !strings.Contains(lines[1], "•") || strings.Contains(lines[1], "○") {
		t.Errorf("idle live row must carry the filled dot: %q", lines[1])
	}
	if !strings.Contains(lines[2], "○") || strings.Contains(lines[2], "•") {
		t.Errorf("dormant row must carry the hollow marker: %q", lines[2])
	}
	if !strings.Contains(lines[3], "· current") || strings.Contains(lines[3], "· live") {
		t.Errorf("viewed row must read · current, not · live: %q", lines[3])
	}
	if !strings.Contains(lines[1], "· live") {
		t.Errorf("attached non-viewed row must read · live: %q", lines[1])
	}
}

// Row metadata: a persisted row carries a faint suffix — relative update
// time and message count — sized into the name budget so the line still
// fits the panel. A live row with zero Updated has no suffix at all: the
// manager's count is not yet backed by anything the user would date, so
// the row stays bare rather than leaking a dangling separator.
func TestBuildThreadTreeLinesMetadata(t *testing.T) {
	now := time.Now()
	rows := []threadRow{
		{ID: "root-a", Agent: "main", Title: "Dated", Updated: now.Add(-3 * time.Hour), Messages: 12, Depth: 0},
		{ID: "root-b", Agent: "main", Title: "Fresh", Updated: now.Add(-2 * time.Minute), Messages: 1, Depth: 0},
		// Zero Updated (live, not yet persisted): no suffix at all, even
		// though the manager already counts its messages.
		{ID: "root-c", Agent: "main", Title: "Undated", Messages: 3, Depth: 0},
		// Zero Updated and zero messages: no suffix whatsoever.
		{ID: "root-d", Agent: "main", Title: "Bare", Depth: 0},
		// Dated but zero messages: the time part only — never "·0".
		{ID: "root-e", Agent: "main", Title: "NoMsgs", Updated: now.Add(-5 * time.Hour), Depth: 0},
	}
	lines := buildThreadTreeLines(rows, threadTreeMarks{}, 0, 48)
	if len(lines) != len(rows) {
		t.Fatalf("want %d lines, got %d: %q", len(rows), len(lines), joinLines(lines))
	}

	for _, tc := range []struct{ line, want string }{
		{lines[0], "· 3h·12"},
		{lines[1], "· 2m·1"}, // a count of one is just the number
	} {
		if !strings.Contains(tc.line, tc.want) {
			t.Errorf("row line missing %q: %q", tc.want, tc.line)
		}
	}
	// Undated rows carry no separator at all — no dangling "·".
	for _, i := range []int{2, 3} {
		if strings.Contains(lines[i], "·") {
			t.Errorf("undated row must carry no suffix: %q", lines[i])
		}
	}
	// Zero messages drops only the count part: the row still dates itself.
	if !strings.Contains(lines[4], " · 5h") || strings.Contains(lines[4], "·0") {
		t.Errorf("dated row with no messages must read time-only: %q", lines[4])
	}
	// The suffix reads as metadata, not title: the dated row still shows
	// its title first.
	if !strings.Contains(lines[0], "Dated") {
		t.Errorf("metadata must not displace the title: %q", lines[0])
	}

	// Width budget: every line — suffix included — fits the panel width
	// for both a narrow and a wide panel, with and without long titles.
	for _, w := range []int{24, 40, 64} {
		for i, line := range buildThreadTreeLines(rows, threadTreeMarks{}, 0, w) {
			if got := ansiWidth(line); got > w {
				t.Errorf("width %d: row %d is %d cells: %q", w, i, got, line)
			}
		}
		long := []threadRow{{ID: "root-long", Agent: "main",
			Title:   strings.Repeat("verylongtitle ", 20),
			Updated: now.Add(-time.Hour), Messages: 42}}
		line := buildThreadTreeLines(long, threadTreeMarks{}, 0, w)[0]
		if got := ansiWidth(line); got > w {
			t.Errorf("width %d: overlong titled row is %d cells: %q", w, got, line)
		}
	}
}

// Regression: the metadata suffix must actually render at the runtime
// sidebar width. The pre-fix format (" · 3h ago · 12 msgs", 17–19 cells)
// always exceeded the ≤9-cell decorations budget at innerW=24 and was
// dropped by the overflow guard, so no real TUI row ever showed metadata.
// The title keeps its ≥4-cell floor: it truncates into the 5 cells the
// suffix leaves instead of colliding with it.
func TestBuildThreadTreeLinesMetadataRendersAtRuntimeWidth(t *testing.T) {
	now := time.Now()
	// Typical runtime width: leftW = min(max(width·20%, 24), 34), then
	// innerW = leftW-4 — 24 cells for most terminal widths.
	const innerW = 24
	rows := []threadRow{
		{ID: "root-a", Agent: "main", Title: "Refactor the sidebar layout",
			Updated: now.Add(-3 * time.Hour), Messages: 12, Depth: 0},
	}
	line := buildThreadTreeLines(rows, threadTreeMarks{}, 0, innerW)[0]
	if !strings.Contains(line, " · 3h·12") {
		t.Errorf("metadata must render at innerW=24 (the old format never did): %q", line)
	}
	// fixed overhead 11 + meta 8 leaves 5 name cells → wrapOneLine's
	// 4 chars plus the ellipsis.
	if !strings.Contains(line, "Refa…") {
		t.Errorf("title must keep ≥4 cells after the suffix: %q", line)
	}
	if w := ansiWidth(line); w > innerW {
		t.Errorf("row is %d cells, exceeds innerW %d: %q", w, innerW, line)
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
	rows := buildThreadRows(threads, nil, rootB, nil, hidden)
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

// The sidebar unions the persisted listing with the live ThreadManager:
// a store-only thread renders as a dormant row (never running, title
// with the persisted title winning over any stale titles-map entry),
// roots order by Updated desc with the viewed root leading, and a live
// thread not yet on disk still appears (zero Updated, so it sorts after
// every persisted root).
func TestBuildThreadRowsStoredUnion(t *testing.T) {
	base := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	const (
		liveRoot = "live-root" // viewed: leads despite being older
		diskNew  = "disk-new"  // most recent persisted root
		diskMid  = "disk-mid"
		fresh    = "fresh-live" // tracked but not persisted yet
	)
	threads := []*simplgent.ManagedThread{
		{ID: liveRoot, Agent: "main"},
		{ID: fresh, Agent: "worker"},
	}
	stored := []simplgent.ThreadInfo{
		{ID: diskNew, Title: "Newest on disk", Messages: 12, Updated: base.Add(3 * time.Hour)},
		{ID: diskMid, Title: "Middle on disk", Messages: 7, Updated: base.Add(2 * time.Hour)},
		{ID: liveRoot, Title: "Stale store title", Messages: 4, Updated: base.Add(time.Hour)},
	}
	titles := map[string]string{
		liveRoot: "The live one",    // live row: the map wins
		diskNew:  "Stale map title", // dormant row: never emitted an event, store wins
	}

	rows := buildThreadRows(threads, stored, liveRoot, titles, nil)
	want := []threadRow{
		{ID: liveRoot, Agent: "main", Title: "The live one", Depth: 0,
			Updated: base.Add(time.Hour), Messages: 4},
		{ID: diskNew, Title: "Newest on disk", Depth: 0, Dormant: true,
			Updated: base.Add(3 * time.Hour), Messages: 12},
		{ID: diskMid, Title: "Middle on disk", Depth: 0, Dormant: true,
			Updated: base.Add(2 * time.Hour), Messages: 7},
		{ID: fresh, Agent: "worker", Depth: 0}, // zero Updated → last
	}
	if len(rows) != len(want) {
		t.Fatalf("want %d rows, got %+v", len(want), rows)
	}
	for i, w := range want {
		if rows[i] != w {
			t.Errorf("row %d: want %+v, got %+v", i, w, rows[i])
		}
	}

	// Without a viewed root the persisted order stands: most recent first,
	// live-only row last; live rows still prefer the titles map, dormant
	// rows the persisted title.
	rows = buildThreadRows(threads, stored, "", titles, nil)
	got := make([]string, 0, len(rows))
	titlesByID := make(map[string]string, len(rows))
	for _, r := range rows {
		got = append(got, r.ID)
		titlesByID[r.ID] = r.Title
	}
	if want := []string{diskNew, diskMid, liveRoot, fresh}; !slices.Equal(got, want) {
		t.Errorf("recency order: want %v, got %v", want, got)
	}
	if titlesByID[liveRoot] != "The live one" {
		t.Errorf("live row: titles map must win, got %q", titlesByID[liveRoot])
	}
	if titlesByID[diskNew] != "Newest on disk" {
		t.Errorf("dormant row: persisted title must win over the map, got %q", titlesByID[diskNew])
	}
}

// The hidden set applies to the merged list: a persisted-only thread is
// dropped like a live one, its (live) children fall back to root level,
// and the viewed root stays visible even when hidden and store-only.
func TestBuildThreadRowsStoredHidden(t *testing.T) {
	const (
		liveRoot  = "live-root"
		diskHide  = "disk-hidden"
		diskRoot  = "disk-root"
		childHide = "disk-hidden.k1" // child of a hidden store-only root
	)
	threads := []*simplgent.ManagedThread{
		{ID: liveRoot, Agent: "main"},
		{ID: childHide, Agent: "scout", ParentID: diskHide},
	}
	stored := []simplgent.ThreadInfo{
		{ID: diskHide, Title: "Gone", Updated: time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)},
		{ID: diskRoot, Title: "Still here", Updated: time.Date(2024, 6, 1, 13, 0, 0, 0, time.UTC)},
	}
	hidden := map[string]bool{diskHide: true}

	rows := buildThreadRows(threads, stored, liveRoot, nil, hidden)
	want := []threadRow{
		{ID: liveRoot, Agent: "main", Depth: 0},
		{ID: diskRoot, Title: "Still here", Depth: 0, Dormant: true,
			Updated: time.Date(2024, 6, 1, 13, 0, 0, 0, time.UTC)},
		{ID: childHide, Agent: "scout", Depth: 0}, // hidden parent → root-level
	}
	if len(rows) != len(want) {
		t.Fatalf("want %d rows, got %+v", len(want), rows)
	}
	for i, w := range want {
		if rows[i] != w {
			t.Errorf("row %d: want %+v, got %+v", i, w, rows[i])
		}
	}

	// The viewed root is never dropped, even when it exists only in the
	// persisted listing and the hidden set names it.
	rows = buildThreadRows(nil, stored, diskHide, nil, map[string]bool{diskHide: true, diskRoot: true})
	if len(rows) != 1 || rows[0].ID != diskHide || !rows[0].Dormant {
		t.Errorf("viewed store-only root: want the single dormant row, got %+v", rows)
	}
}
