// Sidebar section registry: an in-memory, root-scoped store of markdown
// sections written by tools (via the Lua `sidebar` module) and rendered in
// the TUI sidebar. Sections are UI ephemera — deliberately NOT persisted to
// kv, so the TUI's poll reconcile stays off disk and a restart simply
// repopulates as tools run again (plan 2445e040).
//
// Ownership model:
//   - The registry lives on System (one map per process), keyed by root
//     thread then by tool name, so every tool auto-scopes its own section
//     through thread_meta (root_thread_id + tool) — no manual keying.
//   - The delegates section is derived at read time from the ThreadManager
//     (source of truth for thread state), never stored.
//   - A dirty flag per (root, tool) drives the push path: after a tool
//     call, TakeSidebarDirty reports whether to emit sidebar_update; the
//     400ms TUI poll is the fallback (mirrors plan_update, PLAN.md §5).
package core

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// sidebarSectionMax caps one tool's markdown payload. A runaway render
// should degrade to an error the Lua module can return, not balloon the
// in-memory registry or an event payload (precedent: store.go event-row cap).
const sidebarSectionMax = 64 * 1024 // 64 KiB

// sidebarSection is one tool's rendered markdown for a root thread.
type sidebarSection struct {
	Tool     string `json:"tool"`
	Markdown string `json:"markdown"`
}

// sidebarDelegate is one running child thread shown in the derived
// delegates section (root-scoped children of the viewed root).
type sidebarDelegate struct {
	ID     string `json:"id"`
	Agent  string `json:"agent"`
	Status string `json:"status"`
}

// sidebarSnapshot is the whole-sidebar payload shared by GetSidebarSnapshot
// (TUI poll read path) and the sidebar_update event (push path) — one
// shape, two transports, exactly like the plan snapshot pair.
type sidebarSnapshot struct {
	Sections  []sidebarSection  `json:"sections"`
	Delegates []sidebarDelegate `json:"delegates"`
}

// SetSidebarSection stores markdown for (root of threadID, tool) and marks
// the pair dirty for the push path. threadID may be a child: it is scoped
// to its root. Empty markdown clears the section (idempotent write path).
// The pair is only marked dirty when the value actually changes, so
// repeated identical renders do not generate pushes.
func (s *System) SetSidebarSection(threadID, tool, markdown string) error {
	if strings.TrimSpace(threadID) == "" {
		return fmt.Errorf("sidebar section: empty thread id")
	}
	if strings.TrimSpace(tool) == "" {
		return fmt.Errorf("sidebar section: empty tool name")
	}
	if len(markdown) > sidebarSectionMax {
		return fmt.Errorf("sidebar section %q: %d bytes exceeds %d cap", tool, len(markdown), sidebarSectionMax)
	}
	root := rootThreadID(threadID)

	s.sidebarMu.Lock()
	defer s.sidebarMu.Unlock()
	if s.sidebarSections == nil {
		s.sidebarSections = make(map[string]map[string]string)
		s.sidebarDirty = make(map[string]map[string]bool)
	}
	byTool, ok := s.sidebarSections[root]
	if !ok {
		byTool = make(map[string]string)
		s.sidebarSections[root] = byTool
	}
	prev, existed := byTool[tool]
	if markdown == "" {
		if !existed {
			return nil // already clear; nothing changed, nothing to push
		}
		delete(byTool, tool)
	} else {
		if existed && prev == markdown {
			return nil // identical render; not dirty
		}
		byTool[tool] = markdown
	}
	if s.sidebarDirty[root] == nil {
		s.sidebarDirty[root] = make(map[string]bool)
	}
	s.sidebarDirty[root][tool] = true
	return nil
}

// ClearSidebarSection removes the tool's section (a no-op when absent) and
// marks the pair dirty so the TUI drops it on the next push.
func (s *System) ClearSidebarSection(threadID, tool string) {
	_ = s.SetSidebarSection(threadID, tool, "")
}

// emitSidebarUpdate broadcasts the whole-sidebar snapshot for threadID's
// root — the push twin of GetSidebarSnapshot (plan 2445e040). Mirrors
// emitPlanUpdate: the dispatcher calls it when TakeSidebarDirty reports a
// change, so the TUI re-renders without diffing. It emits even when the
// snapshot is "" (every section cleared, no delegates): an empty payload is
// how the TUI learns to drop the sidebar content.
func (s *System) emitSidebarUpdate(threadID string, emit func(StreamEvent)) {
	root := rootThreadID(threadID)
	emit(StreamEvent{
		Type:     "sidebar_update",
		ThreadID: root,
		Result:   s.GetSidebarSnapshot(root),
	})
}

// TakeSidebarDirty reports whether (root of threadID, tool) changed since
// the last take and clears the flag — the push-path gate: the dispatcher
// calls it after every tool call and emits sidebar_update only on true.
func (s *System) TakeSidebarDirty(threadID, tool string) bool {
	root := rootThreadID(threadID)
	s.sidebarMu.Lock()
	defer s.sidebarMu.Unlock()
	if s.sidebarDirty[root] == nil || !s.sidebarDirty[root][tool] {
		return false
	}
	s.sidebarDirty[root][tool] = false
	return true
}

// GetSidebarSnapshot returns the whole-sidebar JSON for rootThreadID — the
// read twin of the sidebar_update event payload:
// {"sections":[{"tool":...,"markdown":...}],"delegates":[{...}]}.
// Sections are sorted by tool name and delegates by thread ID so the
// string-compare dirty guard in the TUI poll is stable. It returns "" when
// the root has no sections and no delegates (nothing to render). The
// delegates list is derived live from the ThreadManager, never stored.
// Marshal cannot fail for these all-string shapes, hence no error result.
func (s *System) GetSidebarSnapshot(threadID string) string {
	root := rootThreadID(threadID)

	s.sidebarMu.Lock()
	byTool := s.sidebarSections[root]
	sections := make([]sidebarSection, 0, len(byTool))
	for tool, md := range byTool {
		sections = append(sections, sidebarSection{Tool: tool, Markdown: md})
	}
	s.sidebarMu.Unlock()

	delegates := s.sidebarDelegates(root)
	if len(sections) == 0 && len(delegates) == 0 {
		return ""
	}
	sort.Slice(sections, func(i, j int) bool { return sections[i].Tool < sections[j].Tool })
	raw, err := json.Marshal(sidebarSnapshot{Sections: sections, Delegates: delegates})
	if err != nil {
		// Unreachable for these shapes; fail loud rather than hand the
		// poll a payload it cannot decode.
		s.logMsg("[SIDEBAR] snapshot marshal failed for root %s: %v", shortID(root), err)
		return ""
	}
	return string(raw)
}

// sidebarDelegates derives the delegates section: child threads of root
// (rootThreadID matches but the thread is not the root itself), sorted by
// ID for a deterministic snapshot. Read under the ThreadManager's own lock.
func (s *System) sidebarDelegates(root string) []sidebarDelegate {
	var delegates []sidebarDelegate
	for _, mt := range s.threads.All() {
		if mt.ID == root || rootThreadID(mt.ID) != root {
			continue
		}
		delegates = append(delegates, sidebarDelegate{ID: mt.ID, Agent: mt.Agent, Status: string(mt.Status)})
	}
	sort.Slice(delegates, func(i, j int) bool { return delegates[i].ID < delegates[j].ID })
	return delegates
}
