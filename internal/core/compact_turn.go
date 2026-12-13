package core

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"simplgent/internal/llm"
	"simplgent/internal/store"
)

// turnSummaryMsgChars caps each message fed to the per-turn summarizer. Far
// larger than compactThread's cap: tool results (file reads, command output)
// are the material being summarized, so cutting them short loses findings.
const turnSummaryMsgChars = 20000

// compactTurn rolls the current turn's tool activity into one summary
// message. It is driven by an agent's compact_every frontmatter key and runs
// at the end of a tool round, after every result has been stored, so no tool
// call is ever split from its result.
//
// Everything up to and including the turn's user message (the task) is kept
// verbatim, and so is the latest tool round: the agent must see its newest
// results first-hand, or it never reasons over raw output at all. What lies
// between, including an earlier rolling summary from this turn, is replaced by
// a fresh summary, so the turn's context stays roughly one summary plus one
// round in size however many tool calls it makes.
//
// Returns the rebuilt message slice, the compaction summary (empty when
// ok=false), and ok; callers keep their current messages on ok=false or
// error.
func (s *System) compactTurn(ctx context.Context, threadID, agentName, model, task string) ([]llm.Message, string, bool, error) {
	history, err := s.store.Load(threadID)
	if err != nil {
		return nil, "", false, fmt.Errorf("loading history: %w", err)
	}

	// The turn starts at the last stored user message that is not a summary.
	// Only the turn's own message and summaries are stored with role user
	// (nudges, hints and notifications live in memory only).
	start := -1
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == "user" && !isSummaryMessage(history[i]) {
			start = i
			break
		}
	}
	if start < 0 {
		return nil, "", false, nil
	}
	segment := history[start+1:]
	// The latest round starts at the last assistant message with tool calls.
	latest := len(segment)
	for i := len(segment) - 1; i >= 0; i-- {
		if _, toolCalls, _ := store.PartsToLLM(segment[i].Content); segment[i].Role == "assistant" && len(toolCalls) > 0 {
			latest = i
			break
		}
	}
	older, kept := segment[:latest], segment[latest:]
	// Nothing new to fold: no earlier round, or only the previous summary.
	if len(older) == 0 || (len(older) == 1 && isSummaryMessage(older[0])) {
		return nil, "", false, nil
	}

	var conv strings.Builder
	for _, msg := range older {
		text, toolCalls, _ := store.PartsToLLM(msg.Content)
		switch {
		case isSummaryMessage(msg):
			fmt.Fprintf(&conv, "[previous summary]\n%s\n\n", summaryBody(text))
		case msg.Role == "tool":
			fmt.Fprintf(&conv, "[tool result]\n%s\n\n", clip(text, turnSummaryMsgChars))
		default:
			if text != "" {
				fmt.Fprintf(&conv, "[%s] %s\n\n", msg.Role, clip(text, turnSummaryMsgChars))
			}
			for _, tc := range toolCalls {
				fmt.Fprintf(&conv, "[tool call] %s(%s)\n\n", tc.Function.Name, tc.Function.Arguments)
			}
		}
	}

	prompt := fmt.Sprintf(`An agent is working on the task below. Summarize its progress so far from the activity log, so it can continue without the raw log. Do not continue the work yourself and do not write tool calls: write only the summary.

Use exactly these sections:

### Done (do not repeat)
Every file read, command run and search made, with its exact path, command or pattern.

### Findings
Every concrete fact relevant to the task: file paths, line numbers, function/type names, and short code excerpts that matter.

### Next step
What the agent was about to do next, and any open questions.

State only what the activity log shows. Never guess, infer or fill in details it does not contain (module paths, purposes, behaviour). Merge the previous summary into the new one; drop nothing from it that is still relevant. Be dense, not chatty.

## Task
%s

## Activity log
%s`, task, conv.String())

	msgs := []llm.Message{
		{Role: "system", Content: "You are a conversation summarizer. You cannot call tools. Produce a concise markdown summary of an agent's progress that preserves all important context. Do not add commentary — just produce the summary."},
		{Role: "user", Content: prompt},
	}

	ch, err := s.llm.ChatStream(ctx, model, msgs, nil, threadID, "")
	if err != nil {
		return nil, "", false, fmt.Errorf("calling LLM for turn summary: %w", err)
	}
	var summary strings.Builder
	for chunk := range ch {
		// P0-5: never rewrite history from a truncated summary stream —
		// an empty or partial summary would erase the turn's work.
		if chunk.Err != nil {
			return nil, "", false, fmt.Errorf("turn summary stream: %w", chunk.Err)
		}
		if len(chunk.Choices) > 0 && chunk.Choices[0].Delta.Content != "" {
			summary.WriteString(chunk.Choices[0].Delta.Content)
		}
	}
	if ctx.Err() != nil {
		return nil, "", false, ctx.Err()
	}
	// An empty summary, or one where the model carried on acting instead of
	// summarizing, would silently erase the turn's work.
	if strings.TrimSpace(summary.String()) == "" {
		return nil, "", false, fmt.Errorf("summarizer returned an empty summary")
	}
	if looksLikeToolCalls(summary.String()) {
		return nil, "", false, fmt.Errorf("summarizer wrote tool calls instead of a summary")
	}

	summaryMsg := store.StoredMessage{
		Role:      "user",
		Content:   store.PartsFromUser(fmt.Sprintf(store.CompactionPrefix+" — tool activity so far this task]\n%s\n"+summaryEnd+"\n\n"+continueNote, summary.String())),
		Agent:     agentName,
		Timestamp: time.Now().Unix(),
	}
	newHistory := make([]store.StoredMessage, 0, start+2+len(kept))
	newHistory = append(newHistory, history[:start+1]...)
	newHistory = append(newHistory, summaryMsg)
	newHistory = append(newHistory, kept...)
	if err := s.store.ReplaceMessages(threadID, newHistory); err != nil {
		return nil, "", false, fmt.Errorf("rewriting history: %w", err)
	}

	s.logMsg("[AGENT:%s] <- compact_turn: %d messages -> 1 summary, ~%d -> ~%d tokens",
		agentName, len(older), store.EstimateTokens(history), store.EstimateTokens(newHistory))
	return rebuildMessages(newHistory), summary.String(), true, nil
}

const (
	summaryEnd = "[/Conversation Summary]"
	// continueNote follows a turn summary so the agent resumes rather than
	// reading the task afresh and starting over.
	continueNote = "You are partway through the task above. This summary replaces your earlier tool calls and results for it; anything after it is your latest round, shown in full. Do not restart or repeat what it lists as done: continue from the next step, or give your final answer if you have enough."
)

// summaryBody returns a turn summary's text without its header line and the
// continuation note, for feeding it into the next summary.
func summaryBody(text string) string {
	body, _, _ := strings.Cut(text, "\n"+summaryEnd)
	if _, rest, ok := strings.Cut(body, "\n"); ok {
		return rest
	}
	return body
}

// looksLikeToolCalls reports whether a summary is really tool-call markup,
// as tool-trained models sometimes emit when shown an agent's activity log.
func looksLikeToolCalls(s string) bool {
	t := strings.TrimSpace(s)
	return strings.Contains(t, "<tool_call") || strings.Contains(t, "<function=") || strings.HasPrefix(t, "[tool call]")
}

func isSummaryMessage(m store.StoredMessage) bool {
	return m.Role == "user" && len(m.Content) > 0 && strings.HasPrefix(m.Content[0].Text, store.CompactionPrefix)
}

// clip shortens s to max bytes, keeping newlines (unlike truncate), since
// tool output layout carries meaning.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max] + "\n…[truncated]"
}
