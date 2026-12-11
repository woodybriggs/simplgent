package core

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// --- Inbox primitive (QueueMessage / DrainQueued) ---

func TestDrainQueuedJoinsFIFOAndClears(t *testing.T) {
	s := &System{}
	s.QueueMessage("thread-a", "first")
	s.QueueMessage("thread-a", "second")

	if got := s.DrainQueued("thread-a"); got != "first\nsecond" {
		t.Fatalf("drain = %q, want %q", got, "first\nsecond")
	}
	if got := s.DrainQueued("thread-a"); got != "" {
		t.Fatalf("second drain = %q, want empty (drain must clear)", got)
	}
}

func TestDrainQueuedIsolatedPerThread(t *testing.T) {
	s := &System{}
	s.QueueMessage("a", "for a")
	s.QueueMessage("b", "for b")

	if got := s.DrainQueued("a"); got != "for a" {
		t.Fatalf("drain a = %q, want %q", got, "for a")
	}
	if got := s.DrainQueued("b"); got != "for b" {
		t.Fatalf("drain b = %q, want %q", got, "for b")
	}
}

func TestQueueMessageNormalizesToRoot(t *testing.T) {
	s := &System{}
	// A view scoped to a child thread and the root's loop share one inbox.
	s.QueueMessage("root.child", "hello")
	if got := s.DrainQueued("root"); got != "hello" {
		t.Fatalf("root drain = %q, want %q", got, "hello")
	}
	s.QueueMessage("root", "world")
	if got := s.DrainQueued("root.child"); got != "world" {
		t.Fatalf("child drain = %q, want %q", got, "world")
	}
}

func TestQueueMessageSkipsBlank(t *testing.T) {
	s := &System{}
	s.QueueMessage("t", "   ")
	s.QueueMessage("t", "\n\t")
	if got := s.DrainQueued("t"); got != "" {
		t.Fatalf("drain = %q, want empty (blank messages dropped)", got)
	}
}

func TestQueueMessageLosslessUnderConcurrency(t *testing.T) {
	s := &System{}
	const n = 100
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s.QueueMessage("t", fmt.Sprintf("m%03d", i))
		}(i)
	}
	wg.Wait()
	if got := s.DrainQueued("t"); len(strings.Split(got, "\n")) != n {
		t.Fatalf("drained %d lines, want %d (inbox must be lossless)", len(strings.Split(got, "\n")), n)
	}
}

// --- runLoop injection ---

// captureLLMHandler returns a handler that records each request body and
// replies with the SSE text chunks from texts[call-1] (last entry repeats).
func captureLLMHandler(bodies *[]string, mu *sync.Mutex, texts ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		*bodies = append(*bodies, string(body))
		call := len(*bodies)
		mu.Unlock()
		text := texts[min(call, len(texts))-1]
		sse(w, fmt.Sprintf(`{"choices":[{"delta":{"content":%q}}]}`, text))
		sse(w, "[DONE]")
	}
}

// TestQueuedMessageInjectedBeforeFirstRequest verifies that messages queued
// before the turn starts are folded into the first LLM request and persisted.
func TestQueuedMessageInjectedBeforeFirstRequest(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	s := newCancelTestSystem(t, captureLLMHandler(&bodies, &mu, "answer"), nil)

	tid := s.store.NewThread()
	s.QueueMessage(tid, "queued question")

	events, _ := s.HandleMessageWithContext(context.Background(), "first question", tid)
	waitFor(t, events, "done")
	waitClosed(t, events)

	mu.Lock()
	if len(bodies) != 1 {
		mu.Unlock()
		t.Fatalf("LLM calls = %d, want 1", len(bodies))
	}
	if !strings.Contains(bodies[0], "first question") || !strings.Contains(bodies[0], "queued question") {
		mu.Unlock()
		t.Fatalf("first request missing messages: %s", bodies[0])
	}
	mu.Unlock()

	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatal(err)
	}
	wantRoles := []string{"user", "user", "assistant"}
	if len(hist) != len(wantRoles) {
		t.Fatalf("history len = %d, want %d: %+v", len(hist), len(wantRoles), hist)
	}
	for i, role := range wantRoles {
		if hist[i].Role != role {
			t.Fatalf("hist[%d].Role = %q, want %q (%+v)", i, hist[i].Role, role, hist)
		}
	}
	if !strings.Contains(hist[1].Content[0].Text, "queued question") {
		t.Fatalf("persisted queued message = %q", hist[1].Content[0].Text)
	}
}

// TestQueuedMessageStartsNextTurn verifies the final-path injection: a
// message queued while the first response is in flight ends the turn with
// turn_end (not done), starts a second LLM round in the same runLoop, and
// only then emits done.
func TestQueuedMessageStartsNextTurn(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	var s *System
	var tid string
	s = newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		call := len(bodies)
		mu.Unlock()
		if call == 1 {
			// Queue while the first response is in flight: this must be
			// picked up by the final-path check, not lost.
			s.QueueMessage(tid, "follow-up")
			sse(w, `{"choices":[{"delta":{"content":"one"}}]}`)
		} else {
			sse(w, `{"choices":[{"delta":{"content":"two"}}]}`)
		}
		sse(w, "[DONE]")
	}, nil)

	tid = s.store.NewThread()
	events, _ := s.HandleMessageWithContext(context.Background(), "start", tid)

	seen := waitFor(t, events, "done")
	waitClosed(t, events)

	// turn_end must precede the single done: the loop continued rather than
	// exiting after the first response.
	var turnEnds int
	for i, ev := range seen {
		if ev.Type == "turn_end" {
			turnEnds++
			if i == len(seen)-1 {
				t.Fatalf("turn_end is last event, want done after it: %+v", seen)
			}
		}
	}
	if turnEnds != 1 {
		t.Fatalf("turn_end count = %d, want 1; events: %+v", turnEnds, seen)
	}

	mu.Lock()
	if len(bodies) != 2 {
		mu.Unlock()
		t.Fatalf("LLM calls = %d, want 2", len(bodies))
	}
	if !strings.Contains(bodies[1], "follow-up") {
		mu.Unlock()
		t.Fatalf("second request missing queued message: %s", bodies[1])
	}
	mu.Unlock()

	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ role, contains string }{
		{"user", "start"},
		{"assistant", "one"},
		{"user", "follow-up"},
		{"assistant", "two"},
	}
	if len(hist) != len(want) {
		t.Fatalf("history len = %d, want %d: %+v", len(hist), len(want), hist)
	}
	for i, w := range want {
		if hist[i].Role != w.role || !strings.Contains(hist[i].Content[0].Text, w.contains) {
			t.Fatalf("hist[%d] = %q %q, want %q containing %q", i, hist[i].Role, hist[i].Content[0].Text, w.role, w.contains)
		}
	}
}
