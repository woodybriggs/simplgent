---
name: stop_task
description: Stop a running background task started with delegate_task
args:
  task_id:
    type: string
    description: The task ID returned by delegate_task
---

## Stop Task Tool

Cancel a background task that was spawned with `delegate_task`. The task's
agent is interrupted and the task ends with status `stopped` (canceled).

### When to use

- The task is no longer needed (the user changed their mind, or the plan changed)
- The task is stuck or taking far longer than it should
- You delegated the wrong task or to the wrong agent

### Examples

```
{"task_id": "abc123"}
```

### Notes

- Only tasks spawned by this conversation can be stopped
- Stopping a task that has already finished does nothing; use `check_task` to read its result
- Any work the task did before it was stopped (file edits, commands) is not undone
- You will also receive a "canceled" notification for the stopped task
