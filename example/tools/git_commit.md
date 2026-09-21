---
name: git_commit
description: Record staged changes to the repository
args:
  message:
    type: string
    description: Commit message describing the changes
script: lua/git_commit.lua
policy:
  modules:
    string: auto
    os: auto
---

## Git Commit

Create a new commit with the currently staged changes.

### Examples
- `{"message": "feat: add user authentication"}`
- `{"message": "fix: resolve null pointer in handler"}`

### Notes
- All files must be staged with git_add before committing.
- Fails if there is nothing staged.
