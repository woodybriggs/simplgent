package core

import (
	"sync"
	"time"
)

// EventKind tags which kind-tagged payload an Event carries. Exactly one
// payload field (Text, Notif, Cross, Question) is set, matching Kind.
type EventKind string

const (
	// EventUserMessage replaces System.queued entries (the lossless inbox).
	EventUserMessage EventKind = "user_message"
	// EventNotification replaces ThreadManager.notifications chan entries.
	EventNotification EventKind = "notification"
	// EventCrossThread replaces ThreadBus ThreadMessage.
	EventCrossThread EventKind = "cross_thread"
	// EventQuestion carries a cross-root question (ask_agent) to its
	// target, or the recorded answer (reply_to) back to its asker.
	EventQuestion EventKind = "question"
)

// Event is the unified envelope stored in a per-thread EventLog. It is the
// input / pending-work plane: what a loop must consume. Stream events stay
// on the output plane (see docs/main-loop-hardening.md §4.1).
type Event struct {
	Kind EventKind
	From string    // origin thread ID ("" for local user input / system)
	Seq  uint64    // assigned under the log lock; defines FIFO per log
	Time time.Time // enqueue time (telemetry/ordering tie-break only)

	// Kind-tagged payloads — at most one is set:
	Text     string        // EventUserMessage: raw user text (may contain newlines)
	Notif    *Notification // EventNotification: {ThreadID, Agent, Message}
	Cross    *CrossMessage // EventCrossThread: {From, Type, Content}
	Question *Question     // EventQuestion: snapshot of a pending question or a recorded answer
}

// CrossMessage is the cross-thread payload, folded in from ThreadMessage
// (loop.go), whose {From, Type, Content} shape it preserves. Type stays
// string-typed ("done" | "context" | "text") for wire compatibility. For a
// cross-thread event, Event.From mirrors Cross.From (producers set both).
type CrossMessage struct {
	From    string // thread ID of sender
	Type    string // "text", "done", "context"
	Content string
}

// EventLog is a per-thread lossless FIFO queue of pending-work events.
// Storage is an unbounded slice: Append never drops and never blocks on the
// consumer. Every operation is mutex-protected, so a Drain is atomic —
// concurrent producers are never partially observed (no torn drains).
type EventLog struct {
	mu      sync.Mutex
	key     string        // the exact thread ID this log is keyed by
	events  []Event       // append-only slice; FIFO = append order (Seq)
	nextSeq uint64        // next Seq to assign; monotonic across drains
	wake    chan struct{} // cap 1, coalescing — see §4.5 of the design doc

	// Single-flight turn state (design §4.5): exactly one runLoop per log,
	// ever. Guarded by mu so BeginTurn/ClaimTurn/FinishTurn serialize with
	// Append — no lost wakeups at turn boundaries.
	turnActive   bool
	activeStream chan StreamEvent // the live turn's events chan (nil when idle)

	// Lifecycle: done is closed by Unregister (children) so the idle wake
	// supervisor exits; roots are process-lifetime and never closed.
	supOnce   sync.Once // starts the supervisor at most once
	closeOnce sync.Once // close() at most once
	done      chan struct{}
}

// NewEventLog creates an empty log keyed by the exact thread ID.
func NewEventLog(key string) *EventLog {
	return &EventLog{
		key:  key,
		wake: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
}

// Key returns the exact thread ID this log is keyed by.
func (l *EventLog) Key() string {
	return l.key
}

// Append adds ev to the log, assigning Seq and Time under the lock (both
// are always overwritten — Seq and enqueue time are the log's, not the
// caller's), then signals the wake channel with a non-blocking coalescing
// send: any number of Appends while a token is pending leave exactly one
// pending token. Lossless and unbounded by design — no cap, no drop.
func (l *EventLog) Append(ev Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ev.Seq = l.nextSeq
	l.nextSeq++
	ev.Time = time.Now()
	l.events = append(l.events, ev)
	select {
	case l.wake <- struct{}{}:
	default: // token already pending — coalesced
	}
}

// Drain atomically removes every pending event and returns them in Seq
// order (cross-kind FIFO preserved), clearing the log. Returns nil when
// empty. The whole take-all happens under one lock acquisition.
func (l *EventLog) Drain() []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	evs := l.events
	l.events = nil
	return evs
}

// DrainByKind atomically removes and returns only the events of kind k in
// Seq order, leaving all other kinds in place in the log. Returns nil when
// no event of that kind is pending.
func (l *EventLog) DrainByKind(k EventKind) []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.events) == 0 {
		return nil
	}
	var out []Event
	kept := make([]Event, 0, len(l.events))
	for _, ev := range l.events {
		if ev.Kind == k {
			out = append(out, ev)
		} else {
			kept = append(kept, ev)
		}
	}
	l.events = kept
	return out
}

// Pending returns the number of events waiting in the log — for exit-gate
// and supervisor checks.
func (l *EventLog) Pending() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.events)
}

// Wake returns the coalescing wake channel (cap 1). A receive succeeds iff
// an Append happened since the last receive drained the token; N Appends
// while a token is pending yield exactly one receive, and no goroutine ever
// piles up on the send. The channel is never closed (Append may still be
// signalling it); waiters park on a separate shutdown signal alongside it.
func (l *EventLog) Wake() <-chan struct{} {
	return l.wake
}

// Done returns the log's shutdown signal, closed by Unregister. The idle
// supervisor parks on it alongside Wake; it is separate from wake because
// wake must stay open for Append (design §4.5).
func (l *EventLog) Done() <-chan struct{} {
	return l.done
}

// close signals shutdown exactly once: the supervisor (if any) exits.
func (l *EventLog) close() {
	l.closeOnce.Do(func() { close(l.done) })
}

// BeginTurn claims the single-flight slot for a fresh turn. When a turn is
// already active it returns that turn's stream and won=false — the caller
// joins the in-flight turn: append its message to the log (already
// lossless) and return the active stream; the turn's exit gate folds the
// message in before the stream closes (design §4.5).
func (l *EventLog) BeginTurn(stream chan StreamEvent) (chan StreamEvent, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.turnActive {
		return l.activeStream, false
	}
	l.turnActive = true
	l.activeStream = stream
	return stream, true
}

// ClaimTurn is the idle supervisor's gate (design §4.5): it wins the slot
// only when the log is idle AND has pending work, so a stale wake token
// never spawns an empty continuation turn. Returns false when a turn is
// active — that turn's exit gate owns the work.
func (l *EventLog) ClaimTurn(stream chan StreamEvent) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.turnActive || len(l.events) == 0 {
		return false
	}
	l.turnActive = true
	l.activeStream = stream
	return true
}

// FinishTurn is the turn wrapper's exit gate (design §4.5): under one lock
// acquisition it checks for work that arrived during the turn. Pending > 0
// → the slot stays held and the caller re-enters runLoop on the same
// stream (emitting turn_end first); otherwise the slot is released and the
// caller closes the stream. Appends and FinishTurn serialize on mu: either
// the append is visible to this check, or it lands after release with the
// wake token still buffered for the supervisor — no lost wakeup.
func (l *EventLog) FinishTurn() (reenter bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.events) > 0 {
		return true
	}
	l.turnActive = false
	l.activeStream = nil
	return false
}

// EndTurn releases the slot unconditionally, leaving pending events in the
// log: cancellation and the bounded error-exit use it (the events wait for
// the next user message, or the next Append's wake — no re-signal here, so
// a persistently failing turn cannot spin through the supervisor).
func (l *EventLog) EndTurn() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.turnActive = false
	l.activeStream = nil
}

// Active reports whether a turn currently holds the slot. It is the
// observability half of single-flight (design §4.8 risk 1): consumers use
// it to notice a background/supervisor turn on a root they are watching.
func (l *EventLog) Active() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.turnActive
}

// EventLogStore is the keyed registry of per-thread EventLogs, keyed by
// exact thread ID — no normalization here; callers normalize with
// rootThreadID before registering when they mean the owning conversation.
// Embedded on System (design §4.4's registry seam): the inbox, notifications,
// and cross-thread send all resolve logs through it.
type EventLogStore struct {
	mu   sync.RWMutex
	logs map[string]*EventLog
}

// NewEventLogStore creates an empty registry.
func NewEventLogStore() *EventLogStore {
	return &EventLogStore{logs: make(map[string]*EventLog)}
}

// Register returns the log for threadID, creating and storing it when
// absent (get-or-create, idempotent): concurrent Register calls for one
// key always return the same log. This is the seam behind logFor — spawn,
// HandleMessageWithContext, and Send all obtain logs through it.
func (s *EventLogStore) Register(threadID string) *EventLog {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.logs == nil { // zero-value safe: tests build bare `&System{}`
		s.logs = make(map[string]*EventLog)
	}
	if l, ok := s.logs[threadID]; ok {
		return l
	}
	l := NewEventLog(threadID)
	s.logs[threadID] = l
	return l
}

// Get returns the log registered for threadID, or nil when none exists —
// the lookup behind Send's "target not registered → fail loudly" behavior.
func (s *EventLogStore) Get(threadID string) *EventLog {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.logs[threadID]
}

// Unregister removes threadID's log. A Send racing an unregister appends to
// the orphaned log, which is simply garbage-collected — harmless (design
// §4.4). The wake channel is deliberately NOT closed here: Append may still
// be signalling it; waiters exit via their own shutdown signal.
// TODO(design §4.8.3): if thread deletion is ever added for root threads,
// it must call Unregister(rootID) and stop that log's wake supervisor.
func (s *EventLogStore) Unregister(threadID string) {
	s.mu.Lock()
	l := s.logs[threadID]
	delete(s.logs, threadID)
	s.mu.Unlock()
	if l != nil {
		// Signal shutdown after releasing the store lock: close only wakes
		// the supervisor, which then drops all references to this log.
		l.close()
	}
}
