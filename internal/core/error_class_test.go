package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"simplgent/internal/llm"
	"simplgent/internal/store"
)

// P0-2: the exit gate's backoff is a pure function so the Retry-After
// contract (honor, cap, ignore for terminal errors) is testable without
// sleeping through real waits.
func TestErrorBackoff(t *testing.T) {
	retryAfter := &llm.APIError{}
	*retryAfter = llm.APIError{Status: 429, Retryable: true, RetryAfter: 5 * time.Second}
	hostile := &llm.APIError{Status: 429, Retryable: true, RetryAfter: time.Hour}
	terminal := &llm.APIError{Status: 401, RetryAfter: 10 * time.Second}
	plain500 := &llm.APIError{Status: 500, Retryable: true}
	contextLen := &llm.APIError{Status: 400, Kind: llm.KindContextLength}

	cases := []struct {
		name   string
		err    error
		streak int
		want   time.Duration
	}{
		{"first failure base", plain500, 1, 100 * time.Millisecond},
		{"exponential by streak", plain500, 3, 400 * time.Millisecond},
		{"retry-after beats base", retryAfter, 1, 5 * time.Second},
		{"retry-after capped", hostile, 1, 30 * time.Second},
		{"terminal ignores retry-after", terminal, 1, 100 * time.Millisecond},
		{"context-length uses base backoff", contextLen, 1, 100 * time.Millisecond},
		{"truncated stream is retryable without wait", errors.New("x: " + llm.ErrTruncatedStream.Error()), 1, 100 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := errorBackoff(tc.err, tc.streak); got != tc.want {
				t.Errorf("errorBackoff(%v, %d) = %v, want %v", tc.err, tc.streak, got, tc.want)
			}
		})
	}
}

// P0-2 end to end: a context-length 400 must not end the turn — the loop
// forces a compaction (summarizer call) and retries with the shrunk
// history, so the user sees the answer instead of an error.
func TestContextLengthForcesCompactionThenRetry(t *testing.T) {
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
			http.Error(w, `{"error":{"message":"maximum context length of 8192 tokens exceeded"}}`, http.StatusBadRequest)
			return
		}
		sse(w, `{"choices":[{"delta":{"content":"recovered"}}]}`)
		sse(w, "[DONE]")
	}

	s := newCancelTestSystem(t, handler, nil)
	// History beyond keepLast=10 so the forced compaction has real work.
	tid := seedStoredThread(t, s, 12)

	events, _ := s.HandleMessageWithContext(context.Background(), "continue", tid)
	seen := waitFor(t, events, "done")
	waitClosed(t, events)

	for _, ev := range seen {
		if ev.Type == "error" {
			t.Fatalf("context-length rejection must not surface as a turn error: %+v", ev)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if summaryCalls != 1 {
		t.Fatalf("summarizer calls = %d, want 1 (forced compaction)", summaryCalls)
	}
	if len(mainBodies) != 2 {
		t.Fatalf("main calls = %d, want 2 (rejected, then retried after compaction)", len(mainBodies))
	}
	if !strings.Contains(mainBodies[1], "recovered") && !strings.Contains(mainBodies[1], "continue") {
		t.Fatalf("second request should carry the conversation: %.200s", mainBodies[1])
	}

	hist, _ := s.store.Load(tid)
	last := hist[len(hist)-1]
	if last.Role != "assistant" || last.Content[0].Text != "recovered" {
		t.Fatalf("answer not persisted: %+v", last)
	}
}

// P0-5 end to end: a stream that ends before [DONE] is an error, not an
// answer. The partial text must not be persisted as the turn's result.
func TestTruncatedStreamIsErrorNotAnswer(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"choices":[{"delta":{"content":"half an ans"}}]}`)
		sse(w, `{"choices":[{"delta":{"content":"wer"}}]}`)
		// Connection closes here: no [DONE] sentinel.
	}

	s := newCancelTestSystem(t, handler, nil)
	tid := s.store.NewThread()

	events, _ := s.HandleMessageWithContext(context.Background(), "hi", tid)
	seen := waitFor(t, events, "error")
	waitClosed(t, events)

	var sawError bool
	for _, ev := range seen {
		if ev.Type == "error" {
			sawError = true
			if !strings.Contains(ev.Error, "truncated") {
				t.Errorf("error event = %q, want truncation wording", ev.Error)
			}
		}
		if ev.Type == "text" && ev.Content == "half an answer" {
			t.Errorf("partial text was streamed as if complete: %+v", ev)
		}
	}
	if !sawError {
		t.Fatal("truncated stream must surface an error event")
	}

	hist, _ := s.store.Load(tid)
	for _, m := range hist {
		if m.Role == "assistant" {
			text, _, _ := store.PartsToLLM(m.Content)
			if strings.Contains(text, "half an ans") {
				t.Fatalf("truncated partial persisted as final answer: %q", text)
			}
		}
	}
	if s.ThreadBusy(tid) {
		t.Fatal("error exit must release the single-flight slot")
	}
}
