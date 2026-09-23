package main

import (
	"fmt"
	"log"
	"simplgent"
	"strings"
	"sync"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// --- Styles ---

var (
	titleStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#FFFDF5")).
			Background(lipgloss.Color("#25A185")).
			Padding(0, 1)

	userStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("62"))

	assistantStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("170"))

	toolCallStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("241")).
			Italic(true)

	errStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("9"))

	// Task list styles
	taskHeaderStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#FFFDF5")).
			Background(lipgloss.Color("#25A185")).
			Padding(0, 1).
			Bold(true)

	taskRunningStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("46"))

	taskAgentStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("170"))

	taskSelectedStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("#FFFDF5")).
				Background(lipgloss.Color("#25A185"))

	taskCursorStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("46")).
			Bold(true)

	focusActive = lipgloss.NewStyle().
			Border(lipgloss.NormalBorder(), true, true, true, true).
			BorderForeground(lipgloss.Color("#25A185"))

	focusInactive = lipgloss.NewStyle().
			Border(lipgloss.NormalBorder(), true, true, true, true).
			BorderForeground(lipgloss.Color("241"))

	inputLabelStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("241")).
			Italic(true)
)

// --- Focus ---

type focusArea int

const (
	focusChat focusArea = iota
	focusTasks
	focusInput
)

// --- Types ---

type message struct {
	role    string
	content string
	isDone  bool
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

	// Layout
	focus        focusArea
	tasks        []taskEntry
	selectedTask int
}

func initialModel() *model {
	lb := &logBuffer{}
	system, err := simplgent.NewSystem(".", "threads", lb)
	if err != nil {
		log.Fatal(err)
	}

	ti := textinput.New()
	ti.Placeholder = "Send a message..."
	ti.CharLimit = 1000
	ti.Width = 80

	return &model{
		system: system,
		input:  ti,
		logs:   lb,
		focus:  focusInput,
	}
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(textinput.Blink, pollThreadNotifications(m.system))
}

func pollThreadNotifications(s *simplgent.System) tea.Cmd {
	return func() tea.Msg {
		notifs := s.Threads().DrainNotifications()
		return threadUpdateMsg{notifications: notifs}
	}
}

type threadUpdateMsg struct {
	notifications []simplgent.Notification
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.recalcLayout()
		m.updateViewportContent()

	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyTab:
			switch m.focus {
			case focusChat:
				m.focus = focusTasks
				m.input.Blur()
			case focusTasks:
				m.focus = focusInput
				cmds = append(cmds, m.input.Focus())
			case focusInput:
				m.focus = focusChat
				m.input.Blur()
			}
		case tea.KeyCtrlC:
			return m, tea.Quit
		case tea.KeyUp, tea.KeyDown:
			if m.focus == focusTasks && len(m.tasks) > 0 {
				if msg.Type == tea.KeyUp {
					m.selectedTask--
					if m.selectedTask < 0 {
						m.selectedTask = len(m.tasks) - 1
					}
				} else {
					m.selectedTask++
					if m.selectedTask >= len(m.tasks) {
						m.selectedTask = 0
					}
				}
				return m, nil
			}
		case tea.KeyEnter:
			if m.focus == focusInput && !m.streaming {
				text := m.input.Value()
				if strings.TrimSpace(text) != "" {
					m.messages = append(m.messages, message{
						role:    "user",
						content: text,
						isDone:  true,
					})
					m.input.Reset()
					cmds = append(cmds, m.sendMessageCmd(text))
				}
				return m, tea.Batch(cmds...)
			}
			if m.focus == focusTasks && len(m.tasks) > 0 {
				selected := m.tasks[m.selectedTask]
				m.switchToThread(selected.id)
				return m, nil
			}
		case tea.KeyEsc:
			if m.focus != focusInput {
				m.focus = focusInput
				cmds = append(cmds, m.input.Focus())
				return m, tea.Batch(cmds...)
			}
		}

	case streamMsg:
		switch msg.event.Type {
		case "text":
			// Concatenate into the last assistant message if one is open.
			if len(m.messages) > 0 && m.messages[len(m.messages)-1].role == "assistant" && !m.messages[len(m.messages)-1].isDone {
				m.messages[len(m.messages)-1].content += msg.event.Content
			} else {
				m.messages = append(m.messages, message{
					role:    "assistant",
					content: msg.event.Content,
				})
			}
		case "tool_call":
			m.messages = append(m.messages, message{
				role:    "tool_call",
				content: msg.event.ToolName,
			})
		case "tool_result":
			m.messages = append(m.messages, message{
				role:    "tool_result",
				content: msg.event.Result,
			})
		case "error":
			m.err = fmt.Errorf("%s", msg.event.Error)
			m.streaming = false
		case "done":
			if len(m.messages) > 0 {
				m.messages[len(m.messages)-1].isDone = true
			}
			m.streaming = false
		}
		m.updateViewportContent()
		return m, nil

	case threadUpdateMsg:
		m.refreshTasks()
		return m, pollThreadNotifications(m.system)
	}

	if m.focus == focusInput {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		cmds = append(cmds, cmd)
	}

	var vpCmd tea.Cmd
	m.vp, vpCmd = m.vp.Update(msg)
	cmds = append(cmds, vpCmd)

	return m, tea.Batch(cmds...)
}

func (m *model) refreshTasks() {
	threads := m.system.Threads().Active()
	m.tasks = m.tasks[:0]
	for _, t := range threads {
		m.tasks = append(m.tasks, taskEntry{
			id:    t.ID,
			agent: t.Agent,
		})
	}
	if m.selectedTask >= len(m.tasks) {
		m.selectedTask = max(0, len(m.tasks)-1)
	}
}

func (m *model) switchToThread(threadID string) {
	m.threadID = threadID
	m.updateViewportContent()
	m.focus = focusChat
	m.input.Blur()
}

type pos struct {
	x int
	y int
}

type size struct {
	w int
	h int
}

type rect struct {
	pos
	size
}

// layout calculates the panel dimensions.
type layout struct {
	chat rect
	task rect
	inpt rect
}

func (m *model) calcLayout() layout {
	l := layout{}

	totalW := m.width
	totalH := m.height

	topArea := rect{
		pos:  pos{x: 0, y: 0},
		size: size{w: totalW, h: int(float64(totalH) * 0.8)},
	}

	l.inpt = rect{
		pos:  pos{x: 0, y: topArea.h},
		size: size{w: totalW, h: totalH - topArea.h},
	}

	leftW := int(float64(totalW) * 0.7)
	l.chat = rect{
		pos:  pos{x: 0, y: 0},
		size: size{w: leftW, h: topArea.h},
	}

	l.task = rect{
		pos:  pos{x: leftW, y: 0},
		size: size{w: totalW - leftW, h: topArea.h},
	}

	return l
}

func (m *model) recalcLayout() {
	if m.width == 0 || m.height == 0 {
		return
	}
	l := m.calcLayout()

	// Viewport inner size: panel minus borders (2w) and title (1h) + border (2h).
	vpW := l.chat.w - 2
	vpH := l.chat.h - 3
	if vpW < 1 {
		vpW = 1
	}
	if vpH < 1 {
		vpH = 1
	}

	if m.vp.Width == 0 {
		m.vp = viewport.New(vpW, vpH)
		m.vp.MouseWheelEnabled = true
	} else {
		m.vp.Width = vpW
		m.vp.Height = vpH
	}

	m.input.Width = l.inpt.w - 4
}

func (m *model) updateViewportContent() {
	w := m.vp.Width
	if w == 0 {
		w = 80
	}

	var sb strings.Builder
	for _, msg := range m.messages {
		switch msg.role {
		case "user":
			sb.WriteString(userStyle.Render("You: ") + wordWrap(msg.content, w-5) + "\n")
		case "assistant":
			sb.WriteString(assistantStyle.Render("Bot: ") + wordWrap(msg.content, w-5) + "\n")
		case "tool_call":
			sb.WriteString(toolCallStyle.Render("Tool: "+msg.content) + "\n")
		case "tool_result":
			sb.WriteString(toolCallStyle.Render("Result: "+msg.content) + "\n")
		}
	}

	if m.err != nil {
		sb.WriteString(errStyle.Render("Error: "+m.err.Error()) + "\n")
	}

	m.vp.SetContent(sb.String())
	m.vp.GotoBottom()
}

func wordWrap(text string, width int) string {
	if width <= 0 {
		return text
	}
	lines := strings.Split(text, "\n")
	var out []string
	for _, line := range lines {
		for len(line) > width {
			out = append(out, line[:width])
			line = line[width:]
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// --- View ---

func (m *model) View() string {
	if m.width == 0 {
		return "Initializing..."
	}

	l := m.calcLayout()

	// --- Chat panel (fixed size) ---
	chatInner := m.vp.View()
	chatBorder := focusActive
	if m.focus != focusChat {
		chatBorder = focusInactive
	}
	chatThread := titleStyle.Render(" Chat ") + "\n" + chatInner
	chatBox := chatBorder.Render(chatThread)

	// --- Task panel (fixed size) ---
	taskContent := m.renderTaskList(l.task.w-2, l.task.h-3)
	taskBorder := focusActive
	if m.focus != focusTasks {
		taskBorder = focusInactive
	}
	taskPanel := taskHeaderStyle.Render(" Tasks ") + "\n" + taskContent
	taskBox := taskBorder.Render(taskPanel)

	// --- Top row: join side by side ---
	topRow := lipgloss.JoinHorizontal(lipgloss.Top, chatBox, taskBox)

	// --- Bottom: input ---
	inputBorder := focusActive
	if m.focus != focusInput {
		inputBorder = focusInactive
	}
	hint := inputLabelStyle.Render("(tab focus \u2022 enter send \u2022 esc back)")
	inputLine := m.input.View()
	bottomBox := inputBorder.Render(inputLine + "\n" + hint)

	finalGrid := lipgloss.JoinVertical(lipgloss.Left, topRow, bottomBox)

	return finalGrid
}

func (m *model) renderTaskList(width, height int) string {
	var lines []string

	if len(m.tasks) == 0 {
		empty := lipgloss.NewStyle().
			Foreground(lipgloss.Color("241")).
			Italic(true).
			Render("No active tasks")
		lines = append(lines, "", empty)
	} else {
		for i, task := range m.tasks {
			cursor := "  "
			if i == m.selectedTask {
				cursor = taskCursorStyle.Render("\u25b6 ")
			}

			agent := taskAgentStyle.Render(task.agent)
			line := cursor + taskRunningStyle.Render("\u25cf ") + agent
			if i == m.selectedTask {
				line = taskSelectedStyle.Render(line)
			}
			lines = append(lines, line)
		}
	}

	// Pad to fill available height.
	for len(lines) < height {
		lines = append(lines, "")
	}

	return strings.Join(lines, "\n")
}

// --- Commands ---

func (m *model) sendMessageCmd(text string) tea.Cmd {
	return func() tea.Msg {
		m.streaming = true
		events, tid := m.system.HandleMessage(text, m.threadID)
		m.threadID = tid

		go func() {
			m.program.Send(threadUpdateMsg{})
		}()

		go func() {
			for event := range events {
				m.program.Send(streamMsg{event: event})
			}
			m.program.Send(threadUpdateMsg{})
		}()

		return nil
	}
}

type streamMsg struct {
	event  simplgent.StreamEvent
	isDone bool
}

// --- Main ---

func main() {
	m := initialModel()
	p := tea.NewProgram(m, tea.WithAltScreen())
	m.program = p

	if _, err := p.Run(); err != nil {
		log.Fatal(err)
	}
}
