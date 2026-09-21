---
name: git_revert
description: Create a new commit that undoes a previous commit
args:
  ref:
    type: string
    description: Commit SHA, branch, or tag to revert
script: lua/git_revert.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Revert

Create a new commit that applies the inverse of a previous commit. This is
a safe way to undo changes as it preserves history.

### Examples
- `{"ref": "abc1234"}` — revert a specific commit
- `{"ref": "HEAD"}` — revert the most recent commit

### Notes
- Unlike git_reset, this creates a new commit rather than rewriting history.
- Safe for use on shared branches.
