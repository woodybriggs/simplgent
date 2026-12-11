package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"simplgent/internal/llm"
	"simplgent/internal/luasbox"
	"simplgent/internal/markdown"
	"simplgent/internal/store"
	"simplgent/internal/tools"
)

const logPrefix = "[simplgent]"
const maxSwaps = 5

// Context window thresholds: above compactThresholdPct a hint is injected
// telling the agent to compact; above hardCompactPct the thread is compacted
// automatically before the next prompt, because ignoring the hint at that
// point would fail the turn at the window limit.
const (
	defaultContextWindow = 128000
	compactThresholdPct  = 0.20
	hardCompactPct       = 0.90
)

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
	Type string `json:"type"` // text, thinking, tool_call, tool_result, approval_request, plan_update, turn_end, done, error, canceled, agent_swap

	Content    string `json:"content,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	Arguments  string `json:"arguments,omitempty"`
	Result     string `json:"result,omitempty"`
	Agent      string `json:"agent,omitempty"`
	ThreadID   string `json:"thread_id,omitempty"`
	Error      string `json:"error,omitempty"`

	Approval *ApprovalRequest `json:"approval,omitempty"` // approval_request
}

// System is the core agent system. Agents are loaded on demand and can swap via the swap_agent tool.
type System struct {
	baseDir             string            // project root containing agents/ and tools/
	defaultAgent        string            // first agent from config, used for new threads
	agents              map[string]string // name → file path (system:2 only)
	tools               *tools.Registry
	llm                 *llm.Client
	store               *store.Store
	approvals           approvals // tool calls waiting on the user
	lua                 markdown.LuaRunner
	logWriter           io.Writer
	threads             *ThreadManager
	queuedMu            sync.Mutex          // guards queued
	queued              map[string][]string // root thread → user messages queued while its turn runs (lossless inbox)
	boards              *TaskBoard // durable per-root plan/task boards (nil = feature off)
	taskClassifier      *taskClassifier // system:1 agent driving auto-compaction (nil = disabled)
	compactionThreshold float64         // fraction of context window to trigger compaction hints (default 0.20)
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
	return sb.Execute(scriptPath, nil)
}

func NewSystem(baseDir string, storeDir string, logWriter io.Writer) (*System, error) {
	agentsDir := filepath.Join(baseDir, "agents")

	s := &System{
		baseDir:   baseDir,
		agents:    make(map[string]string),
		tools:     tools.NewRegistry(),
		llm:       llm.NewClient("/tmp/simpllm.sock"),
		lua:       luaRunner{},
		logWriter: logWriter,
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
	s.boards = NewTaskBoard(storeDir)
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

	// Register the `plan` tool (registered in code, not tools/*.md: its
	// execution is thread-bound — see registerPlanTool/execPlan).
	s.registerPlanTool()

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

Durable task board — mutations persist to <root>.tasks.json and broadcast a
plan_update event, so progress survives compaction, restarts, and thread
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

// execPlan implements the `plan` tool actions (PLAN.md §3). threadID is
// bound by the tool dispatch; every action resolves its board through
// rootThreadID(threadID), which scopes children to their root's plans.
// Failures return an error so the dispatch reports "Error: ..." to the LLM
// and skips the plan_update emission.
func (s *System) execPlan(threadID string, args map[string]any) (string, error) {
	if s.boards == nil {
		return "", fmt.Errorf("plan board not available")
	}
	action, _ := args["action"].(string)
	root := rootThreadID(threadID)
	switch action {
	case "create":
		return s.planCreate(root, args)
	case "show":
		return s.planShow(root, args)
	case "list":
		return s.planList(root)
	case "update":
		return s.planUpdate(root, args)
	case "claim":
		return s.planClaim(root, threadID, args)
	case "":
		return "", fmt.Errorf(`plan: missing required argument "action" (create|show|list|update|claim)`)
	default:
		return "", fmt.Errorf("plan: unknown action %q (valid: create|show|list|update|claim)", action)
	}
}

// planCreate creates a plan (required title) and appends the optional
// ordered task list, returning the plan ID and its snapshot.
func (s *System) planCreate(root string, args map[string]any) (string, error) {
	title, _ := args["title"].(string)
	if strings.TrimSpace(title) == "" {
		return "", fmt.Errorf(`plan create: missing required argument "title"`)
	}
	taskTitles, err := planStringList(args["tasks"], "tasks")
	if err != nil {
		return "", fmt.Errorf("plan create: %w", err)
	}
	plan, err := s.boards.CreatePlan(root, title)
	if err != nil {
		return "", err
	}
	for _, t := range taskTitles {
		if _, err := s.boards.AddTask(root, plan.ID, t); err != nil {
			return "", fmt.Errorf("plan create: adding task %q: %w", t, err)
		}
	}
	snap, err := s.boards.SnapshotPlan(root, plan.ID)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Created plan %s (%q) with %d task(s).\n%s", plan.ID, plan.Title, len(taskTitles), snap), nil
}

// planShow returns the snapshot JSON for the selected plan (plan_id, or
// the most recent plan). No plan yet is a friendly message, not an error.
func (s *System) planShow(root string, args map[string]any) (string, error) {
	planID, _ := args["plan_id"].(string)
	if planID == "" {
		plan, err := s.boards.GetPlan(root)
		if err != nil {
			return "", err
		}
		if plan == nil {
			return "No plan yet — use plan create to start one.", nil
		}
		planID = plan.ID
	}
	snap, err := s.boards.SnapshotPlan(root, planID)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("plan show: unknown plan_id %q", planID)
		}
		return "", err
	}
	return snap, nil
}

// planList lists every plan on the root's board.
func (s *System) planList(root string) (string, error) {
	plans, err := s.boards.ListPlans(root)
	if err != nil {
		return "", err
	}
	if len(plans) == 0 {
		return "No plans on this board.", nil
	}
	var sb strings.Builder
	for _, p := range plans {
		fmt.Fprintf(&sb, "- %s  status=%s  %q\n", p.ID, p.Status, p.Title)
	}
	return strings.TrimSpace(sb.String()), nil
}

// planUpdate mutates a task (status, title, and/or result_summary) or
// appends a new one via add_task.
func (s *System) planUpdate(root string, args map[string]any) (string, error) {
	// Append mode: add_task adds a new pending task to the plan.
	if addTask, _ := args["add_task"].(string); strings.TrimSpace(addTask) != "" {
		planID, _ := args["plan_id"].(string)
		if planID == "" {
			plan, err := s.boards.GetPlan(root)
			if err != nil {
				return "", err
			}
			if plan == nil {
				return "", fmt.Errorf("plan update: no plan exists yet — run plan create first")
			}
			planID = plan.ID
		}
		task, err := s.boards.AddTask(root, planID, addTask)
		if err != nil {
			if os.IsNotExist(err) {
				return "", fmt.Errorf("plan update: unknown plan_id %q", planID)
			}
			return "", err
		}
		return fmt.Sprintf("Added task %s to plan %s (status=%s): %q", task.ID, planID, task.Status, task.Title), nil
	}

	taskID, _ := args["task_id"].(string)
	if taskID == "" {
		return "", fmt.Errorf(`plan update: provide "task_id" (mutate a task) or "add_task" (append a new task)`)
	}
	status, _ := args["status"].(string)
	title, _ := args["title"].(string)
	result, _ := args["result_summary"].(string)
	if status == "" && title == "" && result == "" {
		return "", fmt.Errorf(`plan update: nothing to change — provide at least one of "status", "title", "result_summary"`)
	}
	if status != "" && !isTaskStatus(status) {
		return "", fmt.Errorf("plan update: invalid status %q (valid: %s)", status, strings.Join(TaskStatuses, ", "))
	}
	if status != "" || result != "" {
		if err := s.boards.UpdateTaskStatus(root, taskID, status, result); err != nil {
			return "", planTaskErr("update", taskID, err)
		}
	}
	if title != "" {
		if err := s.boards.UpdateTaskTitle(root, taskID, title); err != nil {
			return "", planTaskErr("update", taskID, err)
		}
	}
	task, err := s.boards.GetTask(root, taskID)
	if err != nil {
		return "", planTaskErr("update", taskID, err)
	}
	raw, err := json.Marshal(task)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Updated task %s: %s", taskID, raw), nil
}

// planClaim atomically claims a pending task for threadID (the calling
// thread): pending → in_progress + assignee (PLAN.md §3).
func (s *System) planClaim(root, threadID string, args map[string]any) (string, error) {
	taskID, _ := args["task_id"].(string)
	task, err := s.boards.ClaimTask(root, taskID, threadID)
	if err != nil {
		switch {
		case os.IsNotExist(err):
			return "", fmt.Errorf("plan claim: unknown task_id %q", taskID)
		case err == ErrNotClaimable:
			if taskID == "" {
				return "", fmt.Errorf("plan claim: no pending task to claim")
			}
			return "", fmt.Errorf("plan claim: task %s is not pending (only pending tasks can be claimed)", taskID)
		default:
			return "", err
		}
	}
	return fmt.Sprintf("Claimed task %s (status=%s, assignee=%s): %q",
		task.ID, task.Status, task.AssigneeThreadID, task.Title), nil
}

// planStringList normalizes a JSON array-of-strings tool argument; a
// missing (nil) value yields an empty list.
func planStringList(v any, name string) ([]string, error) {
	switch t := v.(type) {
	case nil:
		return nil, nil
	case []string:
		return t, nil
	case []any:
		out := make([]string, 0, len(t))
		for i, e := range t {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("%s[%d] must be a string", name, i)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s must be a list of strings", name)
	}
}

// planTaskErr translates board not-found errors into actionable messages.
func planTaskErr(action, taskID string, err error) error {
	if os.IsNotExist(err) {
		return fmt.Errorf("plan %s: unknown task_id %q", action, taskID)
	}
	return err
}

// isTaskStatus reports whether status is one of TaskStatuses.
func isTaskStatus(status string) bool {
	for _, valid := range TaskStatuses {
		if status == valid {
			return true
		}
	}
	return false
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
// keeping the last keepLast messages. Returns a human-readable result and the
// rebuilt in-memory message slice. If compaction isn't needed, returns the
// current history unchanged.
func (s *System) compactThread(threadID, agentName, model string, keepLast int, focus string) (string, []llm.Message, error) {
	fullHistory, err := s.store.Load(threadID)
	if err != nil {
		return "", nil, fmt.Errorf("loading history: %w", err)
	}
	if len(fullHistory) <= keepLast {
		tokens := store.EstimateTokens(fullHistory)
		result := fmt.Sprintf("Conversation is already short enough (%d messages, ~%d tokens). No compaction needed.", len(fullHistory), tokens)
		s.logMsg("[AGENT:%s] compact skipped: %s", agentName, result)
		return result, rebuildMessages(fullHistory), nil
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
		return result, rebuildMessages(fullHistory), nil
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
	ch, err := s.llm.ChatStream(context.Background(), model, summaryMsgs, nil, threadID, "")
	if err != nil {
		return "", nil, fmt.Errorf("calling LLM for summarization: %w", err)
	}
	var summary strings.Builder
	for chunk := range ch {
		if len(chunk.Choices) > 0 && chunk.Choices[0].Delta.Content != "" {
			summary.WriteString(chunk.Choices[0].Delta.Content)
		}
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
		return "", nil, fmt.Errorf("rewriting history: %w", err)
	}

	tokensBefore := store.EstimateTokens(fullHistory)
	tokensAfter := store.EstimateTokens(newHistory)
	s.logMsg("[AGENT:%s] <- compact: %d -> %d messages, ~%d -> ~%d tokens", agentName, len(fullHistory), len(newHistory), tokensBefore, tokensAfter)
	result := fmt.Sprintf("Compacted: %d messages -> %d messages. ~%d tokens -> ~%d tokens. Summary plus %d recent messages preserved.", len(fullHistory), len(newHistory), tokensBefore, tokensAfter, len(recentMessages))
	return result, rebuildMessages(newHistory), nil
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
// (possibly rebuilt) message slice.
func (s *System) maybeAutoCompact(threadID, agentName, model, task, message string, promptTokens int, messages []llm.Message) []llm.Message {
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
	_, newMsgs, err := s.compactThread(threadID, agentName, model, 10, "recent task activity")
	if err != nil {
		s.logMsg("[AUTO-COMPACT] compaction failed: %v", err)
		return messages
	}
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

// ListThreads returns the stored root threads, most recent first.
func (s *System) ListThreads() ([]store.ThreadInfo, error) {
	return s.store.ListThreads()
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

// HandleMessageWithContext runs the agent loop with a context for cancellation.
func (s *System) HandleMessageWithContext(ctx context.Context, userMessage string, threadID string) (<-chan StreamEvent, string) {
	if threadID == "" {
		threadID = s.store.NewThread()
	}
	s.logMsg("[USER] %s (thread=%s)", truncate(userMessage, 200), shortID(threadID))

	events := make(chan StreamEvent, 64)
	go func() {
		defer close(events)
		s.runLoop(ctx, userMessage, threadID, events, nil, nil)
	}()

	return events, threadID
}

// QueueMessage records a user message for a thread whose turn is already
// running. The inbox is lossless (messages wait in FIFO order until the
// thread's runLoop drains them). Keys are normalized to the root thread so
// a view scoped to a child and the root's loop share one inbox.
func (s *System) QueueMessage(threadID, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	key := rootThreadID(threadID)
	s.queuedMu.Lock()
	defer s.queuedMu.Unlock()
	if s.queued == nil {
		s.queued = make(map[string][]string)
	}
	s.queued[key] = append(s.queued[key], text)
}

// DrainQueued removes every message queued for the thread and returns them
// concatenated with "\n" ("" when the inbox is empty), mirroring
// ThreadManager.DrainNotifications: drain-all + clear. The join lives here
// so every consumer folds queued messages identically.
func (s *System) DrainQueued(threadID string) string {
	key := rootThreadID(threadID)
	s.queuedMu.Lock()
	defer s.queuedMu.Unlock()
	msgs := s.queued[key]
	delete(s.queued, key)
	return strings.Join(msgs, "\n")
}

// injectQueued drains the thread's inbox into the running conversation as a
// single role:"user" message, persisting it for replay. ok is false when
// nothing was queued.
func (s *System) injectQueued(threadID string, messages *[]llm.Message) bool {
	joined := s.DrainQueued(threadID)
	if joined == "" {
		return false
	}
	s.logMsg("[AGENT] injecting queued user message (%d chars)", len(joined))
	s.store.Append(threadID, store.StoredMessage{
		Role:    "user",
		Content: store.PartsFromUser(joined),
	})
	*messages = append(*messages, llm.Message{Role: "user", Content: joined})
	return true
}

func (s *System) runLoop(ctx context.Context, userMessage string, threadID string, events chan<- StreamEvent, bus *ThreadBus, eventsActive *atomic.Bool, initialAgent ...string) (string, error) {
	// emit sends an event only when eventsActive is nil (always active) or true.
	emit := func(event StreamEvent) {
		if eventsActive != nil && !eventsActive.Load() {
			return
		}
		// HandleMessage callers (eventsActive == nil) always drain the stream
		// until it closes, so deliver every event: dropping one (e.g. done or
		// canceled) leaves the client waiting. Managed threads may have no
		// reader, so their sends stay best-effort.
		if eventsActive == nil {
			events <- event
			return
		}
		sendEvent(events, event)
	}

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

	messages = append(messages, llm.Message{
		Role:    "user",
		Content: userMessage,
	})
	s.store.Append(threadID, store.StoredMessage{
		Role:    "user",
		Content: store.PartsFromUser(userMessage),
	})

	swapCount := 0
	toolRounds := 0  // tool rounds completed this turn, for compact_every
	emptyNudges := 0 // consecutive empty completions nudged so far in this turn
	var promptTokens int // from the last LLM response usage

	// canceled ends the turn because ctx was canceled (the user stopped it).
	// Only this thread's loop stops: background tasks have their own contexts.
	canceled := func() (string, error) {
		s.logMsg("[AGENT] turn canceled")
		emit(StreamEvent{Type: "canceled", ThreadID: threadID})
		return "", ctx.Err()
	}

	var isMainBus = bus == nil
	for {
		if ctx.Err() != nil {
			return canceled()
		}

		// Check for notifications from background tasks.
		if notifs := s.threads.DrainNotifications(); len(notifs) > 0 {
			var sb strings.Builder
			for _, n := range notifs {
				sb.WriteString(fmt.Sprintf("[Notification] Background task %s (%s) stopped: %s\n", shortID(n.ThreadID), n.Agent, n.Message))
			}
			notifMsg := sb.String()
			s.logMsg("[AGENT] injecting %d notification(s)", len(notifs))
			messages = append(messages, llm.Message{Role: "user", Content: notifMsg})
		}

		// Inbox: messages the user queued while this thread was mid-turn
		// fold in as one user message before the next request. Child loops
		// (bus != nil) must not steal the root's inbox.
		if isMainBus {
			s.injectQueued(threadID, &messages)
		}
		agent, err := s.loadAgent(currentAgentName, &markdown.ThreadMeta{
			PromptTokens: promptTokens,
		})
		if err != nil {
			emit(StreamEvent{Type: "error", Error: err.Error()})
			return "", err
		}

		s.logMsg("[AGENT] agent=%s model=%s", agent.Name, agent.Model)

		// Build tool defs: task tools + swap_agent + reload + agent's own tools.
		// Child threads (bus != nil) cannot delegate or spawn tasks — only the root thread can.
		// Agents may also list builtins in their own tools; skip names already
		// added, since some upstreams reject duplicate tool names.
		var toolDefs []tools.ToolDefinition
		seenTools := make(map[string]bool)
		for _, builtin := range []string{"do_task", "delegate_task", "check_task", "await_task", "stop_task", "list_tasks", "compact_history", "swap_agent", "reload", "plan"} {
			if !isMainBus && (builtin == "do_task" || builtin == "delegate_task" || builtin == "check_task" || builtin == "await_task" || builtin == "stop_task" || builtin == "list_tasks" || builtin == "compact_history") {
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
		// still fits. compactThread loads from the store, so in-memory-only
		// messages appended earlier (e.g. notifications) are dropped —
		// acceptable. On failure fall through to the hint path below: a
		// failed compaction must never fail the turn.
		compacted := false
		if promptTokens > int(float64(ctxWindow)*hardCompactPct) {
			if _, newMsgs, cerr := s.compactThread(threadID, currentAgentName, agent.Model, 10, "context window nearly full"); cerr == nil {
				s.logMsg("[AGENT] hard compaction for thread %s: ~%d / %d tokens before compaction", shortID(threadID), promptTokens, ctxWindow)
				messages = newMsgs
				compacted = true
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

		// Set up bus input channel (nil when no bus).
		var busIn <-chan ThreadMessage
		if bus != nil {
			busIn = bus.ToChild
		}
		s.logMsg("[AGENT] calling model %s", agent.Model)
		ch, err := s.llm.ChatStream(ctx, agent.Model, allMessages, toolDefs, threadID, agent.ReasoningEffort)
		if ctx.Err() != nil {
			return canceled()
		}
		if err != nil {
			s.logMsg("[AGENT] LLM error: %v", err)
			emit(StreamEvent{Type: "error", Error: err.Error()})
			return "", err
		}

		var content strings.Builder
		toolCalls := make(map[int]*llm.ToolCall)
		var lastUsage *llm.Usage

		// Collect LLM response while also checking for bus messages and cancellation.
		collecting := true
		for collecting {
			select {
			case <-ctx.Done():
				// Keep the text the user already saw so the agent knows what it
				// said; drop half-streamed tool calls, which were never run.
				if content.Len() > 0 {
					s.store.Append(threadID, store.StoredMessage{
						Role:    "assistant",
						Content: store.PartsFromAssistant(content.String(), nil),
					})
				}
				return canceled()

			case chunk, ok := <-ch:
				if !ok {
					collecting = false
					continue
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
		// Update prompt token count from the LLM response.
		if lastUsage != nil {
			promptTokens = lastUsage.PromptTokens
			s.logMsg("[AGENT] usage: prompt=%d completion=%d total=%d", lastUsage.PromptTokens, lastUsage.CompletionTokens, lastUsage.TotalTokens)
		}
		// An empty completion (no text, no tool calls) is never a final
		// answer — the upstream dropped the response. Force a follow-up turn
		// and keep looping until a non-empty response (final text or tool
		// calls) arrives; there is no retry budget and no failure path.
		if len(toolCalls) == 0 && content.Len() == 0 {
			// Transient nudge (never stored): instead of re-sending the
			// identical request, append a follow-up turn asking the model
			// for an actual answer. Lives only in the in-memory message
			// slice, same convention as the context-window hint above.
			emptyNudges++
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
			messages = s.maybeAutoCompact(threadID, currentAgentName, agent.Model, userMessage, content.String(), promptTokens, messages)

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

			// Messages queued during the turn start the next response turn
			// in this same loop: a second concurrent runLoop would race on
			// store.Append. turn_end closes the current turn for the UI
			// while streaming stays on; done is emitted only on real exit,
			// so the TUI can safely restart from done (the loop is over).
			if isMainBus && s.injectQueued(threadID, &messages) {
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
				json.Unmarshal([]byte(tc.Function.Arguments), &args)
				swapRequest = &swapInfo{Target: args.Agent, Context: args.Context}
				s.logMsg("[AGENT] -> swap_agent(%s)", args.Agent)
				emit(StreamEvent{
					Type:       "tool_call",
					ToolCallID: tc.ID,
					ToolName:   "swap_agent",
					Arguments:  tc.Function.Arguments,
				})

				// Store the swap as a tool result so history is consistent.
				swapResult := fmt.Sprintf("Swapping conversation to agent %q.", args.Agent)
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
				json.Unmarshal([]byte(tc.Function.Arguments), &args)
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
				if !forwardUntilDone(ctx, managed, emit) {
					managed.Cancel()
					s.storeCanceledToolResult(threadID, tc.ID, emit)
					return canceled()
				}
				// Wait for child result.
				childResult := managed.Wait()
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
				json.Unmarshal([]byte(tc.Function.Arguments), &args)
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

			case "check_task":
				var args struct {
					TaskID string `json:"task_id"`
				}
				json.Unmarshal([]byte(tc.Function.Arguments), &args)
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
				json.Unmarshal([]byte(tc.Function.Arguments), &args)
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
						if !forwardUntilDone(ctx, managed, emit) {
							s.storeCanceledToolResult(threadID, tc.ID, emit)
							return canceled()
						}
					}
					childResult := managed.Wait()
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
				json.Unmarshal([]byte(tc.Function.Arguments), &args)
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

			case "list_tasks":
				s.logMsg("[AGENT:%s] -> list_tasks()", currentAgentName)
				emit(StreamEvent{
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
						sb.WriteString(fmt.Sprintf("- %s  agent=%s  status=%s\n", shortID(mt.ID), mt.Agent, mt.Status))
					}
					result = sb.String()
				}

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
				json.Unmarshal([]byte(tc.Function.Arguments), &args)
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
				compacted, newMsgs, cerr := s.compactThread(threadID, currentAgentName, agent.Model, args.KeepLast, args.Focus)
				if cerr != nil {
					result = cerr.Error()
				} else {
					result = compacted
					messages = newMsgs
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
				json.Unmarshal([]byte(tc.Function.Arguments), &toolArgs)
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
				newMsgs, ok, cerr := s.compactTurn(ctx, threadID, currentAgentName, agent.Model, userMessage)
				switch {
				case ctx.Err() != nil:
					return canceled()
				case cerr != nil:
					s.logMsg("[AGENT:%s] compact_turn failed, keeping raw messages: %v", currentAgentName, cerr)
				case ok:
					messages = newMsgs
				}
			}
		}

		// Auto-compaction at natural breaks: a long tool-using stretch
		// just finished. Classify the latest tool result.
		if len(toolCalls) > 0 {
			lastMsg := messages[len(messages)-1].Content
			messages = s.maybeAutoCompact(threadID, currentAgentName, agent.Model, userMessage, lastMsg, promptTokens, messages)
		}

		// If a swap was requested, switch agents and continue the outer loop.
		if swapRequest != nil {
			swapCount++
			if swapCount > maxSwaps {
				emit(StreamEvent{Type: "error", Error: fmt.Sprintf("exceeded max agent swaps (%d)", maxSwaps)})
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
