// Thread titles (design §6): automatic LLM-generated sidebar titles plus
// the explicit `update_thread_title` tool. The title is stored on the root
// thread's sidecar (store threadMeta) — children never own a title, they
// render the root's. Auto writes never overwrite an explicit title
// (store.ErrTitleProtected), and every persisted change is broadcast as a
// thread_title_update event so sidebars re-render without polling.
package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"simplgent/internal/llm"
	"simplgent/internal/markdown"
	"simplgent/internal/store"
	"simplgent/internal/tools"
)

// titleTimeout bounds one background title generation. A sidebar title is
// never worth blocking or delaying a turn, so generation runs async with
// a hard deadline.
const titleTimeout = 15 * time.Second

// titleSeedMax caps the seed message (runes) appended to the prompt, so a
// long first user message cannot bloat the title request.
const titleSeedMax = 2000

// titlePrompt is the entire instruction half of the title request; the
// seed message follows as the user content to title.
const titlePrompt = "Generate a sidebar title for this conversation. Max 6 words, single line, no quotes, output only the title."

// SetThreadTitle persists an explicit or automatic title for a root
// thread. Validation (non-empty, single-line, ≤ TitleMaxLen, known source)
// and the explicit-title protection live in the store — one authority.
// No event is emitted here: callers that need a broadcast use
// emitTitleUpdate (tool path) or the emit passed to generateTitle (auto).
func (s *System) SetThreadTitle(rootID, title, source string) error {
	return s.store.SetThreadTitle(rootID, strings.TrimSpace(title), source)
}

// ThreadTitles returns every known root title keyed by root thread ID —
// a copy of the store's cache (an in-memory read, no .jsonl), for the
// TUI's 400ms sidebar reconciliation.
func (s *System) ThreadTitles() map[string]string {
	return s.store.ThreadTitles()
}

// ThreadHidden returns the set of thread IDs hidden from the sidebar
// (finished delegated children), a copy of the store's cache — same
// in-memory 400ms reconciliation path as ThreadTitles.
func (s *System) ThreadHidden() map[string]bool {
	return s.store.ThreadHidden()
}

// SetThreadHidden flips a thread's sidebar visibility flag in its
// sidecar (persisted, survives restart). ThreadManager calls this when a
// delegated child finishes successfully; roots are never hidden.
func (s *System) SetThreadHidden(id string, hidden bool) error {
	return s.store.SetThreadHidden(id, hidden)
}

// maybeAutoTitle schedules an automatic title generation for threadID's
// root thread, if one is due. Gating: only a root thread's own turn may
// title it (a child turn must never rewrite the root's sidebar), and an
// explicit title is never touched. An absent title generates; an "auto"
// title refreshes. Returns immediately — the LLM call runs async so the
// turn is never delayed by it.
func (s *System) maybeAutoTitle(threadID, model, seed string, emit func(StreamEvent)) {
	if threadID != s.RootOf(threadID) {
		return
	}
	if _, source := s.store.ThreadTitle(threadID); source == "explicit" {
		return
	}
	go s.generateTitle(threadID, model, seed, emit)
}

// maybeRefreshTitleAfterCompaction re-runs title generation for threadID
// after a compaction rewrote the history the current title was generated
// from. Gates on the autoTitle feature switch and a non-empty seed (the
// compaction skip paths pass ""); everything else — root thread only, never
// overwrite an explicit title, single-flight — stays maybeAutoTitle's
// contract, so no guard is duplicated here. Call after any successful
// compactThread/compactTurn; returns immediately (generation is async).
func (s *System) maybeRefreshTitleAfterCompaction(threadID, model, seed string, emit func(StreamEvent)) {
	if !s.autoTitle || seed == "" {
		return
	}
	s.maybeAutoTitle(threadID, model, seed, emit)
}

// generateTitle produces one automatic title for rootID: a single-flight,
// deadline-bound LLM call whose text is persisted (source "auto") before
// the thread_title_update event is emitted. Single-flight per root: a
// second trigger while a generation is in flight no-ops instead of
// racing. Failures and timeouts are logged and dropped — a missing title
// just leaves the TUI's extractTitle fallback in place.
func (s *System) generateTitle(rootID, model, seed string, emit func(StreamEvent)) {
	if s.llm == nil {
		// A bare System literal without an LLM cannot generate; fail
		// silent rather than panic in a background goroutine.
		return
	}
	s.titleMu.Lock()
	if s.titleInFlight == nil {
		// System literals (tests) may not have gone through NewSystem.
		s.titleInFlight = make(map[string]bool)
	}
	if s.titleInFlight[rootID] {
		s.titleMu.Unlock()
		return
	}
	s.titleInFlight[rootID] = true
	s.titleMu.Unlock()
	defer func() {
		s.titleMu.Lock()
		delete(s.titleInFlight, rootID)
		s.titleMu.Unlock()
	}()

	if r := []rune(seed); len(r) > titleSeedMax {
		seed = string(r[:titleSeedMax])
	}
	ctx, cancel := context.WithTimeout(context.Background(), titleTimeout)
	defer cancel()

	msgs := []llm.Message{{Role: "user", Content: titlePrompt + "\n\n" + seed}}
	ch, err := s.llm.ChatStream(ctx, model, msgs, nil, rootID, "", llm.WithMaxTokens(30))
	if err != nil {
		s.logMsg("[TITLE] generation failed for %s: %v", shortID(rootID), err)
		return
	}
	var b strings.Builder
	for chunk := range ch {
		if chunk.Err != nil {
			s.logMsg("[TITLE] stream failed for %s: %v", shortID(rootID), chunk.Err)
			return
		}
		if len(chunk.Choices) > 0 && chunk.Choices[0].Delta.Content != "" {
			b.WriteString(chunk.Choices[0].Delta.Content)
		}
	}
	if ctx.Err() != nil {
		s.logMsg("[TITLE] timed out for %s", shortID(rootID))
		return
	}
	title := firstTitleLine(b.String())
	if title == "" {
		return // nothing usable: stay silent, the fallback title stands
	}
	// Persist first: the event must never announce a title the store would
	// refuse (e.g. an explicit title set concurrently → ErrTitleProtected).
	if err := s.store.SetThreadTitle(rootID, title, "auto"); err != nil {
		s.logMsg("[TITLE] persist failed for %s: %v", shortID(rootID), err)
		return
	}
	// Best-effort broadcast: this goroutine can outlive the turn that
	// spawned it, and runTurn owns/closes the stream — a title update must
	// never panic on an already-closed channel.
	defer func() {
		if r := recover(); r != nil {
			s.logMsg("[TITLE] update event dropped for %s: %v", shortID(rootID), r)
		}
	}()
	emit(StreamEvent{Type: "thread_title_update", ThreadID: rootID, Title: title})
}

// firstTitleLine reduces raw model output to a single-line title: the
// first non-empty line, trimmed, surrounding quotes stripped, capped at
// store.TitleMaxLen runes. Returns "" when nothing usable remains.
func firstTitleLine(raw string) string {
	var line string
	for _, l := range strings.Split(raw, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			line = t
			break
		}
	}
	if line == "" {
		return ""
	}
	line = strings.Trim(line, `"'“”‘’`)
	line = strings.TrimSpace(line)
	if r := []rune(line); len(r) > store.TitleMaxLen {
		line = string(r[:store.TitleMaxLen])
	}
	return line
}

// emitTitleUpdate broadcasts the stored title of threadID's root after an
// explicit rename (the plan_update pattern: read back from the store, the
// source of truth, rather than echoing the tool's argument). In-turn — the
// dispatch loop calls it right after the tool_result — so no closed-stream
// guard is needed.
func (s *System) emitTitleUpdate(threadID string, emit func(StreamEvent)) {
	root := s.RootOf(threadID)
	title, _ := s.store.ThreadTitle(root)
	emit(StreamEvent{Type: "thread_title_update", ThreadID: root, Title: title})
}

// registerTitleTool installs `update_thread_title` (design §6): sets an
// explicit title for the calling thread's root. Registered in code — not
// tools/*.md — so it survives a reload, same rationale as `plan`. The
// dispatch injects thread_meta into args (loop.go), which is where the
// root ID comes from; a direct registry call without it fails loudly.
func (s *System) registerTitleTool() {
	s.tools.Register(&tools.Tool{
		Name: "update_thread_title",
		Description: "Set an explicit sidebar title for this conversation (stored on the root thread). " +
			"Use when the user names or renames the conversation. Explicit titles persist across " +
			"compaction and restarts and are never overwritten by automatic title generation.",
		Args: map[string]markdown.ArgDef{
			"title": {Type: "string", Description: "New title for this conversation.", Required: true},
		},
		Execute: func(args map[string]any) (string, error) {
			meta, _ := args["thread_meta"].(map[string]any)
			root, _ := meta["root_thread_id"].(string)
			if root == "" {
				return "", fmt.Errorf("update_thread_title: no calling thread context (must be invoked through the agent loop)")
			}
			title, _ := args["title"].(string)
			if err := s.SetThreadTitle(root, title, "explicit"); err != nil {
				return "", err
			}
			return fmt.Sprintf("title set: %s", title), nil
		},
	})
}
