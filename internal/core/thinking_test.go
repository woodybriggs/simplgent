package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"simplgent/internal/store"
)

// TestThinkingStreamedNotStored verifies that thinking deltas, under either
// field name, arrive as "thinking" events ahead of the answer, and that only
// the answer is persisted: thinking is display-only.
func TestThinkingStreamedNotStored(t *testing.T) {
	handler, _, bodies := emptyHandler(t, []string{
		`{"choices":[{"delta":{"role":"assistant","content":null,"reasoning_content":"let me "}}]}` + "\n\ndata: " +
			`{"choices":[{"delta":{"reasoning":"think"}}]}` + "\n\ndata: " +
			`{"choices":[{"delta":{"content":"answer"}}]}`,
	})
	s := newCancelTestSystem(t, handler, nil)

	events, tid := s.HandleMessage("go", "")
	seen := waitFor(t, events, "done")
	waitClosed(t, events)

	var order []string
	var thinking strings.Builder
	for _, ev := range seen {
		switch ev.Type {
		case "thinking":
			thinking.WriteString(ev.Content)
			order = append(order, "thinking")
		case "text":
			order = append(order, "text")
		}
	}
	if got := thinking.String(); got != "let me think" {
		t.Errorf("thinking = %q, want %q", got, "let me think")
	}
	if strings.Join(order, ",") != "thinking,thinking,text" {
		t.Errorf("event order = %v, want thinking before text", order)
	}

	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 2 {
		t.Fatalf("history messages = %d, want 2", len(hist))
	}
	if text, _, _ := store.PartsToLLM(hist[1].Content); text != "answer" {
		t.Errorf("stored answer = %q, want %q", text, "answer")
	}
	if b := bodies(); strings.Contains(b[0], "reasoning_effort") {
		t.Errorf("request sent reasoning_effort though the agent sets none: %s", b[0])
	}
}

// TestThinkingOnlyCompletionIsEmpty verifies that a response with thinking
// but no answer or tool calls still counts as empty and forces a follow-up.
func TestThinkingOnlyCompletionIsEmpty(t *testing.T) {
	handler, calls, _ := emptyHandler(t, []string{
		`{"choices":[{"delta":{"reasoning_content":"hmm"}}]}`,
		`{"choices":[{"delta":{"content":"answer"}}]}`,
	})
	s := newCancelTestSystem(t, handler, nil)

	events, _ := s.HandleMessage("go", "")
	waitFor(t, events, "done")
	waitClosed(t, events)

	if got := calls(); got != 2 {
		t.Errorf("model calls = %d, want 2", got)
	}
}

// TestReasoningEffortSent verifies that an agent's reasoning_effort
// frontmatter reaches the request body.
func TestReasoningEffortSent(t *testing.T) {
	handler, _, bodies := emptyHandler(t, []string{
		`{"choices":[{"delta":{"content":"answer"}}]}`,
	})
	s := newCancelTestSystem(t, handler, nil)
	os.WriteFile(filepath.Join(s.baseDir, "agents", "first.md"),
		[]byte("---\nname: first\nmodel: any\nreasoning_effort: high\ntools:\n  - slow\n---\nRoot agent.\n"), 0644)

	events, _ := s.HandleMessage("go", "")
	waitFor(t, events, "done")
	waitClosed(t, events)

	if b := bodies(); !strings.Contains(b[0], `"reasoning_effort":"high"`) {
		t.Errorf("request lacks reasoning_effort: %s", b[0])
	}
}
