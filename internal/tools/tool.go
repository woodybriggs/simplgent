package tools

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"simplgent/internal/kv"
	"simplgent/internal/luasbox"
	"simplgent/internal/markdown"
)

// Tool represents a callable tool available to agents.
type Tool struct {
	Name        string
	Description string
	Args        map[string]markdown.ArgDef
	UsageGuide  string
	Execute     func(args map[string]any) (string, error)
	Gatekeeper  Gatekeeper            // optional: gates execution before running
	KV          *kv.Store             // optional: bound into Lua tool sandboxes (require("kv"))
	Sidebar     luasbox.SidebarSetter // optional: bound into Lua tool sandboxes (require("sidebar"))
}

// ToolDefinition is the OpenAI-compatible tool schema sent to the LLM.
type ToolDefinition struct {
	Type     string      `json:"type"`
	Function FunctionDef `json:"function"`
}

type FunctionDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

func (t *Tool) Definition() ToolDefinition {
	props := make(map[string]any)
	required := []string{}

	for name, arg := range t.Args {
		prop := map[string]any{
			"type":        arg.Type,
			"description": arg.Description,
		}
		if len(arg.Enum) > 0 {
			prop["enum"] = arg.Enum
		}
		props[name] = prop
		if arg.Required {
			required = append(required, name)
		}
	}

	return ToolDefinition{
		Type: "function",
		Function: FunctionDef{
			Name:        t.Name,
			Description: t.Description,
			Parameters: map[string]any{
				"type":       "object",
				"properties": props,
				"required":   required,
			},
		},
	}
}

// Registry holds all loaded tools by name.
type Registry struct {
	tools map[string]*Tool
}

func NewRegistry() *Registry {
	return &Registry{tools: make(map[string]*Tool)}
}

func (r *Registry) Register(tool *Tool) {
	r.tools[tool.Name] = tool
}

func (r *Registry) Get(name string) (*Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

func (r *Registry) Count() int {
	return len(r.tools)
}

func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// SetGatekeeper assigns a gatekeeper to a tool by name. The gatekeeper is
// checked before the tool's Execute function runs. If the gatekeeper denies
// the call, Execute is never invoked.
func (r *Registry) SetGatekeeper(name string, gk Gatekeeper) {
	if t, ok := r.tools[name]; ok {
		t.Gatekeeper = gk
	}
}

// LoadFromMarkdown parses a tool definition markdown file and registers it.
func (r *Registry) LoadFromMarkdown(path string) error {
	fm, body, err := markdown.ParseFile(path)
	if err != nil {
		return err
	}

	tool := &Tool{
		Name:        fm.Name,
		Description: fm.Description,
		Args:        fm.Args,
		UsageGuide:  body,
	}

	// Lua script tools: execution is defined by the script file.
	if fm.Script != "" {
		scriptPath := fm.Script
		if !filepath.IsAbs(scriptPath) {
			scriptPath = filepath.Join(filepath.Dir(path), scriptPath)
		}
		policy := fm.Policy
		tool.Execute = func(args map[string]any) (string, error) {
			var opts []luasbox.Option
			if tool.KV != nil {
				opts = append(opts, luasbox.WithKV(tool.KV))
			}
			if tool.Sidebar != nil {
				opts = append(opts, luasbox.WithSidebar(tool.Sidebar))
			}
			sb := luasbox.NewSandbox(policy, nil, opts...)
			defer sb.Close()
			return sb.Execute(scriptPath, args)
		}
		r.Register(tool)
		return nil
	}

	// Built-in tools.
	switch fm.Name {
	case "bash":
		tool.Execute = executeBash
		// Set up bash gatekeeper from tool_policy frontmatter.
		if fm.ToolPolicy != nil {
			bp := &BashPolicy{
				Safe:      fm.ToolPolicy["safe"],
				Moderate:  fm.ToolPolicy["moderate"],
				Dangerous: fm.ToolPolicy["dangerous"],
				Blocked:   fm.ToolPolicy["blocked"],
			}
			tool.Gatekeeper = &BashGatekeeper{Policy: bp}
		}
	default:
		tool.Execute = func(args map[string]any) (string, error) {
			return "", fmt.Errorf("tool %q has no execution handler", fm.Name)
		}
	}

	r.Register(tool)
	return nil
}

func executeBash(args map[string]any) (string, error) {
	command, _ := args["command"].(string)
	if command == "" {
		return "", fmt.Errorf("missing required argument: command")
	}

	timeout := 30
	if t, ok := args["timeout"].(float64); ok {
		timeout = int(t)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "bash", "-c", command)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out) + "\nError: " + err.Error(), nil
	}
	return strings.TrimSpace(string(out)), nil
}
