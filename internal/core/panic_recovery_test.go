package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"simplgent/internal/store"
)

// F3a: a panicking tool handler must come back as an error result instead of
// crashing the goroutine (and with it, the process).
func TestExecuteCancelablePanicReturnsError(t *testing.T) {
	result, err, ok := executeCancelable(context.Background(), func(map[string]any) (string, error) {
		panic("boom")
	}, map[string]any{})
	if !ok {
		t.Fatal("expected ok=true: a panic is a tool error, not a cancel")
	}
	if err == nil || !strings.Contains(err.Error(), "panic: boom") {
		t.Fatalf("want panic error, got result=%q err=%v", result, err)
	}
	if result != "" {
		t.Fatalf("want empty result, got %q", result)
	}
}

// F3b: a panic inside runLoop becomes a normal error exit — error event,
// stream closed, single-flight slot released — instead of killing the process.
func TestRunLoopPanicBecomesErrorExit(t *testing.T) {
	// nil LLM client: runLoop derefs it at GetModelContextWindow, which
	// injects a panic somewhere in the loop body without touching the network.
	s := newTestSystem(t, "/tmp/unused-llm.sock", "first", "You are a test agent.")
	s.llm = nil

	events, tid := s.HandleMessageWithContext(context.Background(), "hi", "")

	sawPanicError := false
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				if !sawPanicError {
					t.Fatal("stream closed without an error event carrying the panic")
				}
				if s.rootLog(tid).Active() {
					t.Fatal("single-flight slot still held after panic exit")
				}
				return
			}
			if ev.Type == "error" && strings.Contains(ev.Error, "panic") {
				sawPanicError = true
			}
		case <-time.After(5 * time.Second):
			t.Fatal("stream did not close after the panic")
		}
	}
}

// F3c: a panicking child loop still finishes the managed thread — status
// stopped, Wait returns an error — so the parent cannot wedge on it.
func TestSpawnChildPanicFinishesChild(t *testing.T) {
	s := newTestSystem(t, "/tmp/unused-llm.sock", "first", "You are a test agent.")
	s.llm = nil

	parentID := s.store.NewThread()
	childID := store.ChildThreadID(parentID)
	mt := s.threads.SpawnChild("do something", "first", childID, parentID, false)

	resCh := make(chan ThreadResult, 1)
	go func() { resCh <- mt.Wait() }()
	select {
	case res := <-resCh:
		if res.Error == nil || !strings.Contains(res.Error.Error(), "panic") {
			t.Fatalf("want panic error result, got %+v", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("child thread did not finish after the panic")
	}
	if st, ok := s.threads.GetStatus(childID); !ok || st != StatusStopped {
		t.Fatalf("child status = %v (found=%v), want stopped", st, ok)
	}
}
