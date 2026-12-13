package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"simplgent/internal/tools"
)

// summonTestSystem builds a system whose root agent can call summon_agent
// (a builtin dispatched in loop.go; the shipped markdown definition is
// covered by TestSummonAgentMarkdownLoads).
func summonTestSystem(t *testing.T, handler http.HandlerFunc) *System {
	t.Helper()
	return newCancelTestSystem(t, handler, nil)
}

// waitForNotification drains threadID's root log until an EventNotification
// for wantThread arrives or the deadline passes.
func waitForNotification(t *testing.T, s *System, threadID string, wantThread string) *Notification {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, ev := range s.rootLog(threadID).DrainByKind(EventNotification) {
			if ev.Notif != nil && (wantThread == "" || ev.Notif.ThreadID == wantThread) {
				return ev.Notif
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no notification for thread %s within deadline", shortID(wantThread))
	return nil
}

// TestSpawnSummonedIsPeerRootNotifyingSummoner pins the summon_agent
// contract: the summoned thread is a structural root (fresh UUID, no dot,
// ParentID "") that completes on its own and reports its outcome into the
// summoner's root log — never as a child of the summoner.
func TestSpawnSummonedIsPeerRootNotifyingSummoner(t *testing.T) {
	s := summonTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"choices":[{"delta":{"content":"summoned work done"}}]}`)
		sse(w, "[DONE]")
	})
	summoner := s.store.NewThread()

	mt := s.threads.SpawnSummoned("do the summoned work", "first", summoner)

	if mt.ParentID != "" {
		t.Errorf("ParentID = %q, want %q (summoned thread must have no structural parent)", mt.ParentID, "")
	}
	if strings.Contains(mt.ID, ".") {
		t.Errorf("summoned thread ID %q contains a dot — must be a root", mt.ID)
	}
	if mt.ID == summoner {
		t.Fatal("summoned thread must be a new thread, not the summoner")
	}

	res := mt.Wait()
	if res.Error != nil {
		t.Fatalf("summoned thread failed: %v", res.Error)
	}

	// The completion notification must land in the summoner's root log
	// with the summoned thread's ID and agent attached.
	notif := waitForNotification(t, s, summoner, mt.ID)
	if notif.Agent != "first" {
		t.Errorf("notification agent = %q, want %q", notif.Agent, "first")
	}
	if !strings.Contains(notif.Message, "summoned work done") {
		t.Errorf("notification message = %q, want the thread's result", notif.Message)
	}
}

// TestSpawnSummonedNotifyNormalizesToRoot verifies the notifyID is
// normalized: passing a child ID still delivers the notification to that
// child's root inbox (rootLog keying).
func TestSpawnSummonedNotifyNormalizesToRoot(t *testing.T) {
	s := summonTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`)
		sse(w, "[DONE]")
	})
	root := s.store.NewThread()

	mt := s.threads.SpawnSummoned("work", "first", root+".child-summoner")
	if res := mt.Wait(); res.Error != nil {
		t.Fatalf("summoned thread failed: %v", res.Error)
	}

	notif := waitForNotification(t, s, root, mt.ID)
	if notif.ThreadID != mt.ID {
		t.Errorf("notification ThreadID = %q, want %q", notif.ThreadID, mt.ID)
	}
}

// TestSummonAgentDispatchSpawnsRoot drives summon_agent through the real
// tool-dispatch switch: the model calls the tool, the loop must return the
// new root thread ID immediately in the tool result, persist it, and the
// summoned root must finish with its completion visible to the summoner.
func TestSummonAgentDispatchSpawnsRoot(t *testing.T) {
	argJSON, err := json.Marshal(map[string]string{
		"agent": "first",
		"task":  "summoned task",
		"label": "lbl-1",
	})
	if err != nil {
		t.Fatalf("marshal summon args: %v", err)
	}
	var calls int32
	s := summonTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			sse(w, fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"summon_agent","arguments":%q}}]}}]}`, argJSON))
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	})
	summoner := s.store.NewThread()

	events, _ := s.HandleMessageWithContext(context.Background(), "summon someone", summoner)
	seen := waitFor(t, events, "done")
	waitClosed(t, events)

	// The tool result must carry the new root thread ID and the label.
	var result string
	for i := range seen {
		if seen[i].Type == "tool_result" && seen[i].ToolCallID == "call_1" {
			result = seen[i].Result
		}
	}
	if result == "" {
		t.Fatalf("no tool_result for call_1 in: %+v", seen)
	}
	if !strings.Contains(result, "lbl-1") {
		t.Fatalf("tool result missing label: %q", result)
	}
	idIdx := strings.Index(result, "Thread ID: ")
	if idIdx < 0 {
		t.Fatalf("tool result missing thread ID: %q", result)
	}
	fields := strings.Fields(result[idIdx+len("Thread ID: "):])
	if len(fields) == 0 {
		t.Fatalf("tool result has no thread ID after marker: %q", result)
	}
	newRoot := fields[0]
	if strings.Contains(newRoot, ".") {
		t.Fatalf("summoned ID %q must be a root (no dot)", newRoot)
	}

	// The summoned root must exist as a peer thread and complete.
	mt, ok := s.threads.Get(newRoot)
	if !ok {
		t.Fatalf("summoned thread %s not registered", newRoot)
	}
	if mt.ParentID != "" {
		t.Errorf("summoned ParentID = %q, want %q", mt.ParentID, "")
	}
	if res := mt.Wait(); res.Error != nil {
		t.Fatalf("summoned thread failed: %v", res.Error)
	}
	waitForNotification(t, s, summoner, newRoot)
}

// TestSummonAgentMarkdownLoads verifies the shipped tools/summon_agent.md
// parses through the production registry path into the schema the dispatch
// case expects: agent and task required, label optional.
func TestSummonAgentMarkdownLoads(t *testing.T) {
	reg := tools.NewRegistry()
	if err := reg.LoadFromMarkdown(filepath.Join("..", "..", "tools", "summon_agent.md")); err != nil {
		t.Fatalf("loading shipped tools/summon_agent.md: %v", err)
	}
	tool, ok := reg.Get("summon_agent")
	if !ok {
		t.Fatal("summon_agent not registered from shipped markdown")
	}
	for _, want := range []string{"agent", "task", "label"} {
		if _, ok := tool.Args[want]; !ok {
			t.Errorf("arg %q missing from shipped definition", want)
		}
	}
	if !tool.Args["agent"].Required || !tool.Args["task"].Required {
		t.Error("agent and task must be required")
	}
	if tool.Args["label"].Required {
		t.Error("label must be optional")
	}
}

// TestSummonAgentEnumInjection verifies summon_agent shares delegate_task's
// agent-name enum injection — the schema the LLM sees must list real agent
// names on the NewSystem startup path.
func TestSummonAgentEnumInjection(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents", "first.md"), []byte(`---
name: first
model: any
---
Root agent.
`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "tools"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tools", "summon_agent.md"), []byte(`---
name: summon_agent
description: test stub
args:
  agent:
    type: string
    description: agent name
---
body
`), 0644); err != nil {
		t.Fatal(err)
	}

	s, err := NewSystem(dir, filepath.Join(dir, "threads"), io.Discard)
	if err != nil {
		t.Fatalf("NewSystem: %v", err)
	}
	tool, ok := s.tools.Get("summon_agent")
	if !ok {
		t.Fatal("summon_agent not loaded by scanTools")
	}
	if got := tool.Args["agent"].Enum; len(got) == 0 {
		t.Error("agent enum not injected — summon_agent must share delegate_task's injection list")
	}
}
