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
tool_policy:
  safe: auto
  moderate: prompt
  dangerous: prompt
  blocked: deny
---

## Bash Tool

Execute shell commands on the system. Commands are classified by risk level
and subject to the approval policy defined in `tool_policy`.

### Risk Levels

- **safe** — Read-only commands (ls, cat, grep, echo). Auto-approved.
- **moderate** — Local writes, builds, tests (go build, git add, mkdir). Requires approval.
- **dangerous** — Can delete files or modify system state (rm, sudo, kill). Requires approval.
- **blocked** — Destructive commands (rm -rf /, dd, mkfs). Always denied.

### Examples
- `ls -la` - List files (safe)
- `go test ./...` - Run Go tests (moderate)
- `git status` - Check git status (moderate)
- `rm -rf /tmp/old-build` - Delete directory (dangerous)

### Notes
- Commands run in the current working directory
- Default timeout is 30 seconds
- Both stdout and stderr are returned
