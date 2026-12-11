package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// planTestSystem builds a system for direct execPlan tests. The LLM handler
// fails the test if it is ever reached — these tests drive the tool
// implementation, not the loop.
func planTestSystem(t *testing.T) *System {
	t.Helper()
	return newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("LLM should not be called in a direct execPlan test")
	}, nil)
}

// parsePlanSnapshot decodes the {"plan","tasks"} snapshot JSON the tool
// returns for show/create.
func parsePlanSnapshot(t *testing.T, raw string) (*Plan, []Task) {
	t.Helper()
	var snap struct {
		Plan  *Plan  `json:"plan"`
		Tasks []Task `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		t.Fatalf("snapshot not valid JSON: %v (%q)", err, raw)
	}
	return snap.Plan, snap.Tasks
}

// TestPlanToolCreateUpdateShowRoundTrip drives create → update (status,
// retitle, result_summary, add_task) → show directly through execPlan,
// including child-thread calls resolving to the root's board (PLAN.md §3
// permission model: children act on their root's plan).
func TestPlanToolCreateUpdateShowRoundTrip(t *testing.T) {
	s := planTestSystem(t)
	root := s.store.NewThread()

	// create, invoked from a child thread — must land on the root's board.
	out, err := s.execPlan(root+".child-1", map[string]any{
		"action": "create",
		"title":  "Ship v1",
		"tasks":  []any{"design", "build", "test"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.Contains(out, "Created plan") || !strings.Contains(out, "Ship v1") {
		t.Fatalf("create output unhelpful: %s", out)
	}

	plan, err := s.boards.GetPlan(root)
	if err != nil || plan == nil {
		t.Fatalf("GetPlan after create: %+v, %v", plan, err)
	}
	if plan.OwnerThreadID != root || plan.Title != "Ship v1" {
		t.Fatalf("plan not owned by root: %+v", plan)
	}

	_, tasks := parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))
	if len(tasks) != 3 {
		t.Fatalf("want 3 tasks, got %d: %+v", len(tasks), tasks)
	}
	if tasks[0].Status != TaskPending || tasks[0].Title != "design" {
		t.Fatalf("first task wrong: %+v", tasks[0])
	}
	taskID := tasks[0].ID

	// update: status + result_summary.
	if _, err := s.execPlan(root, map[string]any{
		"action": "update", "task_id": taskID,
		"status": TaskDone, "result_summary": "schema approved",
	}); err != nil {
		t.Fatalf("update status: %v", err)
	}

	// update: retitle.
	if _, err := s.execPlan(root, map[string]any{
		"action": "update", "task_id": taskID, "title": "design schema",
	}); err != nil {
		t.Fatalf("update title: %v", err)
	}

	// update: append a task (no task_id).
	if _, err := s.execPlan(root, map[string]any{
		"action": "update", "add_task": "write docs",
	}); err != nil {
		t.Fatalf("update add_task: %v", err)
	}

	// show: full snapshot with the mutations applied.
	showOut, err := s.execPlan(root, map[string]any{"action": "show"})
	if err != nil {
		t.Fatalf("show: %v", err)
	}
	shownPlan, shownTasks := parsePlanSnapshot(t, showOut)
	if shownPlan == nil || shownPlan.ID != plan.ID || shownPlan.Title != "Ship v1" {
		t.Fatalf("show plan wrong: %+v", shownPlan)
	}
	if len(shownTasks) != 4 {
		t.Fatalf("want 4 tasks after add_task, got %d", len(shownTasks))
	}
	var done *Task
	for i := range shownTasks {
		if shownTasks[i].ID == taskID {
			done = &shownTasks[i]
		}
	}
	if done == nil {
		t.Fatalf("updated task missing from show: %+v", shownTasks)
	}
	if done.Status != TaskDone || done.ResultSummary != "schema approved" || done.Title != "design schema" {
		t.Fatalf("update not persisted: %+v", done)
	}

	// list: both create and the child-scoped call resolve to this board.
	listOut, err := s.execPlan(root, map[string]any{"action": "list"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(listOut, plan.ID) || !strings.Contains(listOut, "Ship v1") {
		t.Fatalf("list missing plan: %s", listOut)
	}
}

// TestPlanToolClaim covers the atomic claim primitive (PLAN.md §3):
// pending → in_progress + assignee, no double-grab, no pending → error.
func TestPlanToolClaim(t *testing.T) {
	s := planTestSystem(t)
	root := s.store.NewThread()

	if _, err := s.execPlan(root, map[string]any{
		"action": "create", "title": "Claim me", "tasks": []any{"first", "second"},
	}); err != nil {
		t.Fatalf("create: %v", err)
	}

	delegate := root + ".delegate-a"
	out, err := s.execPlan(delegate, map[string]any{"action": "claim"})
	if err != nil {
		t.Fatalf("claim next: %v", err)
	}
	if !strings.Contains(out, "Claimed task") || !strings.Contains(out, delegate) {
		t.Fatalf("claim output unhelpful: %s", out)
	}

	_, tasks := parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))
	if len(tasks) != 2 {
		t.Fatalf("want 2 tasks, got %d", len(tasks))
	}
	if tasks[0].Status != TaskInProgress || tasks[0].AssigneeThreadID != delegate {
		t.Fatalf("claim not applied atomically: %+v", tasks[0])
	}
	if tasks[1].Status != TaskPending {
		t.Fatalf("second task must stay pending: %+v", tasks[1])
	}

	// Double-claim of the same task must fail.
	if _, err := s.execPlan(delegate, map[string]any{"action": "claim", "task_id": tasks[0].ID}); err == nil {
		t.Fatal("re-claiming an in_progress task must fail")
	} else if !strings.Contains(err.Error(), "not pending") {
		t.Fatalf("unexpected re-claim error: %v", err)
	}

	// Another delegate claims the remaining pending task explicitly.
	if _, err := s.execPlan(root+".delegate-b", map[string]any{
		"action": "claim", "task_id": tasks[1].ID,
	}); err != nil {
		t.Fatalf("claim second: %v", err)
	}

	// Nothing pending left.
	if _, err := s.execPlan(root, map[string]any{"action": "claim"}); err == nil {
		t.Fatal("claim with no pending task must fail")
	} else if !strings.Contains(err.Error(), "no pending task") {
		t.Fatalf("unexpected empty-claim error: %v", err)
	}
}

// TestPlanToolErrorCases asserts unknown actions, missing required fields,
// and unknown IDs all fail loudly (so the loop logs an error tool result
// and skips the plan_update emission).
func TestPlanToolErrorCases(t *testing.T) {
	s := planTestSystem(t)
	root := s.store.NewThread()

	// Seed a plan + one task for the ID-based cases.
	if _, err := s.execPlan(root, map[string]any{
		"action": "create", "title": "Errs", "tasks": []any{"only task"},
	}); err != nil {
		t.Fatalf("seed create: %v", err)
	}
	_, tasks := parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))
	realTask := tasks[0].ID

	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"unknown action", map[string]any{"action": "dance"}, "unknown action"},
		{"missing action", map[string]any{}, "missing required argument"},
		{"create without title", map[string]any{"action": "create"}, "title"},
		{"update without target", map[string]any{"action": "update"}, "task_id"},
		{"update with nothing to change", map[string]any{"action": "update", "task_id": realTask}, "nothing to change"},
		{"update invalid status", map[string]any{"action": "update", "task_id": realTask, "status": "finished"}, "invalid status"},
		{"update unknown task", map[string]any{"action": "update", "task_id": "nope", "status": TaskDone}, "unknown task_id"},
		{"update unknown plan", map[string]any{"action": "update", "add_task": "x", "plan_id": "nope"}, "unknown plan_id"},
		{"show unknown plan", map[string]any{"action": "show", "plan_id": "nope"}, "unknown plan_id"},
		{"claim unknown task", map[string]any{"action": "claim", "task_id": "nope"}, "unknown task_id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := s.execPlan(root, tc.args)
			if err == nil {
				t.Fatalf("want error, got result: %s", out)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err.Error(), tc.want)
			}
		})
	}
}

// TestPlanUpdateEmittedOnPlanCreate drives the loop end-to-end: a create
// call succeeds and the loop emits plan_update carrying the new plan and
// its tasks (PLAN.md phase-1 delta 1).
func TestPlanUpdateEmittedOnPlanCreate(t *testing.T) {
	var calls int32
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n%2 == 1 {
			args, _ := json.Marshal(map[string]any{
				"action": "create", "title": "Loop plan", "tasks": []string{"one", "two"},
			})
			// OpenAI SSE carries `arguments` as a JSON *string* holding the
			// args object, so marshal the marshaled args again to quote it.
			quoted, _ := json.Marshal(string(args))
			sse(w, fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"plan","arguments":%s}}]}}]}`, quoted))
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}, nil)

	root := s.store.NewThread()
	events, _ := s.HandleMessage("hi", root)
	seen := waitFor(t, events, "plan_update")

	var pu *StreamEvent
	for i := range seen {
		if seen[i].Type == "plan_update" {
			pu = &seen[i]
			break
		}
	}
	if pu == nil {
		t.Fatalf("plan_update not found in: %+v", seen)
	}
	if pu.ThreadID != root {
		t.Fatalf("plan_update ThreadID = %q, want root %q", pu.ThreadID, root)
	}
	plan, tasks := parsePlanSnapshot(t, pu.Result)
	if plan == nil || plan.Title != "Loop plan" {
		t.Fatalf("snapshot missing created plan: %s", pu.Result)
	}
	if len(tasks) != 2 {
		t.Fatalf("snapshot want 2 tasks, got %d: %s", len(tasks), pu.Result)
	}
	waitClosed(t, events)
}

// TestPlanUpdateNotEmittedOnUnknownAction ensures a failing plan call
// (unknown action) reports the error to the LLM and never emits
// plan_update.
func TestPlanUpdateNotEmittedOnUnknownAction(t *testing.T) {
	var calls int32
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n%2 == 1 {
			args, _ := json.Marshal(map[string]any{"action": "dance"})
			quoted, _ := json.Marshal(string(args))
			sse(w, fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"plan","arguments":%s}}]}}]}`, quoted))
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}, nil)

	root := s.store.NewThread()
	events, _ := s.HandleMessage("hi", root)
	sawErrorResult := false
	for {
		ev, ok := <-events
		if !ok {
			break
		}
		if ev.Type == "plan_update" {
			t.Fatalf("unexpected plan_update for failing call: %+v", ev)
		}
		if ev.Type == "tool_result" && strings.Contains(ev.Result, "unknown action") {
			sawErrorResult = true
		}
	}
	if !sawErrorResult {
		t.Fatal("want tool_result carrying the unknown-action error")
	}
}

// mustBoardSnapshot is a small helper to fetch the raw board snapshot.
func mustBoardSnapshot(t *testing.T, s *System, root string) string {
	t.Helper()
	snap, err := s.boards.Snapshot(root)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	return snap
}
