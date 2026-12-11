package store

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"simplgent/internal/llm"
)

// ContentPart is a single piece of content in a message.
// Each part has a type and a string payload.
type ContentPart struct {
	Type string `json:"type"`         // "text", "tool_call", "tool_result"
	ID   string `json:"id,omitempty"` // tool call ID (for tool_call and tool_result)
	Text string `json:"text"`         // the content
}

type StoredMessage struct {
	Role        string        `json:"role"`
	Content     []ContentPart `json:"content,omitempty"`
	Agent       string        `json:"agent,omitempty"`
	ChildThread string        `json:"child_thread,omitempty"`
	Timestamp   int64         `json:"timestamp"`
	// Usage is the LLM-reported token usage for this message when the
	// caller had it at append time; nil on messages stored without it.
	Usage *llm.Usage `json:"usage,omitempty"`
}

// --- Conversion: llm types → content parts ---

// PartsFromAssistant builds content parts from assistant text + tool calls.
func PartsFromAssistant(text string, toolCalls []llm.ToolCall) []ContentPart {
	var parts []ContentPart
	if text != "" {
		parts = append(parts, ContentPart{Type: "text", Text: text})
	}
	for _, tc := range toolCalls {
		data, _ := json.Marshal(tc)
		parts = append(parts, ContentPart{
			Type: "tool_call",
			ID:   tc.ID,
			Text: string(canonicalizeJSON(json.RawMessage(data))),
		})
	}
	return parts
}

// PartsFromToolResult builds a content part for a tool result.
func PartsFromToolResult(toolCallID, result string) []ContentPart {
	return []ContentPart{{Type: "tool_result", ID: toolCallID, Text: result}}
}

// PartsFromUser builds content parts from user text.
func PartsFromUser(text string) []ContentPart {
	if text == "" {
		return nil
	}
	return []ContentPart{{Type: "text", Text: text}}
}

// --- Conversion: content parts → llm types ---

// PartsToLLM extracts text, tool calls, and tool call ID from content parts
// suitable for building an llm.Message.
func PartsToLLM(parts []ContentPart) (text string, toolCalls []llm.ToolCall, toolCallID string) {
	for _, p := range parts {
		switch p.Type {
		case "text":
			if text != "" {
				text += "\n"
			}
			text += p.Text
		case "tool_call":
			var tc llm.ToolCall
			if err := json.Unmarshal([]byte(p.Text), &tc); err == nil {
				toolCalls = append(toolCalls, tc)
			}
		case "tool_result":
			text = p.Text
			toolCallID = p.ID
		}
	}
	return
}

// --- Canonical JSON ---

// canonicalizeJSON normalizes JSON by parsing and re-serializing with sorted
// map keys. Returns the original bytes if parsing fails.
func canonicalizeJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return raw
	}
	out, err := json.Marshal(canonicalValue(v))
	if err != nil {
		return raw
	}
	return out
}

func canonicalValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		sorted := make(map[string]any, len(val))
		for k, v2 := range val {
			sorted[k] = canonicalValue(v2)
		}
		return sorted
	case []any:
		out := make([]any, len(val))
		for i, v2 := range val {
			out[i] = canonicalValue(v2)
		}
		return out
	default:
		return val
	}
}

// --- Store ---

type Store struct {
	dir string
}

func New(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

func (s *Store) NewThread() string {
	return newUUID()
}

func (s *Store) Append(threadID string, msg StoredMessage) error {
	if msg.Timestamp == 0 {
		msg.Timestamp = time.Now().Unix()
	}

	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	path := filepath.Join(s.dir, threadID+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	_, err = f.Write(data)
	return err
}

func (s *Store) Load(threadID string) ([]StoredMessage, error) {
	path := filepath.Join(s.dir, threadID+".jsonl")
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var msgs []StoredMessage
	scanner := bufio.NewScanner(f)
	// Lines hold whole tool results; the 64 KiB default would fail on big ones.
	scanner.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for scanner.Scan() {
		var msg StoredMessage
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		msgs = append(msgs, msg)
	}
	return msgs, scanner.Err()
}

func (s *Store) ThreadExists(threadID string) bool {
	path := filepath.Join(s.dir, threadID+".jsonl")
	_, err := os.Stat(path)
	return err == nil
}

// ThreadInfo summarizes a stored root thread.
type ThreadInfo struct {
	ID       string
	Title    string // first user message, single line
	Messages int
	Updated  time.Time
	Tokens   int // reported usage where available, else per-message estimate
}

// CompactionPrefix starts the synthetic user message that replaces history
// after compaction.
const CompactionPrefix = "[Conversation Summary"

// extractTitle derives a thread title from its stored messages: the first
// non-summary user message, collapsed to a single line. A thread whose
// messages are all compaction summaries so far is titled
// "(compacted conversation)".
func extractTitle(msgs []StoredMessage) string {
	title := ""
	for _, m := range msgs {
		if m.Role != "user" || len(m.Content) == 0 {
			continue
		}
		t := m.Content[0].Text
		if strings.HasPrefix(t, CompactionPrefix) {
			if title == "" {
				title = "(compacted conversation)"
			}
			continue
		}
		title = strings.Join(strings.Fields(t), " ")
		break
	}
	return title
}

// ListThreads returns the stored root threads (not child task threads),
// most recently updated first.
func (s *Store) ListThreads() ([]ThreadInfo, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var out []ThreadInfo
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		id := strings.TrimSuffix(name, ".jsonl")
		if strings.Contains(id, ".") {
			continue // child thread: <parent>.<child>
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		msgs, err := s.Load(id)
		if err != nil || len(msgs) == 0 {
			continue
		}
		info := ThreadInfo{
			ID:       id,
			Title:    extractTitle(msgs),
			Messages: len(msgs),
			Updated:  fi.ModTime(),
			Tokens:   ComputeTokens(msgs),
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated.After(out[j].Updated) })
	return out, nil
}

// ReplaceMessages overwrites the entire message history for a thread.
// Used by compaction to replace old messages with a summary.
func (s *Store) ReplaceMessages(threadID string, messages []StoredMessage) error {
	path := filepath.Join(s.dir, threadID+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	w := bufio.NewWriter(f)
	for _, msg := range messages {
		if msg.Timestamp == 0 {
			msg.Timestamp = time.Now().Unix()
		}
		data, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		data = append(data, '\n')
		if _, err := w.Write(data); err != nil {
			return err
		}
	}
	return w.Flush()
}

// EstimateTokens returns an approximate token count for the message history.
// Uses the heuristic of ~4 characters per token.
func EstimateTokens(messages []StoredMessage) int {
	total := 0
	for _, msg := range messages {
		for _, part := range msg.Content {
			total += len(part.Text)
		}
	}
	return total / 4
}

// ComputeTokens returns the token count for the message history. Messages
// that carry LLM-reported usage contribute PromptTokens+CompletionTokens;
// messages without usage fall back to the per-message EstimateTokens
// heuristic so histories stored before usage tracking still count.
func ComputeTokens(messages []StoredMessage) int {
	total := 0
	for i := range messages {
		if messages[i].Usage != nil {
			total += messages[i].Usage.PromptTokens + messages[i].Usage.CompletionTokens
			continue
		}
		total += EstimateTokens(messages[i : i+1])
	}
	return total
}

// EstimateTokensFromLLM returns an approximate token count for LLM messages.
// Uses the heuristic of ~4 characters per token.
func EstimateTokensFromLLM(messages []llm.Message) int {
	total := 0
	for _, msg := range messages {
		total += len(msg.Content)
	}
	return total / 4
}

// ChildThreadID returns a new thread ID scoped to a parent thread.
func ChildThreadID(parentID string) string {
	return parentID + "." + newUUID()
}

// NewID returns a random UUID suitable for plan/task identifiers.
func NewID() string {
	return newUUID()
}

func newUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
