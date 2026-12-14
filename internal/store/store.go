package store

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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

	// titles caches sidecar titles (threads/<id>.meta.json): loaded once at
	// New, write-through on SetThreadTitle. The store is the only writer in
	// the process, so the cache cannot drift from the files. Info/ListThreads
	// serve titles from here; ThreadTitles gives the TUI poll a read that
	// never touches .jsonl histories.
	mu     sync.RWMutex
	titles map[string]threadMeta
}

func New(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, titles: make(map[string]threadMeta)}
	s.loadTitles()
	return s, nil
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

// threadMeta is the sidecar persisted beside a thread's message history
// (threads/<id>.meta.json). Source records who wrote the title: "auto"
// (generated) or "explicit" (set via the update_thread_title tool). Auto
// regeneration may overwrite an auto title but never an explicit one —
// that contract is what keeps agent renames durable.
type threadMeta struct {
	Title   string `json:"title"`
	Source  string `json:"source,omitempty"`
	Updated string `json:"updated,omitempty"` // RFC3339 of the last write
	Hidden  bool   `json:"hidden,omitempty"`  // sidebar visibility (finished delegated child)
}

// TitleMaxLen caps stored titles: the sidebar renders exactly one line.
const TitleMaxLen = 100

// ErrTitleProtected reports that an auto write would overwrite an explicit
// title. Expected in the rename-vs-regen race, so callers log it and skip
// their event rather than fail the turn.
var ErrTitleProtected = errors.New("store: explicit title protected from auto overwrite")

func (s *Store) metaPath(id string) string {
	return filepath.Join(s.dir, id+".meta.json")
}

// SetThreadTitle persists a title for a thread in its sidecar and updates
// the cache write-through. Validation: non-empty, single line (whitespace
// collapsed), at most TitleMaxLen chars, source "auto" or "explicit". An
// auto write over an explicit title is refused with ErrTitleProtected.
// A stored title takes precedence over the derived extractTitle in Info.
func (s *Store) SetThreadTitle(id, title, source string) error {
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		return errors.New("store: title is empty")
	}
	if utf8.RuneCountInString(title) > TitleMaxLen {
		return fmt.Errorf("store: title exceeds %d chars", TitleMaxLen)
	}
	if source != "auto" && source != "explicit" {
		return fmt.Errorf("store: unknown title source %q", source)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if source == "auto" {
		if prev, ok := s.titles[id]; ok && prev.Source == "explicit" {
			return ErrTitleProtected
		}
	}
	// Flip only the title fields on the cached record: the sidecar is one
	// record per thread, so a title write must not clobber Hidden.
	meta := s.titles[id]
	meta.Title = title
	meta.Source = source
	meta.Updated = time.Now().UTC().Format(time.RFC3339)
	if err := s.writeMeta(id, meta); err != nil {
		return err
	}
	s.titles[id] = meta
	return nil
}

// SetThreadHidden persists the sidebar visibility flag for a thread in
// its sidecar and updates the cache write-through. Hidden is how a
// finished delegated child leaves the TUI sidebar while its message
// history stays untouched on disk. Title and Source are preserved: the
// sidecar is one record per thread, so this reads the cached meta and
// flips only the flag.
func (s *Store) SetThreadHidden(id string, hidden bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta := s.titles[id]
	if meta.Hidden == hidden {
		return nil
	}
	meta.Hidden = hidden
	meta.Updated = time.Now().UTC().Format(time.RFC3339)
	if err := s.writeMeta(id, meta); err != nil {
		return err
	}
	s.titles[id] = meta
	return nil
}

// writeMeta persists a threadMeta sidecar atomically: temp + rename so a
// crash mid-write never leaves a truncated file that loadTitles would
// silently skip. Caller must hold s.mu.
func (s *Store) writeMeta(id string, meta threadMeta) error {
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".meta-*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), s.metaPath(id)); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// loadTitles seeds the title cache from existing sidecars at New. A
// malformed or unreadable sidecar is skipped: that thread degrades to the
// derived extractTitle fallback without failing New.
func (s *Store) loadTitles() {
	matches, err := filepath.Glob(filepath.Join(s.dir, "*.meta.json"))
	if err != nil {
		return
	}
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var meta threadMeta
		if err := json.Unmarshal(data, &meta); err != nil || (meta.Title == "" && !meta.Hidden) {
			continue
		}
		id := strings.TrimSuffix(filepath.Base(path), ".meta.json")
		s.titles[id] = meta
	}
}

// storedTitle returns the persisted title override for a thread, or "" when
// none is set. Served from the cache: sidecars are only read at load time,
// so a broken one degrades to the derived title without per-call I/O.
func (s *Store) storedTitle(id string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.titles[id].Title)
}

// ThreadTitle returns the persisted title and source for a thread, or
// ("", "") when no sidecar exists. Core auto-triggers gate on this:
// absent → may generate, "auto" → may refresh, "explicit" → never
// overwrite (the durability contract for agent renames).
func (s *Store) ThreadTitle(id string) (title, source string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	meta := s.titles[id]
	return strings.TrimSpace(meta.Title), meta.Source
}

// ThreadTitles returns a copy of the title cache (thread ID → title).
// Cheap by construction — no .jsonl reads — so the TUI's 400 ms poll can
// refresh from it without loading message histories.
func (s *Store) ThreadTitles() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]string, len(s.titles))
	for id, meta := range s.titles {
		if meta.Title != "" {
			out[id] = meta.Title
		}
	}
	return out
}

// ThreadHidden returns a copy of the hidden set: thread IDs whose
// sidecar marks them hidden. Cheap in-memory read like ThreadTitles, so
// the TUI's 400ms sidebar poll can drop finished delegated children
// without touching message histories.
func (s *Store) ThreadHidden() map[string]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]bool)
	for id, meta := range s.titles {
		if meta.Hidden {
			out[id] = true
		}
	}
	return out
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
		if info, ok := s.Info(id); ok {
			out = append(out, info)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Updated.After(out[j].Updated) })
	return out, nil
}

// Info summarizes one stored thread, applying the same rules as
// ListThreads — a missing file or empty history reports not-ok — so the
// listing and the per-thread path build ThreadInfo through one authority.
// It exists so callers holding IDs that ListThreads skips structurally
// (e.g. an orphan's dotted ID) can still summarize those threads.
func (s *Store) Info(id string) (ThreadInfo, bool) {
	fi, err := os.Stat(filepath.Join(s.dir, id+".jsonl"))
	if err != nil {
		return ThreadInfo{}, false
	}
	msgs, err := s.Load(id)
	if err != nil || len(msgs) == 0 {
		return ThreadInfo{}, false
	}
	title := s.storedTitle(id)
	if title == "" {
		title = extractTitle(msgs)
	}
	return ThreadInfo{
		ID:       id,
		Title:    title,
		Messages: len(msgs),
		Updated:  fi.ModTime(),
		Tokens:   ComputeTokens(msgs),
	}, true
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
