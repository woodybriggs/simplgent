# Simplgent

A multi-agent orchestration framework where an LLM-powered root agent coordinates
specialized sub-agents. Built in Go with a Lua scripting runtime.

## Core Philosophy

**Agents and tools are markdown.** Everything — system prompts, tool definitions,
agent configurations — lives in human-readable `.md` files with YAML frontmatter.
The directory structure is the configuration:

```
your-project/
├── agents/
│   ├── first.md          # root coordinator agent
│   ├── coder.md          # software engineering specialist
│   └── explorer.md       # codebase analysis specialist
├── tools/
│   ├── bash.md           # shell execution tool
│   ├── glob.md           # file discovery tool
│   ├── do_task.md        # spawn a child agent (builtin)
│   └── lua/              # Lua implementations (script: paths resolve here)
│       ├── glob.lua      # tools/lua/glob.lua ← script: lua/glob.lua
│       └── lib/
│           └── pathcheck.lua
└── simplgent.config.lua  # optional config (see Configuration)
```

No YAML config files. No registration code. Drop a `.md` file in the right
directory and the framework discovers it automatically.

**The LLM decides what to do.** The framework provides the loop, the tools, and
the agent routing. The model decides when to delegate, what tools to call, and
when work is done.

**Sub-agents are isolated.** When the root agent delegates work, it spawns a
child thread with its own conversation history, its own tool access, and its own
LLM calls. The parent agent receives the result and decides what to do next.
Child agents cannot spawn further children.

---

## The Loop

The core of simplgent is the **agent loop** — a continuous cycle of LLM calls and
tool execution within a single thread.

### Flow

```
User message
    ↓
┌──────────────────────────────────────────────┐
│  1. Load conversation history from disk      │
│  2. Determine current agent                  │
│  3. Build message array from history         │
│  4. Append user message                      │
│                                              │
│  ┌────────────────────────────────────────┐  │
│  │  LOOP:                                 │  │
│  │    a. Parse agent .md (fresh each turn)│  │
│  │    b. Inject tool registry into prompt │  │
│  │    c. Stream LLM response              │  │
│  │    d. If text only → store + return    │  │
│  │    e. If tool calls → execute each:    │  │
│  │       - Task tools → spawn children    │  │
│  │       - swap_agent → change agent      │  │
│  │       - Lua tools → fresh sandbox      │  │
│  │       - Shell tools → direct execution │  │
│  │    f. Append tool results to history   │  │
│  │    g. Continue loop (next LLM turn)    │  │
│  └────────────────────────────────────────┘  │
└──────────────────────────────────────────────┘
```

### Key behaviors

- **Agent files are re-parsed every loop iteration.** System prompts can include
  Lua scripts that read runtime metadata (current time, token usage, agent config)
  — these values update automatically each turn.

- **Tool calls are sequential within a turn.** If the LLM returns multiple tool
  calls, they execute one after another. Each result is appended to the message
  history before the next LLM call.

- **Context is managed by the agent.** When token usage exceeds 20% of the
  context window, the framework injects a transient hint suggesting the agent
  call `compact_history`; the agent decides when and how to compact. If usage
  reaches 90% of the window anyway, the framework compacts the thread
  automatically before building the next prompt, so the turn cannot fail at
  the window limit.

- **Agent swaps are bounded.** The root agent can switch to a different agent
  mid-conversation using `swap_agent`. The framework enforces a maximum of 5
  swaps per turn to prevent infinite loops.

### Thread tree

```
Root thread (user conversation)
├── Child thread A (synchronous: parent waits)
│   └── Own conversation, tools, LLM calls
├── Child thread B (async: parent continues)
│   └── Own conversation, tools, LLM calls
│       └── Parent polls with check_task / await_task
└── Child thread C (background)
    └── Parent discovers via list_tasks
```

- **`do_task`** — synchronous delegation. Parent blocks until child completes.
- **`delegate_task`** — async delegation. Parent gets a task ID and continues.
- **`check_task`** — poll an async task for completion.
- **`await_task`** — block until a specific task completes, forwarding its
  streaming events to the parent.
- **`stop_task`** — cancel a running async task.
- **`list_tasks`** — enumerate all tracked child threads.

Child threads are isolated: they cannot spawn further children, and they receive
reduced tool sets (task management tools are stripped).

---

## How Tools Work

Tools are markdown files in `tools/`. The frontmatter defines the schema; the
body is documentation injected into agent prompts.

### Anatomy of a tool

```markdown
---
name: glob
description: Find files and directories matching a glob pattern
args:
  pattern:
    type: string
    description: The glob pattern to match
  path:
    type: string
    description: The base directory to search from
---

## Glob Tool

Use this tool to discover files by pattern. Returns absolute paths sorted
alphabetically. Supports `**` for recursive matching.

### Examples

- `**/*.go` — all Go files
- `tools/*.md` — all markdown files in tools/
```

**Frontmatter fields:**

| Field | Required | Description |
|-------|----------|-------------|
| `name` | yes | Unique tool identifier |
| `description` | yes | One-line description sent to the LLM |
| `args` | no | Named arguments with type, description, required, enum |
| `script` | no | Path to the Lua script, relative to the tool's `.md` file (`lua/glob.lua` → `tools/lua/glob.lua`) |
| `policy` | no | Lua module/function access policy |

**The body is the `UsageGuide`.** It gets appended to the agent's system prompt
under `## Tools Registry`. Write it for the LLM — include examples, constraints,
and edge cases. The LLM reads this to decide when and how to use the tool.

### Argument types

```yaml
args:
  pattern:
    type: string
    description: The glob pattern
  recursive:
    type: boolean
    description: Search subdirectories
  max_results:
    type: integer
    description: Maximum files to return
  mode:
    type: string
    enum: ["read", "write", "append"]
    description: File access mode
```

Supported types: `string`, `boolean`, `integer`, `number`.

---

## Adding a New Tool

### 1. Shell-backed tool (no script)

For tools that just run a command:

```markdown
---
name: my_tool
description: Does something useful
args:
  input:
    type: string
    description: What to process
---

## My Tool

Explain to the LLM when and how to use this tool.
```

Then register the execution logic in `internal/tools/tool.go` by adding a case
to the tool creation switch. This is the path for built-in tools like `bash`
(`file_write` is now Lua-backed — see below).

### 2. Lua-backed tool (recommended)

Create the markdown definition in `tools/` and the Lua script in `tools/lua/`
(the `script:` path resolves relative to the `.md` file's directory):

**`tools/my_tool.md`:**

```markdown
---
name: my_tool
description: Processes data with custom logic
args:
  input:
    type: string
    description: The input to process
  format:
    type: string
    enum: ["json", "csv", "text"]
    description: Output format
script: lua/my_tool.lua
policy:
  modules:
    string: auto
    json: auto
---

## My Tool

Transforms input data into the requested format. Returns the formatted result.

### Usage

Call this tool when you need to restructure data. The `format` parameter
controls the output encoding.
```

**`tools/lua/my_tool.lua`:**

```lua
local input = args.input
local format = args.format

if format == "json" then
    result('{"data": "' .. input .. '"}')
elseif format == "csv" then
    result(input .. ",processed")
else
    result(input)
end
```

The Lua script has access to:
- `args` — tool call arguments as a Lua table
- `result(s)` — set the tool's return value (can be called multiple times)
- `exec(cmd)` — run a shell command, returns stdout
- `print(...)` — captures output (does not go to stdout)

### 3. Verify

```bash
go test ./internal/tools/ -run 'TestLua.*Tool' -v
go build ./...
```

---

## Lua Sandbox

Each tool execution gets a **fresh, isolated Lua VM**. Scripts cannot persist
state between calls or access the host filesystem directly (unless policy-gated).

### Available globals

| Global | Description |
|--------|-------------|
| `args` | Tool call arguments (Lua table) |
| `result(s)` | Set tool return value |
| `exec(cmd)` | Run shell command, returns stdout |
| `print(...)` | Capture output (not real stdout) |
| `os.time()` | Current timestamp (restricted — no `os.execute`) |
| `runtime` | Table with `date`, `time`, `language`, `region`, `platform`, `working_directory` |
| `string`, `math`, `table` | Standard Lua libraries (if policy allows) |

### Module policy

Control what Lua modules a tool can load:

```yaml
policy:
  modules:
    string: auto      # load without approval
    json: auto
    io: prompt        # require approval (interactive)
    os: deny          # blocked entirely
  functions:
    io.open: prompt:args  # prompt with arguments shown
```

Policies: `auto`, `prompt`, `deny`.

### Custom Lua modules

Lua scripts can require other `.lua` files relative to the script's own
directory (so a tool at `tools/lua/my_tool.lua` loads `tools/lua/lib/*.lua`):

```
tools/lua/
├── my_tool.lua
└── lib/
    └── utils.lua     ← require("lib.utils") from my_tool.lua
```

---

## System Prompts (Building Agents)

Agent system prompts are the body of the agent's `.md` file. They support
**include directives** for composition and **Lua injection** for dynamic content.

### Include directives

```markdown
---
name: coder
model: opencode/gpt-5.4
tools:
  - bash
  - file_read
  - file_write
---

# System Prompt

You are a software engineering assistant.

![[agents/includes/policy.md]]         ← verbatim text include
![[lua:agents/includes/runtime.lua]]   ← Lua script output
![[lua:agents/includes/compact.lua]]   ← another Lua script
```

**Text includes** (`![[path]]`) insert the contents of another file verbatim.
Relative paths resolve from the including file's directory.

**Lua includes** (`![[lua:path]]`) execute a Lua script and inject its stdout
into the prompt. This is how dynamic content (timestamps, metadata, conditional
logic) gets into system prompts.

### Metadata injection

Lua scripts in agent files receive metadata as globals:

```lua
-- Access agent configuration from YAML frontmatter
print("Agent: " .. agent.name)
print("Model: " .. agent.model)
print("Context window: " .. agent.context_length .. " tokens")

-- Access current thread token usage
print("Tokens used: " .. thread_meta.total_tokens)
print("Prompt tokens: " .. thread_meta.prompt_tokens)
```

| Global | Fields |
|--------|--------|
| `agent` | `name`, `description`, `model`, `context_length` |
| `thread_meta` | `prompt_tokens`, `completion_tokens`, `total_tokens` |

### Dynamic agent metadata

Agent frontmatter supports a `context_length` field that flows into the `agent`
Lua global:

```yaml
---
name: coder
model: opencode/gpt-5.4
context_length: 131072
tools:
  - bash
  - file_read
---
```

### Rolling compaction (`compact_every`)

For agents that make many context-heavy tool calls (file reads, searches), set
`compact_every: N` to summarize the turn's tool activity after every N tool
rounds:

```yaml
---
name: explorer
model: mimo-v2.6-flash
compact_every: 1   # summarize after every tool round
tools:
  - file_read
---
```

After each Nth round, everything between the turn's user message (the task)
and the latest round (earlier tool calls, results and the previous rolling
summary) is replaced by a single fresh summary. The summary has three sections:
*Done*, *Findings* and *Next step*. A note after it tells the agent to continue
rather than restart. The task, earlier turns and the latest round stay
verbatim, so the agent always sees its newest results first-hand and the turn's
context stays roughly one summary plus one round in size. The first round is
never compacted, since nothing comes before it. The summarizer uses the agent's
own model and costs one extra LLM call per compaction. If it fails, or writes
tool calls instead of a summary, the raw messages are kept. Agents using this
should be told how to read the summary: see `agents/explorer.md`. Rounds that call `swap_agent` are never compacted. Omit the key (or set
`0`) to turn it off.

### Thinking (`reasoning_effort`)

When the model streams its reasoning (`reasoning_content` or `reasoning` in
the chat-completions delta, as llama.cpp, DeepSeek and most OpenAI-compatible
servers do), the TUI shows it live as a dimmed "thinking" block above the
answer. Once the answer starts, the block folds to one line; `ctrl+o` expands
or folds all of them. Thinking is display-only: it is never stored in the
thread or sent back to the model.

Set `reasoning_effort: low | medium | high` in an agent's frontmatter to send
`reasoning_effort` with its requests. Omit it to leave the server's default.
Models that don't reason ignore it.

### Example: runtime context injection

**`agents/includes/runtime.lua`:**

```lua
local os = require("os")
local t = os.time()
local date = os.date("*t", t)

print("Current date/time: " .. os.date("%Y-%m-%d %H:%M:%S", t))
print("Working directory: " .. runtime.working_directory)
print("Platform: " .. runtime.platform)
```

This produces output like:

```
Current date/time: 2026-01-15 14:32:07
Working directory: /home/user/my-project
Platform: linux
```

Which gets embedded directly into the system prompt at runtime.

### Agent swapping

The root agent can switch to a different agent mid-conversation:

```
swap_agent("coder")
```

This changes the active agent and its system prompt. The previous conversation
history is preserved — only the system prompt and tool set change. Limited to 5
swaps per turn.

---

## Builtin Tools

These tools are hardwired into the runtime and cannot be removed. They manage
the execution loop, thread lifecycle, and context.

| Tool | Purpose |
|------|---------|
| `do_task` | Spawn a synchronous child thread (parent blocks) |
| `delegate_task` | Spawn an async child thread (returns immediately) |
| `check_task` | Poll an async task for completion |
| `await_task` | Block until a task completes, stream its events |
| `stop_task` | Cancel a running async task |
| `list_tasks` | Enumerate all tracked child threads |
| `compact_history` | Summarize old messages to free context window |
| `swap_agent` | Switch the active agent |
| `reload` | Rescan agents/ and tools/ directories |

### `do_task`

Synchronous delegation. The parent agent blocks until the child finishes.

```json
{
  "name": "coder",
  "prompt": "Fix the bug in parser.go where nil pointer dereference occurs on empty input."
}
```

The child receives its own conversation, its own tool set (from the agent's
`tools` list), and runs the full agent loop independently. The parent receives
the child's final output as the tool result.

### `delegate_task`

Async delegation. Returns a task ID immediately.

```json
{
  "name": "explorer",
  "prompt": "Analyze the codebase for security vulnerabilities in the authentication module."
}
```

Use `check_task` or `await_task` to retrieve the result later, or `stop_task`
to cancel it.

### `compact_history`

LLM-powered context management. Splits the conversation at a boundary,
summarizes the older portion, and replaces the stored history.

```json
{
  "keep_last": 10
}
```

- Loads full history from disk
- Keeps the last `keep_last` messages intact
- Sends the rest to the LLM for summarization
- Replaces the stored history with [summary ... kept messages]
- Rebuilds the in-memory message array

The framework injects a transient hint when token usage exceeds 20% of the
context window, suggesting the agent call this tool. If usage reaches 90% of
the window and the hint was ignored, the framework compacts automatically
before building the next prompt; if that compaction fails, the hint path
still applies and the turn continues (a failed compaction never fails a turn).

### `swap_agent`

Switches the active agent. The conversation history persists; only the system
prompt and tool set change.

```json
{
  "name": "coder"
}
```

Limited to 5 swaps per turn. The new agent's prompt is loaded fresh on the next
loop iteration.

---

## Approvals

Tools whose policy gates a call as `prompt` (moderate/dangerous bash commands,
`io` module access, …) pause the turn and ask the user before running. Every
frontend supports answering them:

- **TUI** — the approval box replaces the input: `y` allow once, `a` allow for
  the session, `n` deny.
- **CLI** (`cmd/cli`) — the `approval_request` event prints the tool name, risk,
  scope, and arguments, then prompts on stdin: `y` allow, `s` allow for the
  session, anything else (including an empty line) denies.
- **HTTP server** (`cmd/serve`) — the SSE `/chat` stream emits
  `approval_request` events, and pending requests (including ones from
  background tasks, whose events nobody streams) can be listed and answered:

  ```bash
  curl localhost:8080/approvals                          # list pending requests
  curl -X POST localhost:8080/approvals/<id> \
       -d '{"decision":"allow"}'                         # or "deny" / "allow_session"
  ```

  Unknown or already-resolved ids return 404; a bad `decision` returns 400.

Approvals are enabled in the TUI, the CLI, and the HTTP server (`NewServer`
turns them on). Code that builds a `System` directly without calling
`EnableApprovals` gets prompt-policy calls denied immediately, so nothing
hangs.

---

## Configuration

### LLM connection

The LLM client connects over a Unix domain socket at `/tmp/simpllm.sock` that
speaks the OpenAI chat completions API. The `x-opencode-session` header carries
the thread ID for session tracking.

### Directory conventions

| Directory | Purpose |
|-----------|---------|
| `agents/*.md` | Agent definitions (system prompts + tool lists) |
| `tools/*.md` | Tool definitions (schema + documentation) |
| `tools/lua/*.lua` | Lua tool implementations (`script:` paths resolve relative to the `.md`) |
| `threads/*.jsonl` | Conversation history (auto-created; git-ignored) |
| `logs/` | Local debug logs (git-ignored; not created by the binaries) |

### Thread persistence

Each conversation is stored as a JSONL file in `threads/` (the store directory
passed by every binary: `simplgent-tui`, `cli`, and `serve` all default to it).
Messages include
role, content parts (text, tool calls, tool results), agent name, child thread
ID, and timestamp. The store supports append, load, and full replacement (for
compaction).

### simplgent.config.lua

Optional Lua file at the project root. Missing keys keep their defaults:

```lua
return {
    compaction_threshold = 0.2,
    default_agent = "first"
}
```

| Key | Default | Meaning |
|-----|---------|---------|
| `compaction_threshold` | `0.2` | Fraction of the context window (0 < value ≤ 1) above which the compaction hint is injected. The 90% hard fallback is fixed in code. |
| `default_agent` | `"first"` | Agent used for new threads (`agents/<name>.md`). |

### Token tracking

Token usage is reported by the LLM proxy via the `usage` field in streaming
responses. The framework tracks `prompt_tokens` and `completion_tokens` per
iteration and exposes them to Lua scripts via `thread_meta`.

---

## TUI Keyboard

`simplgent-tui` key bindings (also shown live in the footer):

| Key | Action |
|-----|--------|
| `tab` | Cycle focus: input → threads → plan |
| `enter` | Send message, or open the selected thread/task |
| `esc` | Stop the running turn |
| `↑` `↓` | Move the selection (plan tasks, threads) |
| `pgup` `pgdn` | Scroll the transcript |
| `ctrl+p` | Toggle the plan/task sidebar panel |
| `ctrl+r` | Resume a previous thread |
| `ctrl+n` | New thread |
| `ctrl+o` | Toggle the thinking block |
| `ctrl+l` | Clear the transcript |
| `ctrl+c` | Quit |

The plan panel renders the root thread's task board — fed by whole-board
`plan_update` snapshot events — with status glyphs, a progress bar, and the
running delegates below it. Selecting a task row and pressing `enter` opens
that task's delegate thread; plans are refetched automatically when you switch
threads or start a new one.

## Adding a New Agent

1. Create `agents/my_agent.md`:

```markdown
---
name: my_agent
model: opencode/gpt-5.4
context_length: 131072
tools:
  - bash
  - file_read
  - glob
---

# My Agent

You are a specialist in [domain].

![[agents/includes/policy.md]]

## Guidelines

- Be precise and concise
- Verify your work before reporting completion
- Ask clarifying questions when requirements are ambiguous
```

2. Run `reload` from within the framework, or restart. The agent is discovered
   automatically.

3. The root agent can now delegate to it:
   ```
   delegate_task("my_agent", "Analyze the performance bottlenecks in the query pipeline.")
   ```

---

## Testing

```bash
# Unit tests
go test ./internal/... -race -count=1

# Specific package
go test ./internal/markdown/ -v -run TestInclude
go test ./internal/luasbox/ -v -run TestThreadMeta

# Full build
go build -mod=vendor $(go list -mod=vendor ./... | grep -v patches)
```

Or through the Makefile (every target runs with `-mod=vendor`):

```bash
make build   # binaries into bin/
make test    # go test -mod=vendor -race -count=1 ./internal/...
make vet     # go vet -mod=vendor ./cmd/... ./internal/...
```

Lua sandbox tests verify metadata injection, module policy, and script execution
in isolation. Tool tests verify markdown parsing and argument schema generation.
Store tests verify JSONL persistence and compaction.
