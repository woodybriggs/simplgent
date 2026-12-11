package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"simplgent"

	"github.com/charmbracelet/lipgloss"
)

// --- Plan sidebar (PLAN.md "TUI Sidebar UX Design") ---
//
// The sidebar shows the active plan (one row per task) above the running
// delegates; the panel title switches PLAN/TASKS accordingly. Everything in
// this file is pure so plan_test.go can exercise it without a live TUI.

// rowKind distinguishes plan-task rows from running-delegate rows in the
// flattened, selectable sidebar list.
type rowKind int

const (
	rowTask rowKind = iota
	rowDelegate
)

// planRow is one flattened sidebar row. id anchors the selection across
// rebuilds so the 400ms poll never shuffles the cursor (PLAN.md interaction:
// "anchored by task ID, not index").
type planRow struct {
	id    string // task ID, or thread ID for delegate rows
	kind  rowKind
	task  simplgent.Task // rowTask only
	agent string         // rowDelegate only
}

// planSnapshot is the plan_update payload: a whole-board snapshot keyed to
// the root thread, {"plan": <Plan|null>, "tasks": [<Task>, ...]}.
type planSnapshot struct {
	Plan  *simplgent.Plan  `json:"plan"`
	Tasks []simplgent.Task `json:"tasks"`
}

// parsePlanSnapshot decodes the plan_update payload. A malformed snapshot
// is an error so callers keep the last good state instead of blanking the
// sidebar.
func parsePlanSnapshot(raw string) (planSnapshot, error) {
	var snap planSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return planSnapshot{}, err
	}
	return snap, nil
}

// buildPlanRows flattens plan tasks (board order) and running delegates
// into the selectable sidebar list; delegates always come last.
func buildPlanRows(tasks []simplgent.Task, delegates []taskEntry) []planRow {
	rows := make([]planRow, 0, len(tasks)+len(delegates))
	for _, t := range tasks {
		rows = append(rows, planRow{id: t.ID, kind: rowTask, task: t})
	}
	for _, d := range delegates {
		rows = append(rows, planRow{id: d.id, kind: rowDelegate, agent: d.agent})
	}
	return rows
}

// taskGlyph maps a task status to its status glyph and colour (PLAN.md
// glyph table: · pending, ⏸ claimed, ▶ in_progress, ✓ done, ✗ failed,
// ⊘ blocked). A claimed task (in_progress + assignee) reads amber; an
// unclaimed one reads as live aqua.
func taskGlyph(status, assignee string) (glyph, color string) {
	switch status {
	case simplgent.TaskInProgress:
		if assignee != "" {
			return "⏸", colAmber
		}
		return "▶", colAccent2
	case simplgent.TaskDone:
		return "✓", colGreen
	case simplgent.TaskFailed:
		return "✗", colRed
	case simplgent.TaskBlocked:
		return "⊘", colRed
	case simplgent.TaskCancelled:
		return "⊘", colDim
	default: // pending (and any unknown status)
		return "·", colDim
	}
}

// planProgress counts completed tasks over the board total.
func planProgress(tasks []simplgent.Task) (done, total int) {
	for _, t := range tasks {
		if t.Status == simplgent.TaskDone {
			done++
		}
	}
	return done, len(tasks)
}

// currentTaskID returns the task assigned to threadID — the row to mark as
// current work when viewing a thread. Empty when nothing matches (e.g. the
// root thread itself is never an assignee), in which case the renderer
// falls back to the status glyphs alone.
func currentTaskID(tasks []simplgent.Task, threadID string) string {
	if threadID == "" {
		return ""
	}
	for _, t := range tasks {
		if t.AssigneeThreadID == threadID {
			return t.ID
		}
	}
	return ""
}

// shortThreadID renders a thread ID for the narrow assignee column: the
// last path segment (children are "<parent>.<child>"), first 6 chars.
func shortThreadID(id string) string {
	if i := strings.LastIndex(id, "."); i >= 0 {
		id = id[i+1:]
	}
	if len(id) > 6 {
		return id[:6]
	}
	return id
}

// rowState is the per-row render input: cursor position, whether the row
// is the viewed thread's own work, and whether its assignee is a live
// delegate (spinner glyph).
type rowState struct {
	selected bool
	current  bool
	live     bool
	frame    int
}

// renderTaskRow draws one plan task row: selection marker, status glyph,
// title (truncated to width), and the assignee suffix when the column is
// wide enough (PLAN.md inner-width breakpoints: suffix at ≥34 cols).
func renderTaskRow(r planRow, width int, st rowState) string {
	glyph, col := taskGlyph(r.task.Status, r.task.AssigneeThreadID)
	if st.live && r.task.Status == simplgent.TaskInProgress {
		glyph = spinnerFrames[st.frame%len(spinnerFrames)]
	}
	glyphStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(col))

	suffix := ""
	if width >= 34 && r.task.AssigneeThreadID != "" {
		suffix = " " + dimStyle.Render("@"+shortThreadID(r.task.AssigneeThreadID))
	}
	marker := "  "
	if st.selected {
		marker = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(colAccent2)).Render("▸ ")
	}
	// Budget: marker + glyph + space + suffix; the title takes the rest.
	titleW := max(width-lipgloss.Width(marker)-2-lipgloss.Width(suffix), 4)
	title := wrapOneLine(r.task.Title, titleW)
	titleStyle := textStyle
	switch {
	case r.task.Status == simplgent.TaskDone:
		titleStyle = dimStyle // done rows recede
	case st.current:
		titleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(colAccent))
	}
	return marker + glyphStyle.Render(glyph) + " " + titleStyle.Render(title) + suffix
}

// renderProgressBar renders a done/total bar of exactly width cells.
func renderProgressBar(done, total, width int) string {
	if total <= 0 || width <= 0 {
		return ""
	}
	filled := done * width / total
	if done > 0 && filled == 0 {
		filled = 1 // a started plan always shows at least one cell
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(colGreen)).Render(strings.Repeat("█", filled)) +
		faintStyle.Render(strings.Repeat("░", width-filled))
}

// renderPlanHeader draws the plan panel header: "▸ title  3/7", an optional
// progress bar when the column is wide enough (≥30 cols), and the
// empty/all-done states (PLAN.md: "no plan yet" / "all tasks complete").
func renderPlanHeader(title string, tasks []simplgent.Task, width int) []string {
	done, total := planProgress(tasks)
	count := fmt.Sprintf("%d/%d", done, total)
	head := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(colAccent2)).
		Render("▸ "+wrapOneLine(title, max(width-lipgloss.Width(count)-5, 4))) +
		"  " + dimStyle.Render(count)
	out := []string{head}
	if width >= 30 && total > 0 {
		out = append(out, renderProgressBar(done, total, width))
	}
	switch {
	case total == 0:
		out = append(out, faintStyle.Render("no tasks yet"))
	case done == total:
		out = append(out, dimStyle.Render("all tasks complete"))
	}
	return out
}
