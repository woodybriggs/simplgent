package core

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"simplgent/internal/tools"
)

// promptPolicy asks for approval on every call, scoped as "test".
type promptPolicy struct{}

func (promptPolicy) ApproveToolCall(string, map[string]any) bool { return false }
func (promptPolicy) CheckToolCall(string, map[string]any) tools.Verdict {
	return tools.Verdict{Action: tools.ActionPrompt, Risk: "moderate", Scope: "moderate"}
}

// newApprovalTestSystem returns a System whose model calls the gated "slow"
// tool once per user turn, then answers "ok"; ran counts tool executions.
func newApprovalTestSystem(t *testing.T) (s *System, ran *atomic.Int32) {
	t.Helper()
	release := make(chan struct{})
	close(release) // the tool returns immediately
	var calls atomic.Int32
	s = newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1)%2 == 1 {
			sse(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"slow","arguments":"{\"command\":\"go build\"}"}}]}}]}`)
		} else {
			sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`)
		}
		sse(w, "[DONE]")
	}, release)
	ran = &atomic.Int32{}
	tool, _ := s.tools.Get("slow")
	exec := tool.Execute
	tool.Execute = func(a map[string]any) (string, error) { ran.Add(1); return exec(a) }
	tool.Gatekeeper = promptPolicy{}
	return s, ran
}

func toolResultFor(seen []StreamEvent, id string) string {
	for _, ev := range seen {
		if ev.Type == "tool_result" && ev.ToolCallID == id {
			return ev.Result
		}
	}
	return ""
}

func TestApprovalAllowRunsTool(t *testing.T) {
	s, ran := newApprovalTestSystem(t)
	s.EnableApprovals()
	events, _ := s.HandleMessage("build", "")

	seen := waitFor(t, events, "approval_request")
	req := seen[len(seen)-1].Approval
	if req == nil || req.Tool != "slow" || req.Risk != "moderate" || !strings.Contains(req.Arguments, "go build") {
		t.Fatalf("bad approval request: %+v", req)
	}
	if p := s.PendingApprovals(); len(p) != 1 || p[0].ID != req.ID {
		t.Fatalf("pending = %+v", p)
	}
	if !s.ResolveApproval(req.ID, Allow) {
		t.Fatal("ResolveApproval returned false")
	}
	seen = waitFor(t, events, "done")
	if got := toolResultFor(seen, "call_1"); got != "finished" || ran.Load() != 1 {
		t.Fatalf("tool result %q, ran %d", got, ran.Load())
	}
	if len(s.PendingApprovals()) != 0 || s.ResolveApproval(req.ID, Allow) {
		t.Fatal("request still pending after resolve")
	}
}

func TestApprovalDenySkipsTool(t *testing.T) {
	s, ran := newApprovalTestSystem(t)
	s.EnableApprovals()
	events, _ := s.HandleMessage("build", "")
	seen := waitFor(t, events, "approval_request")
	s.ResolveApproval(seen[len(seen)-1].Approval.ID, Deny)
	seen = waitFor(t, events, "done")
	if got := toolResultFor(seen, "call_1"); !strings.Contains(got, "user denied") || ran.Load() != 0 {
		t.Fatalf("tool result %q, ran %d", got, ran.Load())
	}
}

func TestApprovalAllowSessionSkipsLaterPrompts(t *testing.T) {
	s, ran := newApprovalTestSystem(t)
	s.EnableApprovals()
	events, tid := s.HandleMessage("build", "")
	seen := waitFor(t, events, "approval_request")
	s.ResolveApproval(seen[len(seen)-1].Approval.ID, AllowSession)
	waitFor(t, events, "done")
	waitClosed(t, events)

	events, _ = s.HandleMessage("again", tid)
	seen = waitFor(t, events, "done")
	for _, ev := range seen {
		if ev.Type == "approval_request" {
			t.Fatal("asked again after allow-for-session")
		}
	}
	if ran.Load() != 2 {
		t.Fatalf("ran %d, want 2", ran.Load())
	}
}

func TestApprovalDisabledDenies(t *testing.T) {
	s, ran := newApprovalTestSystem(t)
	events, _ := s.HandleMessage("build", "")
	seen := waitFor(t, events, "done")
	if got := toolResultFor(seen, "call_1"); !strings.Contains(got, "denied") || ran.Load() != 0 {
		t.Fatalf("tool result %q, ran %d", got, ran.Load())
	}
}

func TestApprovalCancelWhileWaiting(t *testing.T) {
	s, ran := newApprovalTestSystem(t)
	s.EnableApprovals()
	ctx, cancel := context.WithCancel(context.Background())
	events, _ := s.HandleMessageWithContext(ctx, "build", "")
	waitFor(t, events, "approval_request")
	cancel()
	waitFor(t, events, "canceled")
	waitClosed(t, events)
	deadline := time.Now().Add(time.Second)
	for len(s.PendingApprovals()) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(s.PendingApprovals()) != 0 || ran.Load() != 0 {
		t.Fatalf("pending %d, ran %d", len(s.PendingApprovals()), ran.Load())
	}
}
