package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// TestOrphanThreadContract pins orphan_thread's System-layer contract:
// only a root may orphan, the target must be a managed member of the
// caller's own conversation, and a successful orphan flags the thread and
// clears its parent. Rejection checks run before the success case because
// success mutates the tree.
func TestOrphanThreadContract(t *testing.T) {
	s := newCancelTestSystem(t, blockingHandler, make(chan struct{}))
	parent := s.store.NewThread()
	child := s.threads.SpawnChild("work", "first", parent+".kid", parent, false)
	t.Cleanup(func() { child.Cancel(); child.Wait() })

	root2 := s.store.NewThread()
	child2 := s.threads.SpawnChild("work", "first", root2+".kid", root2, false)
	t.Cleanup(func() { child2.Cancel(); child2.Wait() })

	cases := []struct {
		name, caller, target, want string
	}{
		{"sub-thread caller", parent + ".kid", parent, "sub-threads cannot orphan threads"},
		{"empty target", parent, "", "thread_id is required"},
		{"self target", parent, parent, "cannot orphan the calling thread"},
		{"unknown target", parent, "no-such-thread", "Unknown thread ID"},
		{"other conversation", parent, child2.ID, "not part of this conversation"},
	}
	for _, tc := range cases {
		if got := s.orphanThread(tc.caller, tc.target); !strings.Contains(got, tc.want) {
			t.Errorf("%s: orphanThread = %q, want substring %q", tc.name, got, tc.want)
		}
	}
	// Rejections must leave the tree untouched.
	if p, ok := s.threads.ParentOf(child.ID); !ok || p != parent {
		t.Fatalf("ParentOf after rejections = (%q, %v), want (%q, true)", p, ok, parent)
	}

	got := s.orphanThread(parent, child.ID)
	if !strings.Contains(got, "flagged as its own conversation root") {
		t.Fatalf("success result = %q", got)
	}
	if p, ok := s.threads.ParentOf(child.ID); !ok || p != "" {
		t.Errorf("ParentOf after orphan = (%q, %v), want empty parent", p, ok)
	}
	if !s.IsRootThread(child.ID) {
		t.Errorf("IsRootThread(orphan) = false, want true")
	}
	if s.RootOf(child.ID) != child.ID {
		t.Errorf("RootOf(orphan) = %q, want itself", s.RootOf(child.ID))
	}
	// The sibling subtree is untouched.
	if p, ok := s.threads.ParentOf(child2.ID); !ok || p != root2 {
		t.Errorf("ParentOf(sibling) = (%q, %v), want (%q, true)", p, ok, root2)
	}
}

// TestOrphanEscapesParentCascade pins the survival half of orphan_thread:
// ParentID keys both parent-side controls — stopTask's ownership check and
// Cancel's child sweep — so a cleared ParentID must make the orphan
// invisible to both, while the old parent itself still cancels normally.
func TestOrphanEscapesParentCascade(t *testing.T) {
	s := newCancelTestSystem(t, blockingHandler, make(chan struct{}))
	parent := s.threads.Spawn("parent turn", "first")
	child := s.threads.SpawnChild("work", "first", parent.ID+".kid", parent.ID, false)
	t.Cleanup(func() {
		child.Cancel()
		child.Wait()
		parent.Cancel()
		parent.Wait()
	})

	if got := s.orphanThread(parent.ID, child.ID); !strings.Contains(got, "flagged as its own conversation root") {
		t.Fatalf("orphanThread = %q", got)
	}

	// The old parent lost ownership: stop_task must refuse.
	if got := s.stopTask(t.Context(), parent.ID, child.ID); !strings.HasPrefix(got, "Unknown task ID") {
		t.Errorf("old parent stop_task = %q, want Unknown task ID", got)
	}
	// Cancel(parent)'s sweep matches child.ParentID == parent — the orphan
	// must survive it and stay running.
	s.threads.Cancel(parent.ID)
	if status, _ := s.threads.GetStatus(child.ID); status != StatusRunning {
		t.Errorf("orphan status after Cancel(parent) = %q, want running", status)
	}
	// The old parent itself still cancels normally (control).
	if status, _ := s.threads.GetStatus(parent.ID); status == StatusRunning {
		t.Errorf("parent status after Cancel = running, want stopped")
	}
}

// TestOrphanThreadDispatch drives orphan_thread through the real
// tool-dispatch switch: the model calls the tool with the target's ID, the
// loop must return the contract result and leave the target orphaned.
// Requests that do not carry the root's user message belong to the spawned
// child's own turn and block (the child must outlive nothing here — it is
// cleaned up), so the root's call ordering stays deterministic.
func TestOrphanThreadDispatch(t *testing.T) {
	const rootMsg = "orphan the kid"
	var argJSON []byte
	var rootCalls int32

	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), rootMsg) {
			<-r.Context().Done() // the spawned child's turn: block until cancelled
			return
		}
		if atomic.AddInt32(&rootCalls, 1) == 1 {
			sse(w, fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"orphan_thread","arguments":%q}}]}}]}`, argJSON))
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}, make(chan struct{}))

	parent := s.store.NewThread()
	child := s.threads.SpawnChild("work", "first", parent+".kid", parent, false)
	t.Cleanup(func() { child.Cancel(); child.Wait() })

	var err error
	argJSON, err = json.Marshal(map[string]string{"thread_id": child.ID})
	if err != nil {
		t.Fatalf("marshal orphan args: %v", err)
	}

	events, _ := s.HandleMessageWithContext(context.Background(), rootMsg, parent)
	seen := waitFor(t, events, "done")
	waitClosed(t, events)

	var result string
	for i := range seen {
		if seen[i].Type == "tool_result" && seen[i].ToolCallID == "call_1" {
			result = seen[i].Result
		}
	}
	if !strings.Contains(result, "flagged as its own conversation root") {
		t.Fatalf("tool_result = %q, want contract success", result)
	}
	if !s.IsRootThread(child.ID) {
		t.Error("target not flagged as root after dispatch")
	}
	if p, ok := s.threads.ParentOf(child.ID); !ok || p != "" {
		t.Errorf("ParentOf after dispatch = (%q, %v), want empty parent", p, ok)
	}
}
