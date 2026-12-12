package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"simplgent"
)

// planSnapshot is the plan_update payload: a whole-board snapshot keyed to
// the root thread, {"plan": <Plan|null>, "tasks": [<Task>, ...]} — the same
// document the TUI used to poll (read twin of core.emitPlanUpdate).
type planSnapshot struct {
	Plan  *simplgent.Plan  `json:"plan"`
	Tasks []simplgent.Task `json:"tasks"`
}

// formatPlanTable renders a plan_update snapshot as a compact, plain-text
// table for the CLI. It returns "" when there is nothing to show (no plan
// and no tasks) and an error only for a malformed payload, so the caller
// can surface bad data instead of silently dropping it.
//
// Output shape (leading newline separates it from streaming text):
//
//	[plan] Title (active) 2/5 done
//	  ✓ done task
//	  ▶ live task
func formatPlanTable(raw string) (string, error) {
	var snap planSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return "", fmt.Errorf("plan snapshot decode: %w", err)
	}
	if snap.Plan == nil && len(snap.Tasks) == 0 {
		return "", nil
	}

	done := 0
	for _, t := range snap.Tasks {
		if t.Status == simplgent.TaskDone {
			done++
		}
	}

	var b strings.Builder
	b.WriteString("\n[plan] ")
	if snap.Plan != nil {
		fmt.Fprintf(&b, "%s (%s) ", snap.Plan.Title, snap.Plan.Status)
	}
	fmt.Fprintf(&b, "%d/%d done\n", done, len(snap.Tasks))
	for _, t := range snap.Tasks {
		fmt.Fprintf(&b, "  %s %s\n", taskGlyph(t.Status, t.AssigneeThreadID), t.Title)
	}
	return b.String(), nil
}

// taskGlyph maps a task status to its compact glyph. The table matches the
// TUI's glyph vocabulary (· pending, ⏸ claimed, ▶ in_progress, ✓ done,
// ✗ failed, ⊘ blocked/cancelled) so the two surfaces read the same; a
// claimed task (in_progress + assignee) reads ⏸, a live one ▶.
func taskGlyph(status, assignee string) string {
	switch status {
	case simplgent.TaskInProgress:
		if assignee != "" {
			return "⏸"
		}
		return "▶"
	case simplgent.TaskDone:
		return "✓"
	case simplgent.TaskFailed:
		return "✗"
	case simplgent.TaskBlocked, simplgent.TaskCancelled:
		return "⊘"
	default: // pending (and any unknown status)
		return "·"
	}
}
