---
name: file_write
description: Write content to a file
args:
  path:
    type: string
    description: path to the file to write
  content:
    type: string
    description: The content to write to the file
  mode:
    type: string
    description: Write mode, "overwrite" (default) or "append"
script: lua/file_write.lua
---

## File Write Tool

Write content to a file on disk. Paths are restricted to the working directory.

### Examples
- Write file: `{"path": "main.go", "content": "package main\n..."}`
- Overwrite file: `{"path": "main.go", "content": "package main\n...", "mode": "overwrite"}`
- Append to file: `{"path": "log.txt", "content": "new line\n", "mode": "append"}`

### Notes
- Creates parent directories if needed
- `mode` defaults to "overwrite"; use "append" to add to an existing file

### When to use
- Use when you want to create a file that does not exist yet
- Use when you want to append to a file that already exists
- Do not use when you want to edit a file, prefer edit file or file edit tools instead
