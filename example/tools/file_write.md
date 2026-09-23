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
  append:
    type: boolean
    description: If true, append to the file instead of overwriting
---

## File Write Tool

Write content to a file on disk.

### Examples
- Write file: `{"path": "main.go", "content": "package main\n..."}`
- Append to file: `{"path": "log.txt", "content": "new line\n", "append": true}`

### Notes
- Creates parent directories if needed
- Overwrites existing files unless append is true

### When to use
- Use when you want to create a file that does not exist yet
- Use when you want to append to a file that already exists
- Do not use when you want to edit a file, prefer edit file or file edit tools instead 
