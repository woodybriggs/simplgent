---
name: git_init
description: Initialize a new git repository
args:
  path:
    type: string
    description: Directory to initialize (defaults to current directory)
script: lua/git_init.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Init

Initialize a new git repository in the specified directory.

### Examples
- `{"path": "my-project"}` — init in a subdirectory
- `{}` — init in the current directory
