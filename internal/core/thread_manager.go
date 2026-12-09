package core

import (
	"context"
	"fmt"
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
	ParentID     string       // empty for root threads
	Agent        string       // agent name
	Status       ThreadStatus
	Events       <-chan StreamEvent
	Bus          *ThreadBus   // for parent→child communication; nil for root threads
	eventsActive atomic.Bool  // when false, runLoop skips emitting events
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
	<-mt.done
	return mt.result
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
	notifications chan Notification
	system        *System
}

// NewThreadManager creates a new ThreadManager bound to the given System.
func NewThreadManager(s *System) *ThreadManager {
	return &ThreadManager{
		threads:       make(map[string]*ManagedThread),
		notifications: make(chan Notification, 64),
		system:        s,
	}
}

// Notifications returns the channel to receive background thread notifications.
func (tm *ThreadManager) Notifications() <-chan Notification {
	return tm.notifications
}

// Spawn starts a new root thread (no parent bus).
func (tm *ThreadManager) Spawn(task, agentName string) *ManagedThread {
	threadID := tm.system.store.NewThread()
	return tm.spawn(task, agentName, threadID, "", true)
}

// SpawnChild starts a child thread under a parent.
// threadID should be generated via store.ChildThreadID(parentID).
// If emitEvents is true, the child's runLoop will emit streaming events.
func (tm *ThreadManager) SpawnChild(task, agentName, threadID, parentID string, emitEvents bool) *ManagedThread {
	return tm.spawn(task, agentName, threadID, parentID, emitEvents)
}

func (tm *ThreadManager) spawn(task, agentName, threadID, parentID string, emitEvents bool) *ManagedThread {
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

	// Create a bus for child threads so the parent can send context.
	if parentID != "" {
		mt.Bus = NewThreadBus()
	}

	tm.mu.Lock()
	tm.threads[threadID] = mt
	tm.mu.Unlock()

	tm.system.logMsg("[THREAD] spawned %s (agent=%s, parent=%s)", threadID[:8], agentName, parentID[:8])

	go func() {
		defer close(mt.done)
		defer close(events)

		content, err := tm.system.runLoop(ctx, task, threadID, events, mt.Bus, &mt.eventsActive, agentName)

		tm.mu.Lock()
		defer tm.mu.Unlock()
		mt.Status = StatusStopped
		if ctx.Err() != nil {
			mt.result = ThreadResult{Error: ctx.Err()}
			tm.notify(parentID, threadID, agentName, "canceled")
		} else if err != nil {
			mt.result = ThreadResult{Error: err}
			tm.notify(parentID, threadID, agentName, fmt.Sprintf("failed: %v", err))
		} else {
			mt.result = ThreadResult{Content: content}
			tm.notify(parentID, threadID, agentName, truncate(content, 200))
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

// notify sends a notification if the thread has a parent (root threads don't need notifications).
func (tm *ThreadManager) notify(parentID, threadID, agent string, message string) {
	if parentID == "" {
		return // root threads have no parent to notify
	}
	n := Notification{
		ThreadID: threadID,
		Agent:    agent,
		Message:  message,
	}
	tm.system.logMsg("[THREAD] notification: %s (%s): %s", threadID[:8], agent, truncate(message, 100))
	select {
	case tm.notifications <- n:
	default:
		// channel full — drop notification rather than block
	}
}

// DrainNotifications returns all pending notifications (non-blocking).
func (tm *ThreadManager) DrainNotifications() []Notification {
	var notifs []Notification
	for {
		select {
		case n := <-tm.notifications:
			notifs = append(notifs, n)
		default:
			return notifs
		}
	}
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
	if !ok || managed.ParentID != parentID {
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
