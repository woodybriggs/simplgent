package markdown

import (
	"bytes"
	"os"
	"path/filepath"

	"simplgent/internal/luasbox"

	"gopkg.in/yaml.v3"
)

type FrontMatter struct {
	Name        string              `yaml:"name"`
	Description string              `yaml:"description"`
	Model       string              `yaml:"model"`
	Tools       []string            `yaml:"tools"`
	Args        map[string]ArgDef   `yaml:"args"`
	Script      string              `yaml:"script"`
	Policy      *luasbox.ToolPolicy `yaml:"policy"`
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

	return ParseFileWith(path, s)
}

// ParseFileWith parses a markdown file with a Lua runner for ![[lua:...]] includes.
// Pass nil if no Lua includes are needed.
func ParseFileWith(path string, lua LuaRunner) (*FrontMatter, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	fm, body, err := ParseFrontMatter(data)
	if err != nil {
		return nil, "", err
	}

	// Resolve include directives in the body.
	resolver := NewResolver(lua)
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
