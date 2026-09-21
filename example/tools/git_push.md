---
name: git_push
description: Upload commits to a remote repository
args:
  remote:
    type: string
    description: Remote name (defaults to "origin")
  branch:
    type: string
    description: Branch name to push (defaults to current branch)
script: lua/git_push.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Push

Push local commits to a remote repository.

### Examples
- `{}` — push current branch to origin
- `{"remote": "origin", "branch": "main"}` — push main to origin
- `{"branch": "feature/login"}` — push a specific branch to origin
