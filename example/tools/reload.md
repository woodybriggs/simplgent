---
name: reload
description: Reload all agents and tools from the filesystem without restarting
args: {}
---

## Reload Tool

Hot-reload all agents and tools from the `agents/` and `tools/` directories
without restarting the system or losing the current thread.

Use this after editing, adding, or removing agent or tool markdown files to
make the changes available immediately.

### What gets reloaded

- **Tools** — every `*.md` file in `tools/` is re-parsed and registered
- **Agents** — every `*.md` file in `agents/` is re-parsed and discovered
- **Agent name enums** — `do_task`, `delegate_task`, and `swap_agent` are
  updated with the current list of available agents

### What does NOT change

- The current thread and conversation history are preserved
- The active agent and model remain the same
- The LLM connection is untouched

### Notes

- Takes no arguments
- Returns a summary of how many agents and tools were loaded
- If a file has a syntax error, the reload will fail with an error message
  and the previous configuration remains active
