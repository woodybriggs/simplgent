---
name: file_read
description: Read the contents of a file
args:
  path:
    type: string
    description: path to the file to read
  offset:
    type: integer
    description: Line number to start reading from (1-based)
  limit:
    type: integer
    description: Maximum number of lines to read
script: lua/file_read.lua
policy:
  modules:
    io: auto
    string: auto
    table: auto
---

## File Read Tool

Read the contents of a file from disk.

### Examples
- Read entire file: `{"path": "agents/first.md"}`
- Read from line 10: `{"path": "main.go", "offset": 10}`
- Read 50 lines: `{"path": "main.go", "limit": 50}`

### Notes
- Large files may be truncated
