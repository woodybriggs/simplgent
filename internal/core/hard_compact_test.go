package core

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"simplgent/internal/store"
)

// seedStoredThread creates a thread with n stored user messages so that a
// compaction with keepLast=10 has real work to do. Returns the thread ID.
func seedStoredThread(t *testing.T, s *System, n int) string {
	t.Helper()
	tid := s.store.NewThread()
	for i := 0; i < n; i++ {
		if err := s.store.Append(tid, store.StoredMessage{
			Role:    "user",
			Content: store.PartsFromUser("background step with content worth summarizing later"),
		}); err != nil {
			t.Fatalf("seeding history: %v", err)
		}
	}
	return tid
}

// TestHardCompactWhenWindowNearlyFull drives runLoop through the hard-
// fallback path: the first response reports usage above hardCompactPct, so
// the next iteration must compact before building the prompt, and the turn
// must finish without an error.
//
// The fake socket has no /v1/models endpoint, so GetModelContextWindow
// returns 0 and the default window (128000) applies: hard = 115200,
// soft = 25600.
func TestHardCompactWhenWindowNearlyFull(t *testing.T) {
	var mu sync.Mutex
	var mainBodies []string
	summaryCalls := 0

	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "conversation summarizer") {
			mu.Lock()
			summaryCalls++
			mu.Unlock()
			sse(w, `{"choices":[{"delta":{"content":"EARLIER-WORK-SUMMARY"}}]}`)
			sse(w, "[DONE]")
			return
		}
		mu.Lock()
		mainBodies = append(mainBodies, string(body))
		n := len(mainBodies)
		mu.Unlock()
		if n == 1 {
			// First turn: a tool call whose reported usage is already above
			// the hard threshold.
			sse(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"slow","arguments":"{}"}}]}}],"usage":{"prompt_tokens":120000,"completion_tokens":1,"total_tokens":120001}}`)
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}],"usage":{"prompt_tokens":500,"completion_tokens":1,"total_tokens":501}}`)
		}
		sse(w, "[DONE]")
	}

	release := make(chan struct{})
	close(release) // the "slow" tool returns immediately
	s := newCancelTestSystem(t, handler, release)
	tid := seedStoredThread(t, s, 20)

	events, _ := s.HandleMessage("go", tid)
	waitFor(t, events, "done")
	waitClosed(t, events)

	mu.Lock()
	defer mu.Unlock()
	if summaryCalls != 1 {
		t.Errorf("summarizer calls = %d, want 1", summaryCalls)
	}
	if len(mainBodies) != 2 {
		t.Fatalf("main model calls = %d, want 2", len(mainBodies))
	}
	final := mainBodies[1]
	if !strings.Contains(final, "EARLIER-WORK-SUMMARY") {
		t.Error("prompt after hard compaction missing the summary")
	}
	if strings.Contains(final, "consider calling compact_history") {
		t.Error("prompt after hard compaction still carries the soft hint")
	}

	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatal(err)
	}
	text, _, _ := store.PartsToLLM(hist[0].Content)
	if !strings.Contains(text, store.CompactionPrefix) {
		t.Errorf("history not compacted; first message %q", truncate(text, 80))
	}
}

// TestHardCompactFailureFallsBackToHint verifies that a failing hard
// compaction never fails the turn: runLoop falls through to the soft hint
// and the turn completes normally.
func TestHardCompactFailureFallsBackToHint(t *testing.T) {
	var mu sync.Mutex
	var mainBodies []string

	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "conversation summarizer") {
			http.Error(w, "summarizer unavailable", http.StatusInternalServerError)
			return
		}
		mu.Lock()
		mainBodies = append(mainBodies, string(body))
		n := len(mainBodies)
		mu.Unlock()
		if n == 1 {
			sse(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"slow","arguments":"{}"}}]}}],"usage":{"prompt_tokens":120000,"completion_tokens":1,"total_tokens":120001}}`)
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}],"usage":{"prompt_tokens":500,"completion_tokens":1,"total_tokens":501}}`)
		}
		sse(w, "[DONE]")
	}

	release := make(chan struct{})
	close(release)
	s := newCancelTestSystem(t, handler, release)
	tid := seedStoredThread(t, s, 20)

	events, _ := s.HandleMessage("go", tid)
	seen := waitFor(t, events, "done")
	waitClosed(t, events)
	for _, ev := range seen {
		if ev.Type == "error" {
			t.Fatalf("turn failed after compaction error: %s", ev.Error)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(mainBodies) != 2 {
		t.Fatalf("main model calls = %d, want 2", len(mainBodies))
	}
	if !strings.Contains(mainBodies[1], "consider calling compact_history") {
		t.Error("soft hint missing after hard compaction failure")
	}

	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatal(err)
	}
	text, _, _ := store.PartsToLLM(hist[0].Content)
	if strings.Contains(text, store.CompactionPrefix) {
		t.Errorf("history should not be compacted after failure; first message %q", truncate(text, 80))
	}
}
