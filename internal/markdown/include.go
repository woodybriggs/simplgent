// Package include provides markdown inclusion with pragma-once semantics.
//
// Directives:
//
//	![[path]]             — verbatim text include (equivalent to ![[text:path]])
//	![[text:path]]        — verbatim text include
//	![[lua:path]]         — execute Lua script, inject stdout
//
// Paths are resolved relative to the including file's directory.
// A file can only be included once per resolve tree (pragma-once).
package markdown

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var directiveRe = regexp.MustCompile(`!\[\[((?:text|lua):)?([^\]]+)\]\]`)

const maxDepth = 10

// LuaRunner executes a Lua script and returns its output.
// Implementations should not allow side effects beyond stdout.
type LuaRunner interface {
	Execute(scriptPath string, args map[string]any) (string, error)
}

// Resolver resolves include directives in a markdown body.
type Resolver struct {
	lua   LuaRunner
	seen  map[string]bool
	meta  *ThreadMeta
	agent map[string]any
}

// NewResolver creates a Resolver. lua may be nil if no Lua includes are needed.
func NewResolver(lua LuaRunner) *Resolver {
	return &Resolver{
		lua:  lua,
		seen: make(map[string]bool),
	}
}

// WithMeta sets thread metadata that will be passed to Lua scripts as the
// `thread_meta` global. Returns the resolver for chaining.
func (r *Resolver) WithMeta(meta *ThreadMeta) *Resolver {
	r.meta = meta
	return r
}

// WithAgent sets agent metadata (typically from frontmatter) that will be
// passed to Lua scripts as the `agent` global. Returns the resolver for chaining.
func (r *Resolver) WithAgent(agent map[string]any) *Resolver {
	r.agent = agent
	return r
}

// Resolve processes body, replacing all include directives with file contents.
// baseDir is the directory from which relative paths are resolved.
func (r *Resolver) Resolve(body string, baseDir string) (string, error) {
	return r.resolve(body, baseDir, 0)
}

func (r *Resolver) resolve(body string, baseDir string, depth int) (string, error) {
	var out strings.Builder
	lastEnd := 0

	for _, loc := range directiveRe.FindAllStringSubmatchIndex(body, -1) {
		// Skip directives wrapped in backticks (`![[...]]`).
		if loc[0] > 0 && body[loc[0]-1] == '`' && loc[1] < len(body) && body[loc[1]] == '`' {
			out.WriteString(body[lastEnd : loc[1]+1]) // emit backtick-wrapped text as literal
			lastEnd = loc[1] + 1
			continue
		}

		// Append text before this directive.
		out.WriteString(body[lastEnd:loc[0]])

		// Extract capture groups.
		prefix := ""
		if loc[2] >= 0 {
			prefix = body[loc[2]:loc[3]]
		}
		path := body[loc[4]:loc[5]]

		// Resolve absolute path.
		absPath := path
		if !filepath.IsAbs(path) {
			absPath = filepath.Join(baseDir, path)
		}
		absPath = filepath.Clean(absPath)

		// Pragma-once check.
		if r.seen[absPath] {
			return "", fmt.Errorf("pragma-once: %s already included", path)
		}
		r.seen[absPath] = true

		// Process the directive.
		switch prefix {
		case "lua:":
			if r.lua == nil {
				return "", fmt.Errorf("include lua %s: no lua runner configured", path)
			}
			var args map[string]any
			if r.meta != nil || r.agent != nil {
				args = make(map[string]any)
				if r.meta != nil {
					args["thread_meta"] = map[string]any{
						"prompt_tokens":     r.meta.PromptTokens,
						"completion_tokens": r.meta.CompletionTokens,
						"total_tokens":      r.meta.TotalTokens,
					}
				}
				if r.agent != nil {
					args["agent"] = r.agent
				}
			}
			result, err := r.lua.Execute(absPath, args)
			if err != nil {
				return "", fmt.Errorf("include lua %s: %w", path, err)
			}
			out.WriteString(result)

		default: // "text:" or ""
			if depth > maxDepth {
				return "", fmt.Errorf("include depth %d exceeds maximum", maxDepth)
			}
			data, err := os.ReadFile(absPath)
			if err != nil {
				return "", fmt.Errorf("include text %s: %w", path, err)
			}
			// Recurse with the included file's directory as base.
			included := string(data)
			resolved, err := r.resolve(included, filepath.Dir(absPath), depth+1)
			if err != nil {
				return "", err
			}
			out.WriteString(resolved)
		}

		lastEnd = loc[1]
	}

	out.WriteString(body[lastEnd:])
	return out.String(), nil
}
