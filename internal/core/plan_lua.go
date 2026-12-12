package core

import (
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"simplgent/internal/kv"
	"simplgent/internal/luasbox"
	"simplgent/internal/store"
)

//go:embed plan.lua
var planLua string

// runPlan executes plan.lua (PLAN.md §3) against kv for this root board.
// threadID is the acting thread (claim assignee / outcome target); root
// scopes the board (children act on their root's board). The output is a
// Lua-owned string passed through verbatim — including the snapshot JSON
// the TUI decodes — and the error surfaces with the message plan.lua
// raised, preserving the tool contract the model relies on.
func (s *System) runPlan(root, threadID string, args map[string]any) (string, error) {
	if root == "" {
		root = threadID
	}
	if args == nil {
		args = map[string]any{}
	}
	args["root"] = root
	// An explicit thread_id (e.g. claiming a task on behalf of a child
	// thread) wins; the acting thread is the default.
	if tid, _ := args["thread_id"].(string); tid == "" {
		args["thread_id"] = threadID
	}
	args["now"] = time.Now().UTC().Format(time.RFC3339Nano)

	// thread_meta drives the Lua `sidebar` module's auto-scoping (root +
	// tool). The dispatch path already injects the full meta (with agent)
	// before execPlan, so only fill the gap — the TUI's planSnapshot poll
	// arrives with no meta at all. Never clobber an existing one.
	if _, ok := args["thread_meta"]; !ok {
		args["thread_meta"] = map[string]any{
			"thread_id":      threadID,
			"root_thread_id": root,
			"tool":           "plan",
		}
	}

	sand := luasbox.NewSandbox(nil, nil, luasbox.WithKV(s.kv), luasbox.WithIDGen(store.NewID),
		luasbox.WithSidebar(s.SetSidebarSection))
	return sand.ExecuteCode(planLua, args)
}

// planSnapshot returns the plan_update JSON for root's board — the
// {"plan":…,"tasks":[…]} contract the TUI decodes. It runs the same
// sandbox path as tool actions (read-only "snapshot" action) so the
// document shape has exactly one implementation, and errors instead of
// rendering an empty board when the document is corrupt.
func (s *System) planSnapshot(root, planID string) (string, error) {
	return s.runPlan(root, root, map[string]any{
		"action":  "snapshot",
		"plan_id": planID,
	})
}

// importLegacyBoards migrates <dir>/<root>.tasks.json boards (the
// TaskBoard era, written by Go) into kv at startup. Each file is
// imported only when kv lacks "plan:<root>", so it is idempotent across
// runs and never overwrites a board Lua already owns. The raw file bytes
// are stored verbatim — the legacy document shape is exactly the kv
// storage shape. This is the last remaining file-format knowledge of the
// retired TaskBoard.
func importLegacyBoards(kvs *kv.Store, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".tasks.json") {
			continue
		}
		root := strings.TrimSuffix(name, ".tasks.json")
		if root == "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		// Only migrate well-formed board documents; a corrupt file stays
		// on disk untouched rather than poisoning the kv board.
		var probe struct {
			Plans []json.RawMessage `json:"plans"`
			Tasks []json.RawMessage `json:"tasks"`
		}
		if err := json.Unmarshal(raw, &probe); err != nil {
			continue
		}
		key := "plan:" + root
		if existing, err := kvs.Get(key); err == nil && existing != nil {
			continue // Lua already owns this board
		}
		_ = kvs.Set(key, raw)
	}
}
