package store

import (
	"testing"

	"simplgent/internal/llm"
)

func tempStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestEstimateTokens(t *testing.T) {
	msgs := []StoredMessage{
		{Role: "user", Content: []ContentPart{{Type: "text", Text: "hello world"}}},
		{Role: "assistant", Content: []ContentPart{{Type: "text", Text: "this is a test message with some content"}}},
	}
	tokens := EstimateTokens(msgs)
	// "hello world" = 11 chars, second = 40 chars → 51/4 = 12
	if tokens != 12 {
		t.Fatalf("EstimateTokens: got %d, want 12", tokens)
	}
}

func TestEstimateTokensEmpty(t *testing.T) {
	tokens := EstimateTokens(nil)
	if tokens != 0 {
		t.Fatalf("EstimateTokens(nil): got %d, want 0", tokens)
	}
}

func TestEstimateTokensFromLLM(t *testing.T) {
	msgs := []llm.Message{
		{Role: "user", Content: "hello world"},
		{Role: "assistant", Content: "response text here"},
	}
	tokens := EstimateTokensFromLLM(msgs)
	// 11 + 18 = 29 chars → 29/4 = 7
	if tokens != 7 {
		t.Fatalf("EstimateTokensFromLLM: got %d, want 7", tokens)
	}
}

func TestReplaceMessages(t *testing.T) {
	s := tempStore(t)
	threadID := s.NewThread()

	// Write some initial messages.
	for i := 0; i < 5; i++ {
		s.Append(threadID, StoredMessage{
			Role:    "user",
			Content: []ContentPart{{Type: "text", Text: "message"}},
		})
	}

	// Verify loaded.
	msgs, err := s.Load(threadID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 5 {
		t.Fatalf("before replace: got %d messages, want 5", len(msgs))
	}

	// Replace with 2 messages.
	newMsgs := []StoredMessage{
		{Role: "user", Content: []ContentPart{{Type: "text", Text: "summary"}}},
		{Role: "user", Content: []ContentPart{{Type: "text", Text: "recent"}}},
	}
	if err := s.ReplaceMessages(threadID, newMsgs); err != nil {
		t.Fatal(err)
	}

	// Verify replaced.
	msgs, err = s.Load(threadID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("after replace: got %d messages, want 2", len(msgs))
	}
	if msgs[0].Content[0].Text != "summary" {
		t.Fatalf("first message: got %q, want %q", msgs[0].Content[0].Text, "summary")
	}
	if msgs[1].Content[0].Text != "recent" {
		t.Fatalf("second message: got %q, want %q", msgs[1].Content[0].Text, "recent")
	}
}

func TestReplaceMessagesEmpty(t *testing.T) {
	s := tempStore(t)
	threadID := s.NewThread()

	// Replace empty thread.
	if err := s.ReplaceMessages(threadID, nil); err != nil {
		t.Fatal(err)
	}

	msgs, err := s.Load(threadID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 0 {
		t.Fatalf("empty replace: got %d messages, want 0", len(msgs))
	}
}

func TestExtractTitle(t *testing.T) {
	msgs := []StoredMessage{
		{Role: "assistant", Content: []ContentPart{{Type: "text", Text: "hi"}}},
		{Role: "user", Content: []ContentPart{{Type: "text", Text: "  hello    world  "}}},
		{Role: "user", Content: []ContentPart{{Type: "text", Text: "second message"}}},
	}
	// First non-summary user message wins; whitespace collapses to one line.
	if got := extractTitle(msgs); got != "hello world" {
		t.Fatalf("extractTitle: got %q, want %q", got, "hello world")
	}
}

func TestExtractTitleCompacted(t *testing.T) {
	msgs := []StoredMessage{
		{Role: "user", Content: []ContentPart{{Type: "text", Text: CompactionPrefix + " — older messages were compacted]\nsummary text"}}},
	}
	if got := extractTitle(msgs); got != "(compacted conversation)" {
		t.Fatalf("extractTitle (summary only): got %q, want %q", got, "(compacted conversation)")
	}
}

func TestExtractTitleNoUserMessage(t *testing.T) {
	msgs := []StoredMessage{
		{Role: "assistant", Content: []ContentPart{{Type: "text", Text: "answer"}}},
		{Role: "tool", Content: []ContentPart{{Type: "tool_result", ID: "c1", Text: "ok"}}},
	}
	if got := extractTitle(msgs); got != "" {
		t.Fatalf("extractTitle (no user msg): got %q, want empty", got)
	}
}

func TestComputeTokens(t *testing.T) {
	msgs := []StoredMessage{
		// No usage: falls back to the per-message heuristic (11/4 = 2).
		{Role: "user", Content: []ContentPart{{Type: "text", Text: "hello world"}}},
		// Carries usage: reported tokens win over any content estimate.
		{Role: "assistant", Usage: &llm.Usage{PromptTokens: 100, CompletionTokens: 50}},
	}
	if got := ComputeTokens(msgs); got != 152 {
		t.Fatalf("ComputeTokens: got %d, want 152", got)
	}
}

func TestComputeTokensEmpty(t *testing.T) {
	if got := ComputeTokens(nil); got != 0 {
		t.Fatalf("ComputeTokens(nil): got %d, want 0", got)
	}
}

func TestListThreadsPopulatesTitleAndTokens(t *testing.T) {
	s := tempStore(t)
	id := s.NewThread()
	if err := s.Append(id, StoredMessage{Role: "user", Content: PartsFromUser("hello world")}); err != nil {
		t.Fatal(err)
	}
	infos, err := s.ListThreads()
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 {
		t.Fatalf("ListThreads: got %d threads, want 1", len(infos))
	}
	if infos[0].Title != "hello world" {
		t.Fatalf("Title: got %q, want %q", infos[0].Title, "hello world")
	}
	// 11 chars / 4 = 2 estimated tokens.
	if infos[0].Tokens != 2 {
		t.Fatalf("Tokens: got %d, want 2", infos[0].Tokens)
	}
}

// TestSetThreadHiddenRoundTrip covers the sidebar visibility flag as it
// moves through the sidecar record: set → restart survives; a
// hidden-only sidecar (no title) is not skipped by loadTitles; a title
// written while hidden keeps the flag (and vice versa); unhide persists
// and leaves the title intact.
func TestSetThreadHiddenRoundTrip(t *testing.T) {
	s := tempStore(t)
	id := s.NewThread()

	if err := s.SetThreadHidden(id, true); err != nil {
		t.Fatalf("SetThreadHidden(true): %v", err)
	}
	if !s.ThreadHidden()[id] {
		t.Fatalf("ThreadHidden() missing %q after set", id)
	}

	// Restart: a fresh Store over the same dir must reload the flag, and
	// the hidden-only sidecar must not be dropped by loadTitles.
	s2, err := New(s.dir)
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if !s2.ThreadHidden()[id] {
		t.Fatal("hidden flag lost across restart (hidden-only sidecar skipped?)")
	}
	if got := s2.ThreadTitles()[id]; got != "" {
		t.Fatalf("hidden-only thread must carry no title, got %q", got)
	}

	// One record per thread: a title written while hidden must not clobber
	// the flag, and the flag must not clobber the title.
	if err := s2.SetThreadTitle(id, "Ship it", "explicit"); err != nil {
		t.Fatalf("SetThreadTitle: %v", err)
	}
	if !s2.ThreadHidden()[id] {
		t.Fatal("SetThreadTitle clobbered Hidden")
	}

	// Unhide persists across restart and leaves the title alone.
	if err := s2.SetThreadHidden(id, false); err != nil {
		t.Fatalf("SetThreadHidden(false): %v", err)
	}
	s3, err := New(s.dir)
	if err != nil {
		t.Fatalf("second restart: %v", err)
	}
	if s3.ThreadHidden()[id] {
		t.Fatal("unhide did not persist across restart")
	}
	if title, _ := s3.ThreadTitle(id); title != "Ship it" {
		t.Fatalf("title across restart: got %q, want %q", title, "Ship it")
	}
}
