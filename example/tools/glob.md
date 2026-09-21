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
    description: If true (default), filter entries using .gitignore and .ignore files
  show_hidden:
    type: boolean
    description: If true, include files and folders starting with '.' (default false)
script: lua/glob.lua
policy:
  modules:
    string: auto
---

## Glob Tool

Find files and directories matching a glob pattern.

By default, dotfiles and entries matching `.gitignore` / `.ignore` patterns are
excluded. Set `show_hidden: true` or `respect_ignore: false` to override.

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
