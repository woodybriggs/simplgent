---
name: git_switch
description: Switch to a branch (preferred over checkout)
args:
  branch:
    type: string
    description: Branch name to switch to
script: lua/git_switch.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Switch

Switch to an existing branch. Preferred over checkout for branch switching
as it is more explicit and less error-prone.

### Examples
- `{"branch": "main"}` — switch to main
- `{"branch": "feature/login"}` — switch to a feature branch

### Notes
- The branch must already exist.
- Use git_checkout if you need to restore files or create a branch at the same time.
