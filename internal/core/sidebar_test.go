package core

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// newSidebarTestSystem builds the minimal System the registry needs: a
// ThreadManager for the derived delegates section. No store, LLM, or
// agents — nothing here runs a loop.
func newSidebarTestSystem() *System {
	s := &System{}
	s.threads = NewThreadManager(s)
	return s
}

// registerThread inserts a ManagedThread directly (no goroutine, no LLM)
// so snapshot tests control IDs, agents, and statuses exactly.
func registerThread(s *System, id, agent string, status ThreadStatus) {
	s.threads.mu.Lock()
	defer s.threads.mu.Unlock()
	s.threads.threads[id] = &ManagedThread{ID: id, Agent: agent, Status: status}
}

func decodeSnapshot(t *testing.T, raw string) sidebarSnapshot {
	t.Helper()
	var snap sidebarSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		t.Fatalf("snapshot decode failed: %v (raw: %s)", err, raw)
	}
	return snap
}

func TestSidebarSectionCap(t *testing.T) {
	s := newSidebarTestSystem()

	if err := s.SetSidebarSection("root", "plan", strings.Repeat("x", sidebarSectionMax)); err != nil {
		t.Fatalf("at cap (%d bytes) should be accepted: %v", sidebarSectionMax, err)
	}
	err := s.SetSidebarSection("root", "plan", strings.Repeat("x", sidebarSectionMax+1))
	if err == nil {
		t.Fatal("over cap must return an error")
	}
	if !strings.Contains(err.Error(), "cap") {
		t.Errorf("error should name the cap, got: %v", err)
	}
	// The rejected write must not have replaced the accepted section.
	snap := decodeSnapshot(t, s.GetSidebarSnapshot("root"))
	if got := len(snap.Sections); got != 1 || len(snap.Sections[0].Markdown) != sidebarSectionMax {
		t.Fatalf("rejected write clobbered the section: %d sections", got)
	}

	if err := s.SetSidebarSection("root", "plan", ""); err != nil {
		t.Fatalf("clear should not error: %v", err)
	}
	if err := s.SetSidebarSection("", "plan", "md"); err == nil {
		t.Error("empty thread id must be rejected")
	}
	if err := s.SetSidebarSection("root", "  ", "md"); err == nil {
		t.Error("empty tool name must be rejected")
	}
}

func TestSidebarRootScoping(t *testing.T) {
	s := newSidebarTestSystem()

	// A child thread's write lands on its root's sidebar...
	if err := s.SetSidebarSection("rootA.child1", "plan", "# A"); err != nil {
		t.Fatalf("child write: %v", err)
	}
	// ...and a different root never sees it.
	if err := s.SetSidebarSection("rootB", "plan", "# B"); err != nil {
		t.Fatalf("rootB write: %v", err)
	}

	snapA := decodeSnapshot(t, s.GetSidebarSnapshot("rootA"))
	snapB := decodeSnapshot(t, s.GetSidebarSnapshot("rootB"))
	if len(snapA.Sections) != 1 || snapA.Sections[0].Markdown != "# A" {
		t.Errorf("rootA snapshot wrong: %+v", snapA.Sections)
	}
	if len(snapB.Sections) != 1 || snapB.Sections[0].Markdown != "# B" {
		t.Errorf("rootB snapshot wrong: %+v", snapB.Sections)
	}
	// Reading with the child id resolves to the same root.
	if s.GetSidebarSnapshot("rootA.child1") != s.GetSidebarSnapshot("rootA") {
		t.Error("child id must resolve to the root snapshot")
	}
	// Unknown root: empty (nothing to render).
	if got := s.GetSidebarSnapshot("nope"); got != "" {
		t.Errorf("unknown root should be empty, got %q", got)
	}
}

func TestSidebarDirtyFlags(t *testing.T) {
	s := newSidebarTestSystem()

	// First set is dirty; the take consumes it.
	if err := s.SetSidebarSection("root", "plan", "v1"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if !s.TakeSidebarDirty("root", "plan") {
		t.Fatal("first set must be dirty")
	}
	if s.TakeSidebarDirty("root", "plan") {
		t.Fatal("dirty flag must be consumed by the take")
	}
	// Identical re-render is not dirty (no push for no change).
	if err := s.SetSidebarSection("root", "plan", "v1"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if s.TakeSidebarDirty("root", "plan") {
		t.Error("identical value must not mark dirty")
	}
	// A changed value is dirty again; a different tool is independent.
	if err := s.SetSidebarSection("root", "plan", "v2"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if !s.TakeSidebarDirty("root", "plan") {
		t.Error("changed value must be dirty")
	}
	if s.TakeSidebarDirty("root", "other") {
		t.Error("unrelated tool must not be dirty")
	}
	// Clear marks dirty once; clearing again is a no-op.
	s.ClearSidebarSection("root", "plan")
	if !s.TakeSidebarDirty("root", "plan") {
		t.Error("clear must be dirty")
	}
	s.ClearSidebarSection("root", "plan")
	if s.TakeSidebarDirty("root", "plan") {
		t.Error("repeated clear must not be dirty")
	}
	// Dirty is root-scoped too.
	if err := s.SetSidebarSection("rootB", "plan", "x"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if s.TakeSidebarDirty("root", "plan") {
		t.Error("rootB's write must not dirty rootA")
	}
}

func TestSidebarSnapshotOrderingAndDelegates(t *testing.T) {
	s := newSidebarTestSystem()

	// Sections written out of order must serialize sorted by tool.
	if err := s.SetSidebarSection("root", "zeta", "z"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSidebarSection("root", "alpha", "a"); err != nil {
		t.Fatal(err)
	}
	// Delegates: root itself excluded, other roots excluded, sorted by ID.
	registerThread(s, "root", "main", StatusRunning)
	registerThread(s, "root.child2", "explorer", StatusRunning)
	registerThread(s, "root.child1", "coder", StatusStopped)
	registerThread(s, "other.child", "explorer", StatusRunning)

	snap := decodeSnapshot(t, s.GetSidebarSnapshot("root"))
	if len(snap.Sections) != 2 || snap.Sections[0].Tool != "alpha" || snap.Sections[1].Tool != "zeta" {
		t.Errorf("sections not sorted by tool: %+v", snap.Sections)
	}
	if len(snap.Delegates) != 2 {
		t.Fatalf("want 2 delegates (root + other root excluded), got %+v", snap.Delegates)
	}
	if snap.Delegates[0].ID != "root.child1" || snap.Delegates[1].ID != "root.child2" {
		t.Errorf("delegates not sorted by ID: %+v", snap.Delegates)
	}
	if snap.Delegates[0].Agent != "coder" || snap.Delegates[0].Status != "stopped" {
		t.Errorf("delegate fields wrong: %+v", snap.Delegates[0])
	}

	// No sections and no delegates → empty snapshot (TUI skips it).
	if got := s.GetSidebarSnapshot("lonely"); got != "" {
		t.Errorf("empty root should yield empty snapshot, got %q", got)
	}
}

// TestSidebarConcurrentSetGet hammers the registry from multiple writers
// and readers; correctness under -race is the assertion (dirty takes and
// snapshot equality must never tear).
func TestSidebarConcurrentSetGet(t *testing.T) {
	s := newSidebarTestSystem()
	const workers = 8

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			tool := fmt.Sprintf("tool%d", w%3)
			for i := 0; i < 200; i++ {
				if err := s.SetSidebarSection("root", tool, fmt.Sprintf("md-%d-%d", w, i)); err != nil {
					t.Errorf("concurrent set: %v", err)
					return
				}
				s.TakeSidebarDirty("root", tool)
				s.GetSidebarSnapshot("root")
				if i%50 == 0 {
					s.ClearSidebarSection("root", tool)
				}
			}
		}(w)
	}
	wg.Wait()

	// The registry must still be coherent after the storm.
	snap := decodeSnapshot(t, s.GetSidebarSnapshot("root"))
	if len(snap.Sections) > 3 {
		t.Errorf("unexpected section count: %d", len(snap.Sections))
	}
}
