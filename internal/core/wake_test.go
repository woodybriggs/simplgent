package core

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// waitForCalls polls until at least n LLM request bodies have been recorded.
func waitForCalls(t *testing.T, mu *sync.Mutex, bodies *[]string, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := len(*bodies)
		mu.Unlock()
		if got >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("timed out waiting for %d LLM calls, got %d", n, len(*bodies))
}

// TestHandleMessageJoinReturnsInFlightStream verifies single-flight
// (design §4.5): a HandleMessage during an active turn must return that
// turn's stream (one consumer per root), append the message losslessly to
// the log, and the turn's exit gate must fold the message into a follow-up
// LLM call before the stream closes.
func TestHandleMessageJoinReturnsInFlightStream(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	var bodies []string
	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		block := len(bodies) == 1 // first call blocks until released
		mu.Unlock()
		if block {
			<-release
		}
		sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`)
		sse(w, "[DONE]")
	}
	s := newCancelTestSystem(t, handler, nil)
	tid := s.store.NewThread()

	events1, _ := s.HandleMessageWithContext(context.Background(), "first", tid)
	// First call in flight ⇒ the turn holds the slot (handler blocked).
	waitForCalls(t, &mu, &bodies, 1)

	events2, _ := s.HandleMessageWithContext(context.Background(), "second", tid)
	if events2 != events1 {
		t.Fatal("HandleMessage during an active turn must return the in-flight stream")
	}

	close(release)
	waitClosed(t, events1)

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("LLM calls = %d, want 2 (exit gate must re-enter for the joined message)", len(bodies))
	}
	if !strings.Contains(bodies[1], "first") || !strings.Contains(bodies[1], "second") {
		t.Fatalf("continuation request missing joined messages: %s", bodies[1])
	}
}

// TestSupervisorContinuationProcessesQueuedMessage verifies the idle wake
// path (F5): work queued after the turn ended and the stream closed must
// be picked up by the wake supervisor and processed without user input.
func TestSupervisorContinuationProcessesQueuedMessage(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	s := newCancelTestSystem(t, captureLLMHandler(&bodies, &mu, "answer"), nil)
	tid := s.store.NewThread()

	events, _ := s.HandleMessageWithContext(context.Background(), "first", tid)
	waitFor(t, events, "done")
	waitClosed(t, events) // turn over: slot released, stream closed

	// Queue work while idle — no user message, no attached consumer.
	s.QueueMessage(tid, "queued while idle")

	waitForCalls(t, &mu, &bodies, 2)
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(bodies[1], "queued while idle") {
		t.Fatalf("supervisor continuation request missing queued message: %s", bodies[1])
	}
	// The continuation must not persist a phantom empty user message.
	assertNoEmptyUserMessage(t, s, tid)
}

// TestCancelReleasesSingleFlightSlot verifies that cancellation runs
// EndTurn: after the cancelled stream closes, the slot must be free so a
// fresh HandleMessage claims a new turn instead of joining a dead stream.
func TestCancelReleasesSingleFlightSlot(t *testing.T) {
	var calls int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			<-r.Context().Done() // first call blocks until cancel
			return
		}
		sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`)
		sse(w, "[DONE]")
	}
	s := newCancelTestSystem(t, handler, nil)
	tid := s.store.NewThread()

	ctx, cancel := context.WithCancel(context.Background())
	events1, _ := s.HandleMessageWithContext(ctx, "first", tid)

	// Wait for the first handler entry so cancel lands mid-turn.
	deadline := time.Now().Add(3 * time.Second)
	for atomic.LoadInt32(&calls) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("first LLM call never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	waitClosed(t, events1) // close happens after EndTurn ⇒ slot released

	events2, _ := s.HandleMessageWithContext(context.Background(), "second", tid)
	if events2 == events1 {
		t.Fatal("post-cancel HandleMessage must claim a fresh stream, not join the closed one")
	}
	waitFor(t, events2, "done")
	waitClosed(t, events2)

	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("LLM calls = %d, want 2 (second turn must run its own request)", got)
	}
}

// assertNoEmptyUserMessage fails if the thread's persisted history contains
// a user message with no content — the phantom empty user message a
// continuation must never write (design §4.5: entry-continue carries no
// synthetic user message; store.PartsFromUser("") returns nil).
func assertNoEmptyUserMessage(t *testing.T, s *System, tid string) {
	t.Helper()
	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	for i, m := range hist {
		if m.Role == "user" && len(m.Content) == 0 {
			t.Fatalf("phantom empty user message at history index %d (a continuation must not persist one)", i)
		}
	}
}

// TestHandleMessageEmptyResumesQueuedWorkWithoutPhantom covers the server's
// resume primitive (design §4.7): HandleMessage("") with queued work must
// fold the queue into one LLM call and persist it as a real user message —
// never a phantom empty one.
func TestHandleMessageEmptyResumesQueuedWorkWithoutPhantom(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	s := newCancelTestSystem(t, captureLLMHandler(&bodies, &mu, "answer"), nil)
	tid := s.store.NewThread()

	// Queued before any turn: no continuation is running, so the resume
	// deterministically owns the work (a fast supervisor could win the
	// race instead — either way the assertions below hold: one call, the
	// queued text folded, no phantom).
	s.QueueMessage(tid, "resume me")

	events, got := s.HandleMessage("", tid)
	if got != tid {
		t.Fatalf("threadID = %q, want %q", got, tid)
	}
	waitFor(t, events, "done")
	waitClosed(t, events)

	mu.Lock()
	if len(bodies) != 1 {
		mu.Unlock()
		t.Fatalf("LLM calls = %d, want 1 (the resume must fold the queue)", len(bodies))
	}
	if !strings.Contains(bodies[0], "resume me") {
		mu.Unlock()
		t.Fatalf("resume request missing queued work: %s", bodies[0])
	}
	mu.Unlock()
	assertNoEmptyUserMessage(t, s, tid)
}

// TestHandleMessageEmptyIdleIsNoOp: resuming a quiet root with nothing to
// do emits done and returns without calling the LLM — no empty
// continuation turns.
func TestHandleMessageEmptyIdleIsNoOp(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	s := newCancelTestSystem(t, captureLLMHandler(&bodies, &mu, "answer"), nil)
	tid := s.store.NewThread()

	events, _ := s.HandleMessage("", tid)
	waitFor(t, events, "done")
	waitClosed(t, events)

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 0 {
		t.Fatalf("LLM calls = %d, want 0 (an idle empty HandleMessage must not start a turn)", len(bodies))
	}
}

// TestThreadBusyAndWakeableWork pins the observability predicates the
// consumers rely on (design §4.7 server resume, §4.8 risk 1 TUI poll):
// ThreadBusy is true only while a turn holds the slot; hasWakeableWork
// covers queued events as well, and both go quiet after the stream closes.
func TestThreadBusyAndWakeableWork(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	var bodies []string
	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		block := len(bodies) == 1 // first call blocks until released
		mu.Unlock()
		if block {
			<-release
		}
		sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`)
		sse(w, "[DONE]")
	}
	s := newCancelTestSystem(t, handler, nil)
	tid := s.store.NewThread()

	if s.ThreadBusy(tid) || s.hasWakeableWork(tid) {
		t.Fatal("fresh thread must be quiet: not busy, no work")
	}

	events, _ := s.HandleMessageWithContext(context.Background(), "hi", tid)
	waitForCalls(t, &mu, &bodies, 1)
	if !s.ThreadBusy(tid) || !s.hasWakeableWork(tid) {
		t.Fatal("an in-flight turn must report busy and wakeable")
	}

	// Work queued during the turn is wakeable — the exit gate owns it.
	s.QueueMessage(tid, "more")
	if !s.hasWakeableWork(tid) {
		t.Fatal("a queued event must count as wakeable work")
	}

	close(release)
	waitClosed(t, events)
	if s.ThreadBusy(tid) {
		t.Fatal("stream closed ⇒ the slot must be released")
	}
	if s.hasWakeableWork(tid) {
		t.Fatal("exit gate folded the queue; the root must be quiet")
	}
}
