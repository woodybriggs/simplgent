package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"simplgent/internal/llm"
	"simplgent/internal/luasbox"
	"simplgent/internal/markdown"
	"simplgent/internal/store"
	"simplgent/internal/tools"
)

const logPrefix = "[simplgent]"
const maxSwaps = 5

// ThreadMessage is a unit of communication between parent and child threads.
type ThreadMessage struct {
	From    string // thread ID of sender
	Type    string // "text", "done", "context"
	Content string
}

// ThreadBus enables bidirectional communication between a parent and child thread.
type ThreadBus struct {
	ToChild  chan ThreadMessage
	ToParent chan ThreadMessage
}

func NewThreadBus() *ThreadBus {
	return &ThreadBus{
		ToChild:  make(chan ThreadMessage, 16),
		ToParent: make(chan ThreadMessage, 16),
	}
}

// swapInfo represents a request to hand off the conversation to another agent.
type swapInfo struct {
	Target  string // agent name to swap to
	Context string // context/instructions for the new agent
}

// StreamEvent is emitted by HandleMessage for each meaningful occurrence.
type StreamEvent struct {
	Type string `json:"type"` // text, tool_call, tool_result, done, error, agent_swap

	Content    string `json:"content,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	Arguments  string `json:"arguments,omitempty"`
	Result     string `json:"result,omitempty"`
	Agent      string `json:"agent,omitempty"`
	ThreadID   string `json:"thread_id,omitempty"`
	Error      string `json:"error,omitempty"`
}

// System is the core agent system. Agents are loaded on demand and can swap via the swap_agent tool.
type System struct {
	baseDir      string            // project root containing agents/ and tools/
	defaultAgent string            // first agent from config, used for new threads
	agents       map[string]string // name → file path
	tools        *tools.Registry
	llm          *llm.Client
	store        *store.Store
	lua          markdown.LuaRunner
	logWriter    io.Writer
	threads      *ThreadManager
}

// sendEvent sends a StreamEvent non-blocking. If the channel is full
// (nobody reading, e.g. delegated tasks), the event is dropped rather
// than blocking the runLoop goroutine.
func sendEvent(events chan<- StreamEvent, event StreamEvent) {
	select {
	case events <- event:
	default:
	}
}

func (s *System) logMsg(format string, args ...any) {
	if s.logWriter != nil {
		fmt.Fprintf(s.logWriter, "%s %s\n", logPrefix, fmt.Sprintf(format, args...))
	}
}

// luaRunner is a minimal adapter that satisfies include.LuaRunner.
type luaRunner struct{}

func (luaRunner) Execute(scriptPath string, args map[string]any) (string, error) {
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()
	return sb.Execute(scriptPath, nil)
}

var placeholderAgent = []byte(`---
name: first
model: any 
tools: []
---

You are a helpful assistant. Edit this file to define your personality, instructions, and available tools.
`)

func NewSystem(baseDir string, storeDir string, logWriter io.Writer) (*System, error) {
	agentsDir := filepath.Join(baseDir, "agents")

	// Ensure agents/first.md exists.
	firstPath := filepath.Join(agentsDir, "first.md")
	if _, err := os.Stat(firstPath); os.IsNotExist(err) {
		if err := os.MkdirAll(agentsDir, 0755); err != nil {
			return nil, fmt.Errorf("creating agents directory: %w", err)
		}
		if err := os.WriteFile(firstPath, placeholderAgent, 0644); err != nil {
			return nil, fmt.Errorf("creating placeholder agent: %w", err)
		}
		return nil, fmt.Errorf("agents/first.md not found — created placeholder. Edit it with your agent definition, then restart.")
	}

	s := &System{
		baseDir:   baseDir,
		agents:    make(map[string]string),
		tools:     tools.NewRegistry(),
		llm:       llm.NewClient("/tmp/simpllm.sock"),
		lua:       luaRunner{},
		logWriter: logWriter,
	}

	st, err := store.New(storeDir)
	if err != nil {
		return nil, fmt.Errorf("initializing store: %w", err)
	}
	s.store = st
	s.threads = NewThreadManager(s)

	if err := s.scanTools(); err != nil {
		return nil, err
	}

	if err := s.scanAgents(); err != nil {
		return nil, err
	}

	// Register the reload tool.
	s.tools.Register(&tools.Tool{
		Name:        "reload",
		Description: "Reload all agents and tools from the filesystem without restarting",
		Execute: func(args map[string]any) (string, error) {
			if err := s.scanTools(); err != nil {
				return "", fmt.Errorf("reloading tools: %w", err)
			}
			if err := s.scanAgents(); err != nil {
				return "", fmt.Errorf("reloading agents: %w", err)
			}
			s.logMsg("[STARTUP] reloaded %d agents and %d tools", len(s.agents), s.tools.Count())
			return fmt.Sprintf("Reloaded %d agents and %d tools", len(s.agents), s.tools.Count()), nil
		},
	})

	s.logMsg("[STARTUP] discovered %d agents:", len(s.agents))
	for name, file := range s.agents {
		s.logMsg("[STARTUP]   agent %q → %s", name, file)
	}
	s.logMsg("[STARTUP] discovered %d tools:", s.tools.Count())
	for _, name := range s.tools.Names() {
		s.logMsg("[STARTUP]   tool %q", name)
	}

	if len(s.agents) == 0 {
		return nil, fmt.Errorf("no agents found in agents/")
	}

	// Default agent is the one defined in agents/first.md.
	fm, _, err := markdown.ParseFile(firstPath)
	if err != nil {
		return nil, fmt.Errorf("loading first agent: %w", err)
	}
	s.defaultAgent = fm.Name
	if s.defaultAgent == "" {
		s.defaultAgent = "first"
	}

	// Inject dynamic agent name enums into task and swap tools.
	agentNames := s.AgentNames()
	for _, name := range []string{"do_task", "delegate_task", "swap_agent"} {
		if t, ok := s.tools.Get(name); ok {
			if arg, ok := t.Args["agent"]; ok {
				arg.Enum = agentNames
				t.Args["agent"] = arg
			}
		}
	}

	return s, nil
}

// scanTools reloads all tools from the tools/ directory.
func (s *System) scanTools() error {
	s.tools = tools.NewRegistry()

	toolsDir := filepath.Join(s.baseDir, "tools")
	entries, err := filepath.Glob(filepath.Join(toolsDir, "*.md"))
	if err != nil {
		return err
	}
	for _, file := range entries {
		if err := s.tools.LoadFromMarkdown(file); err != nil {
			return fmt.Errorf("loading tool %s: %w", file, err)
		}
	}

	// Re-register the reload tool after rebuilding the registry.
	s.tools.Register(&tools.Tool{
		Name:        "reload",
		Description: "Reload all agents and tools from the filesystem without restarting",
		Execute: func(args map[string]any) (string, error) {
			if err := s.scanTools(); err != nil {
				return "", fmt.Errorf("reloading tools: %w", err)
			}
			if err := s.scanAgents(); err != nil {
				return "", fmt.Errorf("reloading agents: %w", err)
			}
			return fmt.Sprintf("Reloaded %d agents and %d tools", len(s.agents), s.tools.Count()), nil
		},
	})

	// Inject dynamic agent name enums into task and swap tools.
	agentNames := s.AgentNames()
	taskTools := []string{
		"do_task",
		"delegate_task",
		"swap_agent",
	}

	for _, name := range taskTools {
		if t, ok := s.tools.Get(name); ok {
			if arg, ok := t.Args["agent"]; ok {
				arg.Enum = agentNames
				t.Args["agent"] = arg
			}
		}
	}

	return nil
}

// scanAgents reloads all agents from the agents/ directory.
func (s *System) scanAgents() error {
	agentsDir := filepath.Join(s.baseDir, "agents")
	s.agents = make(map[string]string)

	entries, err := filepath.Glob(filepath.Join(agentsDir, "*.md"))
	if err != nil {
		return err
	}

	for _, file := range entries {
		fm, _, err := markdown.ParseFile(file)
		if err != nil {
			return fmt.Errorf("parsing agent %s: %w", file, err)
		}
		name := fm.Name
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(file), ".md")
		}
		s.agents[name] = file
	}

	if len(s.agents) == 0 {
		return fmt.Errorf("no agents found in agents/")
	}
	// Update the default agent from agents/first.md.
	firstPath := filepath.Join(agentsDir, "first.md")
	if fm, _, err := markdown.ParseFile(firstPath); err == nil {
		s.defaultAgent = fm.Name
		if s.defaultAgent == "" {
			s.defaultAgent = "first"
		}
	}

	return nil
}

func (s *System) AgentNames() []string {
	names := make([]string, 0, len(s.agents))
	for name := range s.agents {
		names = append(names, name)
	}
	return names
}

// AgentInfo holds metadata about an agent.
type AgentInfo struct {
	Name string `json:"name"`
	File string `json:"file"`
}

// Threads returns the thread manager for spawning and managing threads.
func (s *System) Threads() *ThreadManager {
	return s.threads
}

// Agents returns info about all registered agents.
func (s *System) Agents() []AgentInfo {
	out := make([]AgentInfo, 0, len(s.agents))
	for name, file := range s.agents {
		out = append(out, AgentInfo{Name: name, File: file})
	}
	return out
}

// HandleMessage runs the agent loop. Pass empty threadID to start a new thread.
func (s *System) HandleMessage(userMessage string, threadID string) (<-chan StreamEvent, string) {
	return s.HandleMessageWithContext(context.Background(), userMessage, threadID)
}

// HandleMessageWithContext runs the agent loop with a context for cancellation.
func (s *System) HandleMessageWithContext(ctx context.Context, userMessage string, threadID string) (<-chan StreamEvent, string) {
	if threadID == "" {
		threadID = s.store.NewThread()
	}
	s.logMsg("[USER] %s (thread=%s)", truncate(userMessage, 200), threadID[:8])

	events := make(chan StreamEvent)
	go func() {
		defer close(events)
		s.runLoop(ctx, userMessage, threadID, events, nil)
	}()

	return events, threadID
}

func (s *System) runLoop(ctx context.Context, userMessage string, threadID string, events chan<- StreamEvent, bus *ThreadBus, initialAgent ...string) (string, error) {
	history, err := s.store.Load(threadID)
	if err != nil {
		sendEvent(events, StreamEvent{Type: "error", Error: fmt.Sprintf("loading thread: %v", err)})
		return "", fmt.Errorf("loading thread: %w", err)
	}

	// Derive the starting agent: last message with Agent field, or initialAgent, or default.
	currentAgentName := s.defaultAgent
	if len(initialAgent) > 0 && initialAgent[0] != "" {
		currentAgentName = initialAgent[0]
	}
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Agent != "" {
			currentAgentName = history[i].Agent
			break
		}
	}

	// Build messages from history (system prompt is prepended per-agent in the loop).
	var messages []llm.Message
	for _, h := range history {
		text, toolCalls, toolCallID := store.PartsToLLM(h.Content)
		messages = append(messages, llm.Message{
			Role:       h.Role,
			Content:    text,
			ToolCalls:  toolCalls,
			ToolCallID: toolCallID,
		})
	}

	messages = append(messages, llm.Message{
		Role:    "user",
		Content: userMessage,
	})
	s.store.Append(threadID, store.StoredMessage{
		Role:    "user",
		Content: store.PartsFromUser(userMessage),
	})

	swapCount := 0

	for {
		if ctx.Err() != nil {
			s.logMsg("[AGENT] context canceled before iteration")
			sendEvent(events, StreamEvent{Type: "error", Error: "canceled"})
			return "", ctx.Err()
		}

		// Check for notifications from background tasks.
		if notifs := s.threads.DrainNotifications(); len(notifs) > 0 {
			var sb strings.Builder
			for _, n := range notifs {
				sb.WriteString(fmt.Sprintf("[Notification] Background task %s (%s) stopped: %s\n", n.ThreadID[:8], n.Agent, n.Message))
			}
			notifMsg := sb.String()
			s.logMsg("[AGENT] injecting %d notification(s)", len(notifs))
			messages = append(messages, llm.Message{Role: "user", Content: notifMsg})
		}
		agent, err := s.loadAgent(currentAgentName)
		if err != nil {
			sendEvent(events, StreamEvent{Type: "error", Error: err.Error()})
			return "", err
		}

		s.logMsg("[AGENT] agent=%s model=%s", agent.Name, agent.Model)

		// Build tool defs: task tools + swap_agent + reload + agent's own tools.
		// Child threads (bus != nil) cannot delegate or spawn tasks — only the root thread can.
		var toolDefs []tools.ToolDefinition
		for _, builtin := range []string{"do_task", "delegate_task", "check_task", "await_task", "list_tasks", "swap_agent", "reload"} {
			if bus != nil && (builtin == "do_task" || builtin == "delegate_task" || builtin == "check_task" || builtin == "await_task" || builtin == "list_tasks") {
				continue
			}
			if t, ok := s.tools.Get(builtin); ok {
				toolDefs = append(toolDefs, t.Definition())
			}
			for _, toolName := range agent.Tools {
				if tool, ok := s.tools.Get(toolName); ok {
					toolDefs = append(toolDefs, tool.Definition())
				}
			}

			// Prepend system prompt for this agent.
			allMessages := make([]llm.Message, 0, len(messages)+1)
			allMessages = append(allMessages, llm.Message{Role: "system", Content: agent.Prompt})
			allMessages = append(allMessages, messages...)

			// Set up bus input channel (nil when no bus).
			var busIn <-chan ThreadMessage
			if bus != nil {
				busIn = bus.ToChild
			}
			s.logMsg("[AGENT] calling model %s", agent.Model)
			ch, err := s.llm.ChatStream(agent.Model, allMessages, toolDefs, threadID)
			if err != nil {
				s.logMsg("[AGENT] LLM error: %v", err)
				sendEvent(events, StreamEvent{Type: "error", Error: err.Error()})
				return "", err
			}

			var content strings.Builder
			toolCalls := make(map[int]*llm.ToolCall)

			// Collect LLM response while also checking for bus messages and cancellation.
			collecting := true
			for collecting {
				select {
				case <-ctx.Done():
					s.logMsg("[AGENT] context canceled")
					sendEvent(events, StreamEvent{Type: "error", Error: "canceled"})
					return "", ctx.Err()

				case chunk, ok := <-ch:
					if !ok {
						collecting = false
						continue
					}
					if len(chunk.Choices) == 0 {
						continue
					}
					delta := chunk.Choices[0].Delta

					if delta.Content != "" {
						content.WriteString(delta.Content)
						sendEvent(events, StreamEvent{Type: "text", Content: delta.Content})
					}

					for _, tc := range delta.ToolCalls {
						existing, ok := toolCalls[tc.Index]
						if !ok {
							toolCalls[tc.Index] = &llm.ToolCall{
								ID:   tc.ID,
								Type: tc.Type,
								Function: llm.FunctionCall{
									Name:      tc.Function.Name,
									Arguments: tc.Function.Arguments,
								},
							}
						} else {
							if tc.ID != "" {
								existing.ID = tc.ID
							}
							if tc.Type != "" {
								existing.Type = tc.Type
							}
							if tc.Function.Name != "" {
								existing.Function.Name = tc.Function.Name
							}
							existing.Function.Arguments += tc.Function.Arguments
						}
					}
				case msg, ok := <-busIn:
					if !ok {
						busIn = nil // closed, stop checking
						continue
					}
					switch msg.Type {
					case "context":
						s.logMsg("[AGENT] received context from parent: %s", truncate(msg.Content, 100))
						messages = append(messages, llm.Message{Role: "user", Content: msg.Content})
					}
				}
			}
			if len(toolCalls) == 0 {
				s.logMsg("[AGENT] responding with text (%d chars)", content.Len())
				s.store.Append(threadID, store.StoredMessage{
					Role:    "assistant",
					Content: store.PartsFromAssistant(content.String(), nil),
				})

				// If this is a child thread, send result to parent via bus (non-blocking).
				if bus != nil {
					select {
					case bus.ToParent <- ThreadMessage{
						From:    threadID,
						Type:    "done",
						Content: content.String(),
					}:
					default:
						// nobody reading — result captured by ThreadManager
					}
				}
				sendEvent(events, StreamEvent{Type: "done", ThreadID: threadID})
				return content.String(), nil
			}

			calls := make([]llm.ToolCall, 0, len(toolCalls))
			for i := 0; i < len(toolCalls); i++ {
				calls = append(calls, *toolCalls[i])
			}
			s.logMsg("[AGENT] making %d tool call(s)", len(calls))

			s.store.Append(threadID, store.StoredMessage{
				Role:    "assistant",
				Content: store.PartsFromAssistant(content.String(), calls),
			})

			messages = append(messages, llm.Message{
				Role:      "assistant",
				Content:   content.String(),
				ToolCalls: calls,
			})

			// Handle tool calls; detect swap_agent to break and re-enter with new agent.
			var swapRequest *swapInfo
			for _, tc := range calls {
				switch tc.Function.Name {
				case "swap_agent":
					var args struct {
						Agent   string `json:"agent"`
						Context string `json:"context"`
					}
					json.Unmarshal([]byte(tc.Function.Arguments), &args)
					swapRequest = &swapInfo{Target: args.Agent, Context: args.Context}
					s.logMsg("[AGENT] -> swap_agent(%s)", args.Agent)
					sendEvent(events, StreamEvent{
						Type:       "tool_call",
						ToolCallID: tc.ID,
						ToolName:   "swap_agent",
						Arguments:  tc.Function.Arguments,
					})

					// Store the swap as a tool result so history is consistent.
					swapResult := fmt.Sprintf("Swapping conversation to agent %q.", args.Agent)
					sendEvent(events, StreamEvent{
						Type:       "tool_result",
						ToolCallID: tc.ID,
						Result:     swapResult,
					})
					messages = append(messages, llm.Message{
						Role:       "tool",
						Content:    swapResult,
						ToolCallID: tc.ID,
					})
					s.store.Append(threadID, store.StoredMessage{
						Role:    "tool",
						Content: store.PartsFromToolResult(tc.ID, swapResult),
					})

				case "do_task":
					var args struct {
						Agent string `json:"agent"`
						Task  string `json:"task"`
					}
					json.Unmarshal([]byte(tc.Function.Arguments), &args)
					childThreadID := store.ChildThreadID(threadID)
					s.logMsg("[AGENT:%s] -> do_task(%s) child=%s: %s", currentAgentName, args.Agent, childThreadID[:8], truncate(args.Task, 150))
					sendEvent(events, StreamEvent{
						Type:       "tool_call",
						ToolCallID: tc.ID,
						ToolName:   tc.Function.Name,
						Arguments:  tc.Function.Arguments,
					})

					// Spawn child via ThreadManager and wait for result.
					managed := s.threads.SpawnChild(args.Task, args.Agent, childThreadID, threadID)

					// Forward child events to parent.
					for event := range managed.Events {
						events <- event
					}
					// Wait for child result.
					childResult := managed.Wait()
					result := childResult.Content
					if childResult.Error != nil {
						result = fmt.Sprintf("Error: %v", childResult.Error)
					}
					s.logMsg("[AGENT:%s] <- do_task(%s) child=%s returned %d chars", currentAgentName, args.Agent, childThreadID[:8], len(result))

					sendEvent(events, StreamEvent{
						Type:       "tool_result",
						ToolCallID: tc.ID,
						Result:     result,
					})

					messages = append(messages, llm.Message{
						Role:       "tool",
						Content:    result,
						ToolCallID: tc.ID,
					})
					s.store.Append(threadID, store.StoredMessage{
						Role:        "tool",
						Content:     store.PartsFromToolResult(tc.ID, result),
						ChildThread: childThreadID,
					})

				case "delegate_task":
					var args struct {
						Agent string `json:"agent"`
						Task  string `json:"task"`
					}
					json.Unmarshal([]byte(tc.Function.Arguments), &args)
					childThreadID := store.ChildThreadID(threadID)
					s.logMsg("[AGENT:%s] -> delegate_task(%s) child=%s: %s", currentAgentName, args.Agent, childThreadID[:8], truncate(args.Task, 150))
					sendEvent(events, StreamEvent{
						Type:       "tool_call",
						ToolCallID: tc.ID,
						ToolName:   tc.Function.Name,
						Arguments:  tc.Function.Arguments,
					})

					// Spawn child in background via ThreadManager (non-blocking).
					s.threads.SpawnChild(args.Task, args.Agent, childThreadID, threadID)

					result := fmt.Sprintf("Task delegated. Task ID: %s", childThreadID)
					s.logMsg("[AGENT:%s] <- delegate_task(%s) child=%s delegated", currentAgentName, args.Agent, childThreadID[:8])

					sendEvent(events, StreamEvent{
						Type:       "tool_result",
						ToolCallID: tc.ID,
						Result:     result,
					})

					messages = append(messages, llm.Message{
						Role:       "tool",
						Content:    result,
						ToolCallID: tc.ID,
					})
					s.store.Append(threadID, store.StoredMessage{
						Role:    "tool",
						Content: store.PartsFromToolResult(tc.ID, result),
					})

				case "check_task":
					var args struct {
						TaskID string `json:"task_id"`
					}
					json.Unmarshal([]byte(tc.Function.Arguments), &args)
					s.logMsg("[AGENT:%s] -> check_task(%s)", currentAgentName, args.TaskID[:8])
					sendEvent(events, StreamEvent{
						Type:       "tool_call",
						ToolCallID: tc.ID,
						ToolName:   tc.Function.Name,
						Arguments:  tc.Function.Arguments,
					})

					managed, ok := s.threads.Get(args.TaskID)
					var result string
					if !ok {
						result = fmt.Sprintf("Unknown task ID: %s", args.TaskID)
					} else {
						status, _ := s.threads.GetStatus(args.TaskID)
						if status == StatusRunning {
							result = fmt.Sprintf("Status: running (agent=%s)", managed.Agent)
						} else {
							childResult := managed.Wait()
							if childResult.Error != nil {
								result = fmt.Sprintf("Status: stopped (error)\n\n%v", childResult.Error)
							} else {
								result = fmt.Sprintf("Status: stopped (done)\n\n%s", childResult.Content)
							}
						}
					}

					s.logMsg("[AGENT:%s] <- check_task(%s): %s", currentAgentName, args.TaskID[:8], truncate(result, 100))

					sendEvent(events, StreamEvent{
						Type:       "tool_result",
						ToolCallID: tc.ID,
						Result:     result,
					})

					messages = append(messages, llm.Message{
						Role:       "tool",
						Content:    result,
						ToolCallID: tc.ID,
					})
					s.store.Append(threadID, store.StoredMessage{
						Role:    "tool",
						Content: store.PartsFromToolResult(tc.ID, result),
					})

				case "await_task":
					var args struct {
						TaskID string `json:"task_id"`
					}
					json.Unmarshal([]byte(tc.Function.Arguments), &args)
					s.logMsg("[AGENT:%s] -> await_task(%s)", currentAgentName, args.TaskID[:8])
					sendEvent(events, StreamEvent{
						Type:       "tool_call",
						ToolCallID: tc.ID,
						ToolName:   tc.Function.Name,
						Arguments:  tc.Function.Arguments,
					})

					managed, ok := s.threads.Get(args.TaskID)
					var result string
					if !ok {
						result = fmt.Sprintf("Unknown task ID: %s", args.TaskID)
					} else {
						status, _ := s.threads.GetStatus(args.TaskID)
						if status == StatusRunning {
							// Forward events while waiting.
							for event := range managed.Events {
								events <- event
							}
						}
						childResult := managed.Wait()
						result = childResult.Content
						if childResult.Error != nil {
							result = fmt.Sprintf("Error: %v", childResult.Error)
						}
					}

					s.logMsg("[AGENT:%s] <- await_task(%s): %d chars", currentAgentName, args.TaskID[:8], len(result))

					sendEvent(events, StreamEvent{
						Type:       "tool_result",
						ToolCallID: tc.ID,
						Result:     result,
					})

					messages = append(messages, llm.Message{
						Role:       "tool",
						Content:    result,
						ToolCallID: tc.ID,
					})
					s.store.Append(threadID, store.StoredMessage{
						Role:    "tool",
						Content: store.PartsFromToolResult(tc.ID, result),
					})

				case "list_tasks":
					s.logMsg("[AGENT:%s] -> list_tasks()", currentAgentName)
					sendEvent(events, StreamEvent{
						Type:       "tool_call",
						ToolCallID: tc.ID,
						ToolName:   "list_tasks",
					})

					allThreads := s.threads.All()
					var result string
					if len(allThreads) == 0 {
						result = "No tasks."
					} else {
						var sb strings.Builder
						for _, mt := range allThreads {
							sb.WriteString(fmt.Sprintf("- %s  agent=%s  status=%s\n", mt.ID[:8], mt.Agent, mt.Status))
						}
						result = sb.String()
					}

					s.logMsg("[AGENT:%s] <- list_tasks(): %d tasks", currentAgentName, len(allThreads))

					sendEvent(events, StreamEvent{
						Type:       "tool_result",
						ToolCallID: tc.ID,
						Result:     result,
					})

					messages = append(messages, llm.Message{
						Role:       "tool",
						Content:    result,
						ToolCallID: tc.ID,
					})
					s.store.Append(threadID, store.StoredMessage{
						Role:    "tool",
						Content: store.PartsFromToolResult(tc.ID, result),
					})

				case "reload":
					s.logMsg("[AGENT] -> reload()")
					sendEvent(events, StreamEvent{
						Type:       "tool_call",
						ToolCallID: tc.ID,
						ToolName:   "reload",
					})

					reloadTool, ok := s.tools.Get("reload")
					var reloadResult string
					if ok {
						reloadResult, _ = reloadTool.Execute(nil)
					} else {
						reloadResult = "reload tool not found"
					}

					sendEvent(events, StreamEvent{
						Type:       "tool_result",
						ToolCallID: tc.ID,
						Result:     reloadResult,
					})
					messages = append(messages, llm.Message{
						Role:       "tool",
						Content:    reloadResult,
						ToolCallID: tc.ID,
					})
					s.store.Append(threadID, store.StoredMessage{
						Role:    "tool",
						Content: store.PartsFromToolResult(tc.ID, reloadResult),
					})
				default:
					// Execute any tool registered in the tool registry.
					tool, ok := s.tools.Get(tc.Function.Name)
					if !ok {
						s.logMsg("[AGENT] unknown tool: %s", tc.Function.Name)
						toolResult := fmt.Sprintf("Unknown tool: %s", tc.Function.Name)
						sendEvent(events, StreamEvent{
							Type:       "tool_call",
							ToolCallID: tc.ID,
							ToolName:   tc.Function.Name,
							Arguments:  tc.Function.Arguments,
						})
						sendEvent(events, StreamEvent{
							Type:       "tool_result",
							ToolCallID: tc.ID,
							Result:     toolResult,
						})
						messages = append(messages, llm.Message{
							Role:       "tool",
							Content:    toolResult,
							ToolCallID: tc.ID,
						})
						s.store.Append(threadID, store.StoredMessage{
							Role:    "tool",
							Content: store.PartsFromToolResult(tc.ID, toolResult),
						})
						continue
					}

					var toolArgs map[string]any
					json.Unmarshal([]byte(tc.Function.Arguments), &toolArgs)
					s.logMsg("[AGENT] -> %s(%v)", tc.Function.Name, summarizeArgs(toolArgs))

					sendEvent(events, StreamEvent{
						Type:       "tool_call",
						ToolCallID: tc.ID,
						ToolName:   tc.Function.Name,
						Arguments:  tc.Function.Arguments,
					})

					toolResult, err := tool.Execute(toolArgs)
					if err != nil {
						s.logMsg("[AGENT] <- %s error: %v", tc.Function.Name, err)
						toolResult = fmt.Sprintf("Error: %v", err)
					} else {
						s.logMsg("[AGENT] <- %s returned %d chars", tc.Function.Name, len(toolResult))
					}

					sendEvent(events, StreamEvent{
						Type:       "tool_result",
						ToolCallID: tc.ID,
						Result:     toolResult,
					})

					messages = append(messages, llm.Message{
						Role:       "tool",
						Content:    toolResult,
						ToolCallID: tc.ID,
					})
					s.store.Append(threadID, store.StoredMessage{
						Role:    "tool",
						Content: store.PartsFromToolResult(tc.ID, toolResult),
					})
				}
			}

			// If a swap was requested, switch agents and continue the outer loop.
			if swapRequest != nil {
				swapCount++
				if swapCount > maxSwaps {
					sendEvent(events, StreamEvent{Type: "error", Error: fmt.Sprintf("exceeded max agent swaps (%d)", maxSwaps)})
					return "", fmt.Errorf("exceeded max agent swaps (%d)", maxSwaps)
				}

				// Inject the swap context as a tool result so the new agent sees it.
				messages = append(messages, llm.Message{
					Role:       "tool",
					Content:    swapRequest.Context,
					ToolCallID: "swap_" + currentAgentName + "_" + swapRequest.Target,
				})
				s.store.Append(threadID, store.StoredMessage{
					Role:    "tool",
					Content: store.PartsFromToolResult("swap_"+currentAgentName+"_"+swapRequest.Target, swapRequest.Context),
					Agent:   swapRequest.Target,
				})

				sendEvent(events, StreamEvent{Type: "agent_swap", Agent: swapRequest.Target})
				currentAgentName = swapRequest.Target
				continue
			}
		}
	}
}

// loadAgent loads an agent from its file, injects tool registry, and returns it.
func (s *System) loadAgent(name string) (*markdown.Agent, error) {
	filePath, ok := s.agents[name]
	if !ok {
		return nil, fmt.Errorf("unknown agent: %s", name)
	}
	fm, body, err := markdown.ParseFileWith(filePath, s.lua)
	if err != nil {
		return nil, fmt.Errorf("loading agent %s: %w", name, err)
	}
	agent := &markdown.Agent{
		Name:   fm.Name,
		Model:  fm.Model,
		Tools:  fm.Tools,
		Prompt: body,
	}

	s.injectToolRegistry(agent)
	return agent, nil
}

// injectToolRegistry appends a ## Tools Registry section to the agent's prompt
// containing the markdown documentation for each tool the agent has access to.
func (s *System) injectToolRegistry(agent *markdown.Agent) {
	var sb strings.Builder
	sb.WriteString("\n\n## Tools Registry\n")

	for _, toolName := range agent.Tools {
		tool, ok := s.tools.Get(toolName)
		if !ok {
			continue
		}
		sb.WriteString("\n")
		sb.WriteString(tool.UsageGuide)
		sb.WriteString("\n")
	}
	agent.Prompt += sb.String()
}

func truncate(s string, max int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}

func summarizeArgs(args map[string]any) string {
	if args == nil {
		return ""
	}
	parts := make([]string, 0, len(args))
	for k, v := range args {
		s := fmt.Sprintf("%v", v)
		s = truncate(s, 80)
		parts = append(parts, fmt.Sprintf("%s=%s", k, s))
	}
	return strings.Join(parts, ", ")
}
