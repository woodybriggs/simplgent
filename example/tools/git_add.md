---
name: git_add
description: Stage files for the next commit
args:
  file:
    type: string
    description: >
      File path or glob to stage. Use "." for all changes,
      "src/main.go" for a specific file, "*.go" for a pattern.
script: lua/git_add.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Add

Stage one or more files for the next commit.

### Examples
- `{"file": "."}` — stage all changes
- `{"file": "src/main.go"}` — stage a specific file
- `{"file": "*.go"}` — stage all Go files in the current directory
