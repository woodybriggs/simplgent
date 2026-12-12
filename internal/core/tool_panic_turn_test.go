package core

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// P2-13: a panicking tool handler inside a real turn must surface as a
// tool error result (the model sees it), let the turn finish, and release
// the single-flight slot — process, turn, and slot all survive.
func TestToolPanicInTurnIsErrorResultAndReleasesSlot(t *testing.T) {
	var calls atomic.Int32
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			sse(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"slow","arguments":"{}"}}]}}]}`)
		} else {
			sse(w, `{"choices":[{"delta":{"content":"recovered"}}]}`)
		}
		sse(w, "[DONE]")
	}, nil)
	tool, _ := s.tools.Get("slow")
	tool.Execute = func(map[string]any) (string, error) { panic("boom") }
	tid := s.store.NewThread()

	events, _ := s.HandleMessageWithContext(context.Background(), "go", tid)
	seen := waitFor(t, events, "done")
	waitClosed(t, events)

	got := toolResultFor(seen, "call_1")
	if !strings.Contains(got, "panic: boom") {
		t.Fatalf("tool result %q missing panic error", got)
	}
	if s.rootLog(tid).Active() {
		t.Fatal("single-flight slot still held after tool panic")
	}
	for _, ev := range seen {
		if ev.Type == "error" {
			t.Fatalf("unexpected error event in turn: %+v", ev)
		}
	}
}
