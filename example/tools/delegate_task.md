---
name: delegate_task
description: Spawn a background task and return a task ID for later retrieval
args:
  agent:
    type: string
    description: The name of the agent to delegate to
  task:
    type: string
    description: The task description for the sub-agent to complete
---

## Delegate Task Tool

Spawn a sub-agent in the background to handle a task. Returns a task ID
immediately without waiting for completion. Use `check_task` to poll status
or `await_task` to block until the result is ready.

### When to use

- The task is long-running and you have other work to do first
- You want to run multiple tasks in parallel
- The result is not needed immediately

### When NOT to use

- If you need the result right away, use `do_task`
- If the task requires a back-and-forth with the user, use `swap_agent`

### Examples

```
{"agent": "coder", "task": "Run the full test suite and report failures"}
{"agent": "researcher", "task": "Analyze the performance of all API endpoints"}
```

### Notes

- The sub-agent runs independently in the background
- Use `check_task` to see if it's done, `await_task` to wait for the result
- The sub-agent has its own tools based on its `tools:` config

### Working with delegated tasks

When a delegated task stops, you will receive a notification between
conversation turns with the outcome. Keep your response brief:

- If the result indicates success: acknowledge it and collect results via `check_task` or `await_task`.
- If the result indicates failure: note the failure briefly. Do not restate the full task.

Do not analyze the task on a status check. Only `await_task` or receiving a
notification warrants evaluation of the actual result.
