---
name: await_task
description: Wait for a delegated background task to complete and return the result
args:
  task_id:
    type: string
    description: The task ID returned by delegate_task
---

## Await Task Tool

Block until a background task spawned with `delegate_task` completes, then
return the full result. Use this when you need the result before continuing.

### Examples

```
{"task_id": "abc123"}
```

### Notes

- Blocks until the task is done
- Returns the full result text
- Returns an error if the task failed or was canceled
