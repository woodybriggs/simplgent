package core

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"simplgent/internal/kv"
	"simplgent/internal/store"
)

// newRegistryTestSystem builds a minimal System (agent file present, no
// LLM server needed — registry tests never run a turn).
func newRegistryTestSystem(t *testing.T, dir string) *System {
	t.Helper()
	agents := filepath.Join(dir, "agents")
	if err := os.MkdirAll(agents, 0755); err != nil {
		t.Fatalf("mkdir agents: %v", err)
	}
	agent := `---
name: first
model: any
tools: []
---
Root agent.
`
	if err := os.WriteFile(filepath.Join(agents, "first.md"), []byte(agent), 0644); err != nil {
		t.Fatalf("write first.md: %v", err)
	}
	s, err := NewSystem(dir, filepath.Join(dir, "threads"), io.Discard)
	if err != nil {
		t.Fatalf("NewSystem: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// TestRootOfUnflaggedMatchesStructuralRule pins that without any registry
// flags RootOf behaves exactly like rootThreadID: dotless IDs are their
// own root, dotted IDs resolve to the first segment.
func TestRootOfUnflaggedMatchesStructuralRule(t *testing.T) {
	s := newRegistryTestSystem(t, t.TempDir())
	cases := map[string]string{
		"root-abc":            "root-abc",
		"root-abc.child":      "root-abc",
		"root-abc.child.deep": "root-abc",
	}
	for in, want := range cases {
		if got := s.RootOf(in); got != want {
			t.Errorf("RootOf(%q) = %q, want %q", in, got, want)
		}
		if s.IsRootThread(in) != (in == want) {
			t.Errorf("IsRootThread(%q) = %v, want %v", in, s.IsRootThread(in), in == want)
		}
	}
}

// TestMarkRootOverridesAndPersists pins the registry contract: a flagged
// dotted ID becomes its own root, its descendants resolve to it (nearest
// flagged ancestor), the flag survives a reopen of the same storeDir, and
// an unflagged sibling subtree is untouched.
func TestMarkRootOverridesAndPersists(t *testing.T) {
	dir := t.TempDir()
	storeDir := filepath.Join(dir, "threads")

	s := newRegistryTestSystem(t, dir)
	// Orphan shape: dotted ID flagged as a root.
	if err := s.markRoot("root-abc.child"); err != nil {
		t.Fatalf("markRoot: %v", err)
	}
	if got := s.RootOf("root-abc.child"); got != "root-abc.child" {
		t.Errorf("RootOf(flagged) = %q, want itself", got)
	}
	if got := s.RootOf("root-abc.child.grand"); got != "root-abc.child" {
		t.Errorf("RootOf(descendant of flagged) = %q, want nearest flagged ancestor", got)
	}
	// Unflagged subtree under the same original root still resolves
	// structurally.
	if got := s.RootOf("root-abc.other"); got != "root-abc" {
		t.Errorf("RootOf(unflagged sibling) = %q, want root-abc", got)
	}
	if !s.IsRootThread("root-abc.child") {
		t.Error("flagged thread must pass IsRootThread")
	}
	if s.IsRootThread("root-abc.child.grand") {
		t.Error("descendant of flagged thread must not pass IsRootThread")
	}

	// Durability: a fresh System on the same storeDir must load the flag.
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	s2, err := NewSystem(dir, storeDir, io.Discard)
	if err != nil {
		t.Fatalf("reopen NewSystem: %v", err)
	}
	t.Cleanup(func() { s2.Close() })
	if got := s2.RootOf("root-abc.child"); got != "root-abc.child" {
		t.Errorf("RootOf after reopen = %q, want flagged root loaded from kv", got)
	}
}

// TestMarkRootKvFailureLeavesNoPhantom pins the write-through ordering:
// when kv.Set fails, neither the durable flag nor the cache may change,
// so RootOf keeps the structural answer.
func TestMarkRootKvFailureLeavesNoPhantom(t *testing.T) {
	s := newRegistryTestSystem(t, t.TempDir())
	// Overlong key exceeds kv's 4096-byte key cap, forcing Set to fail.
	bad := ""
	for i := 0; i < 4100; i++ {
		bad += "x"
	}
	if err := s.markRoot(bad); err == nil {
		t.Fatal("markRoot(overlong key) = nil, want kv error")
	}
	if s.rootFlags.Has(bad) {
		t.Fatal("cache flag set despite kv failure")
	}
	// Get rejects the overlong key outright (ErrKeyInvalid) — proof the
	// key never reached storage, i.e. no durable flag exists.
	if _, err := s.kv.Get(rootFlagPrefix + bad); !errors.Is(err, kv.ErrKeyInvalid) {
		t.Fatalf("kv.Get(err) = %v, want ErrKeyInvalid (key never stored)", err)
	}
}

// TestListThreadsMergesOrphans pins the thread-list contract: store.ListThreads
// skips any dotted ID as a child thread, so an orphaned thread would
// vanish from the listing after orphan_thread unless the System-level
// merge adds it back. A flag whose file is gone must not fabricate an
// entry either.
func TestListThreadsMergesOrphans(t *testing.T) {
	s := newRegistryTestSystem(t, t.TempDir())

	// A root with messages (listed) and its dotted child (structurally skipped).
	rootID := s.store.NewThread()
	if err := s.store.Append(rootID, store.StoredMessage{
		Role:    "user",
		Content: store.PartsFromUser("root thread"),
	}); err != nil {
		t.Fatalf("append root: %v", err)
	}
	childID := rootID + ".child"
	if err := s.store.Append(childID, store.StoredMessage{
		Role:    "user",
		Content: store.PartsFromUser("child thread"),
	}); err != nil {
		t.Fatalf("append child: %v", err)
	}

	listed := func() map[string]bool {
		t.Helper()
		infos, err := s.ListThreads()
		if err != nil {
			t.Fatalf("ListThreads: %v", err)
		}
		out := make(map[string]bool, len(infos))
		for _, info := range infos {
			out[info.ID] = true
		}
		return out
	}

	if got := listed(); !got[rootID] || got[childID] {
		t.Fatalf("before flag: listed=%v, want root only", got)
	}
	if err := s.markRoot(childID); err != nil {
		t.Fatalf("markRoot: %v", err)
	}
	if got := listed(); !got[rootID] || !got[childID] {
		t.Fatalf("after flag: listed=%v, want root and orphan", got)
	}
	if err := s.markRoot("ghost-thread.dotted"); err != nil {
		t.Fatalf("markRoot(ghost): %v", err)
	}
	if got := listed(); got["ghost-thread.dotted"] {
		t.Fatalf("listed=%v, want no entry for flag without file", got)
	}
}
