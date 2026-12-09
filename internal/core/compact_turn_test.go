package core

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"simplgent/internal/store"
)

// TestCompactEveryRollsTurnIntoSummary drives an agent with compact_every: 1
// through three tool rounds. The latest round always stays raw, so round 1 is
// not compacted; rounds 2 and 3 each fold the rounds before them into one
// summary (the second absorbing the first). The turn's task and earlier
// history must survive verbatim, and the final model call must see the latest
// summary, the latest round in full, and the note to carry on.
func TestCompactEveryRollsTurnIntoSummary(t *testing.T) {
	var mu sync.Mutex
	var mainBodies, summaryBodies []string

	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(string(body), "conversation summarizer") {
			summaryBodies = append(summaryBodies, string(body))
			sse(w, fmt.Sprintf(`{"choices":[{"delta":{"content":"SUMMARY-%d"}}]}`, len(summaryBodies)))
			sse(w, "[DONE]")
			return
		}
		mainBodies = append(mainBodies, string(body))
		switch n := len(mainBodies); n {
		case 1, 2, 3:
			sse(w, fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_%d","type":"function","function":{"name":"slow","arguments":"{}"}}]}}]}`, n))
		default:
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}

	release := make(chan struct{})
	close(release)
	s := newCancelTestSystem(t, handler, release)
	os.WriteFile(filepath.Join(s.baseDir, "agents", "first.md"),
		[]byte("---\nname: first\nmodel: any\ncompact_every: 1\ntools:\n  - slow\n---\nRoot agent.\n"), 0644)
	tid := seedStoredThread(t, s, 3)

	events, _ := s.HandleMessage("find the thing", tid)
	waitFor(t, events, "done")
	waitClosed(t, events)

	mu.Lock()
	defer mu.Unlock()
	if len(summaryBodies) != 2 {
		t.Fatalf("summarizer calls = %d, want 2", len(summaryBodies))
	}
	if n := strings.Count(summaryBodies[0], "[tool call]"); n != 1 {
		t.Error("first summary should fold round 1 only, leaving round 2 raw")
	}
	if !strings.Contains(summaryBodies[1], "[previous summary]") || !strings.Contains(summaryBodies[1], "SUMMARY-1") {
		t.Error("second summary was not built on the first")
	}
	if strings.Contains(summaryBodies[1], "partway through") {
		t.Error("continuation note leaked into the next summary's input")
	}
	if len(mainBodies) != 4 {
		t.Fatalf("main model calls = %d, want 4", len(mainBodies))
	}
	final := mainBodies[3]
	if !strings.Contains(final, "SUMMARY-2") || strings.Contains(final, "SUMMARY-1") {
		t.Error("final prompt should carry only the latest summary")
	}
	if strings.Contains(final, "call_1") || strings.Contains(final, "call_2") {
		t.Error("final prompt still carries folded tool calls")
	}
	if !strings.Contains(final, "call_3") {
		t.Error("final prompt lacks the latest round")
	}
	if !strings.Contains(final, "partway through the task") {
		t.Error("final prompt lacks the continuation note")
	}

	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatal(err)
	}
	// 3 seeded + task + summary + round 3 (call + result) + final answer
	if len(hist) != 8 {
		t.Fatalf("stored messages = %d, want 8", len(hist))
	}
	if text, _, _ := store.PartsToLLM(hist[3].Content); text != "find the thing" {
		t.Errorf("task not kept verbatim: %q", text)
	}
	if text, _, _ := store.PartsToLLM(hist[4].Content); !strings.HasPrefix(text, store.CompactionPrefix) || !strings.Contains(text, "SUMMARY-2") {
		t.Errorf("message after task is not the rolling summary: %q", truncate(text, 80))
	}
}

// TestCompactTurnRejectsToolCallSummary verifies that when the summarizer
// writes tool-call markup instead of a summary, nothing is compacted: the raw
// rounds stay, so the agent keeps what it found.
func TestCompactTurnRejectsToolCallSummary(t *testing.T) {
	var mu sync.Mutex
	mainCalls := 0
	var last string
	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(string(body), "conversation summarizer") {
			sse(w, `{"choices":[{"delta":{"content":"<tool_call><function=bash><parameter=command>ls</parameter></function></tool_call>"}}]}`)
			sse(w, "[DONE]")
			return
		}
		mainCalls++
		last = string(body)
		if mainCalls <= 2 {
			sse(w, fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_%d","type":"function","function":{"name":"slow","arguments":"{}"}}]}}]}`, mainCalls))
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}

	release := make(chan struct{})
	close(release)
	s := newCancelTestSystem(t, handler, release)
	os.WriteFile(filepath.Join(s.baseDir, "agents", "first.md"),
		[]byte("---\nname: first\nmodel: any\ncompact_every: 1\ntools:\n  - slow\n---\nRoot agent.\n"), 0644)

	events, tid := s.HandleMessage("find the thing", "")
	waitFor(t, events, "done")
	waitClosed(t, events)

	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(last, store.CompactionPrefix) || !strings.Contains(last, "call_1") || !strings.Contains(last, "call_2") {
		t.Error("a tool-call summary replaced the raw rounds")
	}
	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range hist {
		if isSummaryMessage(m) {
			t.Fatal("a tool-call summary was stored")
		}
	}
}
