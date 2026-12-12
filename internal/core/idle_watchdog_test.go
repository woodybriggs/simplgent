package core

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// P2-11: a turn that makes no progress while holding the single-flight
// slot must fail with a clear error instead of wedging forever.
func TestIdleTurnWatchdogFailsStalledTurn(t *testing.T) {
	orig := turnIdleTimeout
	turnIdleTimeout = 200 * time.Millisecond
	defer func() { turnIdleTimeout = orig }()

	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		<-block // model never answers: no chunks, no completion
	}, nil)
	tid := s.store.NewThread()

	events, _ := s.HandleMessageWithContext(context.Background(), "hi", tid)
	seen := waitFor(t, events, "error")
	waitClosed(t, events)

	var sawWatchdog bool
	for _, ev := range seen {
		if ev.Type == "error" && strings.Contains(ev.Error, "idle-turn watchdog") {
			sawWatchdog = true
		}
	}
	if !sawWatchdog {
		t.Fatalf("no watchdog error event; saw %+v", seen)
	}
	if s.rootLog(tid).Active() {
		t.Fatal("single-flight slot still held after watchdog trip")
	}
}

// The watchdog must pause while a tool executes: a long tool run is
// legitimate silence, not a stall.
func TestIdleWatchdogPausesDuringToolExecution(t *testing.T) {
	orig := turnIdleTimeout
	turnIdleTimeout = 250 * time.Millisecond
	defer func() { turnIdleTimeout = orig }()

	release := make(chan struct{})
	time.AfterFunc(900*time.Millisecond, func() { close(release) }) // 3.6x the idle window
	var calls atomic.Int32
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1)%2 == 1 {
			sse(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"slow","arguments":"{}"}}]}}]}`)
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}, release)
	tid := s.store.NewThread()

	events, _ := s.HandleMessageWithContext(context.Background(), "run it", tid)
	seen := waitFor(t, events, "done")
	waitClosed(t, events)
	for _, ev := range seen {
		if ev.Type == "error" && strings.Contains(ev.Error, "watchdog") {
			t.Fatalf("watchdog tripped during a legitimate tool wait: %+v", ev)
		}
	}
	if got := toolResultFor(seen, "call_1"); got != "finished" {
		t.Fatalf("tool result %q, want finished", got)
	}
}

// P2-11 telemetry: a re-entry through the exit gate is observable in the
// log with its pending count.
func TestExitGateReentryIsLogged(t *testing.T) {
	var logBuf bytes.Buffer
	var queued atomic.Bool
	var s *System
	tid := ""
	handler := func(w http.ResponseWriter, r *http.Request) {
		if !queued.Swap(true) {
			// First attempt: queue work for the gate to find, then fail
			// retryably so runLoop returns an error into FinishTurn.
			s.QueueMessage(tid, "queued mid-turn")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`)
		sse(w, "[DONE]")
	}
	s = newCancelTestSystem(t, handler, nil)
	s.logWriter = &logBuf
	tid = s.store.NewThread()

	events, _ := s.HandleMessageWithContext(context.Background(), "go", tid)
	waitFor(t, events, "done")
	waitClosed(t, events)
	if got := logBuf.String(); !strings.Contains(got, "exit gate re-entry: pending=1") {
		t.Fatalf("exit-gate re-entry not logged; log follows: %s", got)
	}
}
