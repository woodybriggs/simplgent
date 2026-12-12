package main

import (
	"strings"
	"testing"
)

func TestParseSidebarSnapshot(t *testing.T) {
	// Malformed payloads must error so callers keep the last good state.
	if _, err := parseSidebarSnapshot(`{bad json`); err == nil {
		t.Fatal("malformed snapshot must error so callers keep last good state")
	}
	// "" is the empty sidebar: parses to empty state, not an error.
	snap, err := parseSidebarSnapshot("")
	if err != nil || len(snap.Sections) != 0 || len(snap.Delegates) != 0 {
		t.Fatalf("empty payload: snap=%+v err=%v", snap, err)
	}
	snap, err = parseSidebarSnapshot(`{"sections":[{"tool":"plan","markdown":"## Ship"}],` +
		`"delegates":[{"id":"t.1","agent":"worker","status":"running"}]}`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(snap.Sections) != 1 || snap.Sections[0].Tool != "plan" || snap.Sections[0].Markdown != "## Ship" {
		t.Fatalf("bad sections: %+v", snap.Sections)
	}
	if len(snap.Delegates) != 1 || snap.Delegates[0].ID != "t.1" || snap.Delegates[0].Status != "running" {
		t.Fatalf("bad delegates: %+v", snap.Delegates)
	}
}

func TestBuildSidebarLines(t *testing.T) {
	// Empty snapshot renders the empty state, not a blank panel.
	joined := strings.Join(buildSidebarLines(sidebarSnapshot{}, 40, 0, ""), "\n")
	if !strings.Contains(joined, "sidebar is empty") {
		t.Fatalf("empty state missing: %q", joined)
	}

	// A section renders its tool header, its markdown body, and the
	// running delegates below a separator. selID marks the selected row.
	snap := sidebarSnapshot{
		Sections:  []sidebarSection{{Tool: "plan", Markdown: "hello world"}},
		Delegates: []sidebarDelegate{{ID: "root.abcdef", Agent: "worker", Status: "running"}},
	}
	joined = strings.Join(buildSidebarLines(snap, 40, 0, "root.abcdef"), "\n")
	for _, want := range []string{"plan", "hello", "delegates", "worker", "▸ "} {
		if !strings.Contains(joined, want) {
			t.Errorf("sidebar missing %q:\n%s", want, joined)
		}
	}

	// Finished delegates are dropped: the transcript owns completed work.
	snap.Delegates[0].Status = "done"
	joined = strings.Join(buildSidebarLines(snap, 40, 0, ""), "\n")
	if strings.Contains(joined, "worker") {
		t.Errorf("finished delegate must not render:\n%s", joined)
	}
}
