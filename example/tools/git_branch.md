---
name: git_branch
description: List, create, or delete branches
args:
  name:
    type: string
    description: >
      Branch name. If provided, creates a new branch. If omitted,
      lists all branches.
  ref:
    type: string
    description: >
      Base ref for the new branch (commit SHA, tag, or branch).
      Defaults to current HEAD.
  delete:
    type: string
    description: Name of the branch to delete (mutually exclusive with "name").
script: lua/git_branch.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Branch

List existing branches, create a new branch, or delete one.

### Examples
- `{}` — list all local and remote branches
- `{"name": "feature/login"}` — create branch from HEAD
- `{"name": "feature/login", "ref": "main"}` — create branch from main
- `{"delete": "old-feature"}` — delete a branch
