package core

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// ThreadStatus represents the state of a managed thread.
type ThreadStatus string

const (
	StatusRunning ThreadStatus = "running"
	StatusStopped ThreadStatus = "stopped"
)

// ThreadResult holds the outcome of a managed thread.
type ThreadResult struct {
	Content string
	Error   error
}

// ManagedThread represents a running or completed thread with its event stream.
type ManagedThread struct {
	ID           string
	ParentID     string // empty for root threads
	Agent        string // agent name
	Status       ThreadStatus
	Events       <-chan StreamEvent
	eventsActive atomic.Bool // when false, runLoop skips emitting events
	result       ThreadResult
	cancel       context.CancelFunc
	done         chan struct{} // closed when thread finishes
}

// ActivateEvents tells the runLoop to start emitting events on this thread's
// events channel. Called by await_task when a consumer is ready.
func (mt *ManagedThread) ActivateEvents() {
	mt.eventsActive.Store(true)
}

// Wait blocks until the thread completes and returns its result.
func (mt *ManagedThread) Wait() ThreadResult {
	res, _ := mt.WaitContext(context.Background())
	return res
}

// WaitContext blocks until the thread completes or ctx is done, whichever
// comes first (F14): a thread that never finishes no longer wedges its
// caller. On expiry it returns a zero ThreadResult and an error wrapping
// ctx.Err(); the thread itself keeps running — the caller decides whether
// to cancel it (e.g. via ThreadManager.Cancel). Wait() is the background
// context special case, kept so existing callers are unchanged.
func (mt *ManagedThread) WaitContext(ctx context.Context) (ThreadResult, error) {
	select {
	case <-mt.done:
		return mt.result, nil
	case <-ctx.Done():
		return ThreadResult{}, fmt.Errorf("waiting for thread %s: %w", mt.ID, ctx.Err())
	}
}

// Cancel requests cancellation of the thread.
func (mt *ManagedThread) Cancel() {
	if mt.cancel != nil {
		mt.cancel()
	}
}

// Notification is sent when a background thread changes state.
type Notification struct {
	ThreadID string
	Agent    string
	Message  string
}

// ThreadManager manages the lifecycle of all threads.
type ThreadManager struct {
	mu            sync.RWMutex
	threads       map[string]*ManagedThread
	logs          *EventLogStore // shared per-thread EventLog registry (design §4.4)
	notifications chan Notification
	system        *System
}

// NewThreadManager creates a new ThreadManager bound to the given System.
func NewThreadManager(s *System) *ThreadManager {
	return &ThreadManager{
		threads:       make(map[string]*ManagedThread),
		logs:          &s.eventLogs,
		notifications: make(chan Notification, 64),
		system:        s,
	}
}

// Spawn starts a new root thread (no parent bus).
func (tm *ThreadManager) Spawn(task, agentName string) *ManagedThread {
	threadID := tm.system.store.NewThread()
	return tm.spawn(task, agentName, threadID, "", "", true)
}

// SpawnSummoned starts a new root thread on behalf of summon_agent: a peer
// root (fresh UUID, ParentID "") with no structural parent, but with its
// completion notification routed to notifyID's root log so the summoner
// hears about it (summon_agent spec: ParentID stays "", notifyID carries
// the summoner's root thread ID). Fire-and-forget: emitEvents stays false —
// no consumer is attached to the returned stream.
func (tm *ThreadManager) SpawnSummoned(task, agentName, notifyID string) *ManagedThread {
	threadID := tm.system.store.NewThread()
	return tm.spawn(task, agentName, threadID, "", notifyID, false)
}

// SpawnChild starts a child thread under a parent.
// threadID should be generated via store.ChildThreadID(parentID).
// If emitEvents is true, the child's runLoop will emit streaming events.
func (tm *ThreadManager) SpawnChild(task, agentName, threadID, parentID string, emitEvents bool) *ManagedThread {
	return tm.spawn(task, agentName, threadID, parentID, "", emitEvents)
}

// spawn starts threadID's loop. notifyID overrides whose inbox hears about
// this thread's completion (summon_agent passes the summoner's root);
// when it is "" the structural parent is used, and when both are "" nobody
// is notified — the plain-root case.
func (tm *ThreadManager) spawn(task, agentName, threadID, parentID, notifyID string, emitEvents bool) *ManagedThread {
	ctx, cancel := context.WithCancel(context.Background())
	events := make(chan StreamEvent, 256)

	mt := &ManagedThread{
		ID:       threadID,
		ParentID: parentID,
		Agent:    agentName,
		Status:   StatusRunning,
		Events:   events,
		cancel:   cancel,
		done:     make(chan struct{}),
	}
	mt.eventsActive.Store(emitEvents)

	// Register the thread's EventLog up front (exact key, design §4.4): a
	// Send arriving before the loop's first drain parks losslessly instead
	// of failing, and the loop drains the same log from its first iteration.
	tm.logFor(threadID)

	tm.mu.Lock()
	tm.threads[threadID] = mt
	tm.mu.Unlock()

	// shortID, not [:8]: Spawn (root) passes parentID "" and slicing it
	// panicked before the goroutine ever started (F13).
	tm.system.logMsg("[THREAD] spawned %s (agent=%s, parent=%s)", shortID(threadID), agentName, shortID(parentID))

	// Whose root log receives this thread's completion notification.
	notifiedBy := notifyID
	if notifiedBy == "" {
		notifiedBy = parentID
	}

	go func() {
		defer close(mt.done)
		defer close(events)

		// Panic containment (F3/P0-4): whatever panics in this goroutine —
		// the child's loop or its bookkeeping — is logged and converted
		// into a finished thread state, so the parent's await/stop paths
		// see a stopped thread with an error result instead of wedging on
		// a Status that never leaves "running". Registered before the body
		// runs so it unwinds last, after any lock held by the tail below.
		defer func() {
			r := recover()
			if r == nil {
				return
			}
			stack := make([]byte, 64<<10)
			stack = stack[:runtime.Stack(stack, false)]
			tm.system.logMsg("[THREAD] panic in %s: %v %s", shortID(threadID), r, stack)
			panicked := fmt.Errorf("panic: %v", r)
			tm.logs.Unregister(threadID)
			tm.mu.Lock()
			mt.Status = StatusStopped
			mt.result = ThreadResult{Error: panicked}
			tm.mu.Unlock()
			tm.notify(notifiedBy, threadID, agentName, "failed", fmt.Sprintf("failed: %v", panicked))
		}()

		content, err := tm.system.runLoop(ctx, task, threadID, events, &mt.eventsActive, entryNew, agentName)

		// The managed thread's log dies with it — a Send to a finished
		// thread fails loudly instead of parking events nobody drains.
		// HandleMessage roots never enter tm.threads, so their logs stay
		// process-lifetime (design §4.4). Unregistered before taking tm.mu
		// so no path nests tm.mu around the store lock (lock-order safety).
		tm.logs.Unregister(threadID)

		// Status, notify, and the hide decision all run under tm.mu;
		// the store call must run after it is released — no path nests
		// tm.mu around the store lock (lock-order safety). The inner
		// closure keeps defer-unlock so a panic still releases tm.mu
		// before the recovery defer re-locks it.
		hide := func() bool {
			tm.mu.Lock()
			defer tm.mu.Unlock()
			mt.Status = StatusStopped
			var outcome, msg string
			var res ThreadResult
			switch {
			case ctx.Err() != nil:
				outcome, msg, res = "cancelled", "canceled", ThreadResult{Error: ctx.Err()}
			case err != nil:
				outcome, msg, res = "failed", fmt.Sprintf("failed: %v", err), ThreadResult{Error: err}
			default:
				outcome, msg, res = "done", truncate(content, 200), ThreadResult{Content: content}
			}
			mt.result = res
			tm.notify(notifiedBy, threadID, agentName, outcome, msg)
			// Visibility only: a successfully finished delegated child
			// leaves the sidebar, its history stays on disk. Roots,
			// failed, and cancelled threads are never hidden.
			return outcome == "done" && mt.ParentID != ""
		}()
		if hide {
			if err := tm.system.SetThreadHidden(threadID, true); err != nil {
				tm.system.logMsg("[THREAD] hide %s: %v", shortID(threadID), err)
			}
		}
	}()

	return mt
}

// GetStatus returns the thread's status under the read lock.
func (tm *ThreadManager) GetStatus(id string) (ThreadStatus, bool) {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	mt, ok := tm.threads[id]
	if !ok {
		return "", false
	}
	return mt.Status, true
}

// Get returns a managed thread by ID.
func (tm *ThreadManager) Get(id string) (*ManagedThread, bool) {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	mt, ok := tm.threads[id]
	return mt, ok
}

// ParentOf returns threadID's current parent link ("" when detached or
// never parented). ParentID is mutated at runtime by Detach, so readers
// outside the manager lock must go through this instead of the field on
// a Get result.
func (tm *ThreadManager) ParentOf(id string) (string, bool) {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	mt, ok := tm.threads[id]
	if !ok {
		return "", false
	}
	return mt.ParentID, true
}

// Detach clears threadID's parent link, making it structurally parentless:
// the old parent's stopTask ownership check and Cancel sweep (both keyed
// on ParentID) no longer see it, while the thread itself keeps running.
// Idempotent for a live thread; unknown IDs return an error.
func (tm *ThreadManager) Detach(id string) error {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	mt, ok := tm.threads[id]
	if !ok {
		return fmt.Errorf("unknown thread ID: %s", id)
	}
	mt.ParentID = ""
	return nil
}

// logFor returns the EventLog for threadID (get-or-create, exact key).
// Normalization is the caller's job: inbox/notify paths pass
// rootThreadID(threadID) so a child view and its root share one log;
// spawn passes the thread's own ID so each loop drains its own log
// (design §4.4 keying rules).
func (tm *ThreadManager) logFor(threadID string) *EventLog {
	return tm.logs.Register(threadID)
}

// ErrThreadNotFound is returned by Send when the target thread has no
// registered EventLog: it was never registered, or its managed thread
// has finished and the log was unregistered on close.
var ErrThreadNotFound = errors.New("thread not found")

// Send delivers ev to toThreadID's EventLog — the cross-thread routing
// API that replaces ThreadBus (design §4.4). Keys are exact: Send does
// no normalization, so producers that mean "the owning conversation"
// normalize with rootThreadID before calling (notify →
// rootThreadID(parentID), etc.).
//
// Send fails loudly with ErrThreadNotFound when the target cannot
// receive: never registered, or closed (its log is unregistered when the
// managed thread finishes). A send racing an unregister appends to an
// orphaned log that is simply garbage-collected; that window is accepted
// (design §4.4).
//
// Lazy creation: a Send to a registered-but-never-started thread parks
// the event losslessly until that thread's loop starts draining (design
// §4.4) — spawn and HandleMessageWithContext register the log up front,
// so this fallback only covers threads registered without a log yet.
//
// Lock order: the store lock and tm.mu are never held nested — Get,
// then RLock, then Register — so Send composes safely with spawn's
// unregister-then-Lock sequence.
func (tm *ThreadManager) Send(toThreadID string, ev Event) error {
	if log := tm.logs.Get(toThreadID); log != nil {
		log.Append(ev)
		return nil
	}
	// No log yet: only a live registered thread may receive — the event
	// parks losslessly until that thread's loop starts draining. A stopped
	// or unknown target fails loudly instead of silently dropping.
	tm.mu.RLock()
	mt, ok := tm.threads[toThreadID]
	running := ok && mt.Status == StatusRunning
	tm.mu.RUnlock()
	if !running {
		return fmt.Errorf("%w: %s", ErrThreadNotFound, toThreadID)
	}
	tm.logs.Register(toThreadID).Append(ev)
	return nil
}

// All returns all tracked threads.
func (tm *ThreadManager) All() []*ManagedThread {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	result := make([]*ManagedThread, 0, len(tm.threads))
	for _, mt := range tm.threads {
		result = append(result, mt)
	}
	return result
}

// Active returns all running threads.
func (tm *ThreadManager) Active() []*ManagedThread {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	var result []*ManagedThread
	for _, mt := range tm.threads {
		if mt.Status == StatusRunning {
			result = append(result, mt)
		}
	}
	return result
}

// ActiveCount returns the number of running threads.
func (tm *ThreadManager) ActiveCount() int {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	count := 0
	for _, mt := range tm.threads {
		if mt.Status == StatusRunning {
			count++
		}
	}
	return count
}

// Cancel stops a running thread and its direct children.
func (tm *ThreadManager) Cancel(id string) {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	mt, ok := tm.threads[id]
	if !ok {
		return
	}
	mt.Cancel()
	if mt.Status == StatusRunning {
		mt.Status = StatusStopped
	}

	// Cancel direct children.
	for _, child := range tm.threads {
		if child.ParentID == id && child.Status == StatusRunning {
			child.Cancel()
			child.Status = StatusStopped
		}
	}
}

// CancelAll stops all running threads.
func (tm *ThreadManager) CancelAll() {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	for _, mt := range tm.threads {
		if mt.Status == StatusRunning {
			mt.Cancel()
			mt.Status = StatusStopped
		}
	}
}

// Cleanup removes completed/canceled threads, keeping at most keepMost recent.
func (tm *ThreadManager) Cleanup(keepMost int) {
	tm.mu.Lock()
	defer tm.mu.Unlock()

	type entry struct {
		id string
	}
	var completed []entry
	for id, mt := range tm.threads {
		if mt.Status != StatusRunning {
			completed = append(completed, entry{id: id})
		}
	}

	if len(completed) <= keepMost {
		return
	}

	toRemove := completed[:len(completed)-keepMost]
	for _, e := range toRemove {
		delete(tm.threads, e.id)
	}
}

// notify records a completion outcome for a spawned thread: any
// TaskBoard task assigned to it is updated with status + message
// (PLAN.md:164 — the board sync runs even when there is no inbox to
// notify), and notifyID's root EventLog gets a notification (design §4.4:
// notifications are written root-keyed, lossless — no cap, no drop-on-full
// like the old global channel). notifyID is "" when the thread has nobody
// to tell (a plain root); spawn derives it from the summoner's override
// (summon_agent) or the structural parent.
func (tm *ThreadManager) notify(notifyID, threadID, agent, status, message string) {
	tm.syncAssignedTask(threadID, status, message)
	if notifyID == "" {
		return // nobody to notify (plain root with no summoner)
	}
	tm.system.logMsg("[THREAD] notification: %s (%s): %s", shortID(threadID), agent, truncate(message, 100))
	tm.system.rootLog(notifyID).Append(Event{
		Kind: EventNotification,
		Notif: &Notification{
			ThreadID: threadID,
			Agent:    agent,
			Message:  message,
		},
	})
}

// syncAssignedTask stamps a thread's completion onto its root's plan
// board via plan.lua's "outcome" action (status + result_summary on
// every task assigned to this thread). Best-effort by design: a
// boardless root or an unassigned thread is a plain "0", and a failed
// write is logged and never breaks the completion notification — the
// inbox event is the primary signal and the TUI reconciles the board
// on its next poll.
func (tm *ThreadManager) syncAssignedTask(threadID, status, message string) {
	root := tm.system.RootOf(threadID)
	updatedStr, err := tm.system.runPlan(root, threadID, map[string]any{
		"action":  "outcome",
		"status":  status,
		"summary": message,
	})
	if err != nil {
		tm.system.logMsg("[THREAD] plan outcome sync for %s failed: %v", shortID(threadID), err)
		return
	}
	if updatedStr != "0" {
		tm.system.logMsg("[THREAD] plan: %s assigned task(s) -> %s (%s)", updatedStr, status, shortID(threadID))
	}
}

// DrainNotifications removes and returns every pending notification for
// threadID's own exact-key log (design §4.4: each loop drains its own log;
// notifications are written root-keyed, so a child log never contains the
// root's notifications — keying alone fixes child-stealing, F4.2).
func (tm *ThreadManager) DrainNotifications(threadID string) []Notification {
	evs := tm.logs.Register(threadID).DrainByKind(EventNotification)
	if len(evs) == 0 {
		return nil
	}
	notifs := make([]Notification, 0, len(evs))
	for _, ev := range evs {
		if ev.Notif != nil {
			notifs = append(notifs, *ev.Notif)
		}
	}
	return notifs
}

// String returns a human-readable summary of all threads.
func (tm *ThreadManager) String() string {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	return fmt.Sprintf("ThreadManager: %d threads (%d active)", len(tm.threads), tm.ActiveCount())
}

// stopTaskGrace is how long stop_task waits for a canceled task to wind down
// before reporting that the stop was requested but not yet confirmed.
var stopTaskGrace = 5 * time.Second

// stopTask cancels a background task owned by parentID and returns the tool
// result text. Only the parent's own tasks may be stopped; a task that has
// already finished is left alone and its outcome reported.
func (s *System) stopTask(ctx context.Context, parentID, taskID string) string {
	managed, ok := s.threads.Get(taskID)
	parent, _ := s.threads.ParentOf(taskID)
	if !ok || parent != parentID {
		return fmt.Sprintf("Unknown task ID: %s", taskID)
	}
	if status, _ := s.threads.GetStatus(taskID); status != StatusRunning {
		res := managed.Wait()
		if res.Error != nil {
			return fmt.Sprintf("Task already stopped (error: %v)", res.Error)
		}
		return "Task already stopped (done). Use check_task to read its result."
	}

	s.threads.Cancel(taskID)

	select {
	case <-managed.done:
		return fmt.Sprintf("Task %s stopped (agent=%s).", taskID, managed.Agent)
	case <-time.After(stopTaskGrace):
		return fmt.Sprintf("Stop requested for task %s (agent=%s); it is still shutting down.", taskID, managed.Agent)
	case <-ctx.Done():
		return fmt.Sprintf("Stop requested for task %s (agent=%s).", taskID, managed.Agent)
	}
}

// orphanThread implements the orphan_thread tool: detach target from its
// parent and durably flag it as the root of its own conversation. The
// caller must be a root thread in the target's conversation — the root-only
// gate at tool-offer time is not sufficient on its own (an agent can list
// the tool in its frontmatter), so the contract is re-checked here.
// markRoot runs before Detach: kv is the source of truth, and a failed
// write must leave the tree untouched rather than a parentless thread
// that still resolves into the old conversation. The result text is the
// tool contract.
func (s *System) orphanThread(callerID, target string) string {
	if !s.IsRootThread(callerID) {
		return "sub-threads cannot orphan threads"
	}
	if target == "" {
		return "thread_id is required"
	}
	if target == callerID {
		return "cannot orphan the calling thread"
	}
	parent, ok := s.threads.ParentOf(target)
	if !ok {
		return fmt.Sprintf("Unknown thread ID: %s", target)
	}
	if parent == "" {
		return fmt.Sprintf("Thread %s is already a root thread", shortID(target))
	}
	if s.RootOf(target) != callerID {
		return fmt.Sprintf("Thread %s is not part of this conversation", shortID(target))
	}
	if err := s.markRoot(target); err != nil {
		return fmt.Sprintf("Failed to flag thread %s as root: %v", shortID(target), err)
	}
	if err := s.threads.Detach(target); err != nil {
		return fmt.Sprintf("Flagged thread %s as root, but detach failed: %v", shortID(target), err)
	}
	return fmt.Sprintf("Thread %s detached from %s and flagged as its own conversation root.", shortID(target), shortID(parent))
}
