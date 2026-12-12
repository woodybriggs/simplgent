package core

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"simplgent/internal/kv"
)

// Tests for the plan board now that plan.lua owns it in kv (PLAN.md §3).
// The old TaskBoard file-format tests (temp+rename atomicity, partial-file
// reads) are gone on purpose: atomicity is bbolt's contract and lives in
// the kv package's own tests.

// TestPlanRoundTrip verifies the write-through path: create/update through
// execPlan, read back through the System read API the TUI poll uses, and
// not-found semantics for unknown roots and tasks.
func TestPlanRoundTrip(t *testing.T) {
	s := planTestSystem(t)
	root := s.store.NewThread()

	out, err := s.execPlan(root, map[string]any{
		"action": "create", "title": "Test plan", "tasks": []any{"first task"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.Contains(out, "Created plan") {
		t.Fatalf("create output unhelpful: %s", out)
	}

	plan, err := s.GetPlan(root)
	if err != nil || plan == nil {
		t.Fatalf("GetPlan after create: %+v, %v", plan, err)
	}
	if plan.ID == "" || plan.OwnerThreadID != root || plan.Status != PlanActive || plan.Title != "Test plan" {
		t.Fatalf("bad plan: %+v", plan)
	}

	_, tasks := parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))
	if len(tasks) != 1 || tasks[0].Status != TaskPending || tasks[0].Title != "first task" {
		t.Fatalf("bad tasks: %+v", tasks)
	}
	taskID := tasks[0].ID

	if _, err := s.execPlan(root, map[string]any{
		"action": "update", "task_id": taskID, "status": TaskDone, "result_summary": "all good",
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	_, tasks = parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))
	if tasks[0].Status != TaskDone || tasks[0].ResultSummary != "all good" {
		t.Fatalf("update not persisted: %+v", tasks[0])
	}

	// Unknown roots yield a nil plan without error (empty board, not failure).
	if p, err := s.GetPlan("no-such-root"); err != nil || p != nil {
		t.Fatalf("expected nil plan for unknown root, got %+v, %v", p, err)
	}
	// Unknown tasks error with an actionable message.
	_, err = s.execPlan(root, map[string]any{
		"action": "update", "task_id": "no-such-task", "status": TaskDone,
	})
	if err == nil || !strings.Contains(err.Error(), "unknown task_id") {
		t.Fatalf("want unknown task_id error, got %v", err)
	}
}

// TestPlanRendersSidebarSection verifies plan.lua's self-render (plan
// 2445e040): every successful action refreshes the root's sidebar section
// with the latest plan's title/status/progress, an empty board leaves the
// section clear, and the tool result text keeps its existing contract.
func TestPlanRendersSidebarSection(t *testing.T) {
	s := planTestSystem(t)
	root := s.store.NewThread()

	// No board yet: nothing to render, snapshot stays empty.
	if snap := s.GetSidebarSnapshot(root); snap != "" {
		t.Fatalf("expected empty sidebar before create, got %s", snap)
	}

	if _, err := s.execPlan(root, map[string]any{
		"action": "create", "title": "Ship it", "tasks": []any{"one", "two"},
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	snap := s.GetSidebarSnapshot(root)
	for _, want := range []string{"**Ship it**", "`active` · 0/2 done", "- · one", "- · two"} {
		if !strings.Contains(snap, want) {
			t.Fatalf("sidebar section missing %q after create: %s", want, snap)
		}
	}

	// A mutation updates counts and glyphs; the tool result stays the
	// snapshot contract (asserted by TestPlanRoundTrip).
	_, tasks := parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))
	if _, err := s.execPlan(root, map[string]any{
		"action": "update", "task_id": tasks[0].ID, "status": TaskDone,
	}); err != nil {
		t.Fatalf("update: %v", err)
	}
	snap = s.GetSidebarSnapshot(root)
	for _, want := range []string{"1/2 done", "- ✓ one", "- · two"} {
		if !strings.Contains(snap, want) {
			t.Fatalf("sidebar section missing %q after update: %s", want, snap)
		}
	}
}

// TestPlanSystemWithoutKV is the degenerate System (never opened): the
// read API must fail loudly instead of panicking or inventing an empty
// board — kv is not optional anymore.
func TestPlanSystemWithoutKV(t *testing.T) {
	off := &System{}
	if p, err := off.GetPlan("root-x"); err == nil || p != nil {
		t.Fatalf("nil-kv GetPlan: %+v, %v — want error, nil plan", p, err)
	}
}

// TestImportLegacyBoards covers the one-time migration: a
// <root>.tasks.json written by the retired TaskBoard (written before
// NewSystem) must surface through the Lua read API after startup.
func TestImportLegacyBoards(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents", "first.md"),
		[]byte("---\nname: first\nmodel: any\n---\nRoot agent.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	legacy := `{"plans":[{"id":"p1","title":"Legacy","owner_thread_id":"legacy-root","status":"active",` +
		`"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}],` +
		`"tasks":[{"id":"t1","plan_id":"p1","title":"legacy task","status":"pending",` +
		`"attempts":0,"max_retries":0,"created_at":"2026-01-01T00:00:00Z",` +
		`"updated_at":"2026-01-01T00:00:00Z"}]}`
	// The retired TaskBoard persisted alongside the .jsonl store — the
	// threads dir — which is where importLegacyBoards scans.
	threadsDir := filepath.Join(dir, "threads")
	if err := os.MkdirAll(threadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(threadsDir, "legacy-root.tasks.json"), []byte(legacy), 0644); err != nil {
		t.Fatal(err)
	}

	s, err := NewSystem(dir, filepath.Join(dir, "threads"), io.Discard)
	if err != nil {
		t.Fatalf("NewSystem: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	p, err := s.GetPlan("legacy-root")
	if err != nil || p == nil || p.Title != "Legacy" {
		t.Fatalf("migrated plan: %+v, %v", p, err)
	}
	_, tasks := parsePlanSnapshot(t, mustBoardSnapshot(t, s, "legacy-root"))
	if len(tasks) != 1 || tasks[0].Title != "legacy task" {
		t.Fatalf("migrated tasks: %+v", tasks)
	}
}

// TestPlanConcurrentMutation hammers one board from many goroutines —
// parallel add_task updates plus snapshot reads (meaningful under -race).
// Every mutation runs inside a single kv.update, so all 80 tasks must
// land with no lost writes and no errors.
func TestPlanConcurrentMutation(t *testing.T) {
	s := planTestSystem(t)
	root := s.store.NewThread()

	if _, err := s.execPlan(root, map[string]any{"action": "create", "title": "parallel"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	plan, _ := parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				if _, err := s.execPlan(root, map[string]any{
					"action": "update", "plan_id": plan.ID,
					"add_task": fmt.Sprintf("task-%d-%d", g, i),
				}); err != nil {
					t.Errorf("g%d add_task: %v", g, err)
					return
				}
				if _, err := s.GetPlanSnapshot(root); err != nil {
					t.Errorf("g%d snapshot: %v", g, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	_, tasks := parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))
	if len(tasks) != 80 {
		t.Fatalf("expected 80 tasks, got %d", len(tasks))
	}
}

// TestPlanOutcomeAction covers the completion wire-back (PLAN.md:164) at
// the plan.lua level: the outcome lands on the tasks assigned to the
// thread and only those, an assignee with no tasks reports "0", and a
// boardless root is a clean no-op — never an error.
func TestPlanOutcomeAction(t *testing.T) {
	s := planTestSystem(t)
	root := s.store.NewThread()

	if _, err := s.execPlan(root, map[string]any{
		"action": "create", "title": "plan",
		"tasks": []any{"assigned to the child", "assigned elsewhere", "unassigned"},
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	_, tasks := parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))
	if len(tasks) != 3 {
		t.Fatalf("want 3 tasks, got %d", len(tasks))
	}
	mine, other, free := tasks[0].ID, tasks[1].ID, tasks[2].ID

	for _, c := range []struct{ task, child string }{
		{mine, root + ".c1"},
		{other, root + ".c2"},
	} {
		if _, err := s.execPlan(root, map[string]any{
			"action": "claim", "task_id": c.task, "thread_id": c.child,
		}); err != nil {
			t.Fatalf("claim %s: %v", c.task, err)
		}
	}

	out, err := s.runPlan(root, root+".c1", map[string]any{
		"action": "outcome", "status": TaskFailed, "summary": "failed: boom",
	})
	if err != nil || out != "1" {
		t.Fatalf("outcome: out=%q err=%v, want 1", out, err)
	}

	_, tasks = parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))
	byID := map[string]Task{}
	for _, tk := range tasks {
		byID[tk.ID] = tk
	}
	if got := byID[mine]; got.Status != TaskFailed || got.ResultSummary != "failed: boom" {
		t.Fatalf("assigned task not updated: %+v", got)
	}
	if got := byID[other]; got.Status != TaskInProgress || got.ResultSummary != "" {
		t.Fatalf("other assignee's task mutated: %+v", got)
	}
	if got := byID[free]; got.Status != TaskPending {
		t.Fatalf("unassigned task mutated: %+v", got)
	}

	// An assignee with no tasks is a clean no-op: no error, count 0.
	out, err = s.runPlan(root, root+".nobody", map[string]any{
		"action": "outcome", "status": TaskDone, "summary": "done",
	})
	if err != nil || out != "0" {
		t.Fatalf("unmatched assignee: out=%q err=%v, want 0/nil", out, err)
	}

	// A boardless root reports 0 without creating a board.
	orphan := s.store.NewThread()
	out, err = s.runPlan(orphan, orphan+".child", map[string]any{
		"action": "outcome", "status": TaskDone, "summary": "done",
	})
	if err != nil || out != "0" {
		t.Fatalf("boardless root: out=%q err=%v, want 0/nil", out, err)
	}
	// No board means the key is absent — kv reports that as ErrNotFound.
	if raw, err := s.kv.Get("plan:" + orphan); !errors.Is(err, kv.ErrNotFound) || raw != nil {
		t.Fatalf("boardless root wrote a board: raw=%q err=%v", raw, err)
	}
}
