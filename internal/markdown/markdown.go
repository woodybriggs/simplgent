package markdown

import (
	"bytes"
	"os"
	"path/filepath"

	"simplgent/internal/luasbox"

	"gopkg.in/yaml.v3"
)

// ThreadMeta carries per-thread runtime metadata that is injected into the
// Lua VM as the `thread_meta` global when resolving Lua includes.
type ThreadMeta struct {
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
}

type FrontMatter struct {
	Name            string              `yaml:"name"`
	Description     string              `yaml:"description"`
	Model           string              `yaml:"model"`
	System          int                 `yaml:"system"` // 1 = decision agent (system one), 2 = conversational agent (default)
	ContextLength   int                 `yaml:"context_length"`
	CompactEvery    int                 `yaml:"compact_every"`    // roll the turn's tool work into a summary every N tool rounds (0 = off)
	ReasoningEffort string              `yaml:"reasoning_effort"` // "low", "medium" or "high": ask a reasoning model to think first ("" = server default)
	Tools           []string            `yaml:"tools"`
	Args            map[string]ArgDef   `yaml:"args"`
	State           map[string]ArgDef   `yaml:"state"` // system:1 — state fields passed to the model
	Questions       map[string]Question `yaml:"questions"`
	Script          string              `yaml:"script"`
	Policy          *luasbox.ToolPolicy `yaml:"policy"`
	ToolPolicy      map[string]string   `yaml:"tool_policy"`
}

// Question defines a typed question for a system:1 decision agent.
type Question struct {
	Type    string   `yaml:"type"` // noul, choice, score
	Options []string `yaml:"options,omitempty"`
	Scale   []string `yaml:"scale,omitempty"`
}

type ArgDef struct {
	Type        string   `yaml:"type"`
	Description string   `yaml:"description"`
	Required    bool     `yaml:"required"`
	Enum        []string `yaml:"enum"`
}

// ParseFile parses a markdown file and resolves any include directives in the body.
func ParseFile(path string) (*FrontMatter, string, error) {

	s := luasbox.NewSandbox(nil, nil)

	return ParseFileWith(path, s, nil)
}

// ParseFileWith parses a markdown file with a Lua runner for ![[lua:...]] includes.
// Pass nil if no Lua includes are needed. Pass a ThreadMeta to inject thread
// metadata into the Lua VM as the `thread_meta` global. The parsed frontmatter
// is automatically injected as the `agent` global.
func ParseFileWith(path string, lua LuaRunner, meta *ThreadMeta) (*FrontMatter, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	fm, body, err := ParseFrontMatter(data)
	if err != nil {
		return nil, "", err
	}

	// Build agent args from frontmatter for the Lua VM.
	agentArgs := map[string]any{
		"name":           fm.Name,
		"description":    fm.Description,
		"model":          fm.Model,
		"context_length": fm.ContextLength,
	}

	// Resolve include directives in the body.
	resolver := NewResolver(lua)
	if meta != nil {
		resolver.WithMeta(meta)
	}
	resolver.WithAgent(agentArgs)
	resolved, err := resolver.Resolve(body, filepath.Dir(path))
	if err != nil {
		return nil, "", err
	}

	return fm, resolved, nil
}

func ParseFrontMatter(data []byte) (*FrontMatter, string, error) {
	parts := bytes.SplitN(data, []byte("---"), 3)
	if len(parts) < 3 {
		return &FrontMatter{}, string(data), nil
	}

	var fm FrontMatter
	if err := yaml.Unmarshal(parts[1], &fm); err != nil {
		return nil, "", err
	}

	return &fm, string(bytes.TrimSpace(parts[2])), nil
}
