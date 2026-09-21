---
name: bash
description: Execute a bash command on the system
args:
  command:
    type: string
    description: The bash command to execute
  timeout:
    type: integer
    description: Timeout in seconds (default 30)
---

## Bash Tool

Execute shell commands on the system.

### Examples
- `ls -la` - List files
- `go test ./...` - Run Go tests
- `git status` - Check git status

### Notes
- Commands run in the current working directory
- Default timeout is 30 seconds
- Both stdout and stderr are returned
