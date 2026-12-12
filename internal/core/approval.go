package core

import (
	"context"
	"fmt"
	"sync"
	"time"

	"simplgent/internal/llm"
	"simplgent/internal/tools"
)

// ApprovalRequest asks the user whether a tool call may run. It is raised
// when a tool's policy says "prompt" (e.g. a moderate-risk bash command).
type ApprovalRequest struct {
	ID         string `json:"id"`
	ThreadID   string `json:"thread_id"`
	Agent      string `json:"agent"`
	Tool       string `json:"tool"`
	ToolCallID string `json:"tool_call_id"`
	Arguments  string `json:"arguments"`      // raw JSON
	Risk       string `json:"risk,omitempty"` // e.g. "moderate"
	// Scope describes what "allow for this session" covers, e.g.
	// "moderate bash commands".
	Scope string `json:"scope"`

	key string // session-approval key: tool + policy scope
}

// ApprovalDecision is the user's answer to an ApprovalRequest.
type ApprovalDecision int

const (
	Deny         ApprovalDecision = iota
	Allow                         // this call only
	AllowSession                  // this call and others in its scope until restart
)

// approvalTTL bounds how long a tool-approval request may wait for the user
// before it is auto-denied (F12/P1-10). Deny is the safe default: an
// unanswered prompt must not park a turn forever. Ten minutes is long enough
// for a human to notice a prompt and short enough that a forgotten prompt
// cannot wedge a thread overnight.
const approvalTTL = 10 * time.Minute

// ttlFor formats an approval TTL the way the model-visible denial and log
// lines should read: whole minutes as "10m", anything else verbatim.
func ttlFor(d time.Duration) string {
	if d > 0 && d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return d.String()
}

type pendingApproval struct {
	req     ApprovalRequest
	decided chan ApprovalDecision
}

// approvals tracks requests waiting on the user. The zero value is ready.
type approvals struct {
	mu      sync.Mutex
	enabled bool
	seq     int
	pending []*pendingApproval // oldest first
	session map[string]bool    // keys approved for the session

	// ttl overrides approvalTTL when non-zero (test hook: a short TTL
	// exercises expiry without a 10-minute wait).
	ttl time.Duration
}

// EnableApprovals turns on interactive approvals: tool calls whose policy
// says "prompt" wait for ResolveApproval. Clients that never resolve
// approvals (the default) get those calls denied, so they cannot hang.
func (s *System) EnableApprovals() {
	s.approvals.mu.Lock()
	s.approvals.enabled = true
	s.approvals.mu.Unlock()
}

// PendingApprovals returns the requests waiting on the user, oldest first.
// It includes requests from background tasks, whose events nobody streams.
func (s *System) PendingApprovals() []ApprovalRequest {
	s.approvals.mu.Lock()
	defer s.approvals.mu.Unlock()
	out := make([]ApprovalRequest, len(s.approvals.pending))
	for i, p := range s.approvals.pending {
		out[i] = p.req
	}
	return out
}

// ResolveApproval answers a pending request. It reports false if the request
// is no longer pending (already answered, or its turn was canceled).
func (s *System) ResolveApproval(id string, d ApprovalDecision) bool {
	a := &s.approvals
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, p := range a.pending {
		if p.req.ID != id {
			continue
		}
		a.pending = append(a.pending[:i], a.pending[i+1:]...)
		if d == AllowSession {
			if a.session == nil {
				a.session = make(map[string]bool)
			}
			a.session[p.req.key] = true
		}
		p.decided <- d // buffered: never blocks
		return true
	}
	return false
}

// requestApproval waits for the user to decide on req. It returns at once if
// the scope was approved for the session, or if approvals are not enabled
// (denied). When the approval TTL expires the request is auto-denied (deny is
// the safe default, F12) and denial carries the model-visible explanation.
// An error means ctx was canceled while waiting.
func (s *System) requestApproval(ctx context.Context, req ApprovalRequest, emit func(StreamEvent)) (allowed bool, denial string, err error) {
	a := &s.approvals
	a.mu.Lock()
	if a.session[req.key] {
		a.mu.Unlock()
		return true, "", nil
	}
	if !a.enabled {
		a.mu.Unlock()
		return false, "", nil
	}
	a.seq++
	req.ID = fmt.Sprintf("approval-%d", a.seq)
	p := &pendingApproval{req: req, decided: make(chan ApprovalDecision, 1)}
	a.pending = append(a.pending, p)
	ttl := a.ttl
	a.mu.Unlock()
	if ttl <= 0 {
		ttl = approvalTTL
	}

	s.logMsg("[APPROVAL] %s waiting: %s %s (%s)", req.ID, req.Tool, truncate(req.Arguments, 100), req.Risk)
	emit(StreamEvent{Type: "approval_request", Approval: &req, ThreadID: req.ThreadID})

	// One timer per wait, stopped on every exit path (decided, canceled,
	// expiry): time.After would leave the timer running until it fires,
	// and there is no goroutine here to leak either way (F12).
	timer := time.NewTimer(ttl)
	defer timer.Stop()

	select {
	case d := <-p.decided:
		s.logMsg("[APPROVAL] %s decided: %d", req.ID, d)
		return d != Deny, "", nil
	case <-timer.C:
		a.mu.Lock()
		idx := -1
		for i, q := range a.pending {
			if q == p {
				idx = i
				break
			}
		}
		if idx >= 0 {
			a.pending = append(a.pending[:idx], a.pending[idx+1:]...)
		}
		a.mu.Unlock()
		if idx < 0 {
			// ResolveApproval won the race and already recorded the
			// decision — honor it instead of reporting a phantom timeout.
			d := <-p.decided
			s.logMsg("[APPROVAL] %s decided: %d", req.ID, d)
			return d != Deny, "", nil
		}
		if ctx.Err() != nil {
			return false, "", ctx.Err()
		}
		msg := fmt.Sprintf("approval timed out after %s, tool call denied", ttlFor(ttl))
		s.logMsg("[APPROVAL] %s %s", req.ID, msg)
		return false, fmt.Sprintf("The user did not answer in time: %s. Do not retry it unchanged; ask the user how to proceed if you need it.", msg), nil
	case <-ctx.Done():
		a.mu.Lock()
		for i, q := range a.pending {
			if q == p {
				a.pending = append(a.pending[:i], a.pending[i+1:]...)
				break
			}
		}
		a.mu.Unlock()
		return false, "", ctx.Err()
	}
}

// checkToolPolicy applies the tool's policy to a call, asking the user when
// it says "prompt". If the call may not run, denial is the tool result to
// give the agent. err is non-nil only if ctx was canceled while waiting.
func (s *System) checkToolPolicy(ctx context.Context, tool *tools.Tool, tc llm.ToolCall, args map[string]any, threadID, agent string, emit func(StreamEvent)) (allowed bool, denial string, err error) {
	if tool.Gatekeeper == nil {
		return true, "", nil
	}
	pc, ok := tool.Gatekeeper.(tools.PolicyChecker)
	if !ok {
		if tool.Gatekeeper.ApproveToolCall(tc.Function.Name, args) {
			return true, "", nil
		}
		return false, fmt.Sprintf("Tool %q denied by security policy.", tc.Function.Name), nil
	}

	v := pc.CheckToolCall(tc.Function.Name, args)
	risk := ""
	if v.Risk != "" {
		risk = " (" + v.Risk + " risk)"
	}
	switch v.Action {
	case tools.ActionAuto:
		return true, "", nil
	case tools.ActionPrompt:
	default:
		return false, fmt.Sprintf("Tool %q denied by security policy%s. Do not retry it; find another way or ask the user.", tc.Function.Name, risk), nil
	}

	scope := tc.Function.Name + " calls"
	if v.Scope != "" {
		scope = v.Scope + " " + tc.Function.Name + " commands"
	}
	ok, denialMsg, err := s.requestApproval(ctx, ApprovalRequest{
		ThreadID:   threadID,
		Agent:      agent,
		Tool:       tc.Function.Name,
		ToolCallID: tc.ID,
		Arguments:  tc.Function.Arguments,
		Risk:       v.Risk,
		Scope:      scope,
		key:        tc.Function.Name + "|" + v.Scope,
	}, emit)
	if err != nil {
		return false, "", err
	}
	if !ok {
		if denialMsg != "" {
			return false, denialMsg, nil
		}
		return false, fmt.Sprintf("The user denied this %s call%s. Do not retry it unchanged; ask the user how to proceed if you need it.", tc.Function.Name, risk), nil
	}
	return true, "", nil
}
