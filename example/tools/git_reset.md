---
name: git_reset
description: Reset current HEAD to a specified state
args:
  ref:
    type: string
    description: Target ref (commit SHA, branch, tag). Defaults to HEAD.
  flags:
    type: string
    description: >
      Reset mode: "--soft" (keep changes staged), "--mixed" (default,
      unstage changes), "--hard" (discard all changes).
script: lua/git_reset.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Reset

Reset the current HEAD to a specified state. Use with care — `--hard` discards all changes.

### Examples
- `{"ref": "HEAD~1", "flags": "--soft"}` — undo last commit, keep changes staged
- `{"ref": "HEAD~1", "flags": "--mixed"}` — undo last commit, unstage changes
- `{"ref": "HEAD~1", "flags": "--hard"}` — undo last commit and discard changes
- `{}` — reset to HEAD with default mode
