---
name: git_log
description: Show commit history
args:
  count:
    type: integer
    description: "Maximum number of commits to show (default: all)"
  flags:
    type: string
    description: >
      Extra flags, e.g. "--oneline" for one-line format,
      "--oneline --graph" for a graph view.
script: lua/git_log.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Log

Display the commit history of the repository.

### Examples
- `{}` — full history
- `{"count": 10}` — last 10 commits
- `{"count": 5, "flags": "--oneline"}` — 5 most recent, one-line format
- `{"flags": "--oneline --graph"}` — graph view
