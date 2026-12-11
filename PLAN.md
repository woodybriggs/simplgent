# PLAN: Long-Horizon Task Planning & Execution

> Status: 🚧 In progress. Design approved; Phase 1 backend (steps 1–2: TaskBoard,
> `plan` tool, `plan_update` emission + relay) done. TUI steps 3–6 complete (plan panel: ctrl+p toggle, keyboard nav, live plan_update snapshots, resume/new-thread refetch); docs updated.
> Created: 2026-12-10. Includes backend design + TUI sidebar UX design.

## 1. Core insight: split "execution" from "planning"

Today, execution (threads) and intent (the plan) are the same thing — ephemeral, in-memory, and lost to compaction/eviction. This plan introduces a **durable Plan/Task entity** independent of threads:

- **Threads** = execution vehicles (ephemeral, as today).
- **Plans** = persistent, structured task lists (new), stored in `internal/store`, queryable and mutable by any authorized thread.

This is what makes long horizons survive context compaction, restarts, and thread cleanup: the plan lives in the store, not in conversation history.

## 2. Data model

```
Plan {
  ID, title, owner_thread_id (root), status: active|done|abandoned,
  created_at, updated_at
}
Task {
  ID, plan_id, title, description,
  status: pending|in_progress|blocked|done|failed|cancelled,
  assignee_thread_id?, depends_on: [taskID], attempts, max_retries,
  last_error?, result_summary?, created_at, updated_at
}
```

- Tasks are **flat within a plan** with `depends_on` for ordering (deep nesting deferred).
- A plan is owned by the root thread; delegates get **scoped access** to plans they're assigned to.

### Persistence

- New file per root thread: `<rootThreadID>.tasks.json` alongside the existing `.jsonl`.
- **Write-through snapshot with atomic rename** (temp + `os.Rename`), guarded by a `sync.Mutex` on a new `TaskBoard` struct in `internal/core`.
- Single Go process, so a mutex'd in-memory board + atomic snapshot is simplest and race-free. An append-only event log (history/undo) is a phase-2 upgrade if wanted.

## 3. New tools (markdown + builtin dispatch)

One workhorse tool with an `action` parameter:

| Tool | Args | Who may call | Purpose |
|---|---|---|---|
| `plan` | `action: create\|show\|list\|update\|claim` | root: all; child: show/list/update(own)/claim | Create a plan from a task list, show compact status table, update statuses, atomically claim next ready task |

- `plan show` output is a **compact one-line-per-task table** — injected into context repeatedly, keep it token-cheap.
- `plan claim` is the concurrency primitive: atomic `pending → in_progress + assignee=me` under the mutex, so parallel delegates can't double-grab (same spirit as `stopTask`'s ownership check).

### Permission model (replaces the blanket strip at `loop.go:749`)

- **All threads**: `plan list`, `plan show` (read-only).
- **Child threads**: additionally `plan update` / `plan claim`, validated by walking the `ParentID` ancestor chain to the root — children may only mutate tasks in plans their root owns / tasks assigned to them.
- **Spawning stays root-only in v1.** Nested delegate spawning is phase-3, opt-in per agent with a hard depth cap.

## 4. How first-agent executes through a plan

**Phase 1 (manual orchestration — no runner needed):**
1. Multi-step goal → first-agent calls `plan create` with the task list in one shot.
2. Delegates ready tasks via `delegate_task` (plan/task ref embedded), parallel where independent.
3. On each completion notification (existing mechanism), `plan update` to record status + result summary, then delegate the next ready task.
4. Failures: `attempts`/`max_retries` — re-queue or mark `failed`.

**Phase 2 (optional `plan_run` executor):** a Go-side runner loop driving ready → spawn → await → record → next, with first-agent supervising only at plan boundaries. The long-horizon loop runs *outside* the LLM context entirely — no compaction risk, fewer tokens.

## 5. Delegate-side usage

When first-agent delegates, it passes `plan_id` + task ID. The child can:
- **`plan show`** — see the whole plan and its place in it.
- **`plan claim`** — self-serve from a queue if first-agent delegates a *category* of work.
- **`plan update`** — mark its task done with a `result_summary`, or record `blocked` + reason instead of failing the turn.

Delegates can also **create their own plans** (`plan create`, optionally with `parent_plan_id`) — their own task lists, while cross-plan mutation stays scoped.

## 6. Failure, retry, checkpointing

- **Checkpoint = the plan file.** Every mutation persists, so a crash/restart/compaction loses nothing — `plan show` reconstructs exactly where things stood.
- Retry: `attempts < max_retries` → auto-eligible for re-claim; `last_error` preserved.
- Notification policy: notify on **failure or plan completion only** for long plans (avoid 40 interruptions for a 40-task plan).

## 7. Risks & mitigations

- **Tool/prompt bloat** → one `plan` tool, compact table output (~1 extra tool def).
- **Concurrency races** → single mutex'd TaskBoard, atomic claim transitions, temp+rename writes.
- **Unbounded delegation trees** → spawn stays root-only in v1.
- **Stale plans** → `owner_thread_id` recorded; orphans visible via `plan list`.

---

# TUI Sidebar UX Design: Active Plan

## Core concept: rename, don't stack

Today's sidebar is a *"running delegates"* list — it conflates two concepts. The design unifies them: **the sidebar becomes the plan**, with running delegates demoted to a secondary section.

## Visual layout

```
┌ PLAN ─────────────────────────┐
│ ▸ API redesign          3/7   │  ← header: title + progress (aqua)
│ ───────────────────────────── │    + optional bar when width allows
│ ● design schema          ⟡    │  ● in_progress (spinner if live delegate)
│ ✓ pick storage format         │  ✓ done (green, dimmed title)
│ ✓ spike JSONL append          │  ⏸ claimed (amber) + "@agent"
│ ⏸ write migration        @cod │  ✗ failed / ⊘ blocked (red)
│ ▸ wire TaskBoard tool         │  parent rows: "(n sub)" + expandable
│ ✗ fix race (retry?)           │
│ ⌷ add TUI sidebar      (2 sub)│
│   ✓ add plan model            │
│ ───────────────────────────── │
│ ▸ delegates                   │  ← existing list, demoted below
│ ⠸ coder        a3f21c        │
│ ───────────────────────────── │
│ turns 12   tools 34           │  ← stats, unchanged
└───────────────────────────────┘
```

- **Status glyphs**: `·` pending, `⏸` claimed, `▶` in_progress, `✓` done, `✗` failed, `⊘` blocked — ASCII fallbacks for narrow terminals.
- **Panel title** becomes `PLAN` when a plan exists, falls back to `TASKS` otherwise.
- **Empty states**: "no plan yet — ask the agent to create one"; "all tasks complete" when 7/7.
- **Active plan** = most recent plan owned by the current root thread; `[`/`]` cycles when >1 exists.

## Interaction

| Key | Action |
|---|---|
| `Tab` | cycles chat → sidebar → input (existing slot, rename `focusTasks` → `focusSidebar`) |
| `↑`/`↓` | move over flattened visible rows, **anchored by task ID** (not index) so polls don't shuffle the cursor |
| `Enter` | toggle expand on parent rows; Phase 2: jump to the delegate's transcript |
| `[`/`]` | cycle active plan |
| `Esc` | back to input (existing) |

Narrow terminals (<90 cols) unchanged — plan stays a chat-side concern; inner-width breakpoints drop the progress bar, then `@agent` suffixes.

## Data flow: event-driven + poll reconciliation (hybrid)

Mirrors how approvals already work:

1. **Primary**: new `StreamEvent{Type: "plan_update"}` carrying a **whole-board snapshot** (not deltas — avoids ordering bugs when events drop), emitted from the dispatch switch in `loop.go` after a successful `plan` tool call. Also added to the child-event relay allowlist (`cancel.go`) so a delegate's `plan update` refreshes the root's sidebar.
2. **Fallback**: the existing **400ms poll** calls `m.system.GetPlan(m.threadID)` with an mtime/dirty cache — covers thread resume, child-originated edits, and dropped events (`sendEvent` is non-blocking/lossy by design).

Reuses three existing seams — the poll, the `streamMsg`/`handleEvent` pipeline, and the Tab focus slot — so no architectural rework of `main.go`.

---

# Implementation Steps

## Phase 1 — Backend + TUI (approved scope)

1. **Core: types + read API** — add `internal/core/taskboard.go` (`Plan`/`Task` structs, `(*System).GetPlan(rootThreadID)`, atomic load/save of `threads/<root>.tasks.json`); add `Plan`/`Task` aliases + `GetPlan` wrapper in `simplgent.go`; tests (`taskboard_test.go`: round-trip/atomicity).
2. **Core: event emission** — post-`tool_result` hook in `loop.go` (~line 1407): after successful `plan` tool execution, `emit(StreamEvent{Type:"plan_update", ThreadID: rootID, Result: snapshot})`; update `StreamEvent.Type` comment (~`loop.go:62`); allow `plan_update` in `forwardChildEvent` (`cancel.go:68-74`) re-stamping ThreadID to root; test event emission.
3. **TUI: state model** — replace `taskEntry` (`main.go:239-242`) with flattened `planRow`; add `plan *simplgent.Plan`, `planRows`, ID-anchored `sidebarSelID`, `planIdx`/`planList`, expansion state (`expanded map[string]bool`, default open at depth ≤1); rename `selectedTask`→`sidebarSel`, `focusTasks`→`focusSidebar`.
4. **TUI: data ingestion** — `handleEvent` (`main.go:520`) `case "plan_update"`: unmarshal snapshot → `m.plan`, rebuild rows; rename `refreshTasks`→`refreshSidebar` with mtime-guarded `GetPlan` reconcile called from `pollMsg` (`main.go:362`), `loadThread`/`newThread` (`resume.go`); fetch plan when `m.threadID` first becomes known (`sendMessage`).
5. **TUI: rendering** — rewrite `renderSide` (`main.go:936-976`): plan header (title + `3/7` + optional bar) → task rows (glyph table, `wrapOneLine` truncation, depth×2 indent) → separator → delegates → stats; `PLAN`/`TASKS` title switch; empty states; new palette styles beside `main.go:37-59`; width breakpoints per §narrow above.
6. **TUI: keyboard** — ↑/↓ on selectable rows (ID-anchored, wrap); Enter toggles parent expansion (Phase 2: `switchToThread` on delegate rows); `[`/`]` plan cycling; footer hints `{"↑↓","plan"} {"enter","expand"}`.
7. **Polish & tests** — unit test for `buildPlanRows` (nesting/expansion/ordering) in `cmd/simplgent-tui/plan_test.go`; manual matrix: ≥90-col with plan, <90-col, all-done, no plan, resume, concurrent delegate (verify poll catches child-originated `plan_update`).

**Effort**: Steps 1–2 (core) ≈ 1–2 days; Steps 3–6 (TUI) ≈ 2–3 days; Step 7 ≈ 0.5 day.

## Phase 2 — Execution hardening

- Retry/attempts semantics, failure-only notification policy, `depends_on` ready-set computation.
- Wire result summaries back into plan records automatically on child completion (in `ThreadManager.notify` path).
- `Enter` on delegate-backed row → jump to delegate transcript.

## Phase 3 — Optional power features

- `plan_run` executor loop (LLM-outside-the-loop long horizon).
- Nested delegate spawning, opt-in per agent with depth cap.
- TUI plan panel extras (plan cycling modal, chat-side plan notes when sidebar hidden).

## Phase-1 backend deltas required by the TUI design

1. Whole-board snapshot on every mutation event (not deltas).
2. Atomic `.tasks.json` writes (temp+rename) — concurrent poll reader safety.
3. `rootThreadID` resolvable from a child thread at emit time (for `forwardChildEvent` re-stamping).
4. `plan_update` documented in `StreamEvent.Type` comment and HTTP server event fan-out (verify `server.go` type whitelist during Step 2).

## Codebase facts (ground truth, verified 2026-12-10)

- Task tools dispatch: giant switch in `internal/core/loop.go` (~lines 1011–1260): `do_task` (sync), `delegate_task` (async), `check_task`, `await_task`, `stop_task`, `list_tasks`.
- `loop.go:748-751` hard-strips task tools for non-root threads (`isMainBus`) — delegates currently cannot query/create tasks at all.
- Persistence: `internal/store/store.go` — JSONL per thread, `ChildThreadID(parentID)` → `<parent>.<child>`.
- Ownership precedent: `stopTask` (`thread_manager.go:311`) enforces `ParentID` — model for plan scoping.
- Notifications: `ThreadManager.notify` → parent between turns; child event relay filtered in `cancel.go:68-74` (`tool_call/tool_result/approval_request` allowlist).
- TUI: `cmd/simplgent-tui/main.go` (~1027 lines) — palette `main.go:24-59`, focus enum `main.go:210-216`, model `main.go:261-295`, 400ms `pollMsg` `main.go:362-365`, `refreshTasks` `main.go:583-592`, `calcLayout` `main.go:615-644` (sidebar at width ≥90), `renderSide` `main.go:936-976`, `panel()` `main.go:833-850`, `handleEvent` `main.go:520-581`, key switch `main.go:376-459`, footer hints `main.go:902-909`.
- Tools are markdown-defined (`tools/*.md`); agents declare tools in frontmatter (`agents/first.md`); builtins get special dispatch in `loop.go`.
