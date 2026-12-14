# Thread title generation & agent title updates

Status: accepted
Plan: `3e8f3edb-fa2d-4fab-b1f5-2ddf0fcf9f5f` — "Sidebar thread title generation & agent title updates"

## Problem

The sidebar/tree titles shown to users come from `store.extractTitle`
(`internal/store/store.go:218`): a read-time derivation that collapses the
first non-summary user message onto one line. That is fragile — the "title"
is just the opening line of the prompt, it changes as history is rewritten,
compacted threads degrade to `"(compacted conversation)"`, and the agent has
no way to rename a conversation once it understands what it is about.

## Goals

1. A persistent, explicit title per root thread, stored alongside the
   thread's messages and surviving restarts.
2. Automatic title generation: the first user message of a root thread and
   every compaction kick a small, bounded LLM call that produces a title.
3. An `update_thread_title` tool so the agent can rename the conversation
   when it learns the real topic.
4. Live propagation: the TUI tree re-renders on a `thread_title_update`
   stream event, with the existing 400 ms poll as the loss-recovery path.
5. Graceful degradation: any failure (timeout, canceled generation, missing
   model) leaves `extractTitle` behavior untouched as the fallback.

## Non-goals

- Titles for child/orphan threads as display objects: a title belongs to
  the *root* conversation; children render their root's title.
- A separate "title model" configuration knob. Generation uses the calling
  thread's current agent model.
- Editing titles from the TUI (the tool is the mutation surface for now).

## Storage design

Single source of truth: a sidecar JSON file per root thread,
`threads/<id>.meta.json`:

```json
{"title": "Fix sidebar poll race", "source": "auto", "updated": "2026-02-10T12:00:00Z"}
```

- `title` — the stored title (single line, ≤ 100 chars after trimming).
- `source` — `"auto"` (generated) or `"explicit"` (set via the tool).
  Auto-regeneration may overwrite `auto` titles but **never** an
  `explicit` one. This is the contract that keeps agent renames durable.
- `updated` — RFC3339 timestamp of the last write.

`internal/store` additions:

- `SetThreadTitle(id, title, source string) error` — validates (non-empty,
  single-line, length cap), writes the sidecar atomically
  (temp file + rename), and updates the in-process cache.
- `ThreadTitles() map[string]string` — returns a copy of the in-memory
  title cache. The cache is loaded once at `New()` by globbing
  `threads/*.meta.json` (tiny files; no `.jsonl` reads) and write-through
  on `SetThreadTitle`. The store is the only writer in the process, so the
  cache cannot drift from the files.
- `Info` / `ListThreads` prefer the stored title over `extractTitle`
  (fallback stays for threads that predate the sidecar).

Rationale for the cache: `ListThreads` currently loads full message
histories to derive titles; the TUI's 400 ms poll needs a cheap read, so
`System.ThreadTitles()` delegates to the cache and never touches `.jsonl`.

## Core API

`System.SetThreadTitle(rootID, title, source string) error`
(`internal/core/title.go`):

- Resolves nothing: callers pass a root ID (the tool resolves it through
  `thread_meta.root_thread_id`; triggers pass `s.RootOf(threadID)`).
- Trims, validates, persists via the store, no event emission here —
  emission belongs to the trigger that knows whether a turn is live.
- Gated on `rootID == s.RootOf(rootID)` for auto-triggers: a child
  thread's events must never rewrite the root's title.

## Trigger points

### 1. First user message (auto)

In `runLoop`, inside the `entry == entryNew` block
(`internal/core/loop.go:1335`) — *after* the agent is resolved so
`agent.Model` is known — when:

- `threadID` is a root (`threadID == s.RootOf(threadID)`), and
- no stored title exists for the root (first-ever message).

Then spawn one async generation goroutine (see "Generation call" below).

### 2. End of compaction (auto)

At the end of `compactTurn` (`internal/core/compact_turn.go:33`), invoked
from `runLoop` where `emit` is in scope: kick generation only when the
root's stored title is absent **or** has `source == "auto"`. Compaction can
destroy the message `extractTitle` would use, so an auto title may be
refreshed; an explicit title is never touched.

### 3. `update_thread_title` tool (explicit)

Registered in code from `scanTools` (same pattern as `plan` /
`registerPlanTool`, so it survives tool reloads). Go tool, no Lua:

- Args: `title` (string, required) — "New title for this conversation."
- Reads `args["thread_meta"].(map[string]any)["root_thread_id"]`
  (injected by the dispatch at `loop.go:2314`); errors if absent, so a
  direct registry call without thread context fails loudly.
- Calls `s.SetThreadTitle(root, title)` with `source = "explicit"`.
- Emits `thread_title_update` immediately — the dispatch executes tools
  inside the turn, so the turn's `emit` closure is available exactly the
  same way `emitPlanUpdate`/`emitSidebarUpdate` are called after
  `tool_result` (`loop.go:2371-2383`).

## Generation call (async, bounded)

`internal/core/title.go`:

```go
func (s *System) generateTitle(rootID, model, seed string, emit func(StreamEvent))
```

- **Single-flight per root**: a `map[string]bool` under a mutex; if a
  generation is already in flight for the root, the new trigger is a
  no-op (the in-flight call will produce a fresher title anyway).
- **Bounded**: `context.WithTimeout` 15 s; the request carries
  `max_tokens: 30` (new optional `MaxTokens` field on `chatRequest` in
  `internal/llm/llm.go` — `max_tokens` is currently not settable, and an
  unbounded title request is exactly the kind of runaway this feature
  should not introduce).
- **Prompt**: one user message — "Generate a sidebar title for this
  conversation. Max 6 words, single line, no quotes, output only the
  title." plus the seed (first user message, capped at 2000 chars).
  `reasoningEffort` left empty (server default).
- **Stream**: `s.llm.Client.ChatStream(ctx, model, msgs, nil, rootID, "")`,
  same consumption pattern as `compact_turn.go` — accumulate deltas,
  stop at first error/ctx.Done.
- **Post-processing**: take the first non-empty line, trim, strip
  surrounding quotes, cap at 100 chars. Empty result → abort silently
  (fallback title already renders).
- **Success path**: `s.store.SetThreadTitle(root, title, "auto")` first
  (persistence is authoritative), then best-effort
  `emit(StreamEvent{Type: "thread_title_update", ThreadID: root, Title: title})`.

### Failure & cancellation edge cases

- **Timeout / stream error / empty output**: log via `s.logMsg`, persist
  nothing, emit nothing. The sidebar keeps showing `extractTitle` output.
  The next trigger (compaction, explicit tool) gets another chance.
- **Turn ended before generation completes**: `emit` is safe to call
  out-of-band by construction — `emitBounded`/`sendEvent` are non-blocking
  (F6/F14) and the events channel outlives a single turn. If the event is
  dropped under backpressure or the TUI attaches later, the 400 ms poll
  reads `ThreadTitles()` and repairs the view. Persistence always happens
  before the emit, so no title is ever lost with its event.
- **Generation racing an explicit tool rename**: single-flight only guards
  auto generation; the tool path is synchronous inside its turn. Order is
  write-then-cache in one store call, last writer wins, and `source`
  decides whether a later auto regen may overwrite — an explicit rename
  issued after an auto title always sticks.
- **Orphaned/dotted roots**: `RootOf` + registry handle them like any
  root; titles are keyed by the root ID, and `System.ListThreads` already
  merges registry-confirmed orphans, so their titles surface in the
  sidebar with no extra code.

## Event flow

New `StreamEvent` type: `thread_title_update` with `ThreadID` (always the
root) and `Title`.

Producers:

1. async generation completion (via the turn's captured `emit`, best-effort),
2. `update_thread_title` tool (synchronous, in-turn).

Relay: `forwardChildEvent` (`internal/core/cancel.go:93`) — add
`thread_title_update` to the `plan_update`/`sidebar_update` case so a
child-thread event is re-stamped onto the root (producers already set the
root; the re-stamp keeps the invariant local).

Consumers: the TUI event handler (`cmd/simplgent-tui/main.go:580`) must
pass `thread_title_update` regardless of `ev.ThreadID != m.threadID` —
the tree panel is global, unlike the per-thread chat panel. Handler
applies `m.titles[root] = title` and re-renders.

## TUI integration

- `model.titles map[string]string` — display cache for the tree.
- Refresh paths (mirrors the sidebar pattern exactly):
  - **event**: `thread_title_update` handler above,
  - **poll**: `pollMsg` (`main.go:379`) additionally calls
    `m.refreshTitles()` → `m.titles = m.system.ThreadTitles()` (cheap
    map copy; no `.jsonl` reads). This is the recovery path for dropped
    events, late-attached TUIs, and titles written by another consumer.
- `threadRow` gains `Title string`; `buildThreadRows` takes the titles map
  and sets `Title` from the row's **root** (rows are roots/nested children —
  children inherit their root's title).
- `buildThreadTreeLines` renders: status dot + title (fallback: agent
  name, exactly today's rendering) + faint agent name when a title is
  present + existing faint ID suffix. `cmd/simplgent-tui/threadtree_test.go`
  gains cases: title present, title absent (fallback), child inherits root
  title.

## Edge cases summary

| Case | Behavior |
|---|---|
| Generation times out / errors / empty | silent; `extractTitle` fallback keeps rendering; retried at next trigger |
| Turn ends mid-generation | persist-then-emit; emit best-effort; poll repairs view |
| Explicit rename vs pending auto gen | last write wins; `source` gates later auto overwrite |
| Child thread first message | auto-trigger skipped (not a root) |
| Orphaned dotted root | title keyed by root ID; surfaces via `System.ListThreads` merge |
| Pre-existing threads (no sidecar) | `extractTitle` fallback until first trigger/tool |
| Compaction of an auto-titled thread | title regenerates from post-compaction history |
| Compaction of an explicit-titled thread | title untouched |
| Direct tool call without `thread_meta` | tool errors loudly (no silent no-op) |

## Testing plan

- `internal/store`: sidecar write/read round-trip; `Info`/`ListThreads`
  prefer stored title; cache load at `New()`; validation (empty, multiline,
  over-length).
- `internal/core`: `SetThreadTitle` + tool via registry (thread_meta
  present/absent); single-flight; auto-trigger gating (root only, no
  stored title, `source` rules); `thread_title_update` emission and
  cancel.go relay re-stamp; failure path leaves no sidecar.
- `cmd/simplgent-tui`: `buildThreadRows`/`buildThreadTreeLines` title
  rendering (pure functions, no live TUI — existing threadtree_test.go
  pattern); event handler + poll reconcile apply titles.

## Implementation notes (as built)

Recorded after the full gate went green. Where the build diverged from
the design above, this section is authoritative.

### Where the code lives

- `internal/store/store.go` — sidecar schema, title cache loaded at
  `New()`, `TitleMaxLen = 100` (line 262), `ErrTitleProtected` (line
  267), `SetThreadTitle` (line 278), `ThreadTitles()`.
- `internal/core/title.go` — `titleTimeout` (15 s, line 24),
  `titleSeedMax` (2000 runes, line 28), `titlePrompt` (line 32),
  `System.SetThreadTitle` (line 39), `System.ThreadTitles` (line 46),
  `maybeAutoTitle` (line 56), `generateTitle` (single-flight via
  `titleMu`/`titleInFlight`), `firstTitleLine` (line 145),
  `registerTitleTool` (lines 175–193).
- `internal/core/loop.go` — both trigger sites and the tool's post-call
  re-emit; tool registration at line 387, builtin allowlist entry at
  line 1445.
- `internal/core/cancel.go:93` — relays `thread_title_update` in the
  same case as `plan_update`/`sidebar_update`.
- `cmd/simplgent-tui/main.go` — `model.titles`, `refreshTitles()`
  (line 761, called from the 400 ms poll at line 387), the
  `thread_title_update` handler (line 650) behind the global-tree
  guard exception (line 590); `threadtree.go` renders
  `threadRow.Title`.

### Deltas from the design

1. **`System.autoTitle` opt-in gate** (`loop.go:121`, set by
   `NewSystem` at line 233). Bare `&System{}` literals — the norm in
   unit tests — leave background title generation off. Without the
   gate, the triggers spawned generations against parity-sequenced
   mock LLM handlers (stealing their queued responses) and against a
   nil `s.llm`. Both trigger sites check it first:
   - first message (`loop.go:1432`): `s.autoTitle && entry == entryNew
     && !titleKicked && threadID == s.RootOf(threadID)` — `titleKicked`
     (declared line 1366) reuses the loop's existing once-per-run flag;
   - compaction refresh (`loop.go:2456`): wrapped in `if s.autoTitle`.
   `maybeAutoTitle` itself applies the root/explicit-source gates.
2. **Compaction hook lives in `runLoop`'s compaction case, not inside
   `compactTurn`** — `emit` is in scope there and the turn boundary is
   explicit.
3. **`generateTitle` refuses a nil `s.llm` up front**, and
   `emitTitleUpdate` recover-guards (`title.go:135`): a background
   generation finishing after its event channel closed must never
   panic a goroutine.
4. **Store-side protection**: an auto write over an `explicit` title
   returns `ErrTitleProtected`; the auto path treats that as expected,
   so agent renames always stick.
5. **Tool call re-emits the persisted value** (`loop.go:2409-2411`):
   after a successful `update_thread_title` call the loop re-emits the
   stored root title, so the event carries the canonical post-trim,
   post-cap value rather than the raw argument.
6. **TUI display fallback** is Title → Agent → `"main"` in
   `buildThreadTreeLines`; children inherit their root's title because
   rows are keyed by root.

### Verification

Full gate green: `gofmt -l` clean for first-party code (only
`vendor/` files list, untouched), `go build ./...`, `go vet ./...`,
`go test ./...` — all packages pass. Title coverage:
`internal/store/title_test.go`, `internal/core/title_test.go`,
`internal/core/title_emit_race_test.go`,
`cmd/simplgent-tui/threadtree_test.go`.
