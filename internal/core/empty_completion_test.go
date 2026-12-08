package core

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"simplgent/internal/store"
)

// emptyHandler serves main-model responses in order from bodies; each call
// pops the next response. Summarizer prompts never arrive in these tests.
func emptyHandler(t *testing.T, responses []string) (http.HandlerFunc, func() int) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "conversation summarizer") {
			http.Error(w, "unexpected summarizer call", http.StatusInternalServerError)
			return
		}
		mu.Lock()
		i := n
		n++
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
	}
}

// TestEmptyCompletionRetried verifies that a completion with neither text nor
// tool calls is retried rather than returned as the turn's answer: the second
// response wins and the history holds exactly one assistant message.
func TestEmptyCompletionRetried(t *testing.T) {
	handler, calls := emptyHandler(t, []string{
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

// TestEmptyCompletionFailsAfterRetries verifies that persistently empty
// responses fail the turn with an error after maxEmptyRetries instead of
// returning an empty answer, and that no empty assistant message is stored.
func TestEmptyCompletionFailsAfterRetries(t *testing.T) {
	empty := `{"choices":[{"delta":{"role":"assistant","content":""}}]}`
	responses := make([]string, 0, maxEmptyRetries+1)
	for i := 0; i <= maxEmptyRetries; i++ {
		responses = append(responses, empty)
	}
	handler, calls := emptyHandler(t, responses)
	s := newCancelTestSystem(t, handler, nil)

	events, tid := s.HandleMessage("go", "")
	seen := waitFor(t, events, "error")
	waitClosed(t, events)

	var errMsg string
	for _, ev := range seen {
		if ev.Type == "error" {
			errMsg = ev.Error
		}
	}
	if !strings.Contains(errMsg, "empty response") {
		t.Errorf("error event = %q, want mention of empty response", errMsg)
	}
	if got, want := calls(), maxEmptyRetries+1; got != want {
		t.Errorf("model calls = %d, want %d (initial + %d retries)", got, want, maxEmptyRetries)
	}

	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].Role != "user" {
		t.Fatalf("history = %d messages (first role %s), want only the user message", len(hist), hist[0].Role)
	}
}
