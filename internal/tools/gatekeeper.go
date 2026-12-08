package tools

// Gatekeeper controls whether a tool execution is allowed to proceed.
// Implementations can prompt the user, apply policy rules, or auto-approve.
type Gatekeeper interface {
	// ApproveToolCall is called before a tool executes. It receives the tool
	// name and the arguments the LLM wants to pass. Return true to allow
	// execution, false to deny.
	ApproveToolCall(toolName string, args map[string]any) bool
}

// AutoApprover allows every tool call without prompting.
type AutoApprover struct{}

func (AutoApprover) ApproveToolCall(toolName string, args map[string]any) bool { return true }

// Policy actions.
const (
	ActionAuto   = "auto"   // run without asking
	ActionPrompt = "prompt" // ask the user first
	ActionDeny   = "deny"   // never run
)

// Verdict is a policy's decision about one tool call, made before it runs.
type Verdict struct {
	Action string // ActionAuto, ActionPrompt or ActionDeny
	Risk   string // optional risk label, e.g. "moderate"
	// Scope groups calls for "allow for this session" approvals: calls with
	// the same tool and scope are approved together. Empty means the tool.
	Scope string
}

// PolicyChecker is a Gatekeeper that reports its decision instead of
// resolving prompts itself, so the caller can ask the user.
type PolicyChecker interface {
	CheckToolCall(toolName string, args map[string]any) Verdict
}
