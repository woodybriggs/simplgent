---
name: git_fetch
description: Download objects and refs from a remote
args:
  remote:
    type: string
    description: Remote name (defaults to all remotes)
script: lua/git_fetch.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Fetch

Download the latest history from a remote without merging.

### Examples
- `{}` — fetch from all remotes
- `{"remote": "origin"}` — fetch from origin only
