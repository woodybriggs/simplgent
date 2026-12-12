package core

import (
	"strings"
	"testing"
)

// TestRenderTaskListEmpty pins the empty-state output of list_tasks.
func TestRenderTaskListEmpty(t *testing.T) {
	if got := renderTaskList(nil); got != "No tasks." {
		t.Errorf("renderTaskList(nil) = %q, want %q", got, "No tasks.")
	}
}

// TestFormatTaskRowPutsTaskIDFirst verifies the row layout promised by the
// tool spec (tools/list_tasks.md): task ID first, then agent, status, and
// summary. The ID must be the full task ID — check_task/await_task resolve
// IDs exactly, so a truncated shortID would not be usable.
func TestFormatTaskRowPutsTaskIDFirst(t *testing.T) {
	mt := &ManagedThread{
		ID:     "edfc4019-d735-4ad3-9b1a-b90b0a86fcb5",
		Agent:  "coder",
		Status: StatusRunning,
	}

	row := formatTaskRow(mt)

	wantPrefix := "- edfc4019-d735-4ad3-9b1a-b90b0a86fcb5  agent=coder  status=running"
	if !strings.HasPrefix(row, wantPrefix) {
		t.Errorf("row = %q, want prefix %q", row, wantPrefix)
	}
	// Field order: agent < status < summary.
	agentIdx := strings.Index(row, " agent=")
	statusIdx := strings.Index(row, " status=")
	summaryIdx := strings.Index(row, " summary=")
	if !(agentIdx < statusIdx && statusIdx < summaryIdx) {
		t.Errorf("field order wrong in %q: agent=%d status=%d summary=%d", row, agentIdx, statusIdx, summaryIdx)
	}
	// A running thread has no result yet, so the summary is empty.
	if !strings.HasSuffix(row, " summary=") {
		t.Errorf("row = %q, want empty summary suffix", row)
	}
}

// TestFormatTaskRowSummaryAfterDone verifies that a finished thread's result
// shows up as the summary field, truncated to a single brief line.
func TestFormatTaskRowSummaryAfterDone(t *testing.T) {
	done := make(chan struct{})
	close(done)
	mt := &ManagedThread{
		ID:     "task-42",
		Agent:  "first",
		Status: StatusStopped,
		result: ThreadResult{Content: "shipped the fix\nwith details"},
		done:   done,
	}

	row := formatTaskRow(mt)

	want := "- task-42  agent=first  status=stopped  summary=shipped the fix with details"
	if row != want {
		t.Errorf("row = %q, want %q", row, want)
	}
}
