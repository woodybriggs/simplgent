---
name: list_tasks
description: List all active and recent tasks
args: {}
---

## List Tasks Tool

List all tracked tasks — running and stopped. Shows each task's
ID, agent, status, and a brief summary. Useful for seeing what's in flight
before deciding to check or await a specific task.

### Examples

```
{}
```

### Notes

- Shows running tasks first, then recent completed tasks
- Each entry includes the task ID needed for `check_task` and `await_task`
