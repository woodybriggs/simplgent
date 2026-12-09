# Refactor Plan: internal/core/loop.go

Tracking doc for splitting `internal/core/loop.go` (1,665 lines). Full analysis
(covers, line ranges, risks) was produced 2024-12; line numbers below drift as
work lands — re-verify before each phase.

**Ground rules**
- Package-internal only; no API changes outside `internal/core`.
- Run `make test` (or `go test ./internal/core/...`) after every extraction.
- One phase per PR/commit series; tick items only when the suite is green.

## Phase 1 — Pure moves + dedup (low risk, do first)
- [x] P4: Move `truncate`, `shortID`, `summarizeArgs` (loop.go ~L1638–1665)
      into new `internal/core/util.go`; update consumers in thread_manager.go,
      approval.go, tests.
- [x] P4: Move `forwardUntilDone`, `forwardChildEvent`, `executeCancelable`,
      `storeCanceledToolResult` (loop.go ~L163–226) into new
      `internal/core/cancel.go` (pairs with existing cancel_test.go).
- [ ] P4: Move `checkToolPolicy` (loop.go ~L113–159) into approval.go, next to
      its callee `requestApproval`.
- [ ] P1a (bonus): `gofmt -l` flags loop.go comment alignment at ~L819
      (pre-existing, untouched by moves) — fix in its own commit.
- [ ] P1: Deduplicate the `reload` tool closure — registered twice
      (NewSystem ~L313–326 and scanTools ~L381–393). Extract
      `func (s *System) reloadTool()`.
- [ ] P1: Deduplicate agent-enum injection into task-tool `agent` params
      (~L351–360 vs ~L395–410). Extract `func (s *System) injectAgentEnum(...)`.
      NOTE: the two copies enumerate *different* tool sets today — reconcile
      deliberately, don't silently unify.

## Phase 2 — Compaction consolidation
- [ ] P2: Create `internal/core/compact.go`; move `compactThread`,
      `rebuildMessages`, `maybeAutoCompact`, `classifyTaskComplete` out of
      loop.go so all compaction sits beside `compactTurn`.
- [ ] P2: Extract shared `func (s *System) summarize(...)` (prompt + stream +
      validation) used by both `compactThread` and `compactTurn`.
- [ ] P2: **Bug fix:** give `compactThread` the empty/tool-call output guard
      that `compactTurn` already has (compact_turn.go ~L126–131);
      `compactThread` can currently persist a corrupt summary.
- [ ] P2: Add test — empty summary from ChatStream mock is rejected on the
      auto-compact path (auto_compact_test.go notes ChatStream needs a mock).

## Phase 3 — scanAgents / registerDecisionTool overlap
- [ ] P5: Extract `buildSystemOneQuestions(fm)` shared by scanAgents ~L441–448
      and registerDecisionTool ~L473–476. Keep `task_classifier` assignment in
      scanAgents. Covered by systemone_agent_test.go.

## Phase 4 — Tool dispatch split (highest value; tests FIRST)
- [ ] P0-pre: Add scripted-ChatStream tests driving `HandleMessage` for
      `do_task` and `compact_history` golden paths. The dispatch switch
      (~L1090–1540) currently has zero direct tests.
- [ ] P0: Create `internal/core/tool_dispatch.go` with a `toolDispatcher`
      type; extract the shared 4-block boilerplate (unmarshal → emit
      tool_call → result → emit tool_result → append memory + store) into
      `finishToolCall`.
- [ ] P0: Move cases one at a time, easiest first:
      `stop_task` / `list_tasks` / `reload` → `swap_agent` →
      `check_task` / `await_task` / `delegate_task` / `do_task` →
      `compact_history` (returns replaced message slice) → `default`
      (approval path: checkToolPolicy + executeCancelable).
- [ ] P0: Run full suite after each case; verify cancel semantics preserved
      (`await_task` returns canceled() and leaves task running).

## Phase 5 — runLoop phase splits (after Phase 4)
- [ ] P3: Extract `assembleTools(agent, isMainBus)` (~L864–883); promote the
      hardcoded builtin name list (~L866) to a package const next to `maxSwaps`.
- [ ] P3: Extract `checkContextBudget(...)` (~L887–923) — hard-compact
      fallback + soft hint. Hint strings pinned by hard_compact_test.go.
- [ ] P3: Extract swap handling (~L1570–1592) → `applySwap`. Add a test for
      `maxSwaps` enforcement (currently untested).
- [ ] P3: Extract streaming collect loop (~L947–1020) → `collectStream`.
      Fiddliest (tool-call delta merge by index); do last.

## Done
- [x] Full analysis of loop.go + thread_manager.go, approval.go,
      compact_turn.go, server.go; test-coverage map.
