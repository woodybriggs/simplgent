package main

import (
	"encoding/json"
	"fmt"
	"simplgent"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// historyToMessages rebuilds the chat view from a stored thread, the same
// shape live stream events produce. It returns the messages, the agent the
// thread ended on, and the user-turn and tool-call counts.
func historyToMessages(hist []simplgent.StoredMessage, agent string) (msgs []message, endAgent string, turns, tools int) {
	toolIdx := map[string]int{} // tool call ID -> index in msgs
	for _, h := range hist {
		switch h.Role {
		case "user":
			for _, p := range h.Content {
				if p.Type != "text" {
					continue
				}
				if strings.HasPrefix(p.Text, simplgent.CompactionPrefix) {
					msgs = append(msgs, message{role: "note", content: "earlier messages were compacted", done: true})
					continue
				}
				turns++
				msgs = append(msgs, message{role: "user", content: p.Text, done: true})
			}
		case "assistant":
			for _, p := range h.Content {
				switch p.Type {
				case "text":
					if strings.TrimSpace(p.Text) != "" {
						msgs = append(msgs, message{role: "assistant", content: p.Text, agent: agent, done: true})
					}
				case "tool_call":
					var tc struct {
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					}
					// A corrupt stored tool_call part still counts as a
					// tool call and later tool_results must still line up,
					// so keep the row; show the raw payload as args instead
					// of silently rendering a nameless, argless call.
					if err := json.Unmarshal([]byte(p.Text), &tc); err != nil {
						tc.Function.Arguments = p.Text
					}
					tools++
					toolIdx[p.ID] = len(msgs)
					msgs = append(msgs, message{
						role:    "tool",
						content: tc.Function.Name,
						args:    tc.Function.Arguments,
						callID:  p.ID,
						done:    true,
					})
				}
			}
		case "tool":
			for _, p := range h.Content {
				if p.Type != "tool_result" {
					continue
				}
				// Agent swaps are stored as a synthetic tool result carrying the new agent.
				if h.Agent != "" && strings.HasPrefix(p.ID, "swap_") {
					agent = h.Agent
					msgs = append(msgs, message{role: "swap", content: agent, done: true})
					continue
				}
				if i, ok := toolIdx[p.ID]; ok {
					msgs[i].result = p.Text
				}
			}
		}
	}
	return msgs, agent, turns, tools
}

// loadThread replaces the chat view with a stored thread's history; the
// next message sent continues that thread.
func (m *model) loadThread(threadID string) error {
	hist, err := m.system.LoadThread(threadID)
	if err != nil {
		return err
	}
	m.messages, m.agent, m.turns, m.toolCalls = historyToMessages(hist, m.system.DefaultAgent())
	m.threadID = threadID
	m.err = nil
	m.followTail = true
	m.bgBusy = false // the busy observation belonged to the previous view
	// Plans are keyed to the root thread; refetch for the newly viewed one.
	m.plan, m.planTasks, m.planSrc = nil, nil, ""
	m.refreshPlan()
	m.rebuildRows()
	m.updateViewportContent()
	return nil
}

// newThread starts a fresh conversation.
func (m *model) newThread() {
	m.messages = nil
	m.threadID = ""
	m.agent = ""
	m.turns, m.toolCalls = 0, 0
	m.err = nil
	m.followTail = true
	m.bgBusy = false
	m.plan, m.planTasks, m.planSrc = nil, nil, ""
	m.rebuildRows()
	m.updateViewportContent()
}

// resolveThread finds a stored thread by ID or unique ID prefix.
func resolveThread(sys *simplgent.System, ref string) (string, error) {
	threads, err := sys.ListThreads()
	if err != nil {
		return "", err
	}
	if ref == "" {
		if len(threads) == 0 {
			return "", fmt.Errorf("no threads to continue")
		}
		return threads[0].ID, nil
	}
	var match string
	for _, t := range threads {
		if t.ID == ref {
			return t.ID, nil
		}
		if strings.HasPrefix(t.ID, ref) {
			if match != "" {
				return "", fmt.Errorf("thread prefix %q is ambiguous", ref)
			}
			match = t.ID
		}
	}
	if match == "" {
		return "", fmt.Errorf("no thread matches %q", ref)
	}
	return match, nil
}

// --- Picker ---

func (m *model) openPicker() {
	threads, err := m.system.ListThreads()
	if err != nil {
		m.err = err
		m.updateViewportContent()
		return
	}
	m.threadList = threads
	m.pickSel = 0
	for i, t := range threads {
		if t.ID == m.threadID {
			m.pickSel = i
		}
	}
	m.picking = true
}

func (m *model) movePicker(d int) {
	if n := len(m.threadList); n > 0 {
		m.pickSel = min(max(m.pickSel+d, 0), n-1)
	}
}

func relTime(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
	return t.Format("Jan 2")
}

// renderPicker draws the thread list in a w×h box, two rows per thread,
// scrolled to keep the selection visible.
func (m *model) renderPicker(w, h int) string {
	if len(m.threadList) == 0 {
		return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center,
			dimStyle.Render("no saved threads yet"))
	}
	hint := dimStyle.Render("↑↓ select  ") + keyStyle.Render("enter") + dimStyle.Render(" resume  ") + keyStyle.Render("esc") + dimStyle.Render(" cancel")
	rows := max((h-2)/2, 1)
	start := 0
	if m.pickSel >= rows {
		start = m.pickSel - rows + 1
	}
	lines := []string{hint, ""}
	for i := start; i < len(m.threadList) && i < start+rows; i++ {
		t := m.threadList[i]
		title := t.Title
		if title == "" {
			title = "(no messages)"
		}
		meta := fmt.Sprintf("%s · %s · %d msgs", t.ID[:min(8, len(t.ID))], relTime(t.Updated), t.Messages)
		if t.ID == m.threadID {
			meta += " · current"
		}
		marker, titleStyle := "  ", textStyle
		if i == m.pickSel {
			marker = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(colAccent2)).Render("▸ ")
			titleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(colAccent2))
		}
		lines = append(lines,
			marker+titleStyle.Render(wrapOneLine(title, w-2)),
			"  "+faintStyle.Render(wrapOneLine(meta, w-2)))
	}
	return strings.Join(lines, "\n")
}
