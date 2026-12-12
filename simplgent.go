package simplgent

import (
	"io"
	"simplgent/internal/core"
	"simplgent/internal/llm"
	"simplgent/internal/store"
)

// System is the core agent system.
type System = core.System

// StreamEvent is emitted by HandleMessage for each meaningful occurrence.
type StreamEvent = core.StreamEvent

// Usage carries the per-request token counts attached to a usage event.
type Usage = llm.Usage

// ThreadManager manages the lifecycle of all threads.
type ThreadManager = core.ThreadManager

// ManagedThread represents a running or completed thread.
type ManagedThread = core.ManagedThread

// ThreadResult holds the outcome of a managed thread.
type ThreadResult = core.ThreadResult

// Plan is a durable task board owned by a root thread.
type Plan = core.Plan

// Task is one flat entry in a Plan.
type Task = core.Task

// Task statuses (single source of truth: core.TaskStatuses).
const (
	TaskPending    = core.TaskPending
	TaskInProgress = core.TaskInProgress
	TaskBlocked    = core.TaskBlocked
	TaskDone       = core.TaskDone
	TaskFailed     = core.TaskFailed
	TaskCancelled  = core.TaskCancelled
)

// GetPlan returns the most recent plan owned by rootThreadID (nil when none).
func GetPlan(s *System, rootThreadID string) (*Plan, error) { return s.GetPlan(rootThreadID) }

// RootThreadID maps any thread ID to its root thread: child IDs are
// "<parent>.<child>", so the root is the prefix before the first dot.
// Plans are keyed to the root; frontends viewing a child must resolve it.
func RootThreadID(threadID string) string { return core.RootThreadID(threadID) }

// ThreadStatus represents the state of a managed thread.
type ThreadStatus = core.ThreadStatus

// Thread status constants.
const (
	StatusRunning = core.StatusRunning
	StatusStopped = core.StatusStopped
)

// Notification is sent when a background thread changes state.
type Notification = core.Notification

// ThreadInfo summarizes a stored root thread.
type ThreadInfo = store.ThreadInfo

// StoredMessage is one persisted message of a thread's history.
type StoredMessage = store.StoredMessage

// CompactionPrefix starts the summary message left by history compaction.
const CompactionPrefix = store.CompactionPrefix

// ApprovalRequest asks the user whether a tool call may run.
type ApprovalRequest = core.ApprovalRequest

// ApprovalDecision is the user's answer to an ApprovalRequest.
type ApprovalDecision = core.ApprovalDecision

// Approval decisions.
const (
	Deny         = core.Deny
	Allow        = core.Allow
	AllowSession = core.AllowSession
)

// Server is the HTTP server for the agent system.
type Server = core.Server

// NewSystem creates a new agent system from a base directory containing agents/ and tools/.
func NewSystem(baseDir string, storeDir string, logWriter io.Writer) (*System, error) {
	return core.NewSystem(baseDir, storeDir, logWriter)
}

// NewServer creates a new HTTP server for the given system.
func NewServer(system *System) *Server {
	return core.NewServer(system)
}
