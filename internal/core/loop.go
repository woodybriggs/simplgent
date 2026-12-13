package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"simplgent/internal/kv"
	"simplgent/internal/llm"
	"simplgent/internal/luasbox"
	"simplgent/internal/markdown"
	"simplgent/internal/store"
	"simplgent/internal/tools"
)

const logPrefix = "[simplgent]"

const maxSwaps = 5

// maxEmptyNudges bounds consecutive empty completions per turn (F7): after
// this many nudges, a further empty response fails the turn instead of
// nudging the model forever.
const maxEmptyNudges = 3

// turnIdleTimeout is the no-progress watchdog for a turn that holds the
// single-flight slot (P2-11): if no stream event is emitted, no model
// chunk arrives, and the turn is not inside tool execution for this long,
// the turn fails instead of holding the slot forever. The 60s per-chunk
// LLM watchdog (F2) covers stalls inside a request; this covers the
// turn-level gaps around them. A package var (not const) so tests can
// shorten it; production value is 5 minutes.
var turnIdleTimeout = 5 * time.Minute

// compactionTimeout bounds one compaction summarization request (F11): the
// turn's context is threaded in and this budget is applied on top, so a hung
// summarizer cannot park the loop and a canceled turn aborts it promptly.
const compactionTimeout = 5 * time.Minute

// Context window thresholds: above compactThresholdPct a hint is injected
// telling the agent to compact; above hardCompactPct the thread is compacted
// automatically before the next prompt, because ignoring the hint at that
// point would fail the turn at the window limit.
const (
	defaultContextWindow = 128000
	compactThresholdPct  = 0.20
	hardCompactPct       = 0.90
)

// maxContextLenCompacts bounds how many times one runLoop call forces a
// compaction after a context-length rejection (P0-2) before surfacing the
// error to the exit gate. A compaction that cannot shrink the request far
// enough must not loop; the gate bounds re-entry across attempts.
const maxContextLenCompacts = 1

// maxErrorBackoff caps how long the exit gate may sleep between error
// re-entries, including a server's Retry-After (P0-2): a huge or hostile
// value must not park the turn for minutes.
const maxErrorBackoff = 30 * time.Second

// swapInfo represents a request to hand off the conversation to another agent.
type swapInfo struct {
	Target  string // agent name to swap to
	Context string // context/instructions for the new agent
}

// StreamEvent is emitted by HandleMessage for each meaningful occurrence.
type StreamEvent struct {
	Type string `json:"type"` // text, thinking, tool_call, tool_result, approval_request, plan_update, sidebar_update, thread_title_update, usage, turn_end, done, error, canceled, agent_swap

	Content    string `json:"content,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	Arguments  string `json:"arguments,omitempty"`
	Result     string `json:"result,omitempty"`
	Agent      string `json:"agent,omitempty"`
	ThreadID   string `json:"thread_id,omitempty"`
	Title      string `json:"title,omitempty"` // thread_title_update
	Error      string `json:"error,omitempty"`

	Approval *ApprovalRequest `json:"approval,omitempty"` // approval_request
	Usage    *llm.Usage       `json:"usage,omitempty"`    // usage (per-request token counts, emitted once per LLM request)
}

// System is the core agent system. Agents are loaded on demand and can swap via the swap_agent tool.
type System struct {
	baseDir             string            // project root containing agents/ and tools/
	defaultAgent        string            // first agent from config, used for new threads
	agents              map[string]string // name → file path (system:2 only)
	tools               *tools.Registry
	llm                 *llm.Client
	store               *store.Store
	kv                  *kv.Store     // durable KV backing the Lua `kv` module
	rootFlags           *rootRegistry // durable root registry (orphan_thread): dotted IDs flagged as conversation roots
	approvals           approvals     // tool calls waiting on the user
	lua                 markdown.LuaRunner
	logWriter           io.Writer
	threads             *ThreadManager
	eventLogs           EventLogStore   // per-thread EventLog registry (design §4.4): inbox today; notifications + cross-thread next
	qSeen               sync.Map        // in-process dedupe for question/answer delivery (questions.go): reconcile must not re-queue what ask/reply already appended
	taskClassifier      *taskClassifier // system:1 agent driving auto-compaction (nil = disabled)
	compactionThreshold float64         // fraction of context window to trigger compaction hints (default 0.20)

	// Sidebar section registry (plan 2445e040): in-memory, root → tool →
	// markdown, with a per-pair dirty flag gating sidebar_update pushes.
	sidebarMu       sync.Mutex
	sidebarSections map[string]map[string]string
	sidebarDirty    map[string]map[string]bool

	// Auto-title generation: single-flight guard per root thread (title.go).
	titleMu       sync.Mutex
	titleInFlight map[string]bool
	autoTitle     bool // background title generation; enabled by NewSystem, off in bare literals (tests)
}

// taskClassifier holds a system:1 agent used to detect natural task-completion
// breaks for auto-compaction.
type taskClassifier struct {
	model     string
	questions map[string]llm.SystemOneQuestion
	preamble  string
}

// sendEvent sends a StreamEvent non-blocking. If the channel is full
// (nobody reading, e.g. delegated tasks), the event is dropped rather
// than blocking the runLoop goroutine.
func sendEvent(events chan<- StreamEvent, event StreamEvent) {
	// Closed-stream race (see emitBounded): the turn that owned the
	// channel has ended; dropping is the correct outcome.
	defer func() { _ = recover() }()
	select {
	case events <- event:
	default:
	}
}

// emitBounded sends on an attached consumer's output-plane stream without
// ever blocking the producer (F6). The stream is display-only: the
// conversation is persisted independently by runLoop, so a consumer that
// stops draining loses display events, never work. Policy is
// drop-oldest — when the buffer is full the oldest queued event is
// discarded to make room for the newest, which keeps the latest state
// visible and, because terminal events (done/error/canceled) are emitted
// last, keeps them from being crowded out. Every drop is logged so a
// wedged consumer is diagnosable instead of silent. The EventLog/wake
// input plane is a different plane and never routes through here.
func (s *System) emitBounded(events chan StreamEvent, event StreamEvent) {
	// send on a closed channel panics even in a select with default;
	// an out-of-band emitter (title generation, title.go) can race
	// runTurn's close(events). The consumer is gone — drop the event,
	// the TUI poll repairs the view.
	defer func() { _ = recover() }()
	select {
	case events <- event:
		return
	default:
	}
	// Full: make room by dropping the oldest queued event.
	select {
	case <-events:
	default:
	}
	select {
	case events <- event:
		s.logMsg("[AGENT] stream event dropped (drop-oldest, consumer not draining): %s", event.Type)
	default:
		// Unreachable with a single producer (runLoop owns the stream);
		// kept so the send can never block if that ever changes.
		s.logMsg("[AGENT] stream event dropped (no room, consumer not draining): %s", event.Type)
	}
}

func (s *System) logMsg(format string, args ...any) {
	if s.logWriter != nil {
		fmt.Fprintf(s.logWriter, "%s %s\n", logPrefix, fmt.Sprintf(format, args...))
	}
}

// loadConfig reads simplgent.config.lua from the base directory and applies
// the values. Missing file or fields fall back to defaults.
func (s *System) loadConfig() {
	// Set defaults.
	s.compactionThreshold = compactThresholdPct
	s.defaultAgent = "first"

	cfg, err := luasbox.LoadConfigFile(filepath.Join(s.baseDir, "simplgent.config.lua"))
	if err != nil {
		s.logMsg("[CONFIG] error loading simplgent.config.lua: %v", err)
		return
	}
	if cfg == nil {
		return
	}

	if v, ok := cfg["compaction_threshold"].(float64); ok && v > 0 && v <= 1 {
		s.compactionThreshold = v
		s.logMsg("[CONFIG] compaction_threshold = %.2f", v)
	}
	if v, ok := cfg["default_agent"].(string); ok && v != "" {
		s.defaultAgent = v
		s.logMsg("[CONFIG] default_agent = %s", v)
	}
}

// luaRunner is a minimal adapter that satisfies include.LuaRunner.
type luaRunner struct{}

func (luaRunner) Execute(scriptPath string, args map[string]any) (string, error) {
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()
	return sb.Execute(scriptPath, args)
}

func NewSystem(baseDir string, storeDir string, logWriter io.Writer) (*System, error) {
	agentsDir := filepath.Join(baseDir, "agents")

	s := &System{
		baseDir:       baseDir,
		agents:        make(map[string]string),
		tools:         tools.NewRegistry(),
		llm:           llm.NewClient("/tmp/simpllm.sock"),
		lua:           luaRunner{},
		logWriter:     logWriter,
		titleInFlight: make(map[string]bool),
		autoTitle:     true,
	}

	// Load simplgent.config.lua if present — determines default_agent.
	s.loadConfig()

	// Ensure the default agent file exists.
	rootAgentPath := filepath.Join(agentsDir, s.defaultAgent+".md")
	if _, err := os.Stat(rootAgentPath); os.IsNotExist(err) {
		if err := os.MkdirAll(agentsDir, 0755); err != nil {
			return nil, fmt.Errorf("creating agents directory: %w", err)
		}
		placeholder := []byte(fmt.Sprintf("---\nname: %s\nmodel: any\ntools: []\n---\n\nYou are a helpful assistant. Edit this file to define your personality, instructions, and available tools.\n", s.defaultAgent))
		if err := os.WriteFile(rootAgentPath, placeholder, 0644); err != nil {
			return nil, fmt.Errorf("creating placeholder agent: %w", err)
		}
		return nil, fmt.Errorf("agents/%s.md not found — created placeholder. Edit it with your agent definition, then restart.", s.defaultAgent)
	}

	st, err := store.New(storeDir)
	if err != nil {
		return nil, fmt.Errorf("initializing store: %w", err)
	}
	s.store = st

	// Durable KV store for the Lua `kv` module, coexisting with the thread
	// logs in storeDir. A second Open of the same path fails on bbolt's
	// file lock — that is the signal another simplgent process owns this
	// storeDir.
	kvStore, err := kv.Open(filepath.Join(storeDir, "kv.db"))
	if err != nil {
		return nil, fmt.Errorf("opening kv store — storeDir already in use by another simplgent process? (%s): %w", storeDir, err)
	}
	s.kv = kvStore
	importLegacyBoards(s.kv, storeDir)
	s.rootFlags = newRootRegistry()
	if err := s.loadRootFlags(); err != nil {
		s.Close()
		return nil, fmt.Errorf("loading root registry: %w", err)
	}
	s.threads = NewThreadManager(s)

	if err := s.scanTools(); err != nil {
		s.Close()
		return nil, err
	}

	if err := s.scanAgents(); err != nil {
		s.Close()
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

	// The `plan` tool registers inside scanTools (like reload) so it
	// survives tool reloads; the tool dispatch binds the calling thread
	// before each run — see registerPlanTool and execPlan below.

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

	// Default agent name comes from config; the file was already validated above.
	// If the frontmatter specifies a different name, prefer that.
	fm, _, err := markdown.ParseFile(rootAgentPath)
	if err != nil {
		return nil, fmt.Errorf("loading default agent: %w", err)
	}
	if fm.Name != "" {
		s.defaultAgent = fm.Name
	}

	// Inject dynamic agent name enums into task and swap tools.
	agentNames := s.AgentNames()
	for _, name := range []string{"do_task", "delegate_task", "swap_agent", "summon_agent"} {
		if t, ok := s.tools.Get(name); ok {
			if arg, ok := t.Args["agent"]; ok {
				arg.Enum = agentNames
				t.Args["agent"] = arg
			}
		}
	}

	return s, nil
}

// Close releases resources owned by the System — currently the kv store.
// Idempotent: closing twice (or with no kv) is a no-op. Thread logs and
// plan boards live in kv, closed with the store. Signal handlers are a
// non-goal (see plan 3182f513 task 3).
func (s *System) Close() error {
	if s == nil {
		return nil
	}
	return s.kv.Close()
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

	// Register the `plan` tool (registered in code, not tools/*.md: its
	// execution is thread-bound — see registerPlanTool/execPlan).
	s.registerPlanTool()

	// Register the `update_thread_title` tool (in code, not tools/*.md —
	// it re-stamps the root thread via root_thread_id; see title.go).
	s.registerTitleTool()

	// Inject dynamic agent name enums into task and swap tools.
	agentNames := s.AgentNames()
	taskTools := []string{
		"do_task",
		"delegate_task",
		"summon_agent",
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

	// Stamp the kv store on every tool after the registry rebuild: Lua tool
	// closures read tool.KV at call time and pass it to the sandbox via
	// luasbox.WithKV so require("kv") resolves.
	for _, name := range s.tools.Names() {
		if t, ok := s.tools.Get(name); ok {
			t.KV = s.kv
			// Same stamping for the sidebar setter: Lua tools write their
			// sidebar section through require("sidebar") (plan 2445e040).
			t.Sidebar = s.SetSidebarSection
		}
	}

	return nil
}

// registerPlanTool installs the `plan` workhorse tool (PLAN.md §3). It is
// registered in code — not tools/*.md — because its execution is
// thread-scoped: the tool dispatch binds the calling thread before every
// run (see the default case of the dispatch loop) and execPlan resolves
// the root's board from it. Called from scanTools so the tool survives a
// reload.
func (s *System) registerPlanTool() {
	s.tools.Register(&tools.Tool{
		Name: "plan",
		Description: "Durable task plan board for long-horizon work (survives compaction and restarts). " +
			"One tool, five actions: create a plan from an ordered task list, show the current plan as a " +
			"compact per-task table, list plans on this board, update a task's status/title/result_summary " +
			"or append a new task, and atomically claim a pending task for yourself. All calls operate on " +
			"the board owned by this thread's root.",
		Args:       planArgDefs(),
		UsageGuide: planUsageGuide,
		Execute: func(map[string]any) (string, error) {
			// The dispatch binds the calling thread (board scope) before
			// running plan; a direct registry call has no thread context.
			return "", fmt.Errorf("plan: no calling thread context (must be invoked through the agent loop)")
		},
	})
}

// planArgDefs is the argument schema for the `plan` tool. Field names are
// part of the contract with the LLM — descriptions are explicit so it
// never has to guess (PLAN.md §3).
func planArgDefs() map[string]markdown.ArgDef {
	return map[string]markdown.ArgDef{
		"action": {Type: "string", Description: "Which operation to perform.", Enum: []string{"create", "show", "list", "update", "claim"}, Required: true},
		"title": {Type: "string", Description: "create: plan title (required for create). " +
			"update: new title for the task named by task_id."},
		"tasks": {Type: "array", Description: "create: optional ordered list of task descriptions to add " +
			"to the new plan (JSON array of strings, e.g. [design, build, test])."},
		"plan_id": {Type: "string", Description: "show/update: which plan to target; defaults to the most " +
			"recent plan on this board."},
		"task_id": {Type: "string", Description: "update/claim: ID of the task to mutate or claim. update " +
			"requires task_id unless add_task is set; claim without task_id takes the next pending task."},
		"status": {Type: "string", Description: "update: new status for the task named by task_id.",
			Enum: TaskStatuses},
		"result_summary": {Type: "string", Description: "update: outcome note stored on the task (e.g. what " +
			"a delegate finished). May be set alone; the status then stays unchanged."},
		"add_task": {Type: "string", Description: "update: append a new pending task with this description " +
			"to the plan instead of mutating an existing task."},
	}
}

// planUsageGuide is injected into agent prompts that list `plan` in their
// tools frontmatter; the tool schema above is always sent regardless.
const planUsageGuide = `## plan

Durable task board — mutations persist to the thread-scoped KV store and
broadcast a plan_update event, so progress survives compaction, restarts, and thread
cleanup. Every call resolves to the board of your root thread (children
read and mutate their root's plan).

- ` + "`create`" + ` — make a plan: ` + "`title`" + ` (required) + optional ` + "`tasks`" + ` (ordered list of
  descriptions). Returns the plan ID and a snapshot.
- ` + "`show`" + ` — compact snapshot of the current plan: one line per task with
  status. Optional ` + "`plan_id`" + `; defaults to the most recent plan.
- ` + "`list`" + ` — all plans on this board (id, status, title).
- ` + "`update`" + ` — give ` + "`task_id`" + ` plus at least one of ` + "`status`" + ` / ` + "`title`" + ` / ` + "`result_summary`" + `,
  or give ` + "`add_task`" + ` (a description) to append a new task instead.
- ` + "`claim`" + ` — atomically move a task pending → in_progress and set the
  assignee to you. Optional ` + "`task_id`" + `; without it, claims the first pending
  task. Parallel delegates cannot double-claim the same task.

Task statuses: pending, in_progress, blocked, done, failed, cancelled.
`

// execPlan implements the `plan` tool (PLAN.md §3) by running plan.lua
// against the kv-backed board owned by the calling thread's root —
// children act on their root's board. Tool args pass through verbatim;
// plan.lua validates the action, shapes every output string, and owns
// all board mutations (atomic within a single kv.update). Failures
// return an error so the dispatch reports "Error: ..." to the LLM and
// skips the plan_update emission.
func (s *System) execPlan(threadID string, args map[string]any) (string, error) {
	return s.runPlan(s.RootOf(threadID), threadID, args)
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
		fm, body, err := markdown.ParseFile(file)
		if err != nil {
			return fmt.Errorf("parsing agent %s: %w", file, err)
		}
		name := fm.Name
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(file), ".md")
		}
		// System:1 agents are decision agents — registered as ask_* tools,
		// not as conversational agents.
		if fm.System == 1 {
			if err := s.registerDecisionTool(name, fm, body); err != nil {
				return fmt.Errorf("registering system:1 agent %s: %w", name, err)
			}
			// A system:1 agent named task_complete drives auto-compaction.
			if name == "task_complete" && fm.Model != "" && len(fm.Questions) > 0 {
				qs := make(map[string]llm.SystemOneQuestion, len(fm.Questions))
				for qn, q := range fm.Questions {
					qs[qn] = llm.SystemOneQuestion{Type: q.Type, Options: q.Options, Scale: q.Scale}
				}
				s.taskClassifier = &taskClassifier{model: fm.Model, questions: qs, preamble: body}
				s.logMsg("[STARTUP] auto-compaction classifier: task_complete (model=%s)", fm.Model)
			}
			continue
		}
		s.agents[name] = file
	}

	if len(s.agents) == 0 {
		return fmt.Errorf("no agents found in agents/")
	}

	return nil
}

// registerDecisionTool converts a system:1 agent into an ask_<name> tool.
// The tool's args come from the agent's state fields, the questions are sent
// to the systemone model, and the agent's markdown body serves as the
// preamble/instructions.
func (s *System) registerDecisionTool(name string, fm *markdown.FrontMatter, preamble string) error {
	if fm.Model == "" {
		return fmt.Errorf("system:1 agent %q requires a model", name)
	}
	if len(fm.Questions) == 0 {
		return fmt.Errorf("system:1 agent %q requires questions", name)
	}

	questions := make(map[string]llm.SystemOneQuestion, len(fm.Questions))
	var qdesc strings.Builder
	for qname, q := range fm.Questions {
		questions[qname] = llm.SystemOneQuestion{Type: q.Type, Options: q.Options, Scale: q.Scale}
		switch q.Type {
		case llm.SystemOneChoice:
			fmt.Fprintf(&qdesc, "- %s: pick one of [%s]\n", qname, strings.Join(q.Options, ", "))
		case llm.SystemOneScore:
			fmt.Fprintf(&qdesc, "- %s: rate on scale [%s]\n", qname, strings.Join(q.Scale, ", "))
		default:
			fmt.Fprintf(&qdesc, "- %s: true/null check\n", qname)
		}
	}

	desc := fm.Description
	if desc == "" {
		desc = fmt.Sprintf("System one decision agent %q", name)
	}
	desc += "\nQuestions:\n" + qdesc.String()

	var guide strings.Builder
	guide.WriteString(fmt.Sprintf("## ask_%s\n\nSystem one decision agent.\n\n", name))
	guide.WriteString(preamble)

	model := fm.Model
	toolName := "ask_" + name
	s.tools.Register(&tools.Tool{
		Name:        toolName,
		Description: desc,
		Args:        fm.State,
		UsageGuide:  guide.String(),
		Execute: func(args map[string]any) (string, error) {
			state := make(map[string]any, len(args)+1)
			for k, v := range args {
				state[k] = v
			}
			state["preamble"] = preamble
			answers, err := s.llm.SystemOne(model, state, questions, "")
			if err != nil {
				return "", err
			}
			out, err := json.Marshal(answers)
			if err != nil {
				return "", err
			}
			return string(out), nil
		},
	})
	s.logMsg("[STARTUP] registered system:1 agent %q as tool ask_%s (model=%s)", name, name, model)
	return nil
}

// compactThread summarizes older messages and rewrites the thread history,
// keeping the last keepLast messages. Returns a human-readable result, the
// compaction summary (empty when compaction was skipped), and the rebuilt
// in-memory message slice. If compaction isn't needed, returns the current
// history unchanged with an empty summary.
// ctx is the turn's context (F11/P0-3): compaction is cancellable with the
// turn and additionally bounded by compactionTimeout, instead of running on
// context.Background() where a hung summarizer parked the loop forever.
func (s *System) compactThread(ctx context.Context, threadID, agentName, model string, keepLast int, focus string) (string, string, []llm.Message, error) {
	fullHistory, err := s.store.Load(threadID)
	if err != nil {
		return "", "", nil, fmt.Errorf("loading history: %w", err)
	}
	if len(fullHistory) <= keepLast {
		tokens := store.EstimateTokens(fullHistory)
		result := fmt.Sprintf("Conversation is already short enough (%d messages, ~%d tokens). No compaction needed.", len(fullHistory), tokens)
		s.logMsg("[AGENT:%s] compact skipped: %s", agentName, result)
		return result, "", rebuildMessages(fullHistory), nil
	}

	cutoff := len(fullHistory) - keepLast
	oldMessages := fullHistory[:cutoff]
	recentMessages := fullHistory[cutoff:]

	// Build conversation text for the summarizer.
	var conv strings.Builder
	for _, msg := range oldMessages {
		text, _, _ := store.PartsToLLM(msg.Content)
		if text == "" {
			continue
		}
		role := msg.Role
		if msg.Agent != "" {
			role = fmt.Sprintf("%s/%s", role, msg.Agent)
		}
		conv.WriteString(fmt.Sprintf("[%s] %s\n\n", role, truncate(text, 2000)))
	}
	if conv.Len() == 0 {
		result := fmt.Sprintf("No text content to summarize (%d messages, ~%d tokens).", len(fullHistory), store.EstimateTokens(fullHistory))
		s.logMsg("[AGENT:%s] compact skipped: %s", agentName, result)
		return result, "", rebuildMessages(fullHistory), nil
	}

	summaryUser := fmt.Sprintf("Summarize the following conversation history. Preserve:\n- Key decisions and their rationale\n- File paths, function names, and technical specifics\n- Open questions and pending tasks\n- Important constraints or requirements\n\nBe concise but complete. This summary will replace the original messages.\n\n---\n\n%s", conv.String())
	if focus != "" {
		summaryUser += fmt.Sprintf("\n\nPay special attention to: %s", focus)
	}

	summaryMsgs := []llm.Message{
		{Role: "system", Content: "You are a conversation summarizer. Produce a concise summary that preserves all important context. Do not add commentary — just produce the summary."},
		{Role: "user", Content: summaryUser},
	}

	s.logMsg("[AGENT:%s] compacting: %d old messages -> summary", agentName, len(oldMessages))
	// Compaction-specific budget derived from the turn's ctx (F11): a
	// canceled turn aborts the summarizer; the timeout bounds a hung one.
	cctx, cancel := context.WithTimeout(ctx, compactionTimeout)
	defer cancel()
	ch, err := s.llm.ChatStream(cctx, model, summaryMsgs, nil, threadID, "")
	if err != nil {
		return "", "", nil, fmt.Errorf("calling LLM for summarization: %w", err)
	}
	var summary strings.Builder
	for chunk := range ch {
		// P0-5: never rewrite history from a truncated summary stream —
		// an empty or partial summary would silently erase the thread.
		if chunk.Err != nil {
			return "", "", nil, fmt.Errorf("summarization stream: %w", chunk.Err)
		}
		if len(chunk.Choices) > 0 && chunk.Choices[0].Delta.Content != "" {
			summary.WriteString(chunk.Choices[0].Delta.Content)
		}
	}
	if err := cctx.Err(); err != nil {
		// Cancelled or timed out mid-summary: never rewrite history with a
		// truncated summary — report the failure, keep the thread intact.
		return "", "", nil, fmt.Errorf("summarization interrupted: %w", err)
	}

	summaryText := fmt.Sprintf(store.CompactionPrefix+" — older messages were compacted]\n%s\n[/Conversation Summary]", summary.String())
	summaryMsg := store.StoredMessage{
		Role:      "user",
		Content:   store.PartsFromUser(summaryText),
		Agent:     agentName,
		Timestamp: time.Now().Unix(),
	}

	newHistory := make([]store.StoredMessage, 0, 1+len(recentMessages))
	newHistory = append(newHistory, summaryMsg)
	newHistory = append(newHistory, recentMessages...)

	if err := s.store.ReplaceMessages(threadID, newHistory); err != nil {
		return "", "", nil, fmt.Errorf("rewriting history: %w", err)
	}

	tokensBefore := store.EstimateTokens(fullHistory)
	tokensAfter := store.EstimateTokens(newHistory)
	s.logMsg("[AGENT:%s] <- compact: %d -> %d messages, ~%d -> ~%d tokens", agentName, len(fullHistory), len(newHistory), tokensBefore, tokensAfter)
	result := fmt.Sprintf("Compacted: %d messages -> %d messages. ~%d tokens -> ~%d tokens. Summary plus %d recent messages preserved.", len(fullHistory), len(newHistory), tokensBefore, tokensAfter, len(recentMessages))
	return result, summary.String(), rebuildMessages(newHistory), nil
}

// rebuildMessages converts stored messages back to LLM messages.
// Tool calls that never got a result (the run was interrupted mid-call) get
// a placeholder result, since providers reject a tool call with no reply and
// the thread could not be resumed otherwise.
func rebuildMessages(history []store.StoredMessage) []llm.Message {
	messages := make([]llm.Message, 0, len(history))
	var pending []string // unanswered tool call IDs, in call order
	flush := func() {
		for _, id := range pending {
			messages = append(messages, llm.Message{
				Role:       "tool",
				Content:    "Error: interrupted, no result was recorded for this tool call.",
				ToolCallID: id,
			})
		}
		pending = nil
	}
	for _, h := range history {
		text, toolCalls, toolCallID := store.PartsToLLM(h.Content)
		if h.Role == "tool" {
			for i, id := range pending {
				if id == toolCallID {
					pending = append(pending[:i], pending[i+1:]...)
					break
				}
			}
		} else {
			flush()
		}
		messages = append(messages, llm.Message{
			Role:       h.Role,
			Content:    text,
			ToolCalls:  toolCalls,
			ToolCallID: toolCallID,
		})
		for _, tc := range toolCalls {
			pending = append(pending, tc.ID)
		}
	}
	flush()
	return messages
}

// classifyTaskComplete asks the task_complete system:1 agent whether the
// latest message signals the end of the current task.
func (s *System) classifyTaskComplete(task, message, threadID string) bool {
	if s.taskClassifier == nil {
		return false
	}
	state := map[string]any{
		"task":     task,
		"message":  message,
		"preamble": s.taskClassifier.preamble,
	}
	answers, err := s.llm.SystemOne(s.taskClassifier.model, state, s.taskClassifier.questions, threadID)
	if err != nil {
		s.logMsg("[AUTO-COMPACT] classifier error: %v", err)
		return false
	}
	v, ok := answers["task_complete"]
	if !ok || v == nil {
		return false
	}
	switch val := v.(type) {
	case bool:
		return val
	case float64:
		return val >= 0.8
	case string:
		return val == "true" || val == "yes"
	}
	return false
}

// maybeAutoCompact checks whether auto-compaction should run at this natural
// break: the classifier must be configured, context usage must be above the
// soft threshold, and the classifier must signal task completion. Returns the
// (possibly rebuilt) message slice. A successful compaction refreshes the
// thread title from the summary (emit is the turn's event sink).
func (s *System) maybeAutoCompact(ctx context.Context, threadID, agentName, model, task, message string, promptTokens int, messages []llm.Message, emit func(StreamEvent)) []llm.Message {
	if s.taskClassifier == nil {
		return messages
	}
	ctxWindow := s.llm.GetModelContextWindow(model)
	if ctxWindow == 0 {
		ctxWindow = defaultContextWindow
	}
	if promptTokens <= int(float64(ctxWindow)*s.compactionThreshold) {
		return messages
	}
	if !s.classifyTaskComplete(task, message, threadID) {
		return messages
	}
	s.logMsg("[AUTO-COMPACT] task completion signal at ~%d tokens, compacting thread %s", promptTokens, shortID(threadID))
	_, summary, newMsgs, err := s.compactThread(ctx, threadID, agentName, model, 10, "recent task activity")
	if err != nil {
		s.logMsg("[AUTO-COMPACT] compaction failed: %v", err)
		return messages
	}
	s.maybeRefreshTitleAfterCompaction(threadID, model, summary, emit)
	return newMsgs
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

// ListThreads returns the stored root threads, most recent first. An
// orphaned thread keeps its dotted ID, which store.ListThreads skips as a
// child thread, so registry-confirmed orphans are merged back in here —
// this is the one place that knows both rules (store's structural filter
// and the registry's exception), which keeps either rule from having to
// learn about the other.
func (s *System) ListThreads() ([]store.ThreadInfo, error) {
	threads, err := s.store.ListThreads()
	if err != nil {
		return nil, err
	}
	if s.rootFlags == nil {
		return threads, nil // bare-literal System (tests): no registry, no orphans
	}
	for _, id := range s.rootFlags.All() {
		if !strings.Contains(id, ".") {
			continue // dotless root: already in the store listing
		}
		if info, ok := s.store.Info(id); ok {
			threads = append(threads, info)
		}
		// Flag without a usable file (deleted thread): skip, same as the store.
	}
	// Re-sort so merged orphans interleave by recency; a stable sort on an
	// already-sorted list leaves it untouched.
	sort.SliceStable(threads, func(i, j int) bool {
		return threads[i].Updated.After(threads[j].Updated)
	})
	return threads, nil
}

// LoadThread returns a thread's stored history, for display when resuming.
func (s *System) LoadThread(threadID string) ([]store.StoredMessage, error) {
	return s.store.Load(threadID)
}

// DefaultAgent is the agent a thread starts with before any swap.
func (s *System) DefaultAgent() string {
	return s.defaultAgent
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

// runEntry distinguishes how a runLoop invocation enters a turn.
type runEntry int

const (
	// entryNew carries a user message: appended to history + store up front.
	entryNew runEntry = iota
	// entryContinue is a continuation turn (exit gate / idle supervisor):
	// no synthetic user message — the top-of-loop drain folds pending work.
	entryContinue
)

// HandleMessageWithContext runs the agent loop with a context for cancellation.
func (s *System) HandleMessageWithContext(ctx context.Context, userMessage string, threadID string) (<-chan StreamEvent, string) {
	if threadID == "" {
		threadID = s.store.NewThread()
	}
	// Register the root log up front so a cross-thread Send can target this
	// thread from the instant it exists (design §4.4: logFor used by spawn,
	// HandleMessageWithContext, and Send).
	s.logFor(threadID)
	s.logMsg("[USER] %s (thread=%s)", truncate(userMessage, 200), shortID(threadID))

	log := s.logFor(threadID)
	// Idle wake supervisor (design §4.5): once this root has run a turn,
	// queued work re-enters via the wake channel without user input (F5).
	s.ensureSupervisor(log)

	events := make(chan StreamEvent, 64)
	active, won := log.BeginTurn(events)
	if !won {
		// Join the in-flight turn (design §4.5): the message waits
		// losslessly in the log and the active turn's exit gate folds it in
		// before the stream closes — one consumer per root preserved.
		if strings.TrimSpace(userMessage) != "" {
			log.Append(Event{Kind: EventUserMessage, Text: userMessage})
		}
		return active, threadID
	}
	go func() {
		s.runTurn(ctx, userMessage, threadID, events, log)
	}()

	return events, threadID
}

// logFor returns the EventLog for threadID (get-or-create, exact key).
// Callers normalize with rootThreadID first when they mean the owning
// conversation — the inbox paths below always do.
func (s *System) logFor(threadID string) *EventLog {
	return s.eventLogs.Register(threadID)
}

// rootLog resolves the owning conversation's inbox for any thread ID —
// the one place that knows child IDs share the root's inbox (design §4.4).
// QueueMessage, DrainQueued, ThreadBusy, and the server's resume check all
// normalize through it instead of repeating logFor(RootOf(...)).
func (s *System) rootLog(threadID string) *EventLog {
	return s.logFor(s.RootOf(threadID))
}

// hasWakeableWork reports whether threadID's root still has work the server
// should attach to before closing its response: queued events or a turn in
// flight (design §4.7 — a dead turn must not strand work, F1). foldOwnLog's
// Drain() empties the log wholesale, so a resume turn that folds leaves
// Pending at zero and handleChat's loop terminates once the root is quiet.
func (s *System) hasWakeableWork(threadID string) bool {
	log := s.rootLog(threadID)
	return log.Active() || log.Pending() > 0
}

// ThreadBusy reports whether threadID's root conversation currently has a
// turn in flight — including a supervisor continuation the caller is not
// streaming (design §4.8 risk 1: poll-based observability). False when work
// is merely queued with no turn running.
func (s *System) ThreadBusy(threadID string) bool {
	return s.rootLog(threadID).Active()
}

// runTurn is the single-flight turn wrapper (design §4.5): it drives
// runLoop, applies the exit gate — re-entering on the same stream while
// work is pending — bounds error re-entry, and closes the stream on final
// exit. It owns events: no other goroutine closes it.
func (s *System) runTurn(ctx context.Context, userMessage, threadID string, events chan StreamEvent, log *EventLog) {
	defer close(events)
	// Panic containment (F3/P0-4): runLoop recovers internally and exits
	// through the gate below; this net catches panics in the gate itself
	// (FinishTurn, backoff, turn_end). Best-effort error event so the
	// consumer isn't left waiting, then EndTurn mirrors the bounded-error
	// exit: slot released, queued events wait for the next wake.
	defer func() {
		if r := recover(); r != nil {
			stack := make([]byte, 64<<10)
			stack = stack[:runtime.Stack(stack, false)]
			s.logMsg("[AGENT] panic recovered in turn %s: %v %s", shortID(threadID), r, stack)
			s.emitBounded(events, StreamEvent{Type: "error", Error: fmt.Sprintf("panic: %v", r)})
			log.EndTurn()
		}
	}()
	const maxErrorReentries = 3
	errStreak := 0
	// An empty message is a continuation (supervisor wake, server resume
	// drive): entry-continue folds the log's pending work and carries no
	// synthetic user message (design §4.5). Only a real user message starts
	// entry-new — otherwise every supervisor continuation would persist a
	// phantom empty user message (verified against store.PartsFromUser("")).
	entry := entryNew
	msg := userMessage
	if strings.TrimSpace(msg) == "" {
		entry = entryContinue
	}
	for {
		_, err := s.runLoop(ctx, msg, threadID, events, nil, entry)
		entry = entryContinue
		msg = "" // continuations carry no synthetic user message

		if ctx.Err() != nil {
			// Cancelled: release the slot; pending events wait for the next
			// user message or a fresh Append's wake.
			log.EndTurn()
			return
		}
		if err != nil {
			errStreak++
		} else {
			errStreak = 0
		}
		if !log.FinishTurn() {
			return // idle — slot released, stream closes via defer
		}
		// Exit-gate telemetry (P2-11): re-entry means work arrived while
		// the turn was running — make it observable with the pending
		// count. Pending is a second lock acquisition after FinishTurn's
		// check, so the count is approximate (more may have landed since);
		// it is a log line, not a billing record.
		s.logMsg("[AGENT] exit gate re-entry: pending=%d err=%v streak=%d", log.Pending(), err, errStreak)
		// Work arrived during the turn — re-enter on the same stream.
		if err != nil {
			if errStreak > maxErrorReentries {
				// Bounded: a persistently failing LLM must not spin (F1).
				// Events stay in the log for the next wake or user message.
				s.logMsg("[AGENT] error re-entry bound reached; %d event(s) left queued", log.Pending())
				log.EndTurn()
				return
			}
			backoff := errorBackoff(err, errStreak)
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				log.EndTurn()
				return
			}
		}
		s.emitBounded(events, StreamEvent{Type: "turn_end", ThreadID: threadID})
	}
}

// errorBackoff computes how long the exit gate sleeps before re-entering
// after a failed attempt: exponential by streak (100ms, 200ms, 400ms, …),
// raised to the server's Retry-After on retryable errors (408/429/5xx,
// transport) when that asks for a longer wait, and always bounded by
// maxErrorBackoff so a huge or hostile Retry-After cannot park the turn.
// Terminal errors (401/403/other 4xx) ignore Retry-After — waiting cannot
// make them succeed.
func errorBackoff(err error, streak int) time.Duration {
	backoff := time.Duration(1<<uint(streak-1)) * 100 * time.Millisecond
	if llm.IsRetryable(err) {
		if ra := llm.RetryAfter(err); ra > backoff {
			backoff = ra
		}
	}
	if backoff > maxErrorBackoff {
		backoff = maxErrorBackoff
	}
	return backoff
}

// ensureSupervisor starts the idle wake supervisor for log exactly once
// (design §4.5): a long-lived goroutine parked on the log's wake channel
// that claims a continuation turn when work arrives while the root is
// idle — the F5 fix (queued work re-enters without user input). Started
// from HandleMessageWithContext: only roots that have run a turn need it;
// a log created by QueueMessage/notify alone folds its backlog on the
// next HandleMessage instead.
func (s *System) ensureSupervisor(log *EventLog) {
	log.supOnce.Do(func() { go s.supervise(log) })
}

func (s *System) supervise(log *EventLog) {
	threadID := log.Key()
	for {
		select {
		case <-log.Wake():
			events := make(chan StreamEvent, 64)
			if !log.ClaimTurn(events) {
				continue // stale token or active turn's gate owns the work
			}
			s.runContinuation(threadID, events, log)
		case <-log.Done():
			return
		}
	}
}

// runContinuation runs a supervisor-initiated turn: no user message, no
// attached consumer — the supervisor drains the stream, logging terminal
// events only (design §4.5: the core guarantee is that the work is
// processed and persisted; serving the stream is a consumer-side concern).
func (s *System) runContinuation(threadID string, events chan StreamEvent, log *EventLog) {
	go func() {
		for ev := range events {
			switch ev.Type {
			case "done", "error", "canceled":
				s.logMsg("[AGENT] continuation turn %s: %s", shortID(threadID), ev.Type)
			}
		}
	}()
	s.runTurn(context.Background(), "", threadID, events, log)
}

// QueueMessage records a user message for a thread whose turn is already
// running. The inbox is lossless (messages wait in FIFO order until the
// thread's runLoop drains them). Keys are normalized to the root thread so
// a view scoped to a child and the root's loop share one inbox. Storage is
// the thread's EventLog: unbounded, never drops, never blocks the producer.
func (s *System) QueueMessage(threadID, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	s.rootLog(threadID).Append(Event{
		Kind: EventUserMessage,
		Text: text,
	})
}

// DrainQueued removes every message queued for the thread and returns them
// concatenated with "\n" ("" when the inbox is empty), mirroring
// ThreadManager.DrainNotifications: drain-all + clear. The join lives here
// so every consumer folds queued messages identically.
func (s *System) DrainQueued(threadID string) string {
	evs := s.rootLog(threadID).DrainByKind(EventUserMessage)
	if len(evs) == 0 {
		return ""
	}
	msgs := make([]string, 0, len(evs))
	for _, ev := range evs {
		msgs = append(msgs, ev.Text)
	}
	return strings.Join(msgs, "\n")
}

// foldOwnLog drains the thread's own exact-key EventLog and folds every
// pending event into the conversation (design §4.3 join rules): user
// messages join with a newline into one role:"user" message, notifications
// into one [Notification] block, cross-thread messages as attributed lines.
// Every folded block is persisted with the same store.Append convention as
// the user message (F4.3/P1-7) so the store stays durable ahead of any
// truncation. Returns true when anything was folded. Keying (not a
// main-bus guard) provides inbox isolation: a child loop drains its own
// log, which never holds root-keyed work.
func (s *System) foldOwnLog(threadID string, messages *[]llm.Message) bool {
	// Re-surface durable questions first so this same drain picks them
	// up: a restart lost the in-memory delivery event (questions.go).
	s.reconcileQuestions(threadID)
	evs := s.logFor(threadID).Drain()
	if len(evs) == 0 {
		return false
	}
	var userMsgs []string
	notifCount := 0
	nl := string([]byte{10}) // line terminator for folded message blocks
	var notifSB, crossSB strings.Builder
	var qSB strings.Builder
	var markTarget, markAsker []string
	for _, ev := range evs {
		switch ev.Kind {
		case EventUserMessage:
			userMsgs = append(userMsgs, ev.Text)
		case EventNotification:
			if n := ev.Notif; n != nil {
				fmt.Fprintf(&notifSB, "[Notification] Background task %s (%s) stopped: %s%s", shortID(n.ThreadID), n.Agent, n.Message, nl)
				notifCount++
			}
		case EventCrossThread:
			if c := ev.Cross; c != nil {
				if c.Type == "done" {
					fmt.Fprintf(&crossSB, "[Task %s] completed: %s%s", shortID(ev.From), c.Content, nl)
				} else {
					fmt.Fprintf(&crossSB, "[Cross-thread from %s] %s%s", shortID(ev.From), c.Content, nl)
				}
			}
		case EventQuestion:
			if q := ev.Question; q != nil {
				switch {
				case q.Answer != "" && q.From == threadID:
					fmt.Fprintf(&qSB, "[Answer to your question %s from %s] %s%s", q.ID, shortID(q.AnsweredBy), q.Answer, nl)
					markAsker = append(markAsker, q.ID)
				case q.Answer == "" && q.To == threadID:
					fmt.Fprintf(&qSB, "[Question from %s] %s (question id: %s — answer it with reply_to)%s", shortID(q.From), q.Text, q.ID, nl)
					markTarget = append(markTarget, q.ID)
				}
			}
		}
	}
	// Persistence seam (F4.3/P1-7): every block the model sees in the folded
	// window must be durable before any later truncation (hard compaction's
	// ReplaceMessages rewrites the store from Load). The EventLog is drained
	// take-all-and-clear, so each event is folded — and persisted — exactly
	// once; content already in the store never re-enters this fold (it comes
	// from runLoop's history load). Appends happen in the same sequence as
	// the model-visible appends below, so store order == prompt order.
	if len(userMsgs) > 0 {
		joined := strings.Join(userMsgs, nl)
		s.logMsg("[AGENT] injecting queued user message (%d chars)", len(joined))
		s.store.Append(threadID, store.StoredMessage{
			Role:    "user",
			Content: store.PartsFromUser(joined),
		})
		*messages = append(*messages, llm.Message{Role: "user", Content: joined})
	}
	if notifCount > 0 {
		s.logMsg("[AGENT] injecting %d notification(s)", notifCount)
		s.store.Append(threadID, store.StoredMessage{
			Role:    "user",
			Content: store.PartsFromUser(notifSB.String()),
		})
		*messages = append(*messages, llm.Message{Role: "user", Content: notifSB.String()})
	}
	if crossSB.Len() > 0 {
		s.logMsg("[AGENT] injecting cross-thread message(s)")
		s.store.Append(threadID, store.StoredMessage{
			Role:    "user",
			Content: store.PartsFromUser(crossSB.String()),
		})
		*messages = append(*messages, llm.Message{Role: "user", Content: crossSB.String()})
	}
	if qSB.Len() > 0 {
		s.logMsg("[AGENT] injecting question event(s)")
		s.store.Append(threadID, store.StoredMessage{
			Role:    "user",
			Content: store.PartsFromUser(qSB.String()),
		})
		*messages = append(*messages, llm.Message{Role: "user", Content: qSB.String()})
	}
	// Durable fold marks come after the store appends: a crash between
	// them costs a duplicate on restart, never a lost question — the
	// cheaper failure direction.
	for _, id := range markTarget {
		s.markQuestionFolded(id, true)
	}
	for _, id := range markAsker {
		s.markQuestionFolded(id, false)
	}
	return len(userMsgs) > 0 || notifCount > 0 || crossSB.Len() > 0 || qSB.Len() > 0
}

func (s *System) runLoop(ctx context.Context, userMessage string, threadID string, events chan StreamEvent, eventsActive *atomic.Bool, entry runEntry, initialAgent ...string) (result string, err error) {
	// No-progress watchdog plumbing (P2-11): declared before emit so every
	// emitted event counts as progress. One timer per turn — the goroutine
	// after the recover net below owns it; stopWD closes it on every
	// runLoop exit (normal, error, panic), so nothing leaks.
	ctx, cancelTurn := context.WithCancel(ctx)
	defer cancelTurn()
	var idleTripped atomic.Bool // set when the watchdog fails the turn
	var toolPhase atomic.Bool   // set while the turn executes tools
	idle := turnIdleTimeout
	bump := make(chan struct{}, 1) // cap 1, coalescing; single producer (this goroutine)
	bumpIdle := func() {
		select {
		case bump <- struct{}{}:
		default:
		}
	}

	// emit sends an event only when eventsActive is nil (always active) or true.
	emit := func(event StreamEvent) {
		bumpIdle() // any emitted event is turn progress (P2-11)
		if eventsActive != nil && !eventsActive.Load() {
			return
		}
		// Attached consumers (eventsActive == nil, HandleMessage → server/
		// TUI) must not wedge the turn on a stalled reader (F6): the output
		// plane is display-only (the conversation is persisted separately),
		// so emitBounded drops oldest display events under backpressure
		// instead of blocking — terminal events are emitted last and stay.
		// Managed threads may have no reader at all, so their sends stay
		// best-effort non-blocking (drop-newest, silent).
		if eventsActive == nil {
			s.emitBounded(events, event)
			return
		}
		sendEvent(events, event)
	}

	// Panic containment (F3/P0-4): a panic anywhere in the loop body becomes
	// a normal error exit — the stack is logged, an error event is emitted,
	// and runTurn's exit gate (FinishTurn / bounded error re-entry / EndTurn)
	// releases the single-flight slot exactly as for any other failure, so
	// queued work survives instead of the process dying.
	defer func() {
		if r := recover(); r != nil {
			stack := make([]byte, 64<<10)
			stack = stack[:runtime.Stack(stack, false)]
			s.logMsg("[AGENT] panic recovered in runLoop: %v %s", r, stack)
			emit(StreamEvent{Type: "error", Error: fmt.Sprintf("panic: %v", r)})
			result, err = "", fmt.Errorf("panic: %v", r)
		}
	}()

	// Watchdog goroutine (P2-11): a no-progress turn must not hold the
	// single-flight slot forever. Progress = emitted event, received model
	// chunk, or fresh iteration; long-quiet-but-legitimate phases (tool
	// execution — approvals, slow tools, child waits) re-arm instead of
	// tripping via toolPhase. Approvals are TTL-bounded at 10m (F12), so
	// even a wedged approval cannot outlive this watchdog indefinitely.
	// Compaction runs on its own context (F11) and is bounded by the 60s
	// per-chunk LLM watchdog (F2) for stalls; a compaction that streams
	// longer than the idle window fails the turn when it returns —
	// accepted, and far cheaper than threading progress bumps through
	// every compaction path.
	stopWD := make(chan struct{})
	defer close(stopWD)
	go func() {
		t := time.NewTimer(idle)
		defer t.Stop()
		for {
			select {
			case <-stopWD:
				return
			case <-bump:
				t.Reset(idle)
			case <-t.C:
				if toolPhase.Load() || idleTripped.Load() {
					t.Reset(idle)
					continue
				}
				idleTripped.Store(true)
				s.logMsg("[AGENT] idle-turn watchdog: no progress for %s; failing the turn (thread=%s)", idle, shortID(threadID))
				cancelTurn()
				return
			}
		}
	}()

	history, err := s.store.Load(threadID)
	if err != nil {
		emit(StreamEvent{Type: "error", Error: fmt.Sprintf("loading thread: %v", err)})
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
	messages := rebuildMessages(history)

	if entry == entryNew {
		messages = append(messages, llm.Message{
			Role:    "user",
			Content: userMessage,
		})
		s.store.Append(threadID, store.StoredMessage{
			Role:    "user",
			Content: store.PartsFromUser(userMessage),
		})
	}

	titleKicked := false // auto-title kicked this runLoop (first user msg of a new root thread)
	swapCount := 0
	askCount := 0           // questions sent this turn (per-turn ask_agent budget)
	toolRounds := 0         // tool rounds completed this turn, for compact_every
	emptyNudges := 0        // consecutive empty completions nudged so far in this turn
	contextLenCompacts := 0 // forced compactions after context-length errors this runLoop call
	var promptTokens int    // from the last LLM response usage

	// canceled ends the turn because ctx was canceled (the user stopped it).
	// Only this thread's loop stops: background tasks have their own contexts.
	canceled := func() (string, error) {
		if idleTripped.Load() {
			// The watchdog canceled the ctx (P2-11): fail with the reason
			// instead of a bare "canceled", so the consumer and the exit
			// gate can tell a stalled turn from a user stop.
			werr := fmt.Errorf("no progress for %s while holding the turn (idle-turn watchdog); failing it", idle)
			s.logMsg("[AGENT] %v (thread=%s)", werr, shortID(threadID))
			emit(StreamEvent{Type: "error", Error: werr.Error(), ThreadID: threadID})
			return "", werr
		}
		s.logMsg("[AGENT] turn canceled")
		emit(StreamEvent{Type: "canceled", ThreadID: threadID})
		return "", ctx.Err()
	}

	// Root-only behavior keys off the thread ID (design §4.6): the bus
	// flag is gone, so "am I the root loop?" is now explicit.
	isRoot := s.IsRootThread(threadID)
	firstPass := true
	for {
		if ctx.Err() != nil {
			return canceled()
		}
		// Fresh iteration: any tool phase from the previous round is over,
		// and the model call ahead counts as activity (P2-11).
		toolPhase.Store(false)
		bumpIdle()

		// Single drain of the thread's own exact-key log (design §4.3/§4.5):
		// fold every pending kind into the conversation before the next
		// request. Keying (F4.2) keeps a child loop off the root's inbox —
		// no main-bus guard needed for the drain itself.
		folded := s.foldOwnLog(threadID, &messages)
		if entry == entryContinue && firstPass && !folded {
			// Continuation with no work (raced with another drainer): exit
			// without an LLM call so the exit gate cannot spin.
			s.logMsg("[AGENT] continuation turn found no pending work")
			emit(StreamEvent{Type: "done", ThreadID: threadID})
			return "", nil
		}
		firstPass = false
		agent, err := s.loadAgent(currentAgentName, &markdown.ThreadMeta{
			PromptTokens: promptTokens,
		})
		if err != nil {
			emit(StreamEvent{Type: "error", Error: err.Error()})
			return "", err
		}

		s.logMsg("[AGENT] agent=%s model=%s", agent.Name, agent.Model)

		// First message of a brand-new root thread that has no title yet:
		// kick auto-title generation once (title.go). ThreadTitle's
		// ("", "") contract means "no sidecar" — an existing auto or
		// explicit title is left alone here; compaction refreshes the
		// auto case below.
		if s.autoTitle && entry == entryNew && !titleKicked && threadID == s.RootOf(threadID) {
			if _, source := s.store.ThreadTitle(threadID); source == "" {
				titleKicked = true
				s.maybeAutoTitle(threadID, agent.Model, userMessage, emit)
			}
		}

		// Build tool defs: task tools + swap_agent + reload + agent's own tools.
		// Child threads (bus != nil) cannot delegate or spawn tasks — only the root thread can.
		// Agents may also list builtins in their own tools; skip names already
		// added, since some upstreams reject duplicate tool names.
		var toolDefs []tools.ToolDefinition
		seenTools := make(map[string]bool)
		for _, builtin := range []string{"do_task", "delegate_task", "summon_agent", "ask_agent", "reply_to", "check_task", "await_task", "stop_task", "orphan_thread", "list_tasks", "compact_history", "swap_agent", "reload", "plan", "update_thread_title"} {
			if !isRoot && (builtin == "do_task" || builtin == "delegate_task" || builtin == "check_task" || builtin == "await_task" || builtin == "stop_task" || builtin == "orphan_thread" || builtin == "list_tasks" || builtin == "compact_history") {
				continue
			}
			if t, ok := s.tools.Get(builtin); ok {
				toolDefs = append(toolDefs, t.Definition())
				seenTools[builtin] = true
			}
		}
		for _, toolName := range agent.Tools {
			if seenTools[toolName] {
				continue
			}
			if tool, ok := s.tools.Get(toolName); ok {
				toolDefs = append(toolDefs, tool.Definition())
				seenTools[toolName] = true
			}
		}

		// Context window for this model: fetched from simpllm, falling back
		// to the default window when the endpoint is unreachable.
		ctxWindow := s.llm.GetModelContextWindow(agent.Model)
		if ctxWindow == 0 {
			ctxWindow = defaultContextWindow
		}

		// Hard fallback: the model ignored the compaction hint and the window
		// is nearly full. Compact before the prompt is built so this turn
		// still fits. compactThread loads from the store; foldOwnLog
		// persists every folded block (user, notification, cross-thread)
		// before this point (F4.3/P1-7), so folded content survives into
		// the compaction input instead of being silently dropped. On
		// failure fall through to the hint path below: a failed compaction
		// must never fail the turn.
		compacted := false
		if promptTokens > int(float64(ctxWindow)*hardCompactPct) {
			if _, summary, newMsgs, cerr := s.compactThread(ctx, threadID, currentAgentName, agent.Model, 10, "context window nearly full"); cerr == nil {
				s.logMsg("[AGENT] hard compaction for thread %s: ~%d / %d tokens before compaction", shortID(threadID), promptTokens, ctxWindow)
				messages = newMsgs
				compacted = true
				s.maybeRefreshTitleAfterCompaction(threadID, agent.Model, summary, emit)
			} else {
				s.logMsg("[AGENT] hard compaction failed, falling back to hint: %v", cerr)
			}
		}

		// Prepend system prompt for this agent.
		allMessages := make([]llm.Message, 0, len(messages)+1)
		allMessages = append(allMessages, llm.Message{Role: "system", Content: agent.Prompt})
		allMessages = append(allMessages, messages...)

		// Context threshold hint: inject a transient note when token usage
		// exceeds the soft threshold. Not persisted — the agent sees it this
		// turn and can decide to compact. Skipped when hard compaction just
		// ran: promptTokens still holds the pre-compaction count, so the hint
		// would be stale. Uses the per-model context window.
		if !compacted && promptTokens > int(float64(ctxWindow)*s.compactionThreshold) {
			pct := promptTokens * 100 / ctxWindow
			hint := fmt.Sprintf("[System] Context is at approximately %d%% (~%d / %d tokens). If you are at a natural checkpoint (task complete, about to start new work), consider calling compact_history to summarize older messages and free up context space.", pct, promptTokens, ctxWindow)
			allMessages = append(allMessages, llm.Message{Role: "user", Content: hint})
		}

		s.logMsg("[AGENT] calling model %s", agent.Model)
		ch, err := s.llm.ChatStream(ctx, agent.Model, allMessages, toolDefs, threadID, agent.ReasoningEffort)
		if ctx.Err() != nil {
			return canceled()
		}
		if err != nil {
			// P0-2: a context-length rejection is recoverable, but only
			// after the history shrinks. Force a compaction now and retry
			// within this loop so the next attempt sends a smaller prompt
			// instead of failing identically. compactThread rewrites the
			// store and returns the rebuilt messages; the local budget
			// stops a still-too-long request from spinning here (the exit
			// gate bounds re-entry across attempts regardless).
			if llm.IsContextLength(err) {
				contextLenCompacts++
				if contextLenCompacts > maxContextLenCompacts {
					s.logMsg("[AGENT] context-length error persisted after %d forced compaction(s); surfacing to the exit gate", maxContextLenCompacts)
				} else if _, summary, newMsgs, cerr := s.compactThread(ctx, threadID, currentAgentName, agent.Model, 10, "context length exceeded by the model"); cerr == nil {
					s.logMsg("[AGENT] context-length error forced compaction for thread %s", shortID(threadID))
					messages = newMsgs
					s.maybeRefreshTitleAfterCompaction(threadID, agent.Model, summary, emit)
					// promptTokens predates the compaction; zero it so the
					// hard/soft thresholds re-learn it from the next
					// response instead of compacting again on a stale
					// count.
					promptTokens = 0
					continue
				} else {
					s.logMsg("[AGENT] forced compaction after context-length error failed: %v", cerr)
				}
			}
			s.logMsg("[AGENT] LLM error: %v", err)
			emit(StreamEvent{Type: "error", Error: err.Error()})
			return "", err
		}

		var content strings.Builder
		toolCalls := make(map[int]*llm.ToolCall)
		var lastUsage *llm.Usage

		// keepPartial persists streamed text the user already saw when the
		// turn stops mid-response; half-streamed tool calls are dropped
		// (they never ran).
		keepPartial := func() {
			if content.Len() > 0 {
				s.store.Append(threadID, store.StoredMessage{
					Role:    "assistant",
					Content: store.PartsFromAssistant(content.String(), nil),
				})
			}
		}

		// Collect LLM response while also watching for cancellation.
		collecting := true
		for collecting {
			select {
			case <-ctx.Done():
				keepPartial()
				return canceled()

			case chunk, ok := <-ch:
				if !ok {
					collecting = false
					continue
				}
				bumpIdle() // every received chunk is model-call progress (P2-11)
				// P0-5: a truncated stream's partial text is not a final
				// answer. Nothing is persisted here — content and tool
				// calls stay local until the response completes — the
				// error event tells the consumer the attempt failed, and
				// the exit gate bounds the retry (ErrTruncatedStream is
				// retryable). A truncation racing a cancel keeps the
				// partial text, same as any cancel.
				if chunk.Err != nil {
					if ctx.Err() != nil {
						keepPartial()
						return canceled()
					}
					s.logMsg("[AGENT] stream truncated: %v", chunk.Err)
					emit(StreamEvent{Type: "error", Error: chunk.Err.Error()})
					return "", chunk.Err
				}
				// Capture usage from the final chunk.
				if chunk.Usage != nil {
					lastUsage = chunk.Usage
				}
				if len(chunk.Choices) == 0 {
					continue
				}
				delta := chunk.Choices[0].Delta

				// Thinking is shown live but never stored or sent back:
				// the next request carries only the answer and tool calls.
				if thinking := delta.Thinking(); thinking != "" {
					emit(StreamEvent{Type: "thinking", Content: thinking})
				}

				if delta.Content != "" {
					content.WriteString(delta.Content)
					emit(StreamEvent{Type: "text", Content: delta.Content})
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
			}
		}
		// Update prompt token count from the LLM response.
		if lastUsage != nil {
			promptTokens = lastUsage.PromptTokens
			s.logMsg("[AGENT] usage: prompt=%d completion=%d total=%d", lastUsage.PromptTokens, lastUsage.CompletionTokens, lastUsage.TotalTokens)
			emit(StreamEvent{Type: "usage", Usage: lastUsage, ThreadID: threadID})
		}
		// An empty completion (no text, no tool calls) is never a final
		// answer — the upstream dropped the response. Nudge the model with a
		// follow-up turn, but only up to maxEmptyNudges times per turn (F7):
		// a model that keeps replying with nothing fails the turn with a
		// clear error instead of looping forever.
		if len(toolCalls) == 0 && content.Len() == 0 {
			emptyNudges++
			if emptyNudges > maxEmptyNudges {
				// Budget exhausted: fail loudly (error event + turn error)
				// rather than nudging a model that will not answer.
				err := fmt.Errorf("model returned %d consecutive empty responses", emptyNudges)
				s.logMsg("[AGENT] %v", err)
				emit(StreamEvent{Type: "error", Error: err.Error()})
				return "", err
			}
			// Transient nudge (never stored): instead of re-sending the
			// identical request, append a follow-up turn asking the model
			// for an actual answer. Lives only in the in-memory message
			// slice, same convention as the context-window hint above.
			messages = append(messages, llm.Message{
				Role:    "user",
				Content: "[System] Your previous response was empty. Please provide your final answer now.",
			})
			s.logMsg("[AGENT] empty completion, forcing follow-up turn (%d)", emptyNudges)
			continue
		}
		emptyNudges = 0

		if len(toolCalls) == 0 {
			s.logMsg("[AGENT] responding with text (%d chars)", content.Len())
			s.store.Append(threadID, store.StoredMessage{
				Role:    "assistant",
				Content: store.PartsFromAssistant(content.String(), nil),
			})

			// Auto-compaction at natural breaks: a final result was produced.
			messages = s.maybeAutoCompact(ctx, threadID, currentAgentName, agent.Model, userMessage, content.String(), promptTokens, messages, emit)

			// Messages queued during the turn start the next response turn
			// in this same loop: a second concurrent runLoop would race on
			// store.Append. turn_end closes the current turn for the UI
			// while streaming stays on; done is emitted only on real exit,
			// so the TUI can safely restart from done (the loop is over).
			if s.foldOwnLog(threadID, &messages) {
				emit(StreamEvent{Type: "turn_end", ThreadID: threadID})
				continue
			}
			emit(StreamEvent{Type: "done", ThreadID: threadID})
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
		toolPhase.Store(true) // tools may run long or wait on approvals (P2-11)
		for _, tc := range calls {
			// Calls not run before a cancel get a placeholder result when the
			// thread is next loaded (see rebuildMessages).
			if ctx.Err() != nil {
				return canceled()
			}
			switch tc.Function.Name {
			case "swap_agent":
				var args struct {
					Agent   string `json:"agent"`
					Context string `json:"context"`
				}
				if err := parseToolArgs(tc.Function.Name, tc.Function.Arguments, &args); err != nil {
					messages = append(messages, s.invalidToolArgsResult(threadID, tc, err, emit))
					continue
				}
				s.logMsg("[AGENT] -> swap_agent(%s)", args.Agent)
				emit(StreamEvent{
					Type:       "tool_call",
					ToolCallID: tc.ID,
					ToolName:   "swap_agent",
					Arguments:  tc.Function.Arguments,
				})

				// Swap budget (F10) and target validation (F9) are decided
				// here — the one seam where the swap tool result is produced —
				// so both failure modes give the model an actionable result
				// instead of a dead turn: it stays on the current agent and
				// can adapt (name a real agent, or finish without swapping).
				// This is the only place swapRequest is ever set, so this is
				// also the only place the per-turn swap budget needs checking.
				swapResult := ""
				switch {
				case swapCount+1 > maxSwaps:
					swapResult = fmt.Sprintf(
						"swap_agent rejected: per-turn agent swap limit (%d) reached; stay on agent %q and finish the task without swapping.",
						maxSwaps, currentAgentName)
					s.logMsg("[AGENT] swap_agent(%s) rejected: swap budget (%d) exhausted", args.Agent, maxSwaps)
				default:
					if _, lerr := s.loadAgent(args.Agent, &markdown.ThreadMeta{PromptTokens: promptTokens}); lerr != nil {
						// Agent not found or its file fails to load: tell the
						// model which agents it can actually swap to.
						names := s.AgentNames()
						sort.Strings(names)
						swapResult = fmt.Sprintf("swap_agent failed: %v; available agents: %s", lerr, strings.Join(names, ", "))
						s.logMsg("[AGENT] swap_agent(%s) failed: %v", args.Agent, lerr)
					} else {
						swapRequest = &swapInfo{Target: args.Agent, Context: args.Context}
						swapResult = fmt.Sprintf("Swapping conversation to agent %q.", args.Agent)
					}
				}
				// Store the swap outcome as a tool result so history is consistent.
				emit(StreamEvent{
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
				if err := parseToolArgs(tc.Function.Name, tc.Function.Arguments, &args); err != nil {
					messages = append(messages, s.invalidToolArgsResult(threadID, tc, err, emit))
					continue
				}
				childThreadID := store.ChildThreadID(threadID)
				s.logMsg("[AGENT:%s] -> do_task(%s) child=%s: %s", currentAgentName, args.Agent, shortID(childThreadID), truncate(args.Task, 150))
				emit(StreamEvent{
					Type:       "tool_call",
					ToolCallID: tc.ID,
					ToolName:   tc.Function.Name,
					Arguments:  tc.Function.Arguments,
				})

				// Spawn child via ThreadManager and wait for result.
				managed := s.threads.SpawnChild(args.Task, args.Agent, childThreadID, threadID, true)

				// Forward child events to parent. A consult is part of this
				// turn, so canceling the turn cancels the consulted agent too.
				if !s.forwardUntilDone(ctx, managed, emit) {
					managed.Cancel()
					s.storeCanceledToolResult(threadID, tc.ID, emit)
					return canceled()
				}
				// Wait for child result.
				// F14: bound the wait by the turn's ctx so a wedged
				// child cannot park this turn forever.
				childResult, werr := managed.WaitContext(ctx)
				if werr != nil {
					s.storeCanceledToolResult(threadID, tc.ID, emit)
					return canceled()
				}
				result := childResult.Content
				if childResult.Error != nil {
					result = fmt.Sprintf("Error: %v", childResult.Error)
				}
				s.logMsg("[AGENT:%s] <- do_task(%s) child=%s returned %d chars", currentAgentName, args.Agent, shortID(childThreadID), len(result))

				emit(StreamEvent{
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
				if err := parseToolArgs(tc.Function.Name, tc.Function.Arguments, &args); err != nil {
					messages = append(messages, s.invalidToolArgsResult(threadID, tc, err, emit))
					continue
				}
				childThreadID := store.ChildThreadID(threadID)
				s.logMsg("[AGENT:%s] -> delegate_task(%s) child=%s: %s", currentAgentName, args.Agent, shortID(childThreadID), truncate(args.Task, 150))
				emit(StreamEvent{
					Type:       "tool_call",
					ToolCallID: tc.ID,
					ToolName:   tc.Function.Name,
					Arguments:  tc.Function.Arguments,
				})

				// Spawn child in background via ThreadManager (non-blocking).
				s.threads.SpawnChild(args.Task, args.Agent, childThreadID, threadID, false)

				result := fmt.Sprintf("Task delegated. Task ID: %s", childThreadID)
				s.logMsg("[AGENT:%s] <- delegate_task(%s) child=%s delegated", currentAgentName, args.Agent, shortID(childThreadID))

				emit(StreamEvent{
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

			case "summon_agent":
				var args struct {
					Agent string `json:"agent"`
					Task  string `json:"task"`
					Label string `json:"label"`
				}
				if err := parseToolArgs(tc.Function.Name, tc.Function.Arguments, &args); err != nil {
					messages = append(messages, s.invalidToolArgsResult(threadID, tc, err, emit))
					continue
				}
				s.logMsg("[AGENT:%s] -> summon_agent(%s) label=%q: %s", currentAgentName, args.Agent, args.Label, truncate(args.Task, 150))
				emit(StreamEvent{
					Type:       "tool_call",
					ToolCallID: tc.ID,
					ToolName:   tc.Function.Name,
					Arguments:  tc.Function.Arguments,
				})

				// Fire-and-forget peer root (thread topology): ParentID
				// stays "" — the summoned root is not a child of this
				// thread — while notifyID routes its completion
				// notification to the summoner's root inbox.
				managed := s.threads.SpawnSummoned(args.Task, args.Agent, s.RootOf(threadID))

				result := fmt.Sprintf("Summoned agent %q as a new root thread. Thread ID: %s", args.Agent, managed.ID)
				if args.Label != "" {
					result += fmt.Sprintf(" (label: %s)", args.Label)
				}
				s.logMsg("[AGENT:%s] <- summon_agent(%s) root=%s", currentAgentName, args.Agent, shortID(managed.ID))

				emit(StreamEvent{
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

			case "ask_agent":
				var args struct {
					Target   string `json:"target"`
					Question string `json:"question"`
				}
				if err := parseToolArgs(tc.Function.Name, tc.Function.Arguments, &args); err != nil {
					messages = append(messages, s.invalidToolArgsResult(threadID, tc, err, emit))
					continue
				}
				s.logMsg("[AGENT:%s] -> ask_agent(%s): %s", currentAgentName, shortID(args.Target), truncate(args.Question, 150))
				emit(StreamEvent{
					Type:       "tool_call",
					ToolCallID: tc.ID,
					ToolName:   tc.Function.Name,
					Arguments:  tc.Function.Arguments,
				})

				// Ask budget (maxAsksPerTurn) and validation (root gate,
				// target, size) are decided here — the one seam where the
				// ask tool result is produced — so every failure gives the
				// model an actionable result instead of a dead turn, and a
				// rejected call never spends budget.
				askResult := ""
				switch {
				case askCount+1 > maxAsksPerTurn:
					askResult = fmt.Sprintf(
						"ask_agent rejected: per-turn ask limit (%d) reached; finish the turn without asking more questions.",
						maxAsksPerTurn)
					s.logMsg("[AGENT] ask_agent(%s) rejected: ask budget (%d) exhausted", shortID(args.Target), maxAsksPerTurn)
				default:
					res, aerr := s.askAgent(threadID, args.Target, args.Question)
					if aerr != nil {
						askResult = fmt.Sprintf("ask_agent failed: %v", aerr)
						s.logMsg("[AGENT] ask_agent(%s) failed: %v", shortID(args.Target), aerr)
					} else {
						askResult = res
						askCount++
						s.logMsg("[AGENT] <- ask_agent(%s) ok: %s", shortID(args.Target), truncate(res, 150))
					}
				}
				emit(StreamEvent{
					Type:       "tool_result",
					ToolCallID: tc.ID,
					Result:     askResult,
				})
				messages = append(messages, llm.Message{
					Role:       "tool",
					Content:    askResult,
					ToolCallID: tc.ID,
				})
				s.store.Append(threadID, store.StoredMessage{
					Role:    "tool",
					Content: store.PartsFromToolResult(tc.ID, askResult),
				})

			case "reply_to":
				var args struct {
					QuestionID string `json:"question_id"`
					Answer     string `json:"answer"`
				}
				if err := parseToolArgs(tc.Function.Name, tc.Function.Arguments, &args); err != nil {
					messages = append(messages, s.invalidToolArgsResult(threadID, tc, err, emit))
					continue
				}
				s.logMsg("[AGENT:%s] -> reply_to(%s)", currentAgentName, args.QuestionID)
				emit(StreamEvent{
					Type:       "tool_call",
					ToolCallID: tc.ID,
					ToolName:   tc.Function.Name,
					Arguments:  tc.Function.Arguments,
				})

				replyResult := ""
				if res, rerr := s.replyTo(threadID, args.QuestionID, args.Answer); rerr != nil {
					replyResult = fmt.Sprintf("reply_to failed: %v", rerr)
					s.logMsg("[AGENT] reply_to(%s) failed: %v", args.QuestionID, rerr)
				} else {
					replyResult = res
					s.logMsg("[AGENT] <- reply_to(%s) ok: %s", args.QuestionID, truncate(res, 150))
				}
				emit(StreamEvent{
					Type:       "tool_result",
					ToolCallID: tc.ID,
					Result:     replyResult,
				})
				messages = append(messages, llm.Message{
					Role:       "tool",
					Content:    replyResult,
					ToolCallID: tc.ID,
				})
				s.store.Append(threadID, store.StoredMessage{
					Role:    "tool",
					Content: store.PartsFromToolResult(tc.ID, replyResult),
				})

			case "check_task":
				var args struct {
					TaskID string `json:"task_id"`
				}
				if err := parseToolArgs(tc.Function.Name, tc.Function.Arguments, &args); err != nil {
					messages = append(messages, s.invalidToolArgsResult(threadID, tc, err, emit))
					continue
				}
				s.logMsg("[AGENT:%s] -> check_task(%s)", currentAgentName, shortID(args.TaskID))
				emit(StreamEvent{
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

				s.logMsg("[AGENT:%s] <- check_task(%s): %s", currentAgentName, shortID(args.TaskID), truncate(result, 100))

				emit(StreamEvent{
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
				if err := parseToolArgs(tc.Function.Name, tc.Function.Arguments, &args); err != nil {
					messages = append(messages, s.invalidToolArgsResult(threadID, tc, err, emit))
					continue
				}
				s.logMsg("[AGENT:%s] -> await_task(%s)", currentAgentName, shortID(args.TaskID))
				emit(StreamEvent{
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
						// Activate events so the child starts emitting, then forward.
						managed.ActivateEvents()
						// On cancel, stop waiting but leave the background
						// task running: it was not started by this turn.
						if !s.forwardUntilDone(ctx, managed, emit) {
							s.storeCanceledToolResult(threadID, tc.ID, emit)
							return canceled()
						}
					}
					// F14: bound the wait by the turn's ctx so a wedged
					// background task cannot park this turn forever.
					childResult, werr := managed.WaitContext(ctx)
					if werr != nil {
						s.storeCanceledToolResult(threadID, tc.ID, emit)
						return canceled()
					}
					result = childResult.Content
					if childResult.Error != nil {
						result = fmt.Sprintf("Error: %v", childResult.Error)
					}
				}

				s.logMsg("[AGENT:%s] <- await_task(%s): %d chars", currentAgentName, shortID(args.TaskID), len(result))

				emit(StreamEvent{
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

			case "stop_task":
				var args struct {
					TaskID string `json:"task_id"`
				}
				if err := parseToolArgs(tc.Function.Name, tc.Function.Arguments, &args); err != nil {
					messages = append(messages, s.invalidToolArgsResult(threadID, tc, err, emit))
					continue
				}
				s.logMsg("[AGENT:%s] -> stop_task(%s)", currentAgentName, shortID(args.TaskID))
				emit(StreamEvent{
					Type:       "tool_call",
					ToolCallID: tc.ID,
					ToolName:   tc.Function.Name,
					Arguments:  tc.Function.Arguments,
				})

				result := s.stopTask(ctx, threadID, args.TaskID)
				s.logMsg("[AGENT:%s] <- stop_task(%s): %s", currentAgentName, shortID(args.TaskID), truncate(result, 100))

				emit(StreamEvent{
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

			case "orphan_thread":
				var args struct {
					ThreadID string `json:"thread_id"`
				}
				if err := parseToolArgs(tc.Function.Name, tc.Function.Arguments, &args); err != nil {
					messages = append(messages, s.invalidToolArgsResult(threadID, tc, err, emit))
					continue
				}
				s.logMsg("[AGENT:%s] -> orphan_thread(%s)", currentAgentName, shortID(args.ThreadID))
				emit(StreamEvent{
					Type:       "tool_call",
					ToolCallID: tc.ID,
					ToolName:   tc.Function.Name,
					Arguments:  tc.Function.Arguments,
				})

				result := s.orphanThread(threadID, args.ThreadID)
				s.logMsg("[AGENT:%s] <- orphan_thread(%s): %s", currentAgentName, shortID(args.ThreadID), truncate(result, 100))

				emit(StreamEvent{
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
				emit(StreamEvent{
					Type:       "tool_call",
					ToolCallID: tc.ID,
					ToolName:   "list_tasks",
				})

				allThreads := s.threads.All()
				result := renderTaskList(allThreads)

				s.logMsg("[AGENT:%s] <- list_tasks(): %d tasks", currentAgentName, len(allThreads))

				emit(StreamEvent{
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

			case "compact_history":
				var args struct {
					KeepLast int    `json:"keep_last"`
					Focus    string `json:"focus"`
				}
				if err := parseToolArgs(tc.Function.Name, tc.Function.Arguments, &args); err != nil {
					messages = append(messages, s.invalidToolArgsResult(threadID, tc, err, emit))
					continue
				}
				if args.KeepLast <= 0 {
					args.KeepLast = 10
				}
				s.logMsg("[AGENT:%s] -> compact_history(keep_last=%d, focus=%q)", currentAgentName, args.KeepLast, args.Focus)
				emit(StreamEvent{
					Type:       "tool_call",
					ToolCallID: tc.ID,
					ToolName:   "compact_history",
					Arguments:  tc.Function.Arguments,
				})

				var result string
				compacted, summary, newMsgs, cerr := s.compactThread(ctx, threadID, currentAgentName, agent.Model, args.KeepLast, args.Focus)
				if cerr != nil {
					result = cerr.Error()
				} else {
					result = compacted
					messages = newMsgs
					s.maybeRefreshTitleAfterCompaction(threadID, agent.Model, summary, emit)
				}

				emit(StreamEvent{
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
				emit(StreamEvent{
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

				emit(StreamEvent{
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
					emit(StreamEvent{
						Type:       "tool_call",
						ToolCallID: tc.ID,
						ToolName:   tc.Function.Name,
						Arguments:  tc.Function.Arguments,
					})
					emit(StreamEvent{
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
				if err := parseToolArgs(tc.Function.Name, tc.Function.Arguments, &toolArgs); err != nil {
					messages = append(messages, s.invalidToolArgsResult(threadID, tc, err, emit))
					continue
				}
				// thread_meta: read-only context for every dispatched tool
				// call, injected only after a successful parse (the
				// invalid-args path above skips it). Fresh map per call —
				// read-only by construction; Sandbox.Execute already promotes
				// it to the `thread_meta` global.
				if toolArgs == nil {
					toolArgs = map[string]any{}
				}
				toolArgs["thread_meta"] = map[string]any{
					"thread_id":      threadID,
					"root_thread_id": s.RootOf(threadID),
					"agent":          currentAgentName,
					"tool":           tc.Function.Name,
				}
				s.logMsg("[AGENT] -> %s(%v)", tc.Function.Name, summarizeArgs(toolArgs))

				emit(StreamEvent{
					Type:       "tool_call",
					ToolCallID: tc.ID,
					ToolName:   tc.Function.Name,
					Arguments:  tc.Function.Arguments,
				})

				var toolResult string
				var execErr error
				allowed, denial, err := s.checkToolPolicy(ctx, tool, tc, toolArgs, threadID, currentAgentName, emit)
				if err != nil {
					s.storeCanceledToolResult(threadID, tc.ID, emit)
					return canceled()
				}
				if !allowed {
					toolResult = denial
					s.logMsg("[AGENT] <- %s denied: %s", tc.Function.Name, denial)
				} else {
					// `plan` is thread-scoped: its board belongs to the
					// calling thread's root, which the registry Execute
					// cannot see — bind the thread here (single dispatch
					// call site for registry tools).
					exec := tool.Execute
					if tc.Function.Name == "plan" {
						exec = func(a map[string]any) (string, error) { return s.execPlan(threadID, a) }
					}
					var ok bool
					toolResult, execErr, ok = executeCancelable(ctx, exec, toolArgs)
					if !ok {
						s.storeCanceledToolResult(threadID, tc.ID, emit)
						return canceled()
					}
					if execErr != nil {
						s.logMsg("[AGENT] <- %s error: %v", tc.Function.Name, execErr)
						toolResult = fmt.Sprintf("Error: %v", execErr)
					} else {
						s.logMsg("[AGENT] <- %s returned %d chars", tc.Function.Name, len(toolResult))
					}
				}

				emit(StreamEvent{
					Type:       "tool_result",
					ToolCallID: tc.ID,
					Result:     toolResult,
				})

				// plan_update: after a successful `plan` tool call, broadcast
				// the whole-board snapshot (not a delta) so sidebars re-render
				// without diffing (PLAN.md phase-1 delta 1).
				if tc.Function.Name == "plan" && allowed && execErr == nil {
					s.emitPlanUpdate(threadID, emit)
				}

				// thread_title_update: after a successful explicit
				// `update_thread_title` call, re-emit the stored root title
				// so sidebars re-render (auto-generation emits its own).
				if tc.Function.Name == "update_thread_title" && allowed && execErr == nil {
					s.emitTitleUpdate(threadID, emit)
				}

				// sidebar_update: after any tool call that dirtied its
				// sidebar section (require("sidebar") writes mark the pair),
				// broadcast the whole-snapshot for the root. The dirty flag
				// is the gate — not allowed/execErr — because a partial
				// render may have landed before an error; a canceled call
				// returns above and leaves the flag for the TUI poll
				// (plan 2445e040).
				if s.TakeSidebarDirty(threadID, tc.Function.Name) {
					s.emitSidebarUpdate(threadID, emit)
				}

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

		// Per-agent rolling compaction (compact_every: N): every N tool
		// rounds, fold this turn's tool activity into one summary. Skipped on
		// a swap round: the swap's tool result is appended below and must
		// still find its swap_agent call. A failure keeps the raw messages.
		if len(toolCalls) > 0 && swapRequest == nil && agent.CompactEvery > 0 {
			toolRounds++
			if toolRounds%agent.CompactEvery == 0 {
				newMsgs, summary, ok, cerr := s.compactTurn(ctx, threadID, currentAgentName, agent.Model, userMessage)
				switch {
				case ctx.Err() != nil:
					return canceled()
				case cerr != nil:
					s.logMsg("[AGENT:%s] compact_turn failed, keeping raw messages: %v", currentAgentName, cerr)
				case ok:
					messages = newMsgs
					// Compaction folds away the history the sidebar title
					// was generated from — refresh it from the compaction
					// summary (maybeRefreshTitleAfterCompaction gates autoTitle;
					// maybeAutoTitle gates child threads and explicit titles).
					s.maybeRefreshTitleAfterCompaction(threadID, agent.Model, summary, emit)
				}
			}
		}

		// Auto-compaction at natural breaks: a long tool-using stretch
		// just finished. Classify the latest tool result.
		if len(toolCalls) > 0 {
			lastMsg := messages[len(messages)-1].Content
			messages = s.maybeAutoCompact(ctx, threadID, currentAgentName, agent.Model, userMessage, lastMsg, promptTokens, messages, emit)
		}

		// If a swap was requested, switch agents and continue the outer loop.
		// The per-turn swap budget was already enforced at the swap_agent
		// seam above (the only place swapRequest is set), so a request
		// reaching this branch is always within budget.
		if swapRequest != nil {
			swapCount++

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

			emit(StreamEvent{Type: "agent_swap", Agent: swapRequest.Target})
			currentAgentName = swapRequest.Target
			continue
		}
	}
}

// loadAgent loads an agent from its file, injects tool registry, and returns it.
func (s *System) loadAgent(name string, meta *markdown.ThreadMeta) (*markdown.Agent, error) {
	filePath, ok := s.agents[name]
	if !ok {
		return nil, fmt.Errorf("unknown agent: %s", name)
	}
	fm, body, err := markdown.ParseFileWith(filePath, s.lua, meta)
	if err != nil {
		return nil, fmt.Errorf("loading agent %s: %w", name, err)
	}
	agent := &markdown.Agent{
		Name:   fm.Name,
		Model:  fm.Model,
		Tools:  fm.Tools,
		Prompt: body,

		CompactEvery:    fm.CompactEvery,
		ReasoningEffort: fm.ReasoningEffort,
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
