package core

import (
	"net/http"
	"testing"
	"time"
)

// TestUsageEventEmittedAtTurnEnd drives the loop end-to-end: a final SSE
// usage chunk becomes a usage StreamEvent carrying the counts and the root
// thread ID (task 9b0bb8e1).
func TestUsageEventEmittedAtTurnEnd(t *testing.T) {
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`)
		// The usage chunk rides the same stream as the final content.
		sse(w, `{"usage":{"prompt_tokens":1200,"completion_tokens":340,"total_tokens":1540}}`)
		sse(w, "[DONE]")
	}, nil)

	root := s.store.NewThread()
	events, _ := s.HandleMessage("hi", root)
	seen := waitFor(t, events, "usage")

	var usage *StreamEvent
	for i := range seen {
		if seen[i].Type == "usage" {
			usage = &seen[i]
			break
		}
	}
	if usage == nil {
		t.Fatalf("usage event not found in: %+v", seen)
	}
	if usage.Usage == nil {
		t.Fatal("usage event carries no counts")
	}
	if usage.Usage.PromptTokens != 1200 || usage.Usage.CompletionTokens != 340 || usage.Usage.TotalTokens != 1540 {
		t.Fatalf("usage counts = %+v, want 1200/340/1540", usage.Usage)
	}
	if usage.ThreadID != root {
		t.Fatalf("usage ThreadID = %q, want root %q", usage.ThreadID, root)
	}

	waitClosed(t, events)
}

// TestNoUsageEventWithoutUsageChunk ensures the event is gated on real
// counts: a stream with no usage chunk must not emit a usage event with
// zeroed counts.
func TestNoUsageEventWithoutUsageChunk(t *testing.T) {
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`)
		sse(w, "[DONE]")
	}, nil)

	root := s.store.NewThread()
	events, _ := s.HandleMessage("hi", root)

	timeout := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return // stream closed with no usage event
			}
			if ev.Type == "usage" {
				t.Fatalf("unexpected usage event without a usage chunk: %+v", ev)
			}
		case <-timeout:
			t.Fatal("stream did not close")
		}
	}
}
