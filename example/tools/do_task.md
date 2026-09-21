---
name: do_task
description: Delegate a task to a sub-agent and wait for the result
args:
  agent:
    type: string
    description: The name of the agent to delegate to
  task:
    type: string
    description: The task description for the sub-agent to complete
---

## Do Task Tool

Delegate a task to a sub-agent and wait for the result. The sub-agent runs
in its own isolated thread with its own tools. You block until it completes
and receive the full result.

Use this for one-shot tasks that a specialist can handle without taking
over the conversation.

### When to use

- You need a result from a specialist before continuing
- The task is self-contained and doesn't require ongoing conversation
- You need to act on the result immediately

### When NOT to use

- If the task is long-running and you have other work, use `delegate_task`
- If the task requires a back-and-forth with the user, use `swap_agent`
- If the specialist needs to own the conversation, use `swap_agent`

### Examples

```
{"agent": "reasoner", "task": "What are the trade-offs between Redis and Memcached?"}
{"agent": "coder", "task": "Write a Go function that parses CSV files."}
```

### Notes

- The sub-agent sees only the task you provide, not the full conversation
- The sub-agent has its own tools based on its `tools:` config
- Both `do_task` and `swap_agent` are always available regardless of your `tools:` config
