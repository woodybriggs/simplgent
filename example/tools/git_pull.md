---
name: git_pull
description: Download and integrate changes from a remote
args:
  remote:
    type: string
    description: Remote name (defaults to "origin")
  branch:
    type: string
    description: Branch name to pull (defaults to current branch)
script: lua/git_pull.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Pull

Fetch and merge commits from a remote repository.

### Examples
- `{}` — pull current branch from origin
- `{"remote": "origin", "branch": "main"}` — pull main from origin
- `{"branch": "develop"}` — pull a specific branch from origin
