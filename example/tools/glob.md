---
name: glob
description: Find files and directories matching a glob pattern
args:
  pattern:
    type: string
    description: The glob pattern to match (supports **, *, ?)
  path:
    type: string
    description: The base directory to search from (defaults to current directory)
  respect_ignore:
    type: boolean
    description: If true (default), filter entries using .gitignore via git check-ignore (git repositories only)
  show_hidden:
    type: boolean
    description: If true, include paths containing hidden segments like .git (default false, excludes any path with a hidden segment)
script: lua/glob.lua
policy:
  modules:
    string: auto
---

## Glob Tool

Find files and directories matching a glob pattern.

By default, any path containing a hidden segment (a component starting with `.`,
such as `.git/` or a dotfile at any depth) is excluded; set `show_hidden: true`
to include those. With `respect_ignore: true` (default), entries are filtered
using `.gitignore` via `git check-ignore` — this works only inside git
repositories and does not support `.ignore` files; set `respect_ignore: false`
to disable. `pattern` and `path` are validated and reject shell metacharacters.

### Pattern syntax
- `*` matches any characters except `/`
- `?` matches any single character except `/`
- `**` matches zero or more directory levels
- `[abc]` matches any character inside the brackets

### Examples
- `pattern: "*.go"` — Go files in the current directory
- `pattern: "**/*.go"` — all Go files recursively
- `pattern: "src/**/*.ts"` — TypeScript files under src/
- `pattern: "Makefile"` — a specific file anywhere in the tree
- `pattern: "**/test_*"` — files starting with test_ at any depth
