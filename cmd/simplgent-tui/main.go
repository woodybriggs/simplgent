package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"simplgent"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
)

// --- Palette ---

const (
	colAccent  = "#7C5CFF" // violet
	colAccent2 = "#00E5C7" // aqua
	colPink    = "#FF5CAA"
	colAmber   = "#FFB547"
	colGreen   = "#5CFF9D"
	colRed     = "#FF5C6C"
	colText    = "#E8E6F2"
	colDim     = "#6C6A85"
	colFaint   = "#3A3856"
	colCode    = "#9AE6B4"
)

var (
	dimStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color(colDim))
	faintStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(colFaint))
	textStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color(colText))
	codeStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color(colCode))
	errStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color(colRed)).Bold(true)

	userBar      = lipgloss.NewStyle().Foreground(lipgloss.Color(colAccent2)).Bold(true)
	assistantBar = lipgloss.NewStyle().Foreground(lipgloss.Color(colPink)).Bold(true)
	toolBar      = lipgloss.NewStyle().Foreground(lipgloss.Color(colAmber))
	toolName     = lipgloss.NewStyle().Foreground(lipgloss.Color(colAmber)).Bold(true)

	keyStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color(colText)).Background(lipgloss.Color(colFaint)).Padding(0, 1)
	keyDescStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(colDim))

	panelTitle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(colText))

	keyArgStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(colAmber))

	thinkingBar  = lipgloss.NewStyle().Foreground(lipgloss.Color(colFaint))
	thinkingHead = lipgloss.NewStyle().Foreground(lipgloss.Color(colDim)).Italic(true)
	thinkingText = lipgloss.NewStyle().Foreground(lipgloss.Color(colDim)).Italic(true)
)

// thinkingTail is how many of its latest lines a thinking block shows while it
// streams. Once done it folds to one summary line unless ctrl+o expands it.
const thinkingTail = 6

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// --- Helpers ---

func hexToRGB(h string) (int, int, int) {
	var r, g, b int
	fmt.Sscanf(strings.TrimPrefix(h, "#"), "%02x%02x%02x", &r, &g, &b)
	return r, g, b
}

// gradient renders s with a horizontal colour gradient from a to b.
func gradient(s, a, b string, bold bool) string {
	runes := []rune(s)
	if len(runes) == 0 {
		return ""
	}
	r1, g1, b1 := hexToRGB(a)
	r2, g2, b2 := hexToRGB(b)
	var sb strings.Builder
	for i, r := range runes {
		t := 0.0
		if len(runes) > 1 {
			t = float64(i) / float64(len(runes)-1)
		}
		c := fmt.Sprintf("#%02x%02x%02x",
			int(float64(r1)+(float64(r2-r1))*t),
			int(float64(g1)+(float64(g2-g1))*t),
			int(float64(b1)+(float64(b2-b1))*t))
		sb.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(c)).Bold(bold).Render(string(r)))
	}
	return sb.String()
}

func wrap(text string, width int) string {
	if width < 1 {
		return text
	}
	return lipgloss.NewStyle().Width(width).Render(text)
}

func trimLines(s string) []string {
	return strings.Split(strings.TrimRight(s, "\n"), "\n")
}

// withBar prefixes every line of block with a coloured bar.
func withBar(block string, bar lipgloss.Style, glyph string) string {
	lines := trimLines(block)
	for i, l := range lines {
		lines[i] = bar.Render(glyph) + " " + l
	}
	return strings.Join(lines, "\n")
}

// renderBody renders a message's markdown, reusing the cached output when
// neither the content nor the width has changed since the last render.
func renderBody(msg *message, width int) string {
	if msg.rendered == "" || msg.renderedSrc != msg.content || msg.renderedW != width {
		msg.rendered = renderMarkdown(msg.content, width)
		msg.renderedSrc = msg.content
		msg.renderedW = width
	}
	return msg.rendered
}

// parseToolArgs decodes a tool call's raw JSON arguments into sorted keys and
// display strings. ok is false when raw is not a JSON object.
func parseToolArgs(raw string) (keys []string, vals map[string]string, ok bool) {
	var args map[string]any
	if json.Unmarshal([]byte(raw), &args) != nil {
		return nil, nil, false
	}
	vals = make(map[string]string, len(args))
	for k, a := range args {
		v, isStr := a.(string)
		if !isStr {
			b, _ := json.Marshal(a)
			v = string(b)
		}
		vals[k] = strings.ReplaceAll(v, "\t", "    ")
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, vals, true
}

// inlineToolArgs renders the arguments as " k=v k=v" when they are all
// single-line and fit in width. An empty argument list fits trivially.
func inlineToolArgs(raw string, width int) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" || raw == "null" {
		return "", true
	}
	keys, vals, ok := parseToolArgs(raw)
	if !ok {
		return "", false
	}
	parts := make([]string, len(keys))
	for i, k := range keys {
		if strings.Contains(vals[k], "\n") {
			return "", false
		}
		parts[i] = k + "=" + vals[k]
	}
	one := strings.Join(parts, " ")
	if lipgloss.Width(one) > width {
		return "", false
	}
	return " " + dimStyle.Render(one), true
}

// formatToolArgs lays out the arguments in full as a block, wrapped to
// width: "key: value" when the value is one short line, otherwise a "key:"
// line with the value wrapped beneath.
func formatToolArgs(raw string, width int) []string {
	width = max(width, 10)
	keys, vals, ok := parseToolArgs(raw)
	if !ok {
		return wrapPlain(raw, width) // not an object: show it verbatim
	}
	var out []string
	for _, k := range keys {
		v := vals[k]
		if !strings.Contains(v, "\n") && lipgloss.Width(k+": "+v) <= width {
			out = append(out, keyArgStyle.Render(k+":")+" "+dimStyle.Render(v))
			continue
		}
		out = append(out, keyArgStyle.Render(k+":"))
		for _, l := range wrapPlain(v, width-2) {
			out = append(out, "  "+l)
		}
	}
	return out
}

// wrapPlain wraps unstyled text to width (breaking long words) and dims it.
func wrapPlain(s string, width int) []string {
	lines := strings.Split(xansi.Wrap(strings.TrimRight(s, "\n"), width, ""), "\n")
	for i, l := range lines {
		lines[i] = dimStyle.Render(l)
	}
	return lines
}

// --- Focus ---

type focusArea int

const (
	focusChat focusArea = iota
	focusSidebar
	focusInput
)

// --- Types ---

type message struct {
	role    string // user, assistant, thinking, tool, swap
	content string
	args    string // tool call arguments, raw JSON
	result  string // tool result, once received
	callID  string
	agent   string
	done    bool
	isErr   bool

	started time.Time     // thinking: when it began
	took    time.Duration // thinking: how long it ran, once done

	// markdown render cache
	rendered    string
	renderedSrc string
	renderedW   int
}

type taskEntry struct {
	id    string
	agent string
}

type logBuffer struct {
	mu      sync.Mutex
	builder strings.Builder
}

func (lb *logBuffer) Write(p []byte) (n int, err error) {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	return lb.builder.Write(p)
}

func (lb *logBuffer) String() string {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	return lb.builder.String()
}

type model struct {
	system    *simplgent.System
	threadID  string
	messages  []message
	input     textinput.Model
	vp        viewport.Model
	err       error
	streaming bool
	program   *tea.Program
	logs      *logBuffer
	width     int
	height    int

	agent      string
	frame      int
	started    time.Time
	toolCalls  int
	turns      int
	followTail bool

	showThinking bool // ctrl+o: expand finished thinking instead of folding it

	focus        focusArea
	tasks        []taskEntry // running delegates (sidebar bottom section)
	planRows     []planRow   // flattened selectable rows: plan tasks + delegates
	sidebarSelID string      // selection anchor; stable across poll rebuilds

	plan      *simplgent.Plan  // active plan for the viewed root, nil = none
	planTasks []simplgent.Task // its tasks, board order
	planSrc   string           // last applied snapshot; dirty guard for the poll
	planShown bool             // ctrl+p: show the plan section when a plan exists

	cancel context.CancelFunc // stops the running turn; nil when idle

	// Poll-based turn observability (design §4.8 risk 1): a supervisor
	// continuation runs with no stream attached to this view — set while the
	// viewed root is busy and we are idle, cleared when it goes quiet (which
	// triggers a history reload to pick up the continuation's output).
	bgBusy bool

	approvals []simplgent.ApprovalRequest // tool calls waiting on the user, oldest first

	// thread picker (ctrl+r)
	picking    bool
	threadList []simplgent.ThreadInfo
	pickSel    int
}

func initialModel() *model {
	lb := &logBuffer{}
	system, err := simplgent.NewSystem(".", "threads", lb)
	if err != nil {
		log.Fatal(err)
	}
	system.EnableApprovals()

	ti := textinput.New()
	ti.Placeholder = "Ask anything, delegate everything…"
	ti.Prompt = ""
	ti.CharLimit = 4000
	ti.Width = 80
	ti.PlaceholderStyle = dimStyle
	ti.TextStyle = textStyle
	ti.Cursor.Style = lipgloss.NewStyle().Foreground(lipgloss.Color(colAccent2))
	ti.Focus()

	return &model{
		system:     system,
		input:      ti,
		logs:       lb,
		focus:      focusInput,
		followTail: true,
		planShown:  true,
	}
}

type tickMsg time.Time
type pollMsg struct{}
type threadUpdateMsg struct {
	notifications []simplgent.Notification
}
type streamMsg struct {
	event simplgent.StreamEvent
}

func tick() tea.Cmd {
	return tea.Tick(80*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func pollLater(s *simplgent.System) tea.Cmd {
	return tea.Tick(400*time.Millisecond, func(time.Time) tea.Msg { return pollMsg{} })
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(textinput.Blink, pollLater(m.system))
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.recalcLayout()
		m.updateViewportContent()

	case tickMsg:
		m.frame++
		if m.streaming {
			return m, tick()
		}
		return m, nil

	case pollMsg:
		m.refreshSidebar()
		m.refreshApprovals()
		m.observeBackgroundTurn()
		return m, pollLater(m.system)

	case tea.KeyMsg:
		if m.picking {
			return m, m.updatePicker(msg)
		}
		if len(m.approvals) > 0 {
			if cmd, handled := m.updateApproval(msg); handled {
				return m, cmd
			}
		}
		switch msg.Type {
		case tea.KeyCtrlR:
			if !m.streaming {
				m.openPicker()
			}
			return m, nil
		case tea.KeyCtrlN:
			if !m.streaming {
				m.newThread()
			}
			return m, nil
		case tea.KeyTab:
			switch m.focus {
			case focusChat:
				m.focus = focusSidebar
				m.input.Blur()
			case focusSidebar:
				m.focus = focusInput
				cmds = append(cmds, m.input.Focus())
			case focusInput:
				m.focus = focusChat
				m.input.Blur()
			}
			return m, tea.Batch(cmds...)
		case tea.KeyCtrlC:
			return m, tea.Quit
		case tea.KeyCtrlO:
			m.showThinking = !m.showThinking
			m.updateViewportContent()
			return m, nil
		case tea.KeyCtrlL:
			m.messages = nil
			m.err = nil
			m.updateViewportContent()
			return m, nil
		case tea.KeyCtrlP:
			// Toggle the plan section of the sidebar and jump focus to it
			// when showing it (PLAN.md interaction: sidebar *is* the plan).
			m.planShown = !m.planShown
			if m.planShown && m.width >= 90 {
				m.focus = focusSidebar
				m.input.Blur()
			} else if !m.planShown && m.focus == focusSidebar {
				m.focus = focusInput
				cmds = append(cmds, m.input.Focus())
			}
			m.rebuildRows()
			return m, tea.Batch(cmds...)
		case tea.KeyUp, tea.KeyDown:
			if m.focus == focusSidebar && len(m.planRows) > 0 {
				// ID-anchored movement: selIndex is -1 when the anchored row
				// is gone (its delegate finished); the wrap below handles it.
				i := m.selIndex()
				if msg.Type == tea.KeyUp {
					if i--; i < 0 {
						i = len(m.planRows) - 1
					}
				} else if i++; i >= len(m.planRows) {
					i = 0
				}
				m.sidebarSelID = m.planRows[i].id
				return m, nil
			}
		case tea.KeyEnter:
			if m.focus == focusInput {
				text := m.input.Value()
				if strings.TrimSpace(text) == "" {
					return m, nil
				}
				if m.streaming {
					// The turn is still running: hand the message to the
					// thread's inbox; its loop folds it in at the next safe
					// point (or starts the next turn). threadID was set by
					// sendMessage before streaming became observable.
					m.system.QueueMessage(m.threadID, text)
					m.messages = append(m.messages, message{role: "user", content: text, done: true})
					m.input.Reset()
					m.followTail = true
					m.updateViewportContent()
					return m, nil
				}
				m.messages = append(m.messages, message{role: "user", content: text, done: true})
				m.input.Reset()
				m.err = nil
				// Messages left queued by a canceled turn go out with this
				// one, keeping their original order in history.
				if q := m.system.DrainQueued(m.threadID); q != "" {
					text = q + "\n" + text
				}
				m.streaming = true
				m.started = time.Now()
				m.turns++
				m.followTail = true
				m.updateViewportContent()
				m.sendMessage(text)
				return m, tick()
			}
			if m.focus == focusSidebar && len(m.planRows) > 0 {
				i := m.selIndex()
				if i < 0 {
					i = 0
				}
				if row := m.planRows[i]; row.kind == rowDelegate {
					m.switchToThread(row.id)
				}
				// Task rows: transcript jump / expansion lands in Phase 2.
				return m, nil
			}
		case tea.KeyEsc:
			// Stop the running turn. Only the agent talking to the user (and
			// any agent it is consulting via do_task) stops; delegated
			// background tasks keep running.
			if m.streaming && m.cancel != nil {
				m.cancel()
				return m, nil
			}
			if m.focus != focusInput {
				m.focus = focusInput
				return m, m.input.Focus()
			}
		}

	case streamMsg:
		m.handleEvent(msg.event)
		m.refreshApprovals()
		m.updateViewportContent()
		return m, nil
	}

	if m.focus == focusInput {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		cmds = append(cmds, cmd)
	}
	if _, isKey := msg.(tea.KeyMsg); !isKey || m.focus == focusChat {
		var vpCmd tea.Cmd
		m.vp, vpCmd = m.vp.Update(msg)
		cmds = append(cmds, vpCmd)
		m.followTail = m.vp.AtBottom()
	}

	return m, tea.Batch(cmds...)
}

func (m *model) updatePicker(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "ctrl+c":
		return tea.Quit
	case "esc", "ctrl+r":
		m.picking = false
	case "up", "k":
		m.movePicker(-1)
	case "down", "j":
		m.movePicker(1)
	case "pgup":
		m.movePicker(-5)
	case "pgdown":
		m.movePicker(5)
	case "enter":
		m.picking = false
		if len(m.threadList) > 0 {
			if err := m.loadThread(m.threadList[m.pickSel].ID); err != nil {
				m.err = err
				m.updateViewportContent()
			}
		}
		m.focus = focusInput
		return m.input.Focus()
	}
	return nil
}

// endThinking folds the thinking block that is still streaming, if any: the
// model has moved on to its answer or a tool call.
func (m *model) endThinking() {
	if n := len(m.messages); n > 0 && m.messages[n-1].role == "thinking" && !m.messages[n-1].done {
		m.messages[n-1].done = true
		m.messages[n-1].took = time.Since(m.messages[n-1].started)
	}
}

func (m *model) handleEvent(ev simplgent.StreamEvent) {
	if ev.Type != "thinking" {
		m.endThinking()
	}
	switch ev.Type {
	case "thinking":
		if n := len(m.messages); n > 0 && m.messages[n-1].role == "thinking" && !m.messages[n-1].done {
			m.messages[n-1].content += ev.Content
		} else {
			// A new thinking block ends any answer text before it.
			if n > 0 && m.messages[n-1].role == "assistant" {
				m.messages[n-1].done = true
			}
			m.messages = append(m.messages, message{role: "thinking", content: ev.Content, agent: m.agent, started: time.Now()})
		}
	case "text":
		if n := len(m.messages); n > 0 && m.messages[n-1].role == "assistant" && !m.messages[n-1].done {
			m.messages[n-1].content += ev.Content
		} else {
			m.messages = append(m.messages, message{role: "assistant", content: ev.Content, agent: m.agent})
		}
	case "tool_call":
		if n := len(m.messages); n > 0 && m.messages[n-1].role == "assistant" {
			m.messages[n-1].done = true
		}
		m.toolCalls++
		m.messages = append(m.messages, message{
			role:    "tool",
			content: ev.ToolName,
			args:    ev.Arguments,
			callID:  ev.ToolCallID,
		})
	case "tool_result":
		for i := len(m.messages) - 1; i >= 0; i-- {
			if m.messages[i].role == "tool" && m.messages[i].callID == ev.ToolCallID {
				m.messages[i].result = ev.Result
				m.messages[i].done = true
				break
			}
		}
	case "plan_update":
		// Whole-board snapshot keyed to the root thread: refresh the
		// sidebar's plan section (PLAN.md step 4).
		if m.threadID != "" && simplgent.RootThreadID(m.threadID) == ev.ThreadID {
			m.applyPlan(ev.Result)
		}
	case "agent_swap":
		m.agent = ev.Agent
		m.messages = append(m.messages, message{role: "swap", content: ev.Agent, done: true})
	case "error":
		m.err = fmt.Errorf("%s", ev.Error)
		// Close the in-flight answer (same turn-end hygiene as turn_end/done)
		// so a failed turn doesn't leave a spinner running after the stream
		// closes, then mirror the done handler's drain/re-send (P1-9): a
		// failed turn must not strand queued user messages. The drain races
		// the exit gate/supervisor exactly as in done — whichever wins, the
		// loser sees an empty inbox and no message is lost (a message
		// re-queued by a losing BeginTurn is folded by the gate).
		if n := len(m.messages); n > 0 {
			m.messages[n-1].done = true
		}
		if q := m.system.DrainQueued(m.threadID); q != "" {
			m.endTurn() // release the failed turn's context
			m.sendMessage(q)
			m.streaming = true
			m.started = time.Now()
			m.turns++
			m.followTail = true
		} else {
			m.endTurn()
		}
	case "canceled":
		for i := range m.messages {
			if m.messages[i].role == "thinking" && !m.messages[i].done {
				m.messages[i].took = time.Since(m.messages[i].started)
			}
			m.messages[i].done = true
		}
		m.messages = append(m.messages, message{role: "note", content: "turn canceled", done: true})
		m.endTurn()
	case "turn_end":
		// The turn is over but the loop continues with queued messages:
		// close the current answer and keep the streaming state.
		if n := len(m.messages); n > 0 {
			m.messages[n-1].done = true
		}
	case "done":
		if n := len(m.messages); n > 0 {
			m.messages[n-1].done = true
		}
		// Defensive fallback (design §4.7): the exit gate and the wake
		// supervisor normally claim queued messages, so this drain races
		// them — whichever wins, the loser sees an empty inbox and no
		// message is lost. done may also be followed by turn_end (an
		// exit-gate re-entry), which the stream reader already handles.
		if q := m.system.DrainQueued(m.threadID); q != "" {
			m.endTurn() // release the finished turn's context
			m.sendMessage(q)
			m.streaming = true
			m.started = time.Now()
			m.turns++
			m.followTail = true
		} else {
			m.endTurn()
		}
	}
}

// observeBackgroundTurn is the poll-based half of single-flight
// observability (design §4.8 risk 1): a supervisor continuation runs with
// no stream attached to this view, so while the viewed root is busy and we
// are not streaming, remember it; when the root goes quiet, reload the
// history to pick up the continuation's persisted output.
func (m *model) observeBackgroundTurn() {
	if m.threadID == "" {
		return
	}
	busy := m.system.ThreadBusy(m.threadID)
	switch {
	case busy && !m.streaming:
		m.bgBusy = true
	case !busy && m.bgBusy && !m.streaming:
		m.bgBusy = false
		if err := m.loadThread(m.threadID); err != nil {
			m.err = err
		}
	}
}

// refreshSidebar reconciles the sidebar: running delegates from the thread
// manager plus the plan. plan_update events are the primary plan path; the
// 400ms poll reconcile covers resume, dropped events, and child-originated
// edits (PLAN.md §data flow).
func (m *model) refreshSidebar() {
	threads := m.system.Threads().Active()
	m.tasks = m.tasks[:0]
	for _, t := range threads {
		m.tasks = append(m.tasks, taskEntry{id: t.ID, agent: t.Agent})
	}
	m.refreshPlan()
	m.rebuildRows()
}

// refreshPlan fetches the whole-board snapshot for the current thread's
// root and applies it when it differs from the last one (string-compare
// dirty guard in place of an mtime check: snapshots are small and
// GetPlanSnapshot is an in-memory read).
func (m *model) refreshPlan() {
	if m.threadID == "" {
		return
	}
	raw, err := m.system.GetPlanSnapshot(simplgent.RootThreadID(m.threadID))
	if err != nil || raw == "" || raw == m.planSrc {
		return
	}
	m.applyPlan(raw)
}

// applyPlan decodes a snapshot and rebuilds the sidebar rows. A malformed
// payload keeps the last good state instead of blanking the sidebar.
func (m *model) applyPlan(raw string) {
	snap, err := parsePlanSnapshot(raw)
	if err != nil {
		return
	}
	m.planSrc = raw
	m.plan = snap.Plan
	m.planTasks = snap.Tasks
	if m.plan == nil {
		m.planTasks = nil
	}
	m.rebuildRows()
}

// rebuildRows flattens the visible plan tasks and running delegates into
// the selectable row list (the plan section toggles with ctrl+p).
func (m *model) rebuildRows() {
	var tasks []simplgent.Task
	if m.planShown {
		tasks = m.planTasks
	}
	m.planRows = buildPlanRows(tasks, m.tasks)
}

// selIndex returns the position of the selected row, or -1 when the
// anchored ID is not in the current rows (e.g. its delegate finished).
func (m *model) selIndex() int {
	for i, r := range m.planRows {
		if r.id == m.sidebarSelID {
			return i
		}
	}
	return -1
}

func (m *model) switchToThread(threadID string) {
	if err := m.loadThread(threadID); err != nil {
		m.err = err
		m.updateViewportContent()
	}
	m.focus = focusChat
	m.input.Blur()
}

// --- Layout ---

const (
	headerH = 2 // title line + rule
	footerH = 1 // key hints
)

type layout struct {
	chatW, sideW int // outer widths (including border)
	bodyH        int // outer height of the chat / side panels
}

func (m *model) calcLayout() layout {
	l := layout{}
	l.bodyH = m.height - headerH - footerH - lipgloss.Height(m.renderBottom())
	if l.bodyH < 5 {
		l.bodyH = 5
	}
	if m.width >= 90 {
		l.sideW = min(max(m.width*28/100, 26), 38)
	}
	l.chatW = m.width - l.sideW
	return l
}

func (m *model) recalcLayout() {
	if m.width == 0 || m.height == 0 {
		return
	}
	l := m.calcLayout()
	// border (2) + padding (2) wide; border (2) + title row (1) high.
	vpW := max(l.chatW-4, 1)
	vpH := max(l.bodyH-3, 1)
	if m.vp.Width == 0 {
		m.vp = viewport.New(vpW, vpH)
		m.vp.MouseWheelEnabled = true
	} else {
		m.vp.Width = vpW
		m.vp.Height = vpH
	}
	m.input.Width = max(m.width-8, 10)
}

// --- Rendering ---

func (m *model) updateViewportContent() {
	w := m.vp.Width
	if w == 0 {
		w = 80
	}

	var sb strings.Builder
	if len(m.messages) == 0 && m.err == nil {
		sb.WriteString(m.welcome(w, max(m.vp.Height, 10)))
	}

	for i := range m.messages {
		msg := &m.messages[i]
		if i > 0 && msg.role != "tool" {
			sb.WriteString("\n")
		}
		switch msg.role {
		case "user":
			head := userBar.Render("YOU")
			sb.WriteString(head + "\n" + withBar(renderBody(msg, w-2), userBar, "┃") + "\n")
		case "assistant":
			name := msg.agent
			if name == "" {
				name = "agent"
			}
			head := assistantBar.Render("◆ " + strings.ToUpper(name))
			if !msg.done && m.streaming {
				head += " " + dimStyle.Render("streaming…")
			}
			sb.WriteString(head + "\n" + withBar(renderBody(msg, w-2), assistantBar, "┃") + "\n")
		case "thinking":
			sb.WriteString(m.renderThinking(msg, w) + "\n")
		case "tool":
			sb.WriteString(m.renderTool(msg, w) + "\n")
		case "note":
			label := " ⋯ " + msg.content + " "
			side := max((w-lipgloss.Width(label))/2, 2)
			rule := faintStyle.Render(strings.Repeat("─", side))
			sb.WriteString(rule + dimStyle.Render(label) + rule + "\n")
		case "swap":
			label := " ⇄ swapped to " + msg.content + " "
			side := max((w-lipgloss.Width(label))/2, 2)
			rule := faintStyle.Render(strings.Repeat("─", side))
			sb.WriteString("\n" + rule + lipgloss.NewStyle().Foreground(lipgloss.Color(colAccent)).Render(label) + rule + "\n")
		}
	}

	if m.streaming {
		sb.WriteString("\n" + lipgloss.NewStyle().Foreground(lipgloss.Color(colAccent2)).Render(spinnerFrames[m.frame%len(spinnerFrames)]) +
			" " + dimStyle.Render("working"))
	}
	if m.err != nil {
		sb.WriteString("\n" + errStyle.Render("✖ "+m.err.Error()) + "\n")
	}

	m.vp.SetContent(sb.String())
	if m.followTail {
		m.vp.GotoBottom()
	}
}

// renderThinking draws a thinking block: its latest lines while it streams,
// then a one-line summary, or all of it while ctrl+o has thinking expanded.
func (m *model) renderThinking(msg *message, w int) string {
	text := strings.TrimSpace(msg.content)
	var head string
	if !msg.done {
		head = thinkingHead.Render("✻ thinking…")
	} else {
		head = thinkingHead.Render(fmt.Sprintf("✻ thought for %s", formatTook(msg.took)))
		if !m.showThinking {
			return head + " " + faintStyle.Render("(^o to expand)")
		}
	}
	if text == "" {
		return head
	}
	lines := trimLines(wrap(text, w-2))
	if !msg.done && len(lines) > thinkingTail {
		lines = lines[len(lines)-thinkingTail:]
	}
	for i, l := range lines {
		lines[i] = thinkingText.Render(strings.TrimRight(l, " "))
	}
	return head + "\n" + withBar(strings.Join(lines, "\n"), thinkingBar, "│")
}

// formatTook renders a thinking duration as "4s", "1m12s", or "<1s".
func formatTook(d time.Duration) string {
	if d < time.Second {
		return "<1s"
	}
	return d.Round(time.Second).String()
}

func (m *model) renderTool(msg *message, w int) string {
	icon := toolBar.Render("⚙")
	waiting := !msg.done && m.awaitingApproval(msg.callID)
	switch {
	case msg.done:
		icon = lipgloss.NewStyle().Foreground(lipgloss.Color(colGreen)).Render("✓")
	case waiting:
		icon = approvalTitle.Render("?")
	default:
		icon = toolBar.Render(spinnerFrames[m.frame%len(spinnerFrames)])
	}
	line := "  " + icon + " " + toolName.Render(msg.content)
	if waiting {
		line += approvalTitle.Render(" awaiting approval")
	}
	// Arguments are always shown in full: on the same line when they fit,
	// otherwise as an indented block below. Cached, since they can be long
	// (e.g. file contents) and the view re-renders on every stream event.
	if msg.renderedSrc != msg.args || msg.renderedW != w {
		if one, ok := inlineToolArgs(msg.args, w-lipgloss.Width(line)-1); ok {
			msg.rendered = one
		} else {
			var sb strings.Builder
			for _, l := range formatToolArgs(msg.args, w-6) {
				sb.WriteString("\n      " + l)
			}
			msg.rendered = sb.String()
		}
		msg.renderedSrc, msg.renderedW = msg.args, w
	}
	line += msg.rendered
	if msg.result == "" {
		return line
	}
	rl := trimLines(msg.result)
	shown := rl
	extra := 0
	if len(shown) > 3 {
		shown = shown[:3]
		extra = len(rl) - 3
	}
	var sb strings.Builder
	sb.WriteString(line)
	for _, l := range shown {
		sb.WriteString("\n    " + faintStyle.Render("│ ") + dimStyle.Render(wrapOneLine(l, w-8)))
	}
	if extra > 0 {
		sb.WriteString("\n    " + faintStyle.Render("│ ") + faintStyle.Render(fmt.Sprintf("… +%d more lines", extra)))
	}
	return sb.String()
}

func wrapOneLine(s string, width int) string {
	r := []rune(s)
	if width < 4 {
		width = 4
	}
	if len(r) > width {
		return string(r[:width-1]) + "…"
	}
	return s
}

var logo = []string{
	` ┏━┓╻┏┳┓┏━┓╻  ┏━╸┏━╸┏┓╻╺┳╸`,
	` ┗━┓┃┃┃┃┣━┛┃  ┃╺┓┣╸ ┃┗┫ ┃ `,
	` ┗━┛╹╹ ╹╹  ┗━╸┗━┛┗━╸╹ ╹ ╹ `,
}

func (m *model) welcome(w, h int) string {
	var lines []string
	for i, l := range logo {
		_ = i
		lines = append(lines, gradient(l, colAccent, colAccent2, true))
	}
	lines = append(lines, "", dimStyle.Render("a multi-agent orchestra, driven by markdown"), "")
	names := m.system.AgentNames()
	sort.Strings(names)
	if len(names) > 0 {
		var chips []string
		for _, n := range names {
			chips = append(chips, lipgloss.NewStyle().Foreground(lipgloss.Color(colPink)).Render("◆ "+n))
		}
		lines = append(lines, dimStyle.Render("agents  ")+strings.Join(chips, "  "))
	}
	lines = append(lines, "", dimStyle.Render("type below and press ")+keyStyle.Render("enter"))
	block := lipgloss.JoinVertical(lipgloss.Center, lines...)
	return lipgloss.Place(w, h-2, lipgloss.Center, lipgloss.Center, block)
}

func (m *model) panel(title, body string, w, h int, active bool, accent string) string {
	border := lipgloss.Color(colFaint)
	if active {
		border = lipgloss.Color(accent)
	}
	t := panelTitle.Render(title)
	if active {
		t = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(accent)).Render(title)
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(border).
		Padding(0, 1).
		Width(max(w-2, 1)).
		Height(max(h-2, 1)).
		MaxHeight(h).
		Render(t + "\n" + body)
}

func (m *model) View() string {
	if m.width == 0 {
		return "Initializing..."
	}
	l := m.calcLayout()

	// --- Header ---
	brand := gradient("◆ SIMPLGENT", colAccent, colAccent2, true)
	agent := m.agent
	if agent == "" {
		agent = "—"
	}
	status := dimStyle.Render("● idle")
	if m.streaming {
		status = lipgloss.NewStyle().Foreground(lipgloss.Color(colAccent2)).Render(spinnerFrames[m.frame%len(spinnerFrames)]) +
			" " + lipgloss.NewStyle().Foreground(lipgloss.Color(colAccent2)).Render(fmt.Sprintf("working %ds", int(time.Since(m.started).Seconds())))
	}
	thread := "new thread"
	if m.threadID != "" {
		thread = "thread " + m.threadID[:min(8, len(m.threadID))]
	}
	left := brand + "  " + dimStyle.Render(thread) + "  " + lipgloss.NewStyle().Foreground(lipgloss.Color(colPink)).Render("◆ "+agent)
	right := status
	gap := max(m.width-lipgloss.Width(left)-lipgloss.Width(right)-1, 1)
	header := left + strings.Repeat(" ", gap) + right
	rule := gradient(strings.Repeat("━", m.width), colAccent, colAccent2, false)

	// --- Chat ---
	chatTitle := "CHAT"
	chat := m.panel(chatTitle, m.vp.View(), l.chatW, l.bodyH, m.focus == focusChat, colAccent)
	if m.focus == focusInput {
		chat = m.panel(chatTitle, m.vp.View(), l.chatW, l.bodyH, false, colAccent)
	}
	if m.picking {
		chat = m.panel("RESUME THREAD", m.renderPicker(m.vp.Width, m.vp.Height), l.chatW, l.bodyH, true, colAccent2)
	}

	body := chat
	if l.sideW > 0 {
		side := m.renderSide(l)
		body = lipgloss.JoinHorizontal(lipgloss.Top, chat, side)
	}

	inputBox := m.renderBottom()

	// --- Footer ---
	escHint := "input"
	if m.streaming {
		escHint = "stop"
	}
	enterDesc := "send"
	if m.streaming {
		enterDesc = "queue"
	}
	hints := []struct{ k, d string }{
		{"tab", "focus"}, {"enter", enterDesc}, {"esc", escHint}, {"↑↓", "plan"}, {"^p", "toggle plan"}, {"pgup/pgdn", "scroll"}, {"^r", "resume"}, {"^n", "new"}, {"^o", "thinking"}, {"^l", "clear"}, {"^c", "quit"},
	}
	var hp []string
	for _, h := range hints {
		hp = append(hp, keyStyle.Render(h.k)+" "+keyDescStyle.Render(h.d))
	}
	footer := strings.Join(hp, "  ")

	return lipgloss.JoinVertical(lipgloss.Left, header, rule, body, inputBox, footer)
}

// renderBottom draws what sits under the chat: the oldest pending approval
// if there is one, otherwise the input box.
func (m *model) renderBottom() string {
	if len(m.approvals) > 0 {
		return m.renderApproval(m.width)
	}
	prompt := lipgloss.NewStyle().Foreground(lipgloss.Color(colAccent2)).Bold(true).Render("❯ ")
	if m.streaming {
		prompt = dimStyle.Render("… ")
	}
	inBorder := lipgloss.Color(colFaint)
	if m.focus == focusInput {
		inBorder = lipgloss.Color(colAccent2)
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(inBorder).
		Padding(0, 1).
		Width(max(m.width-2, 1)).
		Render(prompt + m.input.View())
}

func (m *model) renderSide(l layout) string {
	innerW := max(l.sideW-4, 1)
	focused := m.focus == focusSidebar
	showPlan := m.plan != nil && m.planShown

	// Plan section: header + one row per task.
	var lines []string
	if showPlan {
		lines = append(lines, renderPlanHeader(m.plan.Title, m.planTasks, innerW)...)
		cur := currentTaskID(m.planTasks, m.threadID)
		running := make(map[string]bool, len(m.tasks))
		for _, t := range m.tasks {
			running[t.id] = true
		}
		for _, r := range m.planRows {
			if r.kind != rowTask {
				continue
			}
			lines = append(lines, renderTaskRow(r, innerW, rowState{
				selected: focused && r.id == m.sidebarSelID,
				current:  r.id == cur,
				live:     r.task.AssigneeThreadID != "" && running[r.task.AssigneeThreadID],
				frame:    m.frame,
			}))
		}
		lines = append(lines,
			faintStyle.Render(strings.Repeat("─", innerW)),
			dimStyle.Render("delegates"))
	}

	// Delegate section: running sub-agents, always below the plan.
	nDelegates := 0
	for _, r := range m.planRows {
		if r.kind != rowDelegate {
			continue
		}
		i := nDelegates
		nDelegates++
		dot := lipgloss.NewStyle().Foreground(lipgloss.Color(colGreen)).Render(spinnerFrames[(m.frame+i*3)%len(spinnerFrames)])
		name := wrapOneLine(r.agent, innerW-4)
		id := faintStyle.Render(r.id[:min(6, len(r.id))])
		row := dot + " " + lipgloss.NewStyle().Foreground(lipgloss.Color(colPink)).Render(name)
		if focused && r.id == m.sidebarSelID {
			row = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(colAccent2)).Render("▸ ") + row
		} else {
			row = "  " + row
		}
		lines = append(lines, row, "    "+id)
	}
	if nDelegates == 0 {
		if showPlan {
			lines = append(lines, faintStyle.Render("no active delegates"))
		} else {
			lines = append(lines, "", dimStyle.Render("no active tasks"), faintStyle.Render("delegate work to see"), faintStyle.Render("sub-agents appear here"))
		}
	}

	// Stats block pinned to the bottom of the panel.
	stat := func(k string, v any) string {
		return dimStyle.Render(fmt.Sprintf("%-8s", k)) + textStyle.Render(fmt.Sprint(v))
	}
	stats := []string{
		faintStyle.Render(strings.Repeat("─", innerW)),
		stat("turns", m.turns),
		stat("tools", m.toolCalls),
		stat("msgs", len(m.messages)),
	}
	avail := l.bodyH - 2 - 1 // inside borders, minus title row
	pad := avail - len(lines) - len(stats)
	for ; pad > 0; pad-- {
		lines = append(lines, "")
	}
	lines = append(lines, stats...)

	title := "TASKS"
	if showPlan {
		title = "PLAN"
	}
	return m.panel(title, strings.Join(lines, "\n"), l.sideW, l.bodyH, focused, colPink)
}

// --- Commands ---

// sendMessage starts a turn and relays its events to the program. The thread
// ID is known immediately, so it is set here rather than from a goroutine.
func (m *model) sendMessage(text string) {
	ctx, cancel := context.WithCancel(context.Background())
	events, tid := m.system.HandleMessageWithContext(ctx, text, m.threadID)
	m.threadID = tid
	m.refreshPlan()
	m.cancel = cancel

	go func() {
		for event := range events {
			m.program.Send(streamMsg{event: event})
		}
	}()
}

// endTurn releases the turn's context once it has finished.
func (m *model) endTurn() {
	m.streaming = false
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
}

// --- Main ---

func main() {
	resume := flag.String("resume", "", "resume the thread with this ID (or unique ID prefix)")
	cont := flag.Bool("continue", false, "continue the most recently updated thread")
	flag.Parse()

	m := initialModel()
	if *resume != "" || *cont {
		id, err := resolveThread(m.system, *resume)
		if err != nil {
			log.Fatal(err)
		}
		if err := m.loadThread(id); err != nil {
			log.Fatal(err)
		}
	}
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	m.program = p

	if _, err := p.Run(); err != nil {
		log.Fatal(err)
	}
}
