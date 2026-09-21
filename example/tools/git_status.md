---
name: git_status
description: Show working tree status
args:
  flags:
    type: string
    description: >
      Extra flags for git status, e.g. "--short" for compact output,
      "--porcelain" for machine-readable output.
script: lua/git_status.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Status

Show the current state of the working tree and staging area.

### Examples
- `{}` — full status output
- `{"flags": "--short"}` — compact one-line-per-file format
- `{"flags": "--porcelain"}` — machine-readable output
