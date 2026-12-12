package core

import (
	"fmt"
	"strings"
)

// formatTaskRow renders one list_tasks row. Field order follows the tool
// spec (tools/list_tasks.md): the full task ID first — full, not shortID,
// because check_task/await_task resolve task IDs exactly — then agent,
// status, and a brief summary of the task's outcome.
//
// The summary is read only after the thread's done channel closes, which
// happens-after the result write, so it is race-free; a still-running
// thread simply shows an empty summary without blocking the listing.
func formatTaskRow(mt *ManagedThread) string {
	summary := ""
	select {
	case <-mt.done:
		if mt.result.Content != "" {
			summary = truncate(mt.result.Content, 80)
		} else if mt.result.Error != nil {
			summary = truncate(mt.result.Error.Error(), 80)
		}
	default:
	}
	return fmt.Sprintf("- %s  agent=%s  status=%s  summary=%s", mt.ID, mt.Agent, mt.Status, summary)
}

// renderTaskList renders the list_tasks result: "No tasks." when nothing is
// tracked, otherwise one row per thread.
func renderTaskList(all []*ManagedThread) string {
	if len(all) == 0 {
		return "No tasks."
	}
	var sb strings.Builder
	for _, mt := range all {
		sb.WriteString(formatTaskRow(mt))
		sb.WriteByte('\n')
	}
	return sb.String()
}
