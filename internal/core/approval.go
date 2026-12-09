package core

import (
	"context"
	"fmt"
	"sync"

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
// (denied). An error means ctx was canceled while waiting.
func (s *System) requestApproval(ctx context.Context, req ApprovalRequest, emit func(StreamEvent)) (bool, error) {
	a := &s.approvals
	a.mu.Lock()
	if a.session[req.key] {
		a.mu.Unlock()
		return true, nil
	}
	if !a.enabled {
		a.mu.Unlock()
		return false, nil
	}
	a.seq++
	req.ID = fmt.Sprintf("approval-%d", a.seq)
	p := &pendingApproval{req: req, decided: make(chan ApprovalDecision, 1)}
	a.pending = append(a.pending, p)
	a.mu.Unlock()

	s.logMsg("[APPROVAL] %s waiting: %s %s (%s)", req.ID, req.Tool, truncate(req.Arguments, 100), req.Risk)
	emit(StreamEvent{Type: "approval_request", Approval: &req, ThreadID: req.ThreadID})

	select {
	case d := <-p.decided:
		s.logMsg("[APPROVAL] %s decided: %d", req.ID, d)
		return d != Deny, nil
	case <-ctx.Done():
		a.mu.Lock()
		for i, q := range a.pending {
			if q == p {
				a.pending = append(a.pending[:i], a.pending[i+1:]...)
				break
			}
		}
		a.mu.Unlock()
		return false, ctx.Err()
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
	ok, err = s.requestApproval(ctx, ApprovalRequest{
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
		return false, fmt.Sprintf("The user denied this %s call%s. Do not retry it unchanged; ask the user how to proceed if you need it.", tc.Function.Name, risk), nil
	}
	return true, "", nil
}
