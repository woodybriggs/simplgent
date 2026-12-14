package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"simplgent"
	"sort"
	"strconv"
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
	focusLeft           // left THREADS tree; the right sidebar is display-only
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

	agent     string
	frame     int
	started   time.Time
	toolCalls int
	turns     int
	// token totals for the current thread, accumulated from "usage" events
	promptTokens, completionTokens, totalTokens int

	followTail bool

	showThinking bool // ctrl+o: expand finished thinking instead of folding it

	focus      focusArea
	leftSelID  string // selection anchor for the left thread tree; stable across rebuilds
	leftOffset int    // scroll offset of the left tree window, kept following leftSelID
	// by leftWindow (pure, tested in threadtree_test.go)

	// sidebar is the whole-panel state: markdown sections pushed by tools
	// plus the derived delegates list, applied from sidebar_update events
	// and the 400ms poll reconcile. sidebarSrc is the last applied raw
	// payload — the dirty guard (plan 2445e040).
	sidebar    sidebarSnapshot
	sidebarSrc string

	// titles maps root thread ID → sidebar title: refreshed wholesale from
	// the store on the 400ms poll, patched directly by thread_title_update
	// events (global sidebar state, so they pass the thread guard below).
	titles map[string]string

	// hidden maps thread ID → sidebar-hidden (finished delegated
	// children): refreshed wholesale from the store on the 400ms poll —
	// visibility changes only at thread completion, so there is no event path.
	hidden map[string]bool

	// storedThreads is the persisted root-thread listing
	// (System.ListThreads), refreshed wholesale on the 400ms poll so the
	// sidebar can list disk threads without store I/O on every render.
	// nil until the first poll; a failed refresh keeps the last good
	// listing rather than blanking the panel.
	storedThreads []simplgent.ThreadInfo

	cancel context.CancelFunc // stops the running turn; nil when idle

	// attachedThread is the thread whose turn this view started (set by
	// sendMessage, cleared by endTurn): its turn-end events must still run
	// endTurn while another thread is viewed, and switchToThread only
	// re-attaches the spinner to it.
	attachedThread string

	// Poll-based turn observability (design §4.8 risk 1): a supervisor
	// continuation runs with no stream attached to this view — set while the
	// viewed root is busy and we are idle, cleared when it goes quiet (which
	// triggers a history reload to pick up the continuation's output).
	bgBusy bool

	approvals []simplgent.ApprovalRequest // tool calls waiting on the user, oldest first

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
		titles:     make(map[string]string),
		hidden:     make(map[string]bool),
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
		m.refreshTitles()
		m.refreshStoredThreads()
		m.refreshApprovals()
		m.observeBackgroundTurn()
		return m, pollLater(m.system)

	case tea.KeyMsg:
		if len(m.approvals) > 0 {
			if cmd, handled := m.updateApproval(msg); handled {
				return m, cmd
			}
		}
		switch msg.Type {
		case tea.KeyCtrlR:
			// Focus the left THREADS tree (re-anchored to the viewed
			// thread); a second press cycles back to chat. Thread switching
			// still works mid-turn: enter in the tree hands off while the
			// running turn keeps going in the background.
			m.toggleThreadsFocus()
			return m, nil
		case tea.KeyCtrlN:
			if !m.streaming {
				m.newThread()
			}
			return m, nil
		case tea.KeyTab:
			switch m.focus {
			case focusChat:
				m.focus = focusLeft
				m.input.Blur()
			case focusLeft:
				m.focus = focusInput
				cmds = append(cmds, m.input.Focus())
			case focusInput:
				m.focus = focusChat
				m.input.Blur()
			}
			return m, tea.Batch(cmds...)
		case tea.KeyCtrlC:
			m.system.Close()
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
		case tea.KeyUp, tea.KeyDown:
			if m.focus == focusLeft {
				rows := m.threadRows()
				if len(rows) == 0 {
					return m, nil
				}
				// ID-anchored: leftIndex falls back to the current
				// thread's row when the anchor is gone (its thread
				// finished, or the list shrank); the wrap handles -1.
				i := m.leftIndex(rows)
				if msg.Type == tea.KeyUp {
					if i--; i < 0 {
						i = len(rows) - 1
					}
				} else if i++; i >= len(rows) {
					i = 0
				}
				m.leftSelID = rows[i].ID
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
			if m.focus == focusLeft {
				rows := m.threadRows()
				if len(rows) == 0 {
					return m, nil
				}
				i := m.leftIndex(rows)
				if i < 0 {
					i = 0
				}
				m.switchToThread(rows[i].ID)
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

// endThinking folds the thinking block that is still streaming, if any: the
// model has moved on to its answer or a tool call.
func (m *model) endThinking() {
	if n := len(m.messages); n > 0 && m.messages[n-1].role == "thinking" && !m.messages[n-1].done {
		m.messages[n-1].done = true
		m.messages[n-1].took = time.Since(m.messages[n-1].started)
	}
}

func (m *model) handleEvent(ev simplgent.StreamEvent) {
	// Thread view guard: single-flight means the running turn may belong
	// to another thread (a delegate, or main while a sub-thread is shown),
	// and its transcript events must not bleed into this view — the away
	// thread's history is reloaded on switch. Three exceptions:
	// sidebar_update is panel-scoped and filters itself below; a turn-end
	// for the thread this view started still runs endTurn (cleanup only —
	// no view mutation, no drain; the exit gate and wake supervisor claim
	// that thread's queue), so a done seen while another thread is viewed
	// cannot strand streaming/cancel; thread_title_update patches the
	// global title map keyed by root, which is sidebar state for every
	// view. Empty ThreadID fails open as defense only: the sendMessage
	// relay stamps the turn's origin (stampOrigin), so an empty origin
	// here means an unforeseen path — unknown origin beats silently
	// dropping real events.
	if ev.ThreadID != "" && ev.ThreadID != m.threadID &&
		ev.Type != "sidebar_update" && ev.Type != "thread_title_update" {
		if ev.ThreadID == m.attachedThread && (ev.Type == "done" || ev.Type == "canceled" || ev.Type == "error") {
			m.endTurn()
		}
		return
	}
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
	case "usage":
		// Per-turn usage arrives on the same stream as the run; totals are
		// per-thread (reset in switchToThread) and mirror the log line the
		// agent emits.
		if ev.Usage != nil {
			m.promptTokens += ev.Usage.PromptTokens
			m.completionTokens += ev.Usage.CompletionTokens
			m.totalTokens += ev.Usage.TotalTokens
		}
	case "sidebar_update":
		// Whole-sidebar snapshot keyed to the root thread: replaces the
		// panel's sections and delegates (plan 2445e040).
		if m.threadID != "" && m.rootOf(m.threadID) == ev.ThreadID {
			m.applySidebar(ev.Result)
		}
	case "thread_title_update":
		// Titles are keyed by root and stamped root-side, so they apply
		// regardless of which thread this view is on. An empty ThreadID
		// is a contract violation — ignore rather than pollute the map.
		if ev.ThreadID != "" {
			m.titles[ev.ThreadID] = ev.Title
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
	// A lost done for a turn this view started (stream closed without
	// one) would strand the attachment and re-attach a later switch to a
	// dead turn; drop it once its thread is quiet.
	if m.attachedThread != "" && m.attachedThread != m.threadID && !m.system.ThreadBusy(m.attachedThread) {
		m.attachedThread = ""
	}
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

// refreshSidebar reconciles the sidebar from the whole-snapshot read path:
// sidebar_update events are the primary path; the 400ms poll reconcile
// covers resume, dropped events, and child-originated edits. The string
// compare is the dirty guard (snapshots are small and GetSidebarSnapshot
// is an in-memory read).
func (m *model) refreshSidebar() {
	if m.threadID == "" {
		return
	}
	m.applySidebar(m.system.GetSidebarSnapshot(m.rootOf(m.threadID)))
}

// refreshTitles reloads the root-title map and the hidden set wholesale
// from the store: the thread_title_update event is the primary title
// path, the 400ms poll covers titles generated while this view was on
// another thread or idle and any thread hidden since the last tick.
func (m *model) refreshTitles() {
	m.titles = m.system.ThreadTitles()
	m.hidden = m.system.ThreadHidden()
}

// refreshStoredThreads reloads the persisted root-thread listing that the
// sidebar unions with the ThreadManager's live threads. It rides the same
// 400ms poll as refreshTitles: a directory read plus per-thread stat, far
// too heavy for every render but cheap enough four times a second. A
// failure keeps the last good listing — a transient store error must not
// blank the disk threads out of the panel.
func (m *model) refreshStoredThreads() {
	threads, err := m.system.ListThreads()
	if err != nil {
		return
	}
	m.storedThreads = threads
}

// applySidebar decodes a snapshot payload and replaces the sidebar state.
// "" is the empty sidebar; a malformed payload keeps the last good state
// instead of blanking the panel.
func (m *model) applySidebar(raw string) {
	if raw == m.sidebarSrc {
		return
	}
	snap, err := parseSidebarSnapshot(raw)
	if err != nil {
		return
	}
	m.sidebarSrc = raw
	m.sidebar = snap
}

// rootOf resolves id to the root of its conversation through the system's
// root registry (RootOf), falling back to the structural rule for partial
// test models with no system attached (usage_test). It is the TUI's single
// root-resolution seam: orphaned roots must stay visible as their own row.
func (m *model) rootOf(id string) string {
	if m.system == nil {
		return simplgent.RootThreadID(id)
	}
	return m.system.RootOf(id)
}

// leftIndex returns the position of the anchored row in the left thread
// tree, falling back to the current thread's row when the anchor is gone
// (its thread finished, or the list shrank), else -1 for the wrap to
// handle. Anchoring by ID keeps ↑↓ stable across list changes.
func (m *model) leftIndex(rows []threadRow) int {
	for i, r := range rows {
		if r.ID == m.leftSelID {
			return i
		}
	}
	for i, r := range rows {
		if r.ID == m.threadID {
			return i
		}
	}
	return -1
}

// focusThreads moves focus to the left THREADS tree, re-anchoring the
// selection to the viewed thread's row so ↑↓ starts from where the user
// actually is. Called by ctrl+r (toggleThreadsFocus).
func (m *model) focusThreads() {
	m.focus = focusLeft
	m.input.Blur()
	if root := m.rootOf(m.threadID); root != "" {
		m.leftSelID = root
	}
}

// toggleThreadsFocus implements ctrl+r: focus the left tree, or cycle back
// to chat when the tree already has focus. Kept deliberately simple — one
// key, two states; esc from the tree goes to input as before.
func (m *model) toggleThreadsFocus() {
	if m.focus == focusLeft {
		m.focus = focusChat
		m.input.Blur()
		return
	}
	m.focusThreads()
}

func (m *model) switchToThread(threadID string) {
	if err := m.loadThread(threadID); err != nil {
		m.err = err
		m.updateViewportContent()
	}
	m.leftSelID = threadID // the tree's selection follows the viewed thread
	m.focus = focusChat
	m.input.Blur()
	m.promptTokens, m.completionTokens, m.totalTokens = 0, 0, 0 // per-thread totals
	// streaming is per-view: the spinner shows only for this thread's own
	// live turn (one this view started — its events still arrive); any
	// other busy thread is a background turn and rides bgBusy's poll.
	m.streaming = m.attachedThread == threadID && m.system.ThreadBusy(threadID)
	m.started = time.Now() // the elapsed clock belongs to the new view
}

// formatTokens renders a token count compactly for the header readout:
// 999 → "999", 12400 → "12.4k", 1500000 → "1.5M".
func formatTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return strconv.Itoa(n)
	}
}

// --- Layout ---

const (
	headerH = 2 // title line + rule
	footerH = 1 // key hints
)

type layout struct {
	leftW, chatW, sideW int // outer widths (including border)
	bodyH               int // outer height of the chat / side panels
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
	// The left thread tree needs more room than the right panel: below
	// 110 only the right panel shows.
	if m.width >= 110 {
		l.leftW = min(max(m.width*20/100, 24), 34)
	}
	l.chatW = m.width - l.sideW - l.leftW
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
	if m.totalTokens > 0 {
		right = dimStyle.Render(fmt.Sprintf("%s tok", formatTokens(m.totalTokens))) + "  " + status
	}
	gap := max(m.width-lipgloss.Width(left)-lipgloss.Width(right)-1, 1)
	header := left + strings.Repeat(" ", gap) + right
	rule := gradient(strings.Repeat("━", m.width), colAccent, colAccent2, false)

	// --- Chat ---
	chatTitle := "CHAT"
	chat := m.panel(chatTitle, m.vp.View(), l.chatW, l.bodyH, m.focus == focusChat, colAccent)
	if m.focus == focusInput {
		chat = m.panel(chatTitle, m.vp.View(), l.chatW, l.bodyH, false, colAccent)
	}

	body := chat
	if l.leftW > 0 {
		body = lipgloss.JoinHorizontal(lipgloss.Top, m.renderLeft(l), body)
	}
	if l.sideW > 0 {
		body = lipgloss.JoinHorizontal(lipgloss.Top, body, m.renderSide(l))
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
	threadDesc := "threads"
	if m.focus == focusLeft {
		threadDesc = "chat" // second ^r press cycles back
	}
	hints := []struct{ k, d string }{
		{"tab", "focus"}, {"enter", enterDesc}, {"esc", escHint}, {"↑↓", "select"}, {"pgup/pgdn", "scroll"}, {"^r", threadDesc}, {"^n", "new"}, {"^o", "thinking"}, {"^l", "clear"}, {"^c", "quit"},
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

// renderLeft draws the THREADS tree panel: every thread the store knows,
// nested under its root, with the current thread marked and the selection
// anchored by ID so ↑↓ survives list changes.
func (m *model) renderLeft(l layout) string {
	innerW := max(l.leftW-4, 1)
	marks := threadTreeMarks{
		sel:      m.leftSelID,
		current:  m.threadID,
		attached: m.attachedThread,
	}
	rows := m.threadRows()
	lines := buildThreadTreeLines(rows, marks, m.frame, innerW)
	// Window, don't clip: the visible slice follows the selection anchor
	// (leftWindow, pure) so a long tree scrolls instead of hiding its
	// tail. The offset is clamped against the current row count, so a
	// shrinking list or a re-anchored selection can never leave the
	// window past the end.
	avail := max(l.bodyH-3, 0)
	m.leftOffset = leftWindow(len(rows), m.leftIndex(rows), avail, m.leftOffset)
	if len(lines) > avail {
		lines = lines[m.leftOffset : m.leftOffset+avail]
	}
	return m.panel("THREADS", strings.Join(lines, "\n"), l.leftW, l.bodyH, m.focus == focusLeft, colPink)
}

func (m *model) renderSide(l layout) string {
	innerW := max(l.sideW-4, 1)

	// Sections (tool-pushed markdown) only: threads live in the left
	// tree now. The body is clipped to the panel so a long section
	// cannot push the stats away.
	lines := buildSidebarLines(m.sidebar, innerW)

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
	if room := avail - len(stats); len(lines) > room {
		lines = lines[:max(room, 0)] // keep the stats visible
	}
	pad := avail - len(lines) - len(stats)
	for ; pad > 0; pad-- {
		lines = append(lines, "")
	}
	lines = append(lines, stats...)

	return m.panel("SIDEBAR", strings.Join(lines, "\n"), l.sideW, l.bodyH, false, colPink)
}

// --- Commands ---

// sendMessage starts a turn and relays its events to the program. The thread
// ID is known immediately, so it is set here rather than from a goroutine.
func (m *model) sendMessage(text string) {
	ctx, cancel := context.WithCancel(context.Background())
	events, tid := m.system.HandleMessageWithContext(ctx, text, m.threadID)
	m.threadID = tid
	m.attachedThread = tid
	m.refreshSidebar()
	m.cancel = cancel

	go func() {
		for event := range events {
			m.program.Send(streamMsg{event: stampOrigin(event, tid)})
		}
	}()
}

// stampOrigin attributes a stream event to the turn whose channel it arrived
// on when the producer left the origin empty. Producers inside runLoop emit
// text/thinking/tool deltas without a ThreadID (they know only their loop),
// and the view guard fails open on an empty origin — so without this stamp a
// turn's stream would render into whichever thread is on screen after a
// mid-turn switch (the "streaming shows in every view" bug).
//
// The relay owns the stamp, not the emit closure: a child turn's tool
// activity is forwarded onto the parent's stream as progress (cancel.go
// forwardChildEvent) and must render in the parent's view, while root-keyed
// events (sidebar/title/plan updates) and loop-stamped terminal events
// (done/canceled/error/usage) already carry an origin and keep it.
func stampOrigin(ev simplgent.StreamEvent, tid string) simplgent.StreamEvent {
	if ev.ThreadID == "" {
		ev.ThreadID = tid
	}
	return ev
}

// endTurn releases the turn's context once it has finished.
func (m *model) endTurn() {
	m.streaming = false
	m.attachedThread = ""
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
