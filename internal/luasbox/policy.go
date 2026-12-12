package luasbox

// ToolPolicy declares per-module and per-function access rules for a Lua tool script.
type ToolPolicy struct {
	Modules   map[string]string `yaml:"modules"   json:"modules"`
	Functions map[string]string `yaml:"functions" json:"functions"`
}

// GetModule returns the access rule for a module ("auto", "prompt", "deny")
// or "" if not declared.
func (p *ToolPolicy) GetModule(name string) string {
	if p == nil || p.Modules == nil {
		return ""
	}
	return p.Modules[name]
}

// GetFunction returns the access rule for a function ("auto", "prompt",
// "prompt:args", "deny") or "" if not declared.
func (p *ToolPolicy) GetFunction(name string) string {
	if p == nil || p.Functions == nil {
		return ""
	}
	return p.Functions[name]
}

// Gatekeeper decides whether to approve a prompt request at runtime.
type Gatekeeper interface {
	// ApproveModule is called when a script requires a module with policy "prompt".
	ApproveModule(name string) bool

	// ApproveCall is called when a script calls a function with policy
	// "prompt" or "prompt:args". For "prompt:args", args contains the
	// string representations of the call arguments.
	ApproveCall(name string, args []string) bool
}

// AutoApprover approves every request. Suitable for tools that don't need
// human-in-the-loop gating.
type AutoApprover struct{}

func (AutoApprover) ApproveModule(name string) bool              { return true }
func (AutoApprover) ApproveCall(name string, args []string) bool { return true }
