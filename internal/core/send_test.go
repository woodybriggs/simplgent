package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"simplgent/internal/llm"
	"simplgent/internal/store"
)

// startGatedLLMServer is startLLMServer (thread_manager_test.go) with a
// gate: the handler blocks until release is closed. This keeps spawned
// threads in StatusRunning so Send/unregister timing is deterministic.
func startGatedLLMServer(t *testing.T, release <-chan struct{}, text string) string {
	t.Helper()

	short, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	sockPath := filepath.Join(short, "test.llm.sock")

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming not supported", http.StatusInternalServerError)
			return
		}
		for _, ch := range text {
			chunk := llm.StreamChunk{
				Choices: []llm.StreamChoice{{
					Delta: llm.StreamDelta{Content: string(ch)},
				}},
			}
			data, _ := json.Marshal(chunk)
			fmt.Fprintf(w, "data: %s", data)
			fmt.Fprintln(w)
			fmt.Fprintln(w)
			flusher.Flush()
		}
		fmt.Fprintf(w, "data: [DONE]")
		fmt.Fprintln(w)
		fmt.Fprintln(w)
		flusher.Flush()
	})

	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() {
		server.Close()
		os.Remove(sockPath)
	})
	return sockPath
}

// TestSendLifecycle covers the full cross-thread routing contract: spawn
// registers the child's log up front, Send to a running child lands in the
// exact-key log, unregister-on-close makes a post-mortem Send fail loudly,
// and the root conversation's log (not in tm.threads) survives the child.
func TestSendLifecycle(t *testing.T) {
	release := make(chan struct{})
	sockPath := startGatedLLMServer(t, release, "Done!")
	s := newTestSystem(t, sockPath, "explorer", "You are an explorer.")
	var releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(closeRelease) // unblock the gated handler even on early t.Fatal

	parentID := s.store.NewThread()
	s.logFor(parentID) // HandleMessage-style root registration
	childID := store.ChildThreadID(parentID)

	mt := s.threads.SpawnChild("Do something", "explorer", childID, parentID, false)

	// Registered up front: the log exists while the child is still blocked
	// in its first LLM call — a Send here must park, not fail.
	childLog := s.eventLogs.Get(childID)
	if childLog == nil {
		t.Fatal("spawn must register the child's EventLog before the loop starts")
	}

	if err := s.threads.Send(childID, Event{
		Kind:  EventCrossThread,
		From:  parentID,
		Cross: &CrossMessage{From: parentID, Type: "text", Content: "hello"},
	}); err != nil {
		t.Fatalf("Send to a running child must succeed: %v", err)
	}
	evs := childLog.DrainByKind(EventCrossThread)
	if len(evs) != 1 || evs[0].Cross == nil || evs[0].Cross.Content != "hello" {
		t.Fatalf("child log: got %d events, want 1 cross-thread 'hello'", len(evs))
	}
	if evs[0].From != parentID {
		t.Fatalf("event From = %q, want %q", evs[0].From, parentID)
	}

	// Let the child finish; Wait returns only after unregister-on-close ran.
	closeRelease()
	select {
	case <-mt.done:
	case <-time.After(10 * time.Second):
		t.Fatal("child did not finish")
	}
	if got := s.eventLogs.Get(childID); got != nil {
		t.Fatal("child's EventLog must be unregistered on thread close")
	}
	if err := s.threads.Send(childID, Event{Kind: EventCrossThread, Cross: &CrossMessage{Type: "text"}}); !errors.Is(err, ErrThreadNotFound) {
		t.Fatalf("Send to a finished thread must fail with ErrThreadNotFound, got %v", err)
	}

	// The root log is process-lifetime (roots are not in tm.threads).
	if s.eventLogs.Get(parentID) == nil {
		t.Fatal("root's EventLog must outlive a child's close")
	}
	if err := s.threads.Send(parentID, Event{Kind: EventCrossThread, Cross: &CrossMessage{Type: "text", Content: "still here"}}); err != nil {
		t.Fatalf("Send to the root after child close must still succeed: %v", err)
	}
}

// TestSendUnknownTargetFails: never-registered IDs return
// ErrThreadNotFound and must not silently create an orphan log.
func TestSendUnknownTargetFails(t *testing.T) {
	s := &System{}
	s.threads = NewThreadManager(s)

	err := s.threads.Send("ghost", Event{Kind: EventCrossThread, Cross: &CrossMessage{Type: "text"}})
	if !errors.Is(err, ErrThreadNotFound) {
		t.Fatalf("Send to an unregistered thread must fail with ErrThreadNotFound, got %v", err)
	}
	if s.eventLogs.Get("ghost") != nil {
		t.Fatal("a failed Send must not create a log")
	}
}

// TestSendNoKeyNormalization pins design §4.4: Send addresses the exact
// thread. "root.child" must not reach the "root" log even when root exists.
func TestSendNoKeyNormalization(t *testing.T) {
	s := &System{}
	s.threads = NewThreadManager(s)
	s.logFor("root")

	err := s.threads.Send("root.child", Event{Kind: EventCrossThread, Cross: &CrossMessage{Type: "text"}})
	if !errors.Is(err, ErrThreadNotFound) {
		t.Fatalf("Send must not normalize root.child to a registered root, got %v", err)
	}
	if n := s.eventLogs.Get("root").Pending(); n != 0 {
		t.Fatalf("root log received %d events from an unnormalized Send, want 0", n)
	}
}

// TestSendParksForRegisteredNotStartedThread: a thread registered in
// tm.threads but with no log yet (loop not started) receives losslessly —
// the event is parked until the loop's first drain (design §4.4).
func TestSendParksForRegisteredNotStartedThread(t *testing.T) {
	s := &System{}
	s.threads = NewThreadManager(s)
	id := "root.background"

	s.threads.mu.Lock()
	s.threads.threads[id] = &ManagedThread{ID: id, Status: StatusRunning, done: make(chan struct{})}
	s.threads.mu.Unlock()

	if err := s.threads.Send(id, Event{Kind: EventCrossThread, Cross: &CrossMessage{Type: "text", Content: "parked"}}); err != nil {
		t.Fatalf("Send to a registered, not-yet-started thread must succeed: %v", err)
	}
	log := s.eventLogs.Get(id)
	if log == nil {
		t.Fatal("Send must get-or-create the log for a registered thread")
	}
	evs := log.Drain()
	if len(evs) != 1 || evs[0].Cross.Content != "parked" {
		t.Fatalf("parked event: got %d events, want 1 'parked'", len(evs))
	}
}

// TestSendToStoppedThreadFails: a stopped thread with no log cannot
// receive — no silent parking for dead targets.
func TestSendToStoppedThreadFails(t *testing.T) {
	s := &System{}
	s.threads = NewThreadManager(s)
	id := "root.dead"

	s.threads.mu.Lock()
	s.threads.threads[id] = &ManagedThread{ID: id, Status: StatusStopped, done: make(chan struct{})}
	s.threads.mu.Unlock()

	err := s.threads.Send(id, Event{Kind: EventCrossThread, Cross: &CrossMessage{Type: "text"}})
	if !errors.Is(err, ErrThreadNotFound) {
		t.Fatalf("Send to a stopped thread must fail with ErrThreadNotFound, got %v", err)
	}
	if s.eventLogs.Get(id) != nil {
		t.Fatal("a failed Send must not create a log")
	}
}

// TestSendSignalsWake: a successful Send leaves exactly one wake token so
// an idle loop parked on Wake() re-enters.
func TestSendSignalsWake(t *testing.T) {
	s := &System{}
	s.threads = NewThreadManager(s)
	s.logFor("t1")

	if err := s.threads.Send("t1", Event{Kind: EventCrossThread, Cross: &CrossMessage{Type: "text"}}); err != nil {
		t.Fatalf("Send must succeed: %v", err)
	}
	select {
	case <-s.eventLogs.Get("t1").Wake():
	default:
		t.Fatal("Send must signal the wake channel")
	}
}

// TestSendRacingUnregisterIsSafe: concurrent Sends racing an Unregister
// never panic or race (run with -race). A Send may append to the orphaned
// log — that window is documented as harmless (design §4.4).
func TestSendRacingUnregisterIsSafe(t *testing.T) {
	s := &System{}
	s.threads = NewThreadManager(s)
	id := "racy"

	s.threads.mu.Lock()
	s.threads.threads[id] = &ManagedThread{ID: id, Status: StatusRunning, done: make(chan struct{})}
	s.threads.mu.Unlock()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = s.threads.Send(id, Event{Kind: EventCrossThread, Cross: &CrossMessage{Type: "text"}})
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.eventLogs.Unregister(id)
	}()
	wg.Wait()
}
