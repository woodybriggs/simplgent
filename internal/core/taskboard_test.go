package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestTaskBoardRoundTrip verifies write-through persistence: a fresh
// TaskBoard (cold cache) on the same directory reads back everything a
// previous one wrote.
func TestTaskBoardRoundTrip(t *testing.T) {
	dir := t.TempDir()
	b := NewTaskBoard(dir)
	root := "root-thread-1"

	plan, err := b.CreatePlan(root, "Test plan")
	if err != nil {
		t.Fatalf("CreatePlan: %v", err)
	}
	if plan.ID == "" || plan.OwnerThreadID != root || plan.Status != PlanActive {
		t.Fatalf("bad plan: %+v", plan)
	}

	task, err := b.AddTask(root, plan.ID, "first task")
	if err != nil {
		t.Fatalf("AddTask: %v", err)
	}
	if task.Status != TaskPending || task.PlanID != plan.ID {
		t.Fatalf("bad task: %+v", task)
	}

	if err := b.UpdateTaskStatus(root, task.ID, TaskDone, "all good"); err != nil {
		t.Fatalf("UpdateTaskStatus: %v", err)
	}

	// File must exist alongside the .jsonl convention.
	path := filepath.Join(dir, root+".tasks.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading persisted board: %v", err)
	}
	var onDisk struct {
		Plans []Plan `json:"plans"`
		Tasks []Task `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatalf("persisted board is not valid JSON: %v", err)
	}
	if len(onDisk.Plans) != 1 || len(onDisk.Tasks) != 1 {
		t.Fatalf("on-disk shape wrong: %+v", onDisk)
	}

	// Cold cache: a brand-new board must reload the same state.
	b2 := NewTaskBoard(dir)
	got, err := b2.GetPlan(root)
	if err != nil {
		t.Fatalf("GetPlan (cold): %v", err)
	}
	if got == nil || got.Title != "Test plan" || got.ID != plan.ID {
		t.Fatalf("cold GetPlan mismatch: %+v", got)
	}
	snap, err := b2.Snapshot(root)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	var parsed struct {
		Plan  *Plan  `json:"plan"`
		Tasks []Task `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(snap), &parsed); err != nil {
		t.Fatalf("snapshot not valid JSON: %v", err)
	}
	if parsed.Plan == nil || parsed.Plan.Title != "Test plan" || len(parsed.Tasks) != 1 || parsed.Tasks[0].Status != TaskDone {
		t.Fatalf("snapshot mismatch: %s", snap)
	}

	// Unknown roots/tasks return not-found (or nil plan), never garbage.
	if p, err := b2.GetPlan("no-such-root"); err != nil || p != nil {
		t.Fatalf("expected nil plan for unknown root, got %+v, %v", p, err)
	}
	if err := b2.UpdateTaskStatus(root, "no-such-task", TaskDone, ""); !os.IsNotExist(err) {
		t.Fatalf("expected ErrNotExist for unknown task, got %v", err)
	}
}

// TestTaskBoardSystemGetPlan checks the System read API wrapper used by the
// TUI poll reconcile.
func TestTaskBoardSystemGetPlan(t *testing.T) {
	dir := t.TempDir()
	s := &System{boards: NewTaskBoard(dir)}
	root := "root-thread-2"

	if p, err := s.GetPlan(root); err != nil || p != nil {
		t.Fatalf("expected nil plan before create, got %+v, %v", p, err)
	}
	if _, err := s.boards.CreatePlan(root, "via system"); err != nil {
		t.Fatalf("CreatePlan: %v", err)
	}
	p, err := s.GetPlan(root)
	if err != nil || p == nil || p.Title != "via system" {
		t.Fatalf("GetPlan after create: %+v, %v", p, err)
	}

	// A System without boards (feature off) must not panic.
	off := &System{}
	if p, err := off.GetPlan(root); err != nil || p != nil {
		t.Fatalf("nil-boards GetPlan: %+v, %v", p, err)
	}
}

// TestTaskBoardAtomicNoPartialFile hammers one board from a writer while a
// reader repeatedly parses the file. Because saves go through temp+rename,
// the reader must never observe partial JSON, and no .tmp files may linger.
func TestTaskBoardAtomicNoPartialFile(t *testing.T) {
	dir := t.TempDir()
	b := NewTaskBoard(dir)
	root := "root-thread-3"
	plan, err := b.CreatePlan(root, "hammer")
	if err != nil {
		t.Fatalf("CreatePlan: %v", err)
	}
	task, err := b.AddTask(root, plan.ID, "t0")
	if err != nil {
		t.Fatalf("AddTask: %v", err)
	}

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			if err := b.UpdateTaskStatus(root, task.ID, TaskInProgress, "step"); err != nil {
				t.Errorf("writer: %v", err)
				return
			}
			if i%10 == 0 {
				if _, err := b.AddTask(root, plan.ID, "extra"); err != nil {
					t.Errorf("AddTask: %v", err)
					return
				}
			}
		}
		close(done)
	}()

	path := filepath.Join(dir, root+".tasks.json")
	reads := 0
	for {
		select {
		case <-done:
			wg.Wait()
			// Final read + leftover-temp check.
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("final read: %v", err)
			}
			if !json.Valid(raw) {
				t.Fatalf("final file invalid: %s", raw)
			}
			temps, err := filepath.Glob(filepath.Join(dir, "."+root+".tasks.*.tmp"))
			if err != nil {
				t.Fatalf("glob: %v", err)
			}
			if len(temps) != 0 {
				t.Fatalf("leftover temp files: %v", temps)
			}
			if reads == 0 {
				t.Fatal("reader never read concurrently")
			}
			return
		default:
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("concurrent read: %v", err)
			}
			if !json.Valid(raw) {
				t.Fatalf("partial file observed after %d reads: %s", reads, raw)
			}
			reads++
		}
	}
}

// TestTaskBoardConcurrentMutation exercises the mutex under parallel
// create/add/read from many goroutines (meaningful under -race).
func TestTaskBoardConcurrentMutation(t *testing.T) {
	dir := t.TempDir()
	b := NewTaskBoard(dir)
	root := "root-thread-4"
	plan, err := b.CreatePlan(root, "parallel")
	if err != nil {
		t.Fatalf("CreatePlan: %v", err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				if _, err := b.AddTask(root, plan.ID, "task"); err != nil {
					t.Errorf("g%d AddTask: %v", g, err)
					return
				}
				if _, err := b.GetPlan(root); err != nil {
					t.Errorf("g%d GetPlan: %v", g, err)
					return
				}
				if _, err := b.Snapshot(root); err != nil {
					t.Errorf("g%d Snapshot: %v", g, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	snap, err := b.Snapshot(root)
	if err != nil {
		t.Fatalf("final Snapshot: %v", err)
	}
	var parsed struct {
		Tasks []Task `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(snap), &parsed); err != nil {
		t.Fatalf("final snapshot invalid: %v", err)
	}
	if len(parsed.Tasks) != 80 {
		t.Fatalf("expected 80 tasks, got %d", len(parsed.Tasks))
	}
}
