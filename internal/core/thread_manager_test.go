package core

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"simplgent/internal/llm"
	"simplgent/internal/store"
	"simplgent/internal/tools"
)

// startLLMServer starts a minimal HTTP server on a Unix socket that mimics
// the simpllm SSE streaming API. It returns text chunks with no tool calls.
func startLLMServer(t *testing.T, text string) string {
	t.Helper()

	// Short path: unix sockets cap at ~104 bytes on macOS, and t.TempDir()
	// paths (which embed the test name) can exceed that.
	short, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	sockPath := filepath.Join(short, "test.llm.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("failed to create unix socket: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")

		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming not supported", http.StatusInternalServerError)
			return
		}

		// Send text chunks.
		for _, ch := range text {
			chunk := llm.StreamChunk{
				Choices: []llm.StreamChoice{{
					Delta: llm.StreamDelta{
						Content: string(ch),
					},
				}},
			}
			data, _ := json.Marshal(chunk)
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}

		// Send [DONE].
		fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
	})

	server := &http.Server{Handler: mux}
	go func() {
		_ = server.Serve(ln)
	}()

	t.Cleanup(func() {
		server.Close()
		os.Remove(sockPath)
	})

	return sockPath
}

// newTestSystem creates a System with a real store and a mock LLM server.
// It writes a minimal agent markdown file so loadAgent works.
func newTestSystem(t *testing.T, llmSocketPath string, agentName string, agentPrompt string) *System {
	t.Helper()

	storeDir := t.TempDir()
	st, err := store.New(storeDir)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}

	agentsDir := t.TempDir()
	agentPath := filepath.Join(agentsDir, agentName+".md")
	agentContent := fmt.Sprintf("---\nname: %s\nmodel: any\ntools: []\n---\n%s\n", agentName, agentPrompt)
	if err := os.WriteFile(agentPath, []byte(agentContent), 0644); err != nil {
		t.Fatalf("failed to write agent file: %v", err)
	}

	s := &System{
		baseDir:      agentsDir,
		defaultAgent: agentName,
		agents:       map[string]string{agentName: agentPath},
		tools:        tools.NewRegistry(),
		llm:          llm.NewClient(llmSocketPath),
		store:        st,
		lua:          luaRunner{},
		logWriter:    os.Stderr,
	}
	s.threads = NewThreadManager(s)

	return s
}

// TestDelegatedTaskStatusTransition verifies the core bug:
// A delegated task finishes its runLoop (text response, no tool calls),
// and the status transitions from "running" to "stopped".
func TestDelegatedTaskStatusTransition(t *testing.T) {
	sockPath := startLLMServer(t, "Exploration complete. The repo contains a multi-agent orchestration framework.")

	s := newTestSystem(t, sockPath, "explorer", "You are an explorer agent.")

	// Simulate delegate_task: spawn a child thread.
	parentID := s.store.NewThread()
	childID := store.ChildThreadID(parentID)

	managed := s.threads.SpawnChild(
		"Explore the repository and report findings.",
		"explorer",
		childID,
		parentID,
		true,
	)

	// Verify initial status is running.
	status, ok := s.threads.GetStatus(childID)
	if !ok {
		t.Fatal("child thread not found in ThreadManager")
	}
	if status != StatusRunning {
		t.Fatalf("expected initial status 'running', got %q", status)
	}

	// Wait for the child to finish (with timeout).
	done := make(chan struct{})
	go func() {
		managed.Wait()
		close(done)
	}()

	select {
	case <-done:
		// success
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for child thread to complete")
	}

	// THE BUG: after the child finishes, status must be "stopped".
	status, ok = s.threads.GetStatus(childID)
	if !ok {
		t.Fatal("child thread not found after completion")
	}
	if status != StatusStopped {
		t.Fatalf("expected status 'stopped' after completion, got %q", status)
	}

	// Result should be available.
	result := managed.Wait()
	if result.Error != nil {
		t.Fatalf("unexpected error: %v", result.Error)
	}
	if result.Content != "Exploration complete. The repo contains a multi-agent orchestration framework." {
		t.Fatalf("unexpected content: %q", result.Content)
	}
}

// TestCheckTaskAfterCompletion verifies that check_task returns the
// correct status when the child has already finished.
func TestCheckTaskAfterCompletion(t *testing.T) {
	sockPath := startLLMServer(t, "Analysis done.")

	s := newTestSystem(t, sockPath, "explorer", "You are an explorer agent.")

	parentID := s.store.NewThread()
	childID := store.ChildThreadID(parentID)

	_ = s.threads.SpawnChild(
		"Analyze the codebase.",
		"explorer",
		childID,
		parentID,
		true,
	)

	// Wait for completion.
	s.threads.Get(childID) // ensure it exists
	managed, _ := s.threads.Get(childID)
	managed.Wait()

	// Now check_task should see "stopped", not "running".
	status, ok := s.threads.GetStatus(childID)
	if !ok {
		t.Fatal("child thread not found")
	}
	if status != StatusStopped {
		t.Fatalf("check_task sees status %q, want %q", status, StatusStopped)
	}
}

// TestMultipleDelegatedTasks verifies that multiple concurrent delegated
// tasks all transition to stopped independently.
func TestMultipleDelegatedTasks(t *testing.T) {
	sockPath := startLLMServer(t, "Task result")

	s := newTestSystem(t, sockPath, "explorer", "You are an explorer agent.")

	parentID := s.store.NewThread()
	var children []*ManagedThread
	var childIDs []string

	for i := 0; i < 3; i++ {
		childID := store.ChildThreadID(parentID)
		childIDs = append(childIDs, childID)
		children = append(children, s.threads.SpawnChild(
			fmt.Sprintf("Task %d", i),
			"explorer",
			childID,
			parentID,
			true,
		))
	}

	// All should start as running.
	for i, cid := range childIDs {
		status, ok := s.threads.GetStatus(cid)
		if !ok {
			t.Fatalf("child %d not found", i)
		}
		if status != StatusRunning {
			t.Fatalf("child %d: expected running, got %q", i, status)
		}
	}

	// Wait for all to finish.
	for i, child := range children {
		done := make(chan struct{})
		go func() {
			child.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("child %d timed out", i)
		}
	}

	// All should be stopped now.
	for i, cid := range childIDs {
		status, ok := s.threads.GetStatus(cid)
		if !ok {
			t.Fatalf("child %d not found after completion", i)
		}
		if status != StatusStopped {
			t.Fatalf("child %d: expected stopped, got %q", i, status)
		}
	}
}

// TestNotificationOnCompletion verifies that a notification is sent
// when a delegated task completes.
func TestNotificationOnCompletion(t *testing.T) {
	sockPath := startLLMServer(t, "Done!")

	s := newTestSystem(t, sockPath, "explorer", "You are an explorer agent.")

	parentID := s.store.NewThread()
	childID := store.ChildThreadID(parentID)

	_ = s.threads.SpawnChild(
		"Do something",
		"explorer",
		childID,
		parentID,
		true,
	)

	// The notification lands on the parent's root-keyed EventLog; poll-drain
	// until the child goroutine finishes and notify() records it.
	deadline := time.Now().Add(10 * time.Second)
	for {
		notifs := s.threads.DrainNotifications(parentID)
		if len(notifs) > 0 {
			n := notifs[0]
			if n.ThreadID != childID {
				t.Fatalf("notification thread ID: got %q, want %q", n.ThreadID, childID)
			}
			if n.Agent != "explorer" {
				t.Fatalf("notification agent: got %q, want %q", n.Agent, "explorer")
			}
			if n.Message == "" {
				t.Fatal("notification message should not be empty")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for notification")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Notifications are written root-keyed; the child's own log must stay empty.
	if got := s.threads.DrainNotifications(childID); len(got) != 0 {
		t.Fatalf("child log stole notifications: %+v", got)
	}
}

// TestCheckTaskStatusDuringAndAfter verifies the race condition fix:
// GetStatus must return consistent values even when called from
// different goroutines while the child is transitioning.
func TestCheckTaskStatusDuringAndAfter(t *testing.T) {
	sockPath := startLLMServer(t, "Final answer")

	s := newTestSystem(t, sockPath, "explorer", "You are an explorer agent.")

	parentID := s.store.NewThread()
	childID := store.ChildThreadID(parentID)

	managed := s.threads.SpawnChild(
		"Quick task",
		"explorer",
		childID,
		parentID,
		true,
	)

	// Poll GetStatus rapidly while the child runs and completes.
	var lastStatus ThreadStatus
	pollCount := 0
	deadline := time.Now().Add(5 * time.Second)
	done := make(chan struct{})

	go func() {
		managed.Wait()
		close(done)
	}()

	for {
		status, ok := s.threads.GetStatus(childID)
		if !ok {
			t.Fatal("child thread disappeared")
		}
		pollCount++

		// Status should only ever be running or stopped, never anything else.
		if status != StatusRunning && status != StatusStopped {
			t.Fatalf("unexpected status %q during poll #%d", status, pollCount)
		}

		// Once we see stopped, we should keep seeing stopped.
		if lastStatus == StatusStopped && status == StatusRunning {
			t.Fatalf("status regressed from stopped back to running at poll #%d", pollCount)
		}
		lastStatus = status

		if status == StatusStopped {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("child did not reach stopped after %d polls", pollCount)
		}
		time.Sleep(time.Millisecond)
	}

	<-done

	// Final check should still be stopped.
	status, _ := s.threads.GetStatus(childID)
	if status != StatusStopped {
		t.Fatalf("final status: got %q, want %q", status, StatusStopped)
	}
}

// TestDelegatedTaskNoEvents verifies that a delegated task with emitEvents=false
// completes without blocking on the events channel, and the events channel
// has no items in it.
func TestDelegatedTaskNoEvents(t *testing.T) {
	sockPath := startLLMServer(t, "Quick result")

	s := newTestSystem(t, sockPath, "explorer", "You are an explorer agent.")

	parentID := s.store.NewThread()
	childID := store.ChildThreadID(parentID)

	// emitEvents=false — simulates delegate_task
	managed := s.threads.SpawnChild(
		"Do something quick",
		"explorer",
		childID,
		parentID,
		false,
	)

	// Wait for completion.
	done := make(chan struct{})
	go func() {
		managed.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for child thread to complete")
	}

	// Status should be stopped.
	status, ok := s.threads.GetStatus(childID)
	if !ok {
		t.Fatal("child thread not found")
	}
	if status != StatusStopped {
		t.Fatalf("expected stopped, got %q", status)
	}

	// Events channel should have no items (nothing was emitted).
	count := 0
	for event := range managed.Events {
		if event.Type != "" {
			count++
		}
	}
	if count != 0 {
		t.Fatalf("expected 0 events for delegated task, got %d", count)
	}
}

// TestNotifyWiresAssignedTaskOutcome verifies PLAN.md:164: a spawned
// thread's completion outcome lands in the plan task assigned to
// it, and a completion with no assigned task changes nothing.
func TestNotifyWiresAssignedTaskOutcome(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no model call expected", http.StatusInternalServerError)
	}
	s := newCancelTestSystem(t, handler, nil)

	root := s.store.NewThread()
	if _, err := s.execPlan(root, map[string]any{
		"action": "create", "title": "plan", "tasks": []any{"wire the outcome"},
	}); err != nil {
		t.Fatalf("plan create: %v", err)
	}
	_, tasks := parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))
	if len(tasks) != 1 {
		t.Fatalf("want 1 task, got %d", len(tasks))
	}
	taskID := tasks[0].ID
	if _, err := s.execPlan(root+".child1", map[string]any{
		"action": "claim", "task_id": taskID,
	}); err != nil {
		t.Fatalf("claim: %v", err)
	}

	// Child fails: the board records failure + summary for its task.
	s.threads.notify(root, root+".child1", "coder", TaskFailed, "failed: boom")

	_, tasks = parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))
	if got := tasks[0]; got.Status != TaskFailed || got.ResultSummary != "failed: boom" {
		t.Fatalf("outcome not wired: %+v", got)
	}

	// A completion with no assigned task is a silent no-op.
	s.threads.notify(root, root+".other", "coder", TaskDone, "done")
	_, tasks = parsePlanSnapshot(t, mustBoardSnapshot(t, s, root))
	if got := tasks[0]; got.Status != TaskFailed || got.ResultSummary != "failed: boom" {
		t.Fatalf("unrelated completion mutated task: %+v", got)
	}
}

// startHangingLLMServer starts the same Unix-socket SSE mock but its
// handler never answers: it blocks until the client's request context
// dies, so a spawned thread stays mid-turn until it is cancelled.
func startHangingLLMServer(t *testing.T) string {
	t.Helper()

	short, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	sockPath := filepath.Join(short, "hang.llm.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("failed to create unix socket: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // hold the turn open until the client goes away
	})

	server := &http.Server{Handler: mux}
	go func() {
		_ = server.Serve(ln)
	}()

	t.Cleanup(func() {
		server.Close()
		os.Remove(sockPath)
	})

	return sockPath
}

// TestChildHiddenOnDone: a delegated child that finishes successfully is
// hidden from the sidebar once its loop exits (Wait returns only after
// the hide decision has run).
func TestChildHiddenOnDone(t *testing.T) {
	sockPath := startLLMServer(t, "Done.")
	s := newTestSystem(t, sockPath, "explorer", "You are an explorer agent.")

	parentID := s.store.NewThread()
	childID := store.ChildThreadID(parentID)
	managed := s.threads.SpawnChild("Do the thing.", "explorer", childID, parentID, true)
	managed.Wait()

	if !s.ThreadHidden()[childID] {
		t.Fatalf("finished child %q not hidden", childID)
	}
}

// TestRootNeverHidden: root threads stay in the sidebar — hiding one
// would erase the conversation list itself.
func TestRootNeverHidden(t *testing.T) {
	sockPath := startLLMServer(t, "Done.")
	s := newTestSystem(t, sockPath, "explorer", "You are an explorer agent.")

	mt := s.threads.Spawn("Do the thing.", "explorer")
	mt.Wait()

	if s.ThreadHidden()[mt.ID] {
		t.Fatalf("root thread %q hidden", mt.ID)
	}
}

// TestFailedChildNotHidden: a child whose loop errors stays visible —
// the operator needs to find and inspect failures.
func TestFailedChildNotHidden(t *testing.T) {
	dead := filepath.Join(t.TempDir(), "dead.sock") // never served
	s := newTestSystem(t, dead, "explorer", "You are an explorer agent.")

	parentID := s.store.NewThread()
	childID := store.ChildThreadID(parentID)
	managed := s.threads.SpawnChild("Do the thing.", "explorer", childID, parentID, true)
	res := managed.Wait()
	if res.Error == nil {
		t.Fatal("expected a connection error, got none")
	}
	if s.ThreadHidden()[childID] {
		t.Fatalf("failed child %q hidden", childID)
	}
}

// TestCancelledChildNotHidden: cancelling a running child keeps it in the
// sidebar — the operator stopped it deliberately and still needs to see it.
func TestCancelledChildNotHidden(t *testing.T) {
	sockPath := startHangingLLMServer(t)
	s := newTestSystem(t, sockPath, "explorer", "You are an explorer agent.")

	parentID := s.store.NewThread()
	childID := store.ChildThreadID(parentID)
	managed := s.threads.SpawnChild("Do the thing.", "explorer", childID, parentID, true)

	// Cancel once the child is registered as running, so the outcome is
	// "cancelled" rather than a race with a finished loop.
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, ok := s.threads.GetStatus(childID)
		if ok && status == StatusRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child never reached running (status %q, ok %v)", status, ok)
		}
		time.Sleep(5 * time.Millisecond)
	}

	s.threads.Cancel(childID)
	managed.Wait()

	if s.ThreadHidden()[childID] {
		t.Fatalf("cancelled child %q hidden", childID)
	}
}
