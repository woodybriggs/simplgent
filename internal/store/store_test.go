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
