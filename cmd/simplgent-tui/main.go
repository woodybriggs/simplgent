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

	logLabelStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("241")).
			Italic(true)

	logStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("243"))
)

type message struct {
	role    string
	content string
	isDone  bool
}

// logBuffer is a thread-safe buffer that captures core agent logs.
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
	showLogs  bool
	width     int
	height    int
}

func initialModel() *model {
	lb := &logBuffer{}
	system, err := simplgent.NewSystem(".", "threads", lb)
	if err != nil {
		log.Fatal(err)
	}

	ti := textinput.New()
	ti.Placeholder = "Send a message..."
	ti.Focus()
	ti.CharLimit = 1000
	ti.Width = 80

	return &model{
		system: system,
		input:  ti,
		logs:   lb,
	}
}

func (m *model) Init() tea.Cmd {
	return textinput.Blink
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.input.Width = msg.Width - 4
		if m.vp.Width == 0 {
			// First size event: create the viewport.
			m.vp = viewport.New(msg.Width, msg.Height-3)
			m.vp.MouseWheelEnabled = true
		} else {
			m.vp.Width = msg.Width
			m.vp.Height = msg.Height - 3
		}
		m.updateViewportContent()
	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyEnter:
			if !m.streaming && !m.showLogs {
				text := m.input.Value()
				if strings.TrimSpace(text) != "" {
					m.messages = append(m.messages, message{role: "user", content: text, isDone: true})
					m.input.Reset()
					cmds = append(cmds, m.sendMessageCmd(text))
				}
			}
		case tea.KeyCtrlC:
			return m, tea.Quit
		case tea.KeyTab:
			m.showLogs = !m.showLogs
		}
	case streamMsg:
		switch msg.event.Type {
		case "text":
			if len(m.messages) > 0 && m.messages[len(m.messages)-1].role == "assistant" {
				m.messages[len(m.messages)-1].content += msg.event.Content
			} else {
				m.messages = append(m.messages, message{role: "assistant", content: msg.event.Content})
			}
		case "tool_call":
			m.messages = append(m.messages, message{role: "tool_call", content: msg.event.ToolName})
		case "tool_result":
			m.messages = append(m.messages, message{role: "tool_result", content: msg.event.Result})
		case "error":
			m.err = fmt.Errorf(msg.event.Error)
			m.streaming = false
		case "done":
			if len(m.messages) > 0 {
				m.messages[len(m.messages)-1].isDone = true
			}
			m.streaming = false
		}
		m.updateViewportContent()
		return m, nil
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	cmds = append(cmds, cmd)

	// Let the viewport handle scrolling.
	var vpCmd tea.Cmd
	m.vp, vpCmd = m.vp.Update(msg)
	cmds = append(cmds, vpCmd)

	return m, tea.Batch(cmds...)
}

// updateViewportContent rebuilds the viewport's content from the current message list.
func (m *model) updateViewportContent() {
	w := m.width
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
		sb.WriteString(errStyle.Render("Error: " + m.err.Error()) + "\n")
	}

	m.vp.SetContent(sb.String())
	m.vp.GotoBottom()
}

// wordWrap wraps text to the given width, breaking at newlines first.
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

func (m *model) View() string {
	if m.width == 0 {
		return "Initializing..."
	}

	if m.showLogs {
		sb := strings.Builder{}
		sb.WriteString(logLabelStyle.Render("LOGS (Tab to toggle back)") + "\n\n")
		logs := m.logs.String()
		if len(logs) > 4000 {
			logs = logs[len(logs)-4000:]
		}
		if logs == "" {
			sb.WriteString("No logs yet.\n")
		} else {
			sb.WriteString(logStyle.Render(logs))
		}
		return sb.String()
	}

	// Bottom row: input + hint (3 lines total).
	hint := lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Render("(ctrl-c quit, tab logs, scroll with mouse)")
	bottom := m.input.View() + "\n" + hint

	// Fill any remaining space so the input is flush at the bottom.
	used := m.vp.Height + 3 // viewport + input + hint
	gap := m.height - used
	if gap < 0 {
		gap = 0
	}
	spacer := strings.Repeat("\n", gap)

	return titleStyle.Render("Simplgent TUI") + "\n" +
		m.vp.View() + "\n" +
		spacer +
		bottom + "\n"
}

func (m *model) sendMessageCmd(text string) tea.Cmd {
	return func() tea.Msg {
		m.streaming = true
		events, tid := m.system.HandleMessage(text, m.threadID)
		m.threadID = tid

		// Forward events to the program using the stored reference
		go func() {
			for event := range events {
				m.program.Send(streamMsg{event: event})
			}
		}()

		// Return nil since we are streaming via the goroutine
		return nil
	}
}

func main() {
	m := initialModel()
	p := tea.NewProgram(m, tea.WithAltScreen())

	// Set the program reference so the model can send messages back to itself
	m.program = p

	if _, err := p.Run(); err != nil {
		log.Fatal(err)
	}
}

type streamMsg struct {
	event  simplgent.StreamEvent
	isDone bool
}
