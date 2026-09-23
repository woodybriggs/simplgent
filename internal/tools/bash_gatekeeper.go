package tools

import "fmt"

// BashPolicy maps risk levels to approval actions.
type BashPolicy struct {
	Safe      string `yaml:"safe"      json:"safe"`      // "auto", "prompt", "deny"
	Moderate  string `yaml:"moderate"  json:"moderate"`  // "auto", "prompt", "deny"
	Dangerous string `yaml:"dangerous" json:"dangerous"` // "auto", "prompt", "deny"
	Blocked   string `yaml:"blocked"   json:"blocked"`   // "auto", "prompt", "deny"
}

// DefaultBashPolicy returns the default policy: safe=auto, moderate=prompt, dangerous=prompt, blocked=deny.
func DefaultBashPolicy() *BashPolicy {
	return &BashPolicy{
		Safe:      "auto",
		Moderate:  "prompt",
		Dangerous: "prompt",
		Blocked:   "deny",
	}
}

// actionFor returns the policy action for a risk level.
func (p *BashPolicy) actionFor(risk RiskLevel) string {
	if p == nil {
		return DefaultBashPolicy().actionFor(risk)
	}
	switch risk {
	case RiskSafe:
		return p.Safe
	case RiskModerate:
		return p.Moderate
	case RiskDangerous:
		return p.Dangerous
	case RiskBlocked:
		return p.Blocked
	default:
		return "prompt"
	}
}

// ApprovalFunc is called when a tool call requires user approval.
// It receives the tool name, the classified risk, and the command string.
// Return true to approve, false to deny.
type ApprovalFunc func(toolName string, risk RiskLevel, command string) bool

// BashGatekeeper gates bash tool calls based on command classification and policy.
type BashGatekeeper struct {
	Policy   *BashPolicy
	Approve  ApprovalFunc // called when action is "prompt"
}

func (g *BashGatekeeper) ApproveToolCall(toolName string, args map[string]any) bool {
	if toolName != "bash" {
		return true // only gates bash
	}

	command, _ := args["command"].(string)
	if command == "" {
		return true // no command, let the tool handle the error
	}

	risk := ClassifyCommand(command)
	policy := g.Policy
	if policy == nil {
		policy = DefaultBashPolicy()
	}

	action := policy.actionFor(risk)

	switch action {
	case "auto":
		return true
	case "deny":
		return false
	case "prompt":
		if g.Approve != nil {
			return g.Approve(toolName, risk, command)
		}
		// No approval function — deny by default.
		return false
	default:
		return false
	}
}

// BashDenialError is returned when a bash command is denied by the gatekeeper.
type BashDenialError struct {
	Command string
	Risk    RiskLevel
	Reason  string
}

func (e *BashDenialError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("command denied (%s risk): %s — %s", e.Risk, e.Command, e.Reason)
	}
	return fmt.Sprintf("command denied (%s risk): %s", e.Risk, e.Command)
}
