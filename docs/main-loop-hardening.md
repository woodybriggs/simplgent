# Simplgent Hardening Analysis: Agent-Loop Idle/Stall Audit

| | |
|---|---|
| **Date** | 11 Dec 2026 |
| **Status** | Proposal |

---

## [1] Current State Assessment

### Architecture map

| Component | Location | Role |
|---|---|---|
| **Main agent loop** | `internal/core/loop.go:1005–1857` (`runLoop`) | Single `for {}` driving all iterations for root turns *and* child tasks |
| Root entry | `loop.go:938–956` (`HandleMessageWithContext`) | Spawns `runLoop` goroutine with `context.Background()` (`loop.go:939`), `events` chan cap 64 |
| Child entry | `thread_manager.go:100–148` (`spawn`) | Own cancelable ctx, events cap 256, `eventsActive` gate |
| LLM client | `internal/llm/llm.go:175–241` (`ChatStream`) | HTTP POST over unix socket, SSE scan, **no timeout, no retry** |
| Tool execution | `cancel.go:30–46` (`executeCancelable`) | Goroutine + `select` on `ctx.Done()`; **no panic recovery** |
| Pending-work stores | `loop.go:962–1003` (queued inbox), `thread_manager.go:267–295` (notifications chan, cap 64) | Lossless user inbox; lossy notification channel |
| Compaction | `loop.go:713–791` (`compactThread`), `871–892` (`maybeAutoCompact`), `compact_turn.go` | Summary via LLM with `context.Background()` |

### How the loop decides to stop

All exits are explicit `return`s inside `runLoop`:

1. **Legit idle**: final assistant text, no tool calls, and queued inbox empty → `done` event, `return` (`loop.go:1283–1316`).
2. **Cancellation**: `ctx.Err()` checks at `1067`, `1170`, `1187`, `1341`, `1815` → `canceled()`.
3. **Terminal errors**: store load failure (`1023`), `loadAgent` failure (`1091`), **any `ChatStream` error (`1173–1177`)**, `maxSwaps` exceeded (`1835`).
4. **Mid-turn continuation**: empty completion → nudge (`1268–1280`); queued messages present → `turn_end` + `continue` (`1311–1314`); swap → `continue` (`1855`).

**What's already correct** (worth preserving): tool execution *errors* are fed back to the model as `Error: %v` tool results (`loop.go:1773–1775`), unknown tools and policy denials are model-visible (`1713`, `1755–1757`), compaction failures fall back to raw messages (`1142–1144`, `1817–1818`), and the queued-inbox is drained at both iteration top (`1085`) and at turn end (`1311`). The gaps are elsewhere.

---

## [2] Key Findings

### F1 — LLM request failure is terminal: no retry, turn dies, pending work stranded — **HIGH**

```go
// loop.go:1173-1177
if err != nil {
    s.logMsg("[AGENT] LLM error: %v", err)
    emit(StreamEvent{Type: "error", Error: err.Error()})
    return "", err
}
```

`ChatStream` returns errors for connection failure (`llm.go:199–202`) and *any* non-200 (`llm.go:204–208`) — including 429 rate limits, 5xx, and context-length 400s. There is **no retry logic anywhere** in `llm.go` or `loop.go`.

**Idle scenario**: transient 429/network blip mid-turn → loop exits. Messages queued during the turn stay in `s.queued` (`loop.go:972`) with **no loop running to drain them**. The TUI's `error` handler (`cmd/simplgent-tui/main.go:613–615`) only does `endTurn()` — unlike `done` (`main.go:639–648`) and `canceled` (`main.go:467–469`), it never calls `DrainQueued`. The HTTP server (`server.go:54–81`) never drains the inbox after the loop closes at all. Background notifications also sit undelivered. The user must type a new message to restart anything — and the queued messages are only folded in when *that* loop starts.

### F2 — No HTTP timeout + root `context.Background()` → permanent stall — **HIGH**

```go
// llm.go:123-129 — no Timeout set
client: &http.Client{ Transport: &http.Transport{ DialContext: ... } }
// loop.go:939
return s.HandleMessageWithContext(context.Background(), userMessage, threadID)
```

The request is bound to ctx (`llm.go:190`), but the root turn's ctx is `context.Background()` — never canceled, no deadline. If simpllm accepts the connection but never responds (hung upstream, half-open socket), `c.client.Do` **blocks forever** at `loop.go:1169` with queued messages, notifications, and pending tool results all waiting. No watchdog exists at any layer. Child tasks have cancelable ctx, but only user action frees them.

**Related — premature-idle variant**: the SSE scanner ignores errors (`llm.go:218–237`). If the stream dies mid-response (network drop, >1MB line hitting the scanner buffer at `llm.go:216`), the channel just closes; `runLoop` treats whatever partial content arrived as a **final answer** (`loop.go:1283`) and goes idle, silently discarding the rest of the response and any tool calls that were streaming in. Truncated tool-call JSON then hits `json.Unmarshal` whose error is ignored (`loop.go:1738`) → tool executes with `nil` args.

### F3 — Zero panic recovery in the entire codebase → process crash — **HIGH**

A `grep` for `recover()` across `internal/` and `cmd/` (non-test) returns **nothing**. Consequences:

- `executeCancelable` (`cancel.go:36–39`) runs `exec(args)` in a bare goroutine. A panicking tool (bash, lua sandbox, file tool) **crashes the whole process** — every thread, every pending turn goes idle at once.
- A panic inside `runLoop` itself (e.g., the `messages[len(messages)-1]` indexing at `loop.go:1828`, reachable if `messages` is empty after a compaction edge case) likewise kills the process before `defer close(events)` helps anyone — an unrecovered panic terminates the program.

### F4 — Background notifications: dropped when full, stolen by child loops, erased by compaction — **MEDIUM-HIGH**

Three distinct defects on the same event path:

1. **Lossy**: `notify` drops silently when the 64-slot channel is full (`thread_manager.go:277–281`).
2. **Misrouted**: the drain at `loop.go:1072` (`s.threads.DrainNotifications()`) is *global* and has **no `isMainBus` guard** — unlike `injectQueued` (`loop.go:1085`). A child task's loop drains notifications intended for the root and injects them into the *child's* conversation (`loop.go:1079`); the root never sees them.
3. **Erased before the model sees them**: notifications are appended to the in-memory `messages` only (not persisted, `loop.go:1079`). The hard-compaction check runs *later in the same iteration* (`loop.go:1137–1141`) and replaces `messages` with the store-loaded copy — the code comment (`loop.go:1133–1135`) explicitly calls this "acceptable". It is not: a task-completion notification is dropped **before the model is ever asked about it**, and the loop then proceeds as if nothing happened.

### F5 — No wakeup mechanism; idle loop + arriving event = event waits for next user message — **MEDIUM**

Nothing restarts `runLoop` when:

- a background task completes while the root is idle (notification sits in the channel until the next turn's top-of-loop drain),
- a message is queued after an `error` exit (F1) via the HTTP API (server never re-drains),
- an approval is resolved after the waiting turn was abandoned.

The TUI patches over the `done` case with a client-side re-send (`main.go:639–645`) — but that's a **UI-layer workaround for a core-layer invariant violation**: the loop exited while the inbox was non-empty. The server has no equivalent patch at all.

### F6 — Blocking `emit` is a latent deadlock for any consumer that stops reading — **MEDIUM**

```go
// loop.go:1015-1017 — eventsActive == nil (root turns)
if eventsActive == nil {
    events <- event   // blocking, cap 64
```

The comment (`loop.go:1011–1014`) asserts all `HandleMessage` callers drain until close. Current callers do (`server.go:59/76`, TUI, CLI), but any future caller that abandons the channel mid-turn deadlocks `runLoop` permanently — with pending work inside it. This is an unenforced contract, not an invariant.

### F7 — Empty-completion nudge loop has no budget — **MEDIUM**

```go
// loop.go:1264-1280 — "there is no retry budget and no failure path"
emptyNudges++
... continue
```

If the upstream persistently returns empty responses (misconfigured model), the loop spins **forever**: never idle (violating nothing), but the turn never ends — queued messages and notifications are starved indefinitely, with no watchdog. A livelock in the opposite direction of the idle bug.

### F8 — All terminal-exit paths bypass the pending-work check — **MEDIUM** (aggravates F1/F2)

Exits at `loop.go:1025, 1093, 1176, 1837` and every `canceled()` path skip the `injectQueued` gate at `1311`. Each strands whatever accumulated in `s.queued` / the notification channel. Only `done` and `canceled` are compensated by the TUI; `error` is not, and the server compensates never.

### F9 — `loadAgent` failure is terminal instead of model-visible — **LOW-MEDIUM**

`loop.go:1091–1094`: an unknown agent (file deleted/renamed mid-turn, or a swap to a nonexistent target — the swap sets `currentAgentName` at `1853` and only fails on the *next* iteration) kills the turn. Should be fed back to the model with a fallback to the default agent.

### F10 — `maxSwaps` exceeded is terminal — **LOW**

`loop.go:1835–1838` returns an error instead of falling back to the default agent with a model-visible note — again stranding queued work (F8).

### F11 — Compaction summarizer ignores turn cancellation and has no timeout — **MEDIUM**

`compactThread` calls `ChatStream(context.Background(), ...)` (`loop.go:759`) and then ranges the channel with no deadline (`loop.go:764–768`). A hung summarizer blocks the turn; a user cancel during compaction is ignored (the hard-compaction call site checks `ctx` only *after* `compactThread` returns, `loop.go:1815`).

### F12 — Approval wait has no expiry — **LOW-MEDIUM**

`requestApproval` parks the turn on `<-p.decided` vs `<-ctx.Done()` (`approval.go:119–133`) with no timeout. Legitimate waiting for the user — but the HTTP server is poll-based (`server.go:91–93`: "clients … must poll"); a client that disconnects and never polls leaves a tool call pending **forever**. There is no expiry or abandonment detection.

### F13 — Latent panic: `Spawn` (root) slices empty `parentID` — **LOW**

`thread_manager.go:124`: `parentID[:8]` panics when `parentID == ""`. `Spawn` (`thread_manager.go:88–91`) currently has no non-test callers, so it's dead code — but it's a loaded footgun.

### F14 — `managed.Wait()` has no timeout — **LOW** (bounded by F2 fix)

`thread_manager.go:46–49` blocks on `<-mt.done` unconditionally. In `do_task`/`await_task` it's preceded by `forwardUntilDone` which honors `ctx` (`cancel.go:11–25`), so user cancel always frees it — the unbounded case only materializes if F2's hang occurs.

---

## [3] Strategic Improvement Plan (prioritized)

### P0 — Make the loop structurally incapable of idling with pending work

**1. Single exit gate (the loop invariant).**
Refactor `runLoop` so no `return` site exits directly: collect bodies into a typed `exit` value (`exitDone{content}`, `exitErr{err}`, `exitCanceled`) and funnel through one gate before `close(events)`:

```go
// pseudo-code for the gate at the bottom of runLoop
for {
    switch ex := runIteration(...); ex.kind {
    case exContinue: continue
    case exExit:
        if q := s.DrainQueued(threadID); q != "" { // pending user work
            inject into messages; emit turn_end; continue
        }
        if n := s.threads.DrainNotificationsFor(rootID); len(n) > 0 { continue }
        if ex.kind == exErr && retryable(ex.err) { backoff; continue }
        return gate...
    }
}
```

This moves the TUI's `done`-requeue workaround (`main.go:639–645`) — which is currently the *only* thing preventing idle-with-queued-work — into the core where every caller benefits. Enforce with an assertion: `assertNoPendingWork(threadID)` logs/increments a counter if it ever finds pending work at a non-error exit.

**2. Error classification + bounded retry in `ChatStream`.**
In `llm.go`: classify at the two error sites (`llm.go:199–208`) — *retryable*: connection errors, 408/429/5xx (honor `Retry-After`); *recoverable-with-action*: 400 containing context-length → signal `runLoop` to force compaction and retry once; *terminal*: 401/403/unknown model. Retry with capped exponential backoff + jitter (e.g., 3 attempts). Terminal errors still pass through the P0-1 exit gate.

**3. Timeouts everywhere the loop can park.**

- Set `http.Client{Timeout}` *and* a first-byte/idle-between-chunks deadline: wrap `ctx` per request (`context.WithTimeout(ctx, 60s)` for connect/first byte, reset on each chunk — a `ResettingDeadline` helper on the conn, or simply a per-chunk watchdog goroutine).
- `compactThread` (`loop.go:759`): accept and use the turn's ctx (derived with a compaction-specific timeout), not `context.Background()`.
- `emit` contract (`loop.go:1015–1017`): either document + enforce by making terminal events (`done`/`error`/`canceled`) blocking-with-timeout and progress events best-effort, or wrap consumers in a drain-to-sink helper so abandonment is impossible.

**4. Panic recovery at three layers.**

- In `executeCancelable`'s goroutine (`cancel.go:36`): `recover()` → return `(result:"Tool panicked: %v", err, ok=true)` so the **model sees the failure** and can adapt — this is the single highest-leverage fix for tool robustness.
- Top of `runLoop`: recover → emit `error` event → run the exit gate (so queued work survives).
- Top of `spawn`'s goroutine (`thread_manager.go:126`): recover → record `ThreadResult{Error: panicked}` → `close(mt.done)` path still runs → parent's `do_task` gets an error **tool result** instead of a dead process.

**5. Don't accept truncated streams as final answers.**
In `llm.go`'s scanner goroutine: check `scanner.Err()` after the loop and set a `sawDone` flag on `[DONE]`; expose truncation on the channel (e.g., a sentinel chunk or a separate `errc`). In `runLoop`, a truncated stream is treated exactly like an empty completion (retryable, F7's budget applies) — never like a final answer.

### P1 — Wakeups, event durability, consumer compensation

**6. Keyed notifications + `isMainBus` guard.**
Change `DrainNotifications()` to `DrainNotificationsFor(parentID)` (`thread_manager.go:285`), and only call it when `isMainBus` in `runLoop` — fixes the child-stealing bug (F4.2). Make `notify` bounded-but-durable: on channel-full, fall back to appending a stored `user` message on the parent thread (mirroring `injectQueued`'s lossless pattern, `loop.go:991–1003`) instead of dropping (F4.1).

**7. Persist notifications before compaction can erase them.**
At `loop.go:1079`, persist the notification to the store exactly like `injectQueued` does — then hard compaction (`loop.go:1137`) and `compact_history` (`loop.go:1660`) naturally preserve it (F4.3).

**8. Wakeup channel.**
Add `wakeup chan struct{}` (buffer 1) to `System`; signal it from `QueueMessage` (`loop.go:962`) and `ThreadManager.notify`. While the loop is *inside* a turn, the top-of-iteration drains already suffice; the signal matters for the supervisor: after the exit gate closes a turn, a supervisor goroutine (or the TUI/server, but preferably core) checks pending work on wakeup and re-enters `HandleMessage` with a synthetic message. This gives external events a real re-trigger path (F5).

**9. Compensate the consumers.**

- TUI `case "error"` (`main.go:613`): mirror the `done` handler — `DrainQueued` + re-send.
- Server `handleChat` (`server.go:76–81`): after the events channel closes, check `DrainQueued` and loop the run (or return `"pending_queued": true` so the client can re-POST). Today the HTTP API strands queued messages indefinitely after any non-`done` exit.

**10. Approval expiry.**
Add a TTL to `pendingApproval` (`approval.go:112`) with a timer that auto-denies (or re-prompts) when no resolver has polled within N minutes, so an orphaned client can't park a turn forever (F12).

### P2 — Watchdogs, budgets, telemetry, tests

**11. Watchdogs.**

- *No-progress watchdog*: a per-turn timer reset on every emitted event/chunk; if it fires (e.g., 5 min without progress during a turn), synthesize an error through the exit gate instead of parking forever (covers F2's residual cases).
- *Exit-gate telemetry*: on every non-`done` exit, log `turn_exit{reason=..., queued=N, notifs=M, running_children=K}`; increment a counter whenever `queued > 0 || notifs > 0` at exit — this is the direct "idle-when-busy" regression metric.

**12. Budgets.**
Empty-completion nudges (F7): cap at ~3, then terminal error through the gate. `maxSwaps` (F10) and `loadAgent` failure (F9): instead of returning, append a model-visible `user`/`tool` message ("swap target unknown; staying on X") and continue with the default agent.

**13. Tests to prove the invariant** (new file e.g. `internal/core/loop_invariant_test.go`, using a fake `llm.Client`):

- **Queued + error**: queue a message, force `ChatStream` to return a retryable error → assert the loop either retries or exits only *after* the queued message is consumed/re-dispatched.
- **Tool panic**: tool that panics → assert the process survives and the model receives a `Tool panicked` tool result.
- **Notification during LLM call**: notification arrives mid-stream → assert it's delivered in the next iteration and survives a subsequent forced hard-compaction (regression for F4.3).
- **Child cannot steal root notifications**: spawn a child, notify root → assert only the root's loop injects it.
- **Truncated stream**: close the fake stream without `[DONE]` after partial content → assert the loop does *not* treat it as a final answer.
- **Exit-gate property test**: random interleavings of queue/notify/error/cancel → assert `assertNoPendingWork` never fires on a `done` exit.

### Suggested sequencing

| Phase | Items | Effort | Risk reduced |
|---|---|---|---|
| **Week 1** | P0-1 exit gate, P0-2 retry classification, P0-4 panic recovery | Small (localized refactors) | F1, F3, F8 — the two highest-severity classes |
| **Week 2** | P0-3 timeouts, P0-5 stream integrity, P1-7 notification persistence, P1-9 consumer compensation | Medium | F2, F4, F11 |
| **Week 3** | P1-6 keyed notifications, P1-8 wakeup, P1-10 approval TTL, P2 budgets | Medium | F5, F7, F12 |
| **Ongoing** | P2-11 telemetry + P2-13 invariant test suite in CI | Small | Regression coverage for the whole goal |

The core insight: today's design *relies on consumers* (the TUI's `done` re-queue) to uphold the "never idle with pending work" invariant, while the core itself has five terminal exits that violate it, one event path that silently drops work, and no timeout or recovery layer anywhere above the HTTP client. Moving the invariant into a single exit gate inside `runLoop`, backed by error classification and panic recovery, closes the majority of the audit surface with three localized refactors.

---

## [4] Design — Unified Event System (EventLog + Envelope + Wake + Cross-Thread Routing)

| | |
|---|---|
| **Date** | 11 Dec 2026 |
| **Status** | Design settled — ready for implementation (plan tasks 496fab94…4151d4af) |
| **Supersedes** | Scattered behavior in `loop.go:962–1003` (inbox), `thread_manager.go:66–295` (notifications), `loop.go:42–53 + 1296–1303` (ThreadBus) |

### 4.0 Problem restated

Three independent mechanisms carry "pending work into a thread's loop", each with its own loss policy, keying, and drain API:

| Mechanism | Location | Keying | Loss policy | Drain |
|---|---|---|---|---|
| User inbox | `System.queued` (`loop.go:89–90`), `QueueMessage`/`DrainQueued`/`injectQueued` (`loop.go:962–1003`) | `rootThreadID` (`util.go:42`) | **Lossless** FIFO `[]string` | drain-all + clear, `"\n"`-join |
| Notifications | `ThreadManager.notifications` (`thread_manager.go:69,77`), `notify`/`DrainNotifications` (`:267–295`) | **None** — global unkeyed chan cap 64 | **Lossy** — drop when full | drain-all + clear |
| ThreadBus | `loop.go:42–53`; ToParent send `:1296–1303`; ToChild read `:1247` | per-child pair of chans cap 16 | **Lossy** — non-blocking send with `default:` drop | n/a (single message) |

Defects this design eliminates (from §[2]): F4.1 (notification drop), F4.2 (child loop steals root's notifications — drain at `loop.go:1072` is global), F5 (no wake: events wait for the next user message), the `done`-requeue TUI patch (`main.go:639–648`) as a core-invariant workaround, and two dead channel directions on the bus.

### 4.1 Settled decision — stream-event scope: **OUT of the unified log**

**`StreamEvent` stays exactly where it is.** The unified `EventLog` is the *input / pending-work plane* (what the loop must consume); `StreamEvent` remains the *output plane* (what a running turn streams to its single consumer).

Rationale — these are not the same abstraction:

- **Lifetime:** log events are *thread*-scoped and durable until drained; stream events are *turn*-scoped and die with `close(events)` (`loop.go:951`).
- **Consumer contract:** the stream is 1:1 and close-delimited (`server.go` ranges to close; TUI `streamMsg`). Folding it into a shared log would break close-on-drain, the `eventsActive` gate (`loop.go:1007–1020`), and the child relay allowlist (`cancel.go:66–79`, `forwardChildEvent`).
- **Loss semantics:** progress events (`text`, `tool_call`) are deliberately best-effort (`sendEvent` drops when full); pending work must be lossless. Mixing them forces one policy onto the other.
- **F6:** the blocking root `emit` (`loop.go:1015–1017`) has an unenforced "caller drains to close" contract; a durable log removes that hazard for *input* without touching output.

Cross-plane interaction is limited to one rule: **the log never contains stream events, and the stream never carries inbox/notification/cross-thread payload.**

### 4.2 The Event envelope

```go
// internal/core/event.go (new file)
type EventKind string

const (
    EventUserMessage  EventKind = "user_message"   // replaces s.queued entries
    EventNotification EventKind = "notification"   // replaces Notification chan entries
    EventCrossThread  EventKind = "cross_thread"   // replaces ThreadBus ThreadMessage
)

// Event is the unified envelope stored in a per-thread EventLog.
type Event struct {
    Kind EventKind
    From    string    // origin thread ID ("" for local user input / system)
    Seq     uint64    // assigned under the log lock; defines FIFO per log
    Time    time.Time // enqueue time (telemetry/ordering tie-break only)

    // Kind-tagged payloads — at most one is set:
    Text     string        // EventUserMessage: raw user text (may contain "\n")
    Notif    *Notification // EventNotification: reuse {ThreadID, Agent, Message}
    Cross    *CrossMessage // EventCrossThread: reuse {From, Type, Content} (see 4.6)
}
```

Implementation note: a closed three-payload struct is preferred over `any` (no type assertions at drain sites, trivially JSON-serializable for future persistence). `ThreadMessage` (`loop.go:36–40`) is **deleted**; its `{From, Type, Content}` shape lives on as `CrossMessage` (fields `Type` = `"done" | "context" | "text"` — kept string-typed for wire compatibility).

### 4.3 EventLog — storage, loss policy, drain, join

```go
type EventLog struct {
    mu     sync.Mutex
    key    string        // the exact thread ID this log is keyed by
    events []Event       // append-only slice; FIFO = append order (Seq)
    wake   chan struct{} // cap 1, coalescing — see 4.5
    // turn-state lives here too (see 4.5): turnActive, activeStream
}

func (l *EventLog) Append(ev Event)      // under lock: assign Seq, append, signal wake (non-blocking)
func (l *EventLog) Drain() []Event       // under lock: take-all + clear; returns nil when empty
func (l *EventLog) DrainByKind(k EventKind) []Event // filter+take; leaves other kinds in place
func (l *EventLog) Pending() int         // len under lock — for exit-gate / supervisor checks
```

**Loss policy — lossless FIFO, unbounded.** All three kinds are appended without any cap and without any `select/default` drop. This deletes `notify`'s drop-on-full (`thread_manager.go:277–281`) and the bus's `default:` drops. Unboundedness is acceptable at this scale (events are small, per-thread, and drained every iteration); add a *telemetry* watermark (log a warning at, say, 10k pending) but **never drop** — the inbox test `TestQueueMessageLosslessUnderConcurrency` (`inbox_test.go:63–76`) pins losslessness and the same guarantee now extends to notifications and cross-thread messages.

**Drain-all-and-clear.** `Drain()` atomically removes *every* pending event and returns them in `Seq` order (cross-kind FIFO preserved), clearing the log — the same drain-all+clear shape as today's `DrainQueued`/`DrainNotifications`, but returning `[]Event` instead of pre-joined text. A drain is atomic under the lock, so concurrent producers are never partially observed (no torn drains).

**Join-on-drain — settled: join at the injection seam, never in the log.** The log returns structured events; *consumers* join per kind when injecting into the conversation:

- **User messages:** all `EventUserMessage` from one drain are `strings.Join(msgs, "\n")`-ed into a *single* `role:"user"` message (exactly `injectQueued`'s behavior today, `loop.go:991–1003`). This preserves `TestDrainQueuedJoinsFIFOAndClears` (`"first\nsecond"`).
- **Notifications:** formatted into one `[Notification] …` block per drain (mirrors the multi-notification builder at `loop.go:1073–1077`).
- **Cross-thread:** formatted per handler (e.g. `[Task …] completed: …`).

**Compatibility wrapper (keeps `inbox_test.go` green unchanged):**

```go
// DrainQueued remains: normalize → drain user-message events → join → clear.
func (s *System) DrainQueued(threadID string) string {
    evs := s.eventLog(rootThreadID(threadID)).DrainByKind(EventUserMessage)
    // join Text fields with "\n"; "" when none — byte-identical to today.
}
```

`QueueMessage` (`loop.go:962`) becomes `Append(Event{Kind: EventUserMessage, Text: text})` on `log[rootThreadID(threadID)]` — blank-skip (`TrimSpace`) stays in `QueueMessage`. `injectQueued` becomes: drain own log, fold kinds per the join rules above, persist via `store.Append` exactly as today (`loop.go:997–1001`).

### 4.4 Keying and cross-thread routing (ThreadManager registry)

**Two keying rules — settled:**

1. **Inbox & notification paths normalize to root** via `rootThreadID` (`util.go:42`, prefix before first `.`): `QueueMessage`, `DrainQueued`, `injectQueued`, and `notify`'s target (`rootThreadID(parentID)`). This preserves the pinned semantics of `TestQueueMessageNormalizesToRoot` and makes "a view scoped to a child and the root's loop share one inbox".
2. **Each loop drains its own exact-key log.** A child loop drains `log[childID]`, the root loop drains `log[rootID]`. Because user messages and notifications are *written* only to root-keyed logs, **keying alone fixes F4.2** — a child can no longer swallow the root's notifications, because they are never in the child's log. The `isMainBus` guard at `loop.go:1085` becomes redundant (retained initially as belt-and-braces, removed once tests prove keying).

**Registry:** `ThreadManager` owns `logs map[string]*EventLog` (exact thread-ID keys), guarded by the existing `tm.mu`:

```go
// get-or-create; used by spawn, HandleMessageWithContext, and Send
func (tm *ThreadManager) logFor(threadID string) *EventLog

// cross-thread send — the replacement for ThreadBus:
// returns false when the target is not registered (closed / never existed).
func (tm *ThreadManager) Send(toThreadID string, ev Event) bool {
    // RLock → lookup exact toThreadID → Append under the log's own lock.
    // Unregister-on-close means a send to a dead thread fails loudly
    // (caller logs a warning) — no silent loss for explicit sends.
}
```

- **Normalization inside `Send`: none** — callers address a specific thread. Producers that mean "the owning conversation" normalize *before* calling (`notify` → `rootThreadID(parentID)`; bus-`done` replacement → `rootThreadID(parentID)`).
- **Lazy creation:** logs are created on first use; a `Send` to a registered-but-never-started thread parks the event losslessly until that thread's loop starts.
- **Unregister-on-close:** the spawn goroutine (`thread_manager.go:126–145`) deletes `tm.threads[id]`'s log entry when the managed thread finishes *and* it is a child log (child logs are exact-key, root-scoped logs are **not** removed on turn end — the root conversation outlives turns). A `Send` racing an unregister appends to an orphaned log that is simply garbage-collected — harmless, and documented.
- **Root-log lifecycle:** root logs are process-lifetime (roots are not in `tm.threads`; they are created by `HandleMessageWithContext`). Bounded by the number of distinct root threads. If the store ever gains thread deletion, hook `unregister(rootID)` there — *open question, see 4.8*.

**Ownership:** the log for a thread is owned by that thread's loop for *draining*; ownership for *writing* is shared (any producer via `QueueMessage`/`notify`/`Send`). The mutex is the single coordination point.

### 4.5 Wake signal & single-flight turn state

**Mechanism — settled: cap-1 channel, not a cond var.**

```go
// inside EventLog: wake chan struct{} (cap 1)
func (l *EventLog) signal() {          // called after every Append, under/after lock
    select { case l.wake <- struct{}{}: default: }  // coalescing: N appends → 1 pending token
}
```

Why a channel: it composes with `select` alongside `ctx.Done()` (a cond var cannot be selected on and forces wake-all with predicate re-checks); cap-1 + non-blocking send gives **single-flight coalescing** for free (any number of appends while a token is pending produce no growth and no goroutine pile-up); no spurious wakeups — a token exists iff an append happened since the last consume.

**Turn state machine (per root log, under the log lock):**

```go
turnActive bool                  // exactly one runLoop per root, ever
activeStream chan StreamEvent    // the live turn's events chan (nil when idle)
```

Every entry into a turn goes through one protocol:

```go
beginTurn(root) (stream chan StreamEvent, won bool):
    lock; if turnActive { return activeStream, false }
    turnActive = true; create/reuse stream; unlock; spawn runLoop wrapper; return stream, true

finishTurn(root):                 // runLoop has returned
    lock
    if log.Pending() > 0 {        // exit gate: work arrived during the turn
        unlock; emit turn_end; re-enter runLoop (entry = continue)   // same stream
    }
    turnActive = false; activeStream = nil; unlock; close(stream)
```

- **`HandleMessageWithContext` single-flight (settled):** it calls `beginTurn`. On **win**, it spawns the wrapper as today (`loop.go:950–953`). On **lose** (a turn is already running — e.g. wake-supervisor fired at the same instant, or a concurrent server POST), it appends its user message to the log (already lossless) and **returns the *active* stream** — the caller joins the in-flight turn, and its message is consumed by the exit gate before that stream closes. This preserves the "one consumer per root" assumption that already underlies the TUI's queue-while-streaming path (`main.go:455–457`) and closes the double-`HandleMessage` race on `store.Append` that the comment at `loop.go:1306–1308` warns about.
- **Mid-turn:** no wake needed for correctness — every loop iteration already drains at the top (`loop.go:1072/1085` → now a single own-log drain). Wake matters at the *boundaries*.

**Who waits on `wake` — two waiters, one mechanism:**

1. **The turn wrapper (in-turn boundary):** after `runLoop` returns, before `finishTurn` closes the stream, the wrapper drains-checks `Pending()` (the `finishTurn` gate above). Appends that landed during the final check are inside the lock's critical section — no lost wakeup, because `Append` and `finishTurn` serialize on the same mutex: either the append is visible to `Pending()`, or it happens after `turnActive=false` and the token is still buffered in `wake`.
2. **The idle supervisor (post-exit boundary — fixes F5):** one long-lived goroutine per *root* log, parked on `<-l.wake` (vs. a shutdown/ unregister channel). On token: lock → if `!turnActive && Pending() > 0` → `beginTurn` → spawn a **continuation turn** (`runLoop` entry kind `continue`: *no* synthetic user message, *no* `store.Append` of a user message — the top-of-loop drain folds the events in exactly like `injectQueued` does today). If `turnActive`, the token is a no-op — the active turn's exit gate owns the work. Supervisor exits when the root log is unregistered or the System shuts down.

This is the "loop re-enters on queued work without user input" requirement: a notification arriving while the root is idle spins up a continuation turn within milliseconds, with no TUI patch and no user keystroke.

**Continuation-turn output:** its fresh `events` chan has no attached consumer. It is owned and drained by the supervisor (discarded except for logging terminal `done`/`error`). **Observing** continuation output in the TUI is a consumer-side concern (poll/attach — see 4.8 open question); the core guarantee is that the work is *processed and persisted*, not that a stream is served.

**Error-exit re-dispatch:** when `runLoop` returns an error and `Pending() > 0`, the wrapper re-enters via `finishTurn`'s gate as well — but **bounded**: at most 3 consecutive error re-entries with backoff, then the stream closes with events left in the log (picked up by the supervisor on its next wake, or the next user message). Without the bound, a persistently failing LLM (F1's 429 loop) would spin forever — this preserves the hardening doc's retry-budget intent.

### 4.6 ThreadBus retirement — settled: **replace and delete**

| Direction | Evidence | Fate |
|---|---|---|
| `ToChild` (`loop.go:44`, read `:1247`) | Reader exists, **zero producers anywhere** (only assignment is the read-side `busIn` setup at `:1164–1167`) | **Delete.** Nothing to migrate. |
| `ToParent` (`loop.go:45`, written `:1296–1303`) | Producer exists, **zero readers** (the `default:` branch comment admits "nobody reading"); content duplicated by `tm.notify` → `ThreadResult` (`thread_manager.go:137–143`), which `do_task`/`Wait()` consume | **Delete the send.** The capability ("parent learns child outcome") already lives on the notification path and is preserved there. |

**Approach — replace, don't keep alongside:**

1. Delete `ThreadBus`, `NewThreadBus`, `ThreadMessage`, the `bus *ThreadBus` parameter of `runLoop` (`loop.go:1005`), `ManagedThread.Bus` (`thread_manager.go:32`), the bus creation (`:117`), the `busIn` select case (`loop.go:1247–1249`), and the ToParent send (`:1293–1304`).
2. `bus == nil` / `isMainBus` (`loop.go:1065`) — which today doubles as "am I the root loop?" — is replaced by the keying rule (4.4): each loop drains its own log; root-only behavior (tool-def filtering at `:1105`, task tools) keys off an explicit `isRoot := rootThreadID(threadID) == threadID` instead of bus presence, so the flag stops being overloaded.
3. `tm.notify` (`thread_manager.go:267`) becomes `tm.Send(rootThreadID(parentID), Event{Kind: EventNotification, Notif: &n})` — **lossless, keyed, wake-signalling**. Its "root threads have no parent" early-return stays (roots have no one to notify).
4. The general `Send(toThreadID, Event)` API is the *substitution* for the bus's intended purpose (direct parent↔child messaging). v1 has no legacy traffic to move onto it — both directions were dead — so it launches clean; `EventCrossThread` with `Type: "done"` is the documented pattern for future direct messaging.

Keeping the bus "alongside" is rejected: two messaging paths with different loss policies is exactly the fragmentation this unification removes, and both bus directions are provably dead code today.

### 4.7 Migration mapping (implementation checklist)

| Old | New | Notes |
|---|---|---|
| `System.queued` + `queuedMu` (`loop.go:89–90`) | root `EventLog.events`, kind `EventUserMessage` | delete `queued`/`queuedMu` fields |
| `QueueMessage` (`:962`) | `logFor(rootThreadID(id)).Append(...)` | keep blank-skip; test `:54` |
| `DrainQueued` (`:979`) | compat wrapper: `DrainByKind(EventUserMessage)` + `"\n"` join | tests `:15,28,41` pass unchanged |
| `injectQueued` (`:991`) | drain own log, join per kind, persist | test `:99,144` |
| `ThreadManager.notifications` chan (`:69,77`) | root `EventLog`, kind `EventNotification` | delete field + `NewThreadManager` init |
| `notify` (`:267`) | `Send(rootThreadID(parentID), …)` | fixes F4.1 (no drop) |
| `DrainNotifications` (`:285`) + call at `loop.go:1072` | own-log `Drain()` in top-of-loop | fixes F4.2 by keying; delete API |
| Notification inject (`loop.go:1073–1080`) | fold `EventNotification`s into one block + `store.Append` | fixes F4.3 (persists before compaction) |
| ThreadBus (all of 4.6) | `Send` + `EventCrossThread` | tests: `thread_manager_test.go` updated |
| TUI `done` requeue (`main.go:639–648`) | core exit gate + wake supervisor | consumer keeps only a defensive fallback |
| TUI `DrainQueued` on send (`main.go:~467`) | unchanged (wrapper) | |
| Server `handleChat` (`server.go:47–81`) | after stream close: if `Pending()>0` → re-`beginTurn` or return `pending_queued:true` | closes F1's server stranding |
| `isMainBus` (`loop.go:1065,1085,1105,1311`) | `isRoot := rootThreadID(threadID) == threadID` + own-log drain | un-flags the overloaded bus check |

### 4.8 Risks & open questions deliberately left to implementation

1. **Continuation-turn observability (consumer UX).** Core guarantees processing + persistence; *how* the TUI attaches to a supervisor-initiated turn's output (poll-based `loadThread`, or `Attach(root) -> chan StreamEvent` via `activeStream`) is unspecified. TUI's 400ms poll makes the poll-based answer viable; decide during task cce6b765.
2. **Error re-entry bound (3) and backoff values** are provisional — tune against the real failure modes in task e91c3261; the *shape* (bounded, then park) is settled.
3. **Root-log eviction** has no hook today (roots are process-lifetime). If thread deletion is added to the store, `unregister(rootID)` must also stop that log's supervisor — flag in code comment.
4. **`Send` to a child whose loop has exited** fails loudly (returns false). v1 has no producers targeting children, so the loss path is theoretical; if a future feature targets children, decide: park-until-respawn vs. redirect-to-root vs. fail (policy not settled — no current requirement).
5. **Seq is per-log, not global.** Cross-log ordering (root vs child) is by `Time` only, with no causal guarantee — acceptable because cross-thread causality flows through `From`, not timestamps.
6. **Concurrent `HandleMessage` for one root now shares a stream** (4.5). This is strictly better than today's silent double-run, but a second HTTP POST mid-turn changes response semantics (both requests see the same event stream until close) — server task should document this.
7. **Persistence:** the log is in-memory only; a crash mid-turn loses queued events exactly as today. Durable event logs are explicitly out of scope (store already persists the *conversation*, and `injectQueued` persists before compaction can erase it).
8. **`plan_event_test.go` / `forwardChildEvent`** touch only the stream plane (4.1) and must remain untouched by this migration — regression guard for the scope decision.
