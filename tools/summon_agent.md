---
name: summon_agent
description: Summon a new independent root agent in the background and return its thread ID immediately
args:
  agent:
    type: string
    description: The name of the agent to summon
    required: true
  task:
    type: string
    description: The task description for the summoned agent
    required: true
  label:
    type: string
    description: Optional short label identifying this summon in logs and the result
---

## Summon Agent Tool

Summon a brand-new root agent — an independent peer conversation, not a
sub-task of this one. Returns the new root thread ID immediately without
waiting for completion.

### When to use

- You need a fresh, independent agent working in parallel with its own
  conversation history
- The work should outlive this thread's task tree (there is no
  parent-child link between you and the summoned agent)
- You want a background agent you can check on later

### When NOT to use

- If you need the result in this turn, use `do_task`
- If you want a sub-task of this conversation (reported through
  `check_task`/`await_task` under this thread), use `delegate_task`

### Examples

```
{"agent": "coder", "task": "Refactor the store package and run the tests"}
{"agent": "reasoner", "task": "Audit error handling", "label": "error-audit"}
```

### Notes

- The summoned thread is a root: it shows up in `list_tasks` and the
  TUI's thread sidebar like any other root, and has no parent — `stop_task`
  does not apply to it
- When it finishes, a notification lands in your root's inbox; your root
  can read the result with `check_task` using the returned thread ID
- The summoned agent runs with its own tools based on its `tools:` config
