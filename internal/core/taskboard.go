package core

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"simplgent/internal/store"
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

// ErrNotClaimable reports a claim on a task that exists but is not pending
// (or on a board with no pending tasks). Only pending tasks can be claimed,
// which is what makes the claim transition atomic against double-grabs.
var ErrNotClaimable = errors.New("task not claimable: only pending tasks can be claimed")

// Plan is a durable task board owned by a root thread. It lives in the
// store (not conversation history) so it survives compaction, restarts,
// and thread cleanup.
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

// boardData is the on-disk shape of <rootThreadID>.tasks.json: every plan
// owned by the root thread plus their tasks.
type boardData struct {
	Plans []Plan `json:"plans"`
	Tasks []Task `json:"tasks"`
}

// TaskBoard is the in-memory, mutex-guarded view of the per-root task
// boards, persisted write-through as `<rootThreadID>.tasks.json` alongside
// the existing `.jsonl` thread files. Single process + mutex + atomic
// rename keeps readers (e.g. the TUI poll) from ever seeing a partial file.
type TaskBoard struct {
	mu    sync.Mutex
	dir   string                // threads dir (same as the .jsonl store)
	cache map[string]*boardData // rootThreadID → board
}

// NewTaskBoard creates a board persisted under dir (the threads directory).
func NewTaskBoard(dir string) *TaskBoard {
	return &TaskBoard{dir: dir, cache: make(map[string]*boardData)}
}

func (b *TaskBoard) path(rootThreadID string) string {
	return filepath.Join(b.dir, rootThreadID+".tasks.json")
}

// load returns the board for root, loading it from disk on first access.
// Caller must hold b.mu.
func (b *TaskBoard) load(rootThreadID string) (*boardData, error) {
	if data, ok := b.cache[rootThreadID]; ok {
		return data, nil
	}
	data := &boardData{}
	raw, err := os.ReadFile(b.path(rootThreadID))
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		// No board yet: an empty one, cached so we don't re-stat every read.
		b.cache[rootThreadID] = data
		return data, nil
	}
	if err := json.Unmarshal(raw, data); err != nil {
		return nil, err
	}
	b.cache[rootThreadID] = data
	return data, nil
}

// save persists the board with a temp file + os.Rename so a reader never
// observes a partially written file. Caller must hold b.mu.
func (b *TaskBoard) save(rootThreadID string, data *boardData) error {
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(b.dir, "."+rootThreadID+".tasks.*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, b.path(rootThreadID)); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// GetPlan returns the most recent plan owned by rootThreadID, or nil when
// none exists. The returned Plan is a copy: callers must not mutate the
// board without going through TaskBoard methods.
func (b *TaskBoard) GetPlan(rootThreadID string) (*Plan, error) {
	if b == nil {
		return nil, nil // plan feature not wired (nil board)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	data, err := b.load(rootThreadID)
	if err != nil {
		return nil, err
	}
	if len(data.Plans) == 0 {
		return nil, nil
	}
	latest := data.Plans[0]
	for _, p := range data.Plans[1:] {
		if p.CreatedAt.After(latest.CreatedAt) {
			latest = p
		}
	}
	return &latest, nil
}

// CreatePlan appends a new active plan owned by rootThreadID and persists
// the board. It returns the created plan.
func (b *TaskBoard) CreatePlan(rootThreadID, title string) (*Plan, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	data, err := b.load(rootThreadID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	plan := Plan{
		ID:            store.NewID(),
		Title:         title,
		OwnerThreadID: rootThreadID,
		Status:        PlanActive,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	data.Plans = append(data.Plans, plan)
	if err := b.save(rootThreadID, data); err != nil {
		data.Plans = data.Plans[:len(data.Plans)-1]
		return nil, err
	}
	return &plan, nil
}

// GetPlan returns the most recent plan owned by rootThreadID, or nil when
// none exists. The returned Plan is a copy; mutate only through TaskBoard
// methods so the write-through snapshot stays consistent.
//
// This is the read API behind the TUI's 400ms poll reconcile (PLAN.md §4).
func (s *System) GetPlan(rootThreadID string) (*Plan, error) {
	return s.boards.GetPlan(rootThreadID)
}

// GetPlanSnapshot returns the whole-board snapshot JSON for rootThreadID —
// the read twin of the plan_update event payload
// ({"plan":<Plan|null>,"tasks":[...]}). It powers the TUI's 400ms poll
// reconcile (PLAN.md §5); read-only, additive, no new behavior.
func (s *System) GetPlanSnapshot(rootThreadID string) (string, error) {
	return s.boards.Snapshot(rootThreadID)
}

// AddTask appends a pending task to the plan and persists the board.
func (b *TaskBoard) AddTask(rootThreadID, planID, title string) (*Task, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	data, err := b.load(rootThreadID)
	if err != nil {
		return nil, err
	}
	found := false
	for i := range data.Plans {
		if data.Plans[i].ID == planID {
			found = true
			break
		}
	}
	if !found {
		return nil, os.ErrNotExist
	}
	now := time.Now().UTC()
	task := Task{
		ID:        store.NewID(),
		PlanID:    planID,
		Title:     title,
		Status:    TaskPending,
		CreatedAt: now,
		UpdatedAt: now,
	}
	data.Tasks = append(data.Tasks, task)
	if err := b.save(rootThreadID, data); err != nil {
		data.Tasks = data.Tasks[:len(data.Tasks)-1]
		return nil, err
	}
	return &task, nil
}

// UpdateTaskStatus sets a task's status (and optional result summary) and
// persists the board. An empty status leaves the current status unchanged,
// so a result summary can be recorded without restating the status.
// It returns os.ErrNotExist when the task is unknown.
func (b *TaskBoard) UpdateTaskStatus(rootThreadID, taskID, status, resultSummary string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	data, err := b.load(rootThreadID)
	if err != nil {
		return err
	}
	for i := range data.Tasks {
		if data.Tasks[i].ID != taskID {
			continue
		}
		if status != "" {
			data.Tasks[i].Status = status
		}
		if resultSummary != "" {
			data.Tasks[i].ResultSummary = resultSummary
		}
		data.Tasks[i].UpdatedAt = time.Now().UTC()
		return b.save(rootThreadID, data)
	}
	return os.ErrNotExist
}

// GetTask returns a copy of the task with taskID on root's board, or
// os.ErrNotExist when it is unknown.
func (b *TaskBoard) GetTask(rootThreadID, taskID string) (*Task, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	data, err := b.load(rootThreadID)
	if err != nil {
		return nil, err
	}
	for i := range data.Tasks {
		if data.Tasks[i].ID == taskID {
			task := data.Tasks[i]
			return &task, nil
		}
	}
	return nil, os.ErrNotExist
}

// UpdateTaskTitle rewrites a task's title and persists the board. It
// returns os.ErrNotExist when the task is unknown.
func (b *TaskBoard) UpdateTaskTitle(rootThreadID, taskID, title string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	data, err := b.load(rootThreadID)
	if err != nil {
		return err
	}
	for i := range data.Tasks {
		if data.Tasks[i].ID != taskID {
			continue
		}
		data.Tasks[i].Title = title
		data.Tasks[i].UpdatedAt = time.Now().UTC()
		return b.save(rootThreadID, data)
	}
	return os.ErrNotExist
}

// ClaimTask atomically transitions a pending task to in_progress and
// records assigneeThreadID as the claimer, so parallel delegates cannot
// double-grab (PLAN.md §3). An empty taskID claims the first pending task
// in board order. Returns os.ErrNotExist for an unknown taskID and
// ErrNotClaimable when the target (or the board) has no pending task.
func (b *TaskBoard) ClaimTask(rootThreadID, taskID, assigneeThreadID string) (*Task, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	data, err := b.load(rootThreadID)
	if err != nil {
		return nil, err
	}
	for i := range data.Tasks {
		task := &data.Tasks[i]
		if taskID != "" {
			if task.ID != taskID {
				continue
			}
			if task.Status != TaskPending {
				return nil, ErrNotClaimable
			}
		} else if task.Status != TaskPending {
			continue
		}
		prevStatus, prevAssignee := task.Status, task.AssigneeThreadID
		task.Status = TaskInProgress
		task.AssigneeThreadID = assigneeThreadID
		task.UpdatedAt = time.Now().UTC()
		claimed := *task
		if err := b.save(rootThreadID, data); err != nil {
			task.Status, task.AssigneeThreadID = prevStatus, prevAssignee
			return nil, err
		}
		return &claimed, nil
	}
	if taskID != "" {
		return nil, os.ErrNotExist
	}
	return nil, ErrNotClaimable // no pending task on the board
}

// ListPlans returns copies of every plan owned by rootThreadID in board
// (creation) order.
func (b *TaskBoard) ListPlans(rootThreadID string) ([]Plan, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	data, err := b.load(rootThreadID)
	if err != nil {
		return nil, err
	}
	plans := make([]Plan, len(data.Plans))
	copy(plans, data.Plans)
	return plans, nil
}

// emitPlanUpdate broadcasts a plan_update event carrying the whole-board
// snapshot for the root of threadID. A snapshot failure is logged, not
// fatal: the TUI's 400ms poll reconcile is the fallback (PLAN.md §5).
func (s *System) emitPlanUpdate(threadID string, emit func(StreamEvent)) {
	if s.boards == nil {
		return
	}
	root := rootThreadID(threadID)
	snap, err := s.boards.Snapshot(root)
	if err != nil {
		s.logMsg("[PLAN] snapshot failed for root %s: %v", shortID(root), err)
		return
	}
	emit(StreamEvent{Type: "plan_update", ThreadID: root, Result: snap})
}

// Snapshot returns the board for rootThreadID as JSON — the payload carried
// by plan_update events (whole snapshot, not deltas).
// Shape: {"plan": <Plan|null>, "tasks": [<Task>, ...]}
func (b *TaskBoard) Snapshot(rootThreadID string) (string, error) {
	return b.SnapshotPlan(rootThreadID, "")
}

// SnapshotPlan returns the same shape as Snapshot, scoped to planID: the
// plan plus its tasks only. An empty planID selects the latest plan (the
// same pick as GetPlan); an unknown planID returns os.ErrNotExist. An
// empty board yields {"plan":null,"tasks":[]}.
func (b *TaskBoard) SnapshotPlan(rootThreadID, planID string) (string, error) {
	if b == nil {
		return "", os.ErrInvalid
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	data, err := b.load(rootThreadID)
	if err != nil {
		return "", err
	}
	var plan *Plan
	if planID == "" {
		plan, _ = b.planForSnapshot(data)
	} else {
		for i := range data.Plans {
			if data.Plans[i].ID == planID {
				plan = &data.Plans[i]
				break
			}
		}
		if plan == nil {
			return "", os.ErrNotExist
		}
	}
	tasks := make([]Task, 0, len(data.Tasks))
	for _, t := range data.Tasks {
		if plan == nil || t.PlanID == plan.ID {
			tasks = append(tasks, t)
		}
	}
	raw, err := json.Marshal(struct {
		Plan  *Plan  `json:"plan"`
		Tasks []Task `json:"tasks"`
	}{Plan: plan, Tasks: tasks})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// planForSnapshot picks the same plan GetPlan would. Caller holds b.mu.
func (b *TaskBoard) planForSnapshot(data *boardData) (*Plan, error) {
	if len(data.Plans) == 0 {
		return nil, nil
	}
	latest := data.Plans[0]
	for _, p := range data.Plans[1:] {
		if p.CreatedAt.After(latest.CreatedAt) {
			latest = p
		}
	}
	return &latest, nil
}
