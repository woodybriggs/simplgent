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
