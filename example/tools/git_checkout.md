---
name: git_checkout
description: Switch branches or restore working tree files
args:
  branch:
    type: string
    description: Branch name to switch to, or a file path to restore
script: lua/git_checkout.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Checkout

Switch to a different branch or restore files from a commit.

### Examples
- `{"branch": "main"}` — switch to main
- `{"branch": "feature/login"}` — switch to a feature branch
- `{"branch": "-- src/main.go"}` — restore a file from HEAD
