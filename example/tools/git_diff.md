---
name: git_diff
description: Show changes in the working tree
args:
  flags:
    type: string
    description: >
      Extra flags, e.g. "--staged" for staged changes,
      "--cached" (alias), "HEAD" to compare against last commit.
script: lua/git_diff.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Diff

Show differences between the working tree and the index, or between commits.

### Examples
- `{}` — unstaged changes
- `{"flags": "--staged"}` — staged changes
- `{"flags": "HEAD"}` — all changes since last commit
