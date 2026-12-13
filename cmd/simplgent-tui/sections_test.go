package main

import (
	"strings"
	"testing"
	"time"

	"simplgent"
	"simplgent/internal/store"
)

// joinLines flattens rendered panel lines for substring checks. Byte 10 is
// the newline, written directly so the test source carries no escape that
// could be mangled on write.
func joinLines(lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l)
		b.WriteByte(10)
	}
	return b.String()
}

func TestParseSidebarSnapshot(t *testing.T) {
	// Malformed payloads must error so callers keep the last good state.
	if _, err := parseSidebarSnapshot(`{bad json`); err == nil {
		t.Fatal("malformed snapshot must error so callers keep last good state")
	}
	// "" is the empty sidebar: parses to empty state, not an error.
	snap, err := parseSidebarSnapshot("")
	if err != nil || len(snap.Sections) != 0 {
		t.Fatalf("empty payload: snap=%+v err=%v", snap, err)
	}
	// A legacy "delegates" array in the payload is ignored: thread rows
	// come from the store (buildThreadRows), not from the snapshot.
	snap, err = parseSidebarSnapshot(`{"sections":[{"tool":"plan","markdown":"## Ship"}],` +
		`"delegates":[{"id":"t.1","agent":"worker","status":"running"}]}`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(snap.Sections) != 1 || snap.Sections[0].Tool != "plan" || snap.Sections[0].Markdown != "## Ship" {
		t.Fatalf("bad sections: %+v", snap.Sections)
	}
}

func TestBuildSidebarLines(t *testing.T) {
	// Empty snapshot renders the empty state, not a blank panel.
	joined := joinLines(buildSidebarLines(sidebarSnapshot{}, 40))
	if !strings.Contains(joined, "sidebar is empty") {
		t.Fatalf("empty state missing: %q", joined)
	}

	// A section renders its tool header and its markdown body.
	snap := sidebarSnapshot{Sections: []sidebarSection{{Tool: "plan", Markdown: "hello world"}}}
	joined = joinLines(buildSidebarLines(snap, 40))
	for _, want := range []string{"plan", "hello"} {
		if !strings.Contains(joined, want) {
			t.Errorf("sidebar missing %q: %s", want, joined)
		}
	}

	// Two sections render two headers, separated by a blank line so the
	// panel reads as a list of blocks rather than one run-on document.
	snap = sidebarSnapshot{Sections: []sidebarSection{
		{Tool: "plan", Markdown: "first"},
		{Tool: "grep", Markdown: "second"},
	}}
	joined = joinLines(buildSidebarLines(snap, 40))
	if got := strings.Count(joined, "▸ "); got != 2 {
		t.Errorf("want 2 section headers, got %d: %s", got, joined)
	}
	// Byte 10 twice is a blank line: no escape in source (see joinLines).
	if !strings.Contains(joined, string([]byte{10, 10})) {
		t.Errorf("sections not separated by a blank line: %s", joined)
	}
}

// The ctrl+R picker enumerates ALL root threads from the store — main and
// summoned alike — never only children of the current root. A summoned
// root is a fresh UUID (no dot) whose task is persisted as its first
// message, so it must survive both of the store's filters: no "." in the
// ID, at least one message. (openPicker → System.ListThreads →
// Store.ListThreads; System.ListThreads is a passthrough.)
func TestPickerEnumeratesSummonedRoots(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	const (
		mainRoot = "11111111-2222-4333-8444-555555555555"
		summoned = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
		child    = mainRoot + ".child01"
	)
	appendMsg := func(id, text string) {
		t.Helper()
		if err := st.Append(id, store.StoredMessage{Role: "user", Content: store.PartsFromUser(text)}); err != nil {
			t.Fatalf("append to %s: %v", id, err)
		}
	}
	appendMsg(mainRoot, "main conversation")
	appendMsg(summoned, "summoned helper task")
	appendMsg(child, "delegated work")

	threads, err := st.ListThreads()
	if err != nil {
		t.Fatalf("ListThreads: %v", err)
	}
	got := make(map[string]bool, len(threads))
	for _, th := range threads {
		got[th.ID] = true
	}
	if !got[mainRoot] {
		t.Errorf("main root missing from picker enumeration: %+v", threads)
	}
	if !got[summoned] {
		t.Errorf("summoned peer root missing from picker enumeration: %+v", threads)
	}
	if got[child] {
		t.Errorf("child thread must not be listed: %+v", threads)
	}
}

// A summoned root listed by the picker renders like any other root:
// title plus ID prefix, so the user can recognize it.
func TestRenderPickerShowsSummonedRoot(t *testing.T) {
	m := &model{threadList: []simplgent.ThreadInfo{{
		ID:       "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
		Title:    "summoned helper task",
		Messages: 3,
		Updated:  time.Now(),
	}}}
	out := m.renderPicker(40, 12)
	if !strings.Contains(out, "summoned helper task") || !strings.Contains(out, "aaaaaaaa") {
		t.Fatalf("summoned root missing from picker render: %q", out)
	}
}
