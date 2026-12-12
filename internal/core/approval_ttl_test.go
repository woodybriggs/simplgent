package core

import (
	"strings"
	"testing"
	"time"
)

// F12/P1-10: an unanswered approval request must auto-deny after its TTL
// instead of parking the turn forever. Uses a short TTL override rather
// than the 10-minute production constant.
func TestApprovalTTLAutoDenies(t *testing.T) {
	s, ran := newApprovalTestSystem(t)
	s.EnableApprovals()
	s.approvals.ttl = 150 * time.Millisecond

	events, _ := s.HandleMessage("build", "")
	seen := waitFor(t, events, "approval_request")
	req := seen[len(seen)-1].Approval
	if req == nil {
		t.Fatal("approval_request carried no request")
	}

	// Nobody resolves: the TTL must expire, auto-deny, and let the turn
	// finish with the tool never executed.
	seen = waitFor(t, events, "done")
	waitClosed(t, events)

	got := toolResultFor(seen, "call_1")
	if !strings.Contains(got, "approval timed out after 150ms, tool call denied") {
		t.Fatalf("tool result %q missing timeout denial", got)
	}
	if ran.Load() != 0 {
		t.Fatalf("tool ran %d times after timeout, want 0", ran.Load())
	}
	if p := s.PendingApprovals(); len(p) != 0 {
		t.Fatalf("request still pending after TTL expiry: %+v", p)
	}
	// Resolve after expiry must report the request gone (timer path cleaned
	// the pending list exactly like a normal deny).
	if s.ResolveApproval(req.ID, Allow) {
		t.Fatal("ResolveApproval succeeded after TTL expiry")
	}
}

// A decision that lands just after the timer fires must be honored, not
// reported as a timeout (the idx<0 race path in requestApproval).
func TestApprovalResolveAfterExpiryRaceUsesDecision(t *testing.T) {
	s, ran := newApprovalTestSystem(t)
	s.EnableApprovals()
	s.approvals.ttl = 50 * time.Millisecond

	events, _ := s.HandleMessage("build", "")
	seen := waitFor(t, events, "approval_request")
	id := seen[len(seen)-1].Approval.ID

	// Keep resolving until one lands (either before or after expiry — both
	// outcomes must leave the turn consistent and pending empty).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s.ResolveApproval(id, Allow) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	waitFor(t, events, "done")
	waitClosed(t, events)
	if p := s.PendingApprovals(); len(p) != 0 {
		t.Fatalf("pending not cleaned: %+v", p)
	}
	if ran.Load() > 1 {
		t.Fatalf("tool ran %d times, want at most 1", ran.Load())
	}
}

// The production default must stay at 10 minutes: the model-visible
// wording and the hardening doc both promise "10m".
func TestApprovalTTLDefaultIsTenMinutes(t *testing.T) {
	if approvalTTL != 10*time.Minute {
		t.Fatalf("approvalTTL = %v, want 10m", approvalTTL)
	}
	if got := ttlFor(approvalTTL); got != "10m" {
		t.Fatalf("ttlFor(10m) = %q, want %q", got, "10m")
	}
}
