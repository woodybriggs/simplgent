package main

import (
	"fmt"
	"simplgent"
	"strings"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var (
	approvalBorder = lipgloss.Color(colAmber)
	approvalTitle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(colAmber))
	riskStyles     = map[string]lipgloss.Style{
		"safe":      lipgloss.NewStyle().Foreground(lipgloss.Color(colGreen)),
		"moderate":  lipgloss.NewStyle().Foreground(lipgloss.Color(colAmber)).Bold(true),
		"dangerous": lipgloss.NewStyle().Foreground(lipgloss.Color(colRed)).Bold(true),
	}
)

// refreshApprovals syncs the pending approvals from the system. Polling as
// well as reacting to events matters: background tasks stream no events,
// but their approval requests still need answering.
func (m *model) refreshApprovals() {
	next := m.system.PendingApprovals()
	changed := len(next) != len(m.approvals)
	for i := 0; !changed && i < len(next); i++ {
		changed = next[i].ID != m.approvals[i].ID
	}
	if !changed {
		return
	}
	m.approvals = next
	m.recalcLayout() // the approval box replaces the input and changes height
	m.updateViewportContent()
}

// awaitingApproval reports whether a tool call is waiting on the user.
func (m *model) awaitingApproval(callID string) bool {
	for _, a := range m.approvals {
		if a.ToolCallID == callID && callID != "" {
			return true
		}
	}
	return false
}

// updateApproval handles keys while an approval is shown: y/a/n answer the
// oldest request; esc still stops the turn; chat scrolling keeps working so
// the user can read the context. Everything else is ignored, so a stray
// keystroke can neither approve nor end up in the input.
func (m *model) updateApproval(msg tea.KeyMsg) (tea.Cmd, bool) {
	req := m.approvals[0]
	var d simplgent.ApprovalDecision
	switch msg.String() {
	case "y", "Y":
		d = simplgent.Allow
	case "a", "A":
		d = simplgent.AllowSession
	case "n", "N":
		d = simplgent.Deny
	case "ctrl+c", "esc":
		return nil, false // fall through to normal handling (quit / stop turn)
	case "pgup", "pgdown", "up", "down":
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		m.followTail = m.vp.AtBottom()
		return cmd, true
	default:
		return nil, true
	}
	m.system.ResolveApproval(req.ID, d)
	m.refreshApprovals()
	return nil, true
}

// renderApproval draws the oldest pending request, in place of the input box.
func (m *model) renderApproval(width int) string {
	req := m.approvals[0]
	innerW := max(width-4, 10)

	who := lipgloss.NewStyle().Foreground(lipgloss.Color(colPink)).Render("◆ " + req.Agent)
	if req.ThreadID != m.threadID {
		who += dimStyle.Render(" (background task)")
	}
	head := approvalTitle.Render("⚠ approve?") + "  " + who + dimStyle.Render(" wants to run ") + toolName.Render(req.Tool)
	if req.Risk != "" {
		rs, ok := riskStyles[req.Risk]
		if !ok {
			rs = dimStyle
		}
		head += dimStyle.Render(" · ") + rs.Render(req.Risk+" risk")
	}
	if n := len(m.approvals) - 1; n > 0 {
		head += dimStyle.Render(fmt.Sprintf("  (+%d more waiting)", n))
	}

	// Show the arguments, capped so a huge call cannot push the chat off
	// screen; the full call is in the chat above (for the active thread).
	args := formatToolArgs(req.Arguments, innerW-2)
	maxLines := max(m.height/3, 3)
	if len(args) > maxLines {
		extra := len(args) - maxLines + 1
		args = append(args[:maxLines-1], faintStyle.Render(fmt.Sprintf("… +%d more lines", extra)))
	}
	lines := []string{head}
	for _, l := range args {
		lines = append(lines, "  "+l)
	}

	hint := func(k, d string) string { return keyStyle.Render(k) + " " + keyDescStyle.Render(d) }
	lines = append(lines, hint("y", "allow")+"  "+hint("a", "always allow "+req.Scope+" (this session)")+"  "+hint("n", "deny"))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(approvalBorder).
		Padding(0, 1).
		Width(max(width-2, 1)).
		Render(strings.Join(lines, "\n"))
}
