package core

import (
	"fmt"
	"strings"
)

func truncate(s string, max int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}

// shortID returns the first 8 characters of an ID, or the full string if shorter.
func shortID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

func summarizeArgs(args map[string]any) string {
	if args == nil {
		return ""
	}
	parts := make([]string, 0, len(args))
	for k, v := range args {
		s := fmt.Sprintf("%v", v)
		s = truncate(s, 80)
		parts = append(parts, fmt.Sprintf("%s=%s", k, s))
	}
	return strings.Join(parts, ", ")
}

// rootThreadID maps any thread ID to its root thread. Child threads are
// created via store.ChildThreadID(parent) → "<parent>.<child>", so the root
// is the prefix before the first dot; a thread without a dot is a root.
// Used to scope plan ownership and to re-stamp child-originated plan_update
// events onto the root thread (PLAN.md: rootThreadID resolvable at emit time).
func rootThreadID(threadID string) string {
	if i := strings.Index(threadID, "."); i >= 0 {
		return threadID[:i]
	}
	return threadID
}

// RootThreadID is the exported form of rootThreadID for frontends that must
// scope a plan fetch to the owning root (e.g. the TUI viewing a child
// thread). Same rule, one source of truth: prefix before the first dot.
func RootThreadID(threadID string) string {
	return rootThreadID(threadID)
}
