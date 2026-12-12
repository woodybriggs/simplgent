// Plan document types and the System read API for the task plan board
// (PLAN.md §3). The board document itself is owned by plan.lua and lives
// in the kv store (see plan_lua.go); this file keeps only what Go readers
// decode — the TUI poll and GetPlan share the snapshot shape below.
package core

import (
	"encoding/json"
	"fmt"
	"time"
)

// Plan and task statuses (PLAN.md §2).
const (
	PlanActive    = "active"
	PlanDone      = "done"
	PlanAbandoned = "abandoned"

	TaskPending    = "pending"
	TaskInProgress = "in_progress"
	TaskBlocked    = "blocked"
	TaskDone       = "done"
	TaskFailed     = "failed"
	TaskCancelled  = "cancelled"
)

// TaskStatuses is the ordered set of valid task statuses — the single
// source of truth for validation in the `plan` tool (PLAN.md §2).
var TaskStatuses = []string{TaskPending, TaskInProgress, TaskBlocked, TaskDone, TaskFailed, TaskCancelled}

// Plan is a durable task board owned by a root thread. It lives in the
// store (not conversation history) so it survives compaction, restarts,
// and thread cleanup. plan.lua owns the document in kv; these structs
// are only the decode shape for Go readers (GetPlan, the TUI poll).
type Plan struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	OwnerThreadID string    `json:"owner_thread_id"` // root thread
	Status        string    `json:"status"`          // active|done|abandoned
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Task is one flat entry in a plan; ordering comes from DependsOn, not
// nesting (deep nesting is deferred per PLAN.md §2).
type Task struct {
	ID               string    `json:"id"`
	PlanID           string    `json:"plan_id"`
	Title            string    `json:"title"`
	Description      string    `json:"description,omitempty"`
	Status           string    `json:"status"` // pending|in_progress|blocked|done|failed|cancelled
	AssigneeThreadID string    `json:"assignee_thread_id,omitempty"`
	DependsOn        []string  `json:"depends_on,omitempty"`
	Attempts         int       `json:"attempts"`
	MaxRetries       int       `json:"max_retries"`
	LastError        string    `json:"last_error,omitempty"`
	ResultSummary    string    `json:"result_summary,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// GetPlan returns the most recent plan owned by rootThreadID, or nil when
// none exists. It decodes the plan.lua snapshot — the same document the
// TUI polls — so there is exactly one reader shape for the board.
//
// This is the read API behind the TUI's 400ms poll reconcile (PLAN.md §4).
func (s *System) GetPlan(rootThreadID string) (*Plan, error) {
	raw, err := s.planSnapshot(rootThreadID, "")
	if err != nil {
		return nil, err
	}
	var snap struct {
		Plan *Plan `json:"plan"`
	}
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return nil, fmt.Errorf("plan snapshot decode: %w", err)
	}
	return snap.Plan, nil
}

// GetPlanSnapshot returns the whole-board snapshot JSON for rootThreadID —
// the read twin of the plan_update event payload
// ({"plan":<Plan|null>,"tasks":[...]}). It powers the TUI's 400ms poll
// reconcile (PLAN.md §5); read-only, additive, no new behavior.
func (s *System) GetPlanSnapshot(rootThreadID string) (string, error) {
	return s.planSnapshot(rootThreadID, "")
}

// emitPlanUpdate broadcasts a plan_update event carrying the whole-board
// snapshot for the root of threadID. A snapshot failure is logged, not
// fatal: the TUI's 400ms poll reconcile is the fallback (PLAN.md §5).
func (s *System) emitPlanUpdate(threadID string, emit func(StreamEvent)) {
	root := rootThreadID(threadID)
	snap, err := s.planSnapshot(root, "")
	if err != nil {
		s.logMsg("[PLAN] snapshot failed for root %s: %v", shortID(root), err)
		return
	}
	emit(StreamEvent{Type: "plan_update", ThreadID: root, Result: snap})
}
