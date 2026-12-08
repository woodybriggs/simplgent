package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// httpPostDecision POSTs a decision to /approvals/{id} and returns the status.
func httpPostDecision(t *testing.T, base, id, body string) int {
	t.Helper()
	resp, err := http.Post(base+"/approvals/"+id, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /approvals/%s: %v", id, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// TestServerApprovalsLifecycle exercises the HTTP approval endpoints end to
// end: NewServer enables approvals, GET /approvals lists the pending request,
// POST /approvals/{id} resolves it, and the gated tool then runs.
func TestServerApprovalsLifecycle(t *testing.T) {
	s, ran := newApprovalTestSystem(t)
	ts := httptest.NewServer(NewServer(s).Handler()) // NewServer enables approvals
	defer ts.Close()

	events, _ := s.HandleMessage("build", "")
	seen := waitFor(t, events, "approval_request")
	req := seen[len(seen)-1].Approval
	if req == nil {
		t.Fatal("approval_request event missing approval payload")
	}

	// List: exactly one pending request, matching the event.
	resp, err := http.Get(ts.URL + "/approvals")
	if err != nil {
		t.Fatalf("GET /approvals: %v", err)
	}
	var pending []ApprovalRequest
	if err := json.NewDecoder(resp.Body).Decode(&pending); err != nil {
		resp.Body.Close()
		t.Fatalf("decoding /approvals: %v", err)
	}
	resp.Body.Close()
	if len(pending) != 1 || pending[0].ID != req.ID {
		t.Fatalf("pending = %+v, want exactly [%s]", pending, req.ID)
	}

	// Bad decision → 400; unknown id → 404.
	if got := httpPostDecision(t, ts.URL, req.ID, `{"decision":"maybe"}`); got != http.StatusBadRequest {
		t.Errorf("bad decision: status %d, want 400", got)
	}
	if got := httpPostDecision(t, ts.URL, "approval-999", `{"decision":"allow"}`); got != http.StatusNotFound {
		t.Errorf("unknown id: status %d, want 404", got)
	}

	// Resolve for real; answering again is a 404 (no longer pending).
	if got := httpPostDecision(t, ts.URL, req.ID, `{"decision":"allow"}`); got != http.StatusOK {
		t.Fatalf("resolve: status %d, want 200", got)
	}
	if got := httpPostDecision(t, ts.URL, req.ID, `{"decision":"allow"}`); got != http.StatusNotFound {
		t.Errorf("double resolve: status %d, want 404", got)
	}

	seen = waitFor(t, events, "done")
	waitClosed(t, events)
	if got := toolResultFor(seen, "call_1"); got != "finished" || ran.Load() != 1 {
		t.Fatalf("tool result %q, ran %d", got, ran.Load())
	}
}

// TestServerApprovalDeny checks the deny mapping: the tool must not run and
// the agent gets a denial as the tool result.
func TestServerApprovalDeny(t *testing.T) {
	s, ran := newApprovalTestSystem(t)
	ts := httptest.NewServer(NewServer(s).Handler())
	defer ts.Close()

	events, _ := s.HandleMessage("build", "")
	seen := waitFor(t, events, "approval_request")
	id := seen[len(seen)-1].Approval.ID

	if got := httpPostDecision(t, ts.URL, id, `{"decision":"deny"}`); got != http.StatusOK {
		t.Fatalf("deny: status %d, want 200", got)
	}
	seen = waitFor(t, events, "done")
	waitClosed(t, events)
	if got := toolResultFor(seen, "call_1"); !strings.Contains(got, "denied") || ran.Load() != 0 {
		t.Fatalf("tool result %q, ran %d", got, ran.Load())
	}
}
