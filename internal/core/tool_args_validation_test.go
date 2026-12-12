package core

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"simplgent/internal/store"
)

// malformedArgsHandler serves two canned responses: the first carries one
// tool call with the given arguments, the second is the final text answer
// that closes the turn.
func malformedArgsHandler(t *testing.T, toolName, args string) http.HandlerFunc {
	t.Helper()
	var n atomic.Int32
	return func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			sse(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"`+toolName+`","arguments":`+strconv.Quote(args)+`}}]}}]}`)
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}
}

// P0-5: malformed JSON arguments to a typed tool (do_task) must not spawn a
// child with empty args. The model gets an "invalid JSON arguments" tool
// result, the tool never runs, no child thread exists, and the turn keeps
// going to its final answer without an error event.
func TestMalformedTypedToolArgsYieldErrorResultNotExecution(t *testing.T) {
	handler := malformedArgsHandler(t, "do_task", `{"agent":"first","task":`)
	s := newCancelTestSystem(t, handler, nil)
	tid := s.store.NewThread()

	events, _ := s.HandleMessageWithContext(context.Background(), "go", tid)
	seen := waitFor(t, events, "done")
	waitClosed(t, events)

	got := toolResultFor(seen, "call_1")
	if !strings.Contains(got, "invalid JSON arguments for do_task") {
		t.Fatalf("tool result = %q, want invalid-JSON error", got)
	}
	if children := s.threads.All(); len(children) != 0 {
		t.Fatalf("do_task executed with empty args: %d child thread(s) spawned", len(children))
	}
	for _, ev := range seen {
		if ev.Type == "error" {
			t.Fatalf("unexpected error event in turn: %+v", ev)
		}
	}

	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	for _, m := range hist {
		if m.Role != "tool" {
			continue
		}
		text, _, _ := store.PartsToLLM(m.Content)
		stored = text
	}
	if !strings.Contains(stored, "invalid JSON arguments for do_task") {
		t.Fatalf("stored tool result = %q, want invalid-JSON error", stored)
	}
}

// P0-5: malformed JSON arguments to a registry (generic) tool must not run
// the tool with nil args. Same contract as the typed path: model-visible
// error result, no execution, turn continues.
func TestMalformedGenericToolArgsYieldErrorResultNotExecution(t *testing.T) {
	handler := malformedArgsHandler(t, "slow", `{"command":`)
	s := newCancelTestSystem(t, handler, nil)
	ran := false
	tool, _ := s.tools.Get("slow")
	tool.Execute = func(map[string]any) (string, error) { ran = true; return "finished", nil }
	tid := s.store.NewThread()

	events, _ := s.HandleMessageWithContext(context.Background(), "go", tid)
	seen := waitFor(t, events, "done")
	waitClosed(t, events)

	got := toolResultFor(seen, "call_1")
	if !strings.Contains(got, "invalid JSON arguments for slow") {
		t.Fatalf("tool result = %q, want invalid-JSON error", got)
	}
	if ran {
		t.Fatal("generic tool executed with malformed args")
	}
	for _, ev := range seen {
		if ev.Type == "error" {
			t.Fatalf("unexpected error event in turn: %+v", ev)
		}
	}
}

// P0-5 empty-arguments contract: models may omit arguments (or send "") for
// no-arg tools. That must keep working — the tool runs with nil args instead
// of being rejected as malformed JSON.
func TestEmptyGenericToolArgsStillExecute(t *testing.T) {
	handler := malformedArgsHandler(t, "slow", "")
	s := newCancelTestSystem(t, handler, nil)
	var got map[string]any
	tool, _ := s.tools.Get("slow")
	tool.Execute = func(a map[string]any) (string, error) { got = a; return "ran", nil }
	tid := s.store.NewThread()

	events, _ := s.HandleMessageWithContext(context.Background(), "go", tid)
	seen := waitFor(t, events, "done")
	waitClosed(t, events)

	if res := toolResultFor(seen, "call_1"); res != "ran" {
		t.Fatalf("tool result = %q, want %q", res, "ran")
	}
	// The empty-arguments contract still holds: an omitted/empty arguments
	// object must not be rejected — the tool runs with nothing beyond the
	// thread_meta that dispatch now injects on every call.
	if len(got) != 1 {
		t.Fatalf("args for empty-arguments call = %#v, want only thread_meta", got)
	}
	if got["thread_meta"] == nil {
		t.Fatalf("args for empty-arguments call = %#v, want thread_meta injected", got)
	}
}

// P0-5 empty-arguments contract on the typed path: compact_history takes no
// required arguments and defaults keep_last, so "" must keep reaching the
// tool (defaulting path) instead of failing JSON validation.
func TestEmptyTypedToolArgsStillExecute(t *testing.T) {
	handler := malformedArgsHandler(t, "compact_history", "")
	s := newCancelTestSystem(t, handler, nil)
	tid := s.store.NewThread()

	events, _ := s.HandleMessageWithContext(context.Background(), "go", tid)
	seen := waitFor(t, events, "done")
	waitClosed(t, events)

	got := toolResultFor(seen, "call_1")
	if got == "" {
		t.Fatal("no tool_result event for compact_history")
	}
	if strings.Contains(got, "invalid JSON arguments") {
		t.Fatalf("empty arguments rejected: %q", got)
	}
	for _, ev := range seen {
		if ev.Type == "error" {
			t.Fatalf("unexpected error event in turn: %+v", ev)
		}
	}
}
