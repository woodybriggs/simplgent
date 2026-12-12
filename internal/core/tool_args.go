package core

import (
	"encoding/json"
	"fmt"
	"strings"

	"simplgent/internal/llm"
	"simplgent/internal/store"
)

// parseToolArgs decodes a tool call's argument string into v.
//
// P0-5 contract: a malformed argument string must never reach a tool as
// zero-valued args. Empty or whitespace-only arguments are treated as
// "no arguments" — models legitimately omit arguments (or send "") for
// no-arg tools, and that has always decoded to the zero value — so only
// non-empty malformed JSON is an error. The returned error is phrased for
// the model: it becomes the tool result the LLM reads.
func parseToolArgs(toolName, raw string, v any) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		return fmt.Errorf("invalid JSON arguments for %s: %w", toolName, err)
	}
	return nil
}

// invalidToolArgsResult records a tool call whose arguments were not valid
// JSON, so the tool does not run with empty args (P0-5). It mirrors the
// swap-failure fallback: log, emit the same tool_call/tool_result pair the
// normal path emits (the UI pairs them by call ID), persist a tool result
// the model can read and adapt to, and return the in-memory message the
// caller must append so the turn continues to the next call.
func (s *System) invalidToolArgsResult(threadID string, tc llm.ToolCall, err error, emit func(StreamEvent)) llm.Message {
	result := err.Error()
	s.logMsg("[AGENT] <- %s error: %v", tc.Function.Name, err)
	emit(StreamEvent{
		Type:       "tool_call",
		ToolCallID: tc.ID,
		ToolName:   tc.Function.Name,
		Arguments:  tc.Function.Arguments,
	})
	emit(StreamEvent{
		Type:       "tool_result",
		ToolCallID: tc.ID,
		Result:     result,
	})
	s.store.Append(threadID, store.StoredMessage{
		Role:    "tool",
		Content: store.PartsFromToolResult(tc.ID, result),
	})
	return llm.Message{
		Role:       "tool",
		Content:    result,
		ToolCallID: tc.ID,
	}
}
