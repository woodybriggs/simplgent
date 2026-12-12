package core

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"simplgent/internal/store"
)

// emptyHandler serves main-model responses in order from responses; each call
// pops the next response. It also records every request body, returned by the
// captured accessor. Summarizer prompts never arrive in these tests. Safe for
// concurrent use: all state is guarded by the same mutex.
func emptyHandler(t *testing.T, responses []string) (http.HandlerFunc, func() int, func() []string) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	var bodies []string
	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "conversation summarizer") {
			http.Error(w, "unexpected summarizer call", http.StatusInternalServerError)
			return
		}
		mu.Lock()
		i := n
		n++
		bodies = append(bodies, string(body))
		mu.Unlock()
		if i >= len(responses) {
			t.Errorf("unexpected extra model call #%d", i+1)
			http.Error(w, "no more canned responses", http.StatusInternalServerError)
			return
		}
		sse(w, responses[i])
		sse(w, "[DONE]")
	}
	return handler, func() int {
			mu.Lock()
			defer mu.Unlock()
			return n
		}, func() []string {
			mu.Lock()
			defer mu.Unlock()
			out := make([]string, len(bodies))
			copy(out, bodies)
			return out
		}
}

// TestEmptyCompletionRetried verifies that a completion with neither text nor
// tool calls forces a follow-up turn rather than being returned as the turn's
// answer: the second response wins, the follow-up request carries the empty-
// response nudge (injected on every empty, no retry budget), the nudge is
// never persisted, and history holds exactly one assistant message.
func TestEmptyCompletionRetried(t *testing.T) {
	handler, calls, bodies := emptyHandler(t, []string{
		`{"choices":[{"delta":{"role":"assistant","content":""}}]}`,
		`{"choices":[{"delta":{"content":"recovered"}}]}`,
	})
	s := newCancelTestSystem(t, handler, nil)

	events, tid := s.HandleMessage("go", "")
	waitFor(t, events, "done")
	waitClosed(t, events)

	if got := calls(); got != 2 {
		t.Errorf("model calls = %d, want 2 (1 empty + 1 retry)", got)
	}
	reqs := bodies()
	if len(reqs) != 2 {
		t.Fatalf("captured request bodies = %d, want 2", len(reqs))
	}
	if !strings.Contains(reqs[1], "previous response was empty") {
		t.Errorf("second request lacks the forced-turn nudge")
	}
	if strings.Contains(reqs[0], "previous response was empty") {
		t.Errorf("first request unexpectedly contains the forced-turn nudge")
	}

	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 2 {
		t.Fatalf("history messages = %d, want 2 (user + assistant)", len(hist))
	}
	if hist[0].Role != "user" || hist[1].Role != "assistant" {
		t.Fatalf("unexpected roles: %s, %s", hist[0].Role, hist[1].Role)
	}
	text, _, _ := store.PartsToLLM(hist[1].Content)
	if text != "recovered" {
		t.Errorf("assistant text = %q, want %q", text, "recovered")
	}
}

// TestEmptyCompletionNudgesCapped verifies the F7 nudge budget: at most
// maxEmptyNudges (3) follow-up nudges are injected for consecutive empty
// completions, and a further empty response fails the turn with a clear
// error instead of nudging forever. Four empties must produce four model
// calls, a nudge in requests 2-4, an error event naming the count, and no
// persisted assistant message (a failed turn persists nothing).
func TestEmptyCompletionNudgesCapped(t *testing.T) {
	empty := `{"choices":[{"delta":{"role":"assistant","content":""}}]}`
	handler, calls, bodies := emptyHandler(t, []string{
		empty,
		empty,
		empty,
		empty,
	})
	s := newCancelTestSystem(t, handler, nil)

	events, tid := s.HandleMessage("go", "")
	seen := waitFor(t, events, "error")
	waitClosed(t, events)

	if got, want := calls(), 4; got != want {
		t.Errorf("model calls = %d, want %d (3 nudged empties + 1 empty that trips the budget)", got, want)
	}
	reqs := bodies()
	if len(reqs) != 4 {
		t.Fatalf("captured request bodies = %d, want 4", len(reqs))
	}
	for i := 1; i < 4; i++ {
		if !strings.Contains(reqs[i], "previous response was empty") {
			t.Errorf("request %d lacks the forced-turn nudge", i+1)
		}
	}
	if strings.Contains(reqs[0], "previous response was empty") {
		t.Errorf("first request unexpectedly contains the forced-turn nudge")
	}

	var errMsg string
	for _, ev := range seen {
		if ev.Type == "error" {
			errMsg = ev.Error
		}
	}
	if !strings.Contains(errMsg, "4 consecutive empty responses") {
		t.Errorf("error event = %q, want it to name 4 consecutive empty responses", errMsg)
	}

	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 {
		t.Fatalf("history messages = %d, want 1 (user only; the failed turn persists nothing)", len(hist))
	}
	if hist[0].Role != "user" {
		t.Fatalf("unexpected role: %s", hist[0].Role)
	}
}
