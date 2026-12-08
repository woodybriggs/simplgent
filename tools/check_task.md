---
name: check_task
description: Check the status of a previously delegated background task
args:
  task_id:
    type: string
    description: The task ID returned by delegate_task
---

## Check Task Tool

Check the status of a background task that was spawned with `delegate_task`.
Returns the current status and, if complete, the result.

### Statuses

- `running` — the task is still in progress
- `stopped` — the task has finished (result or error is included)

### Examples

```
{"task_id": "abc123"}
```

### Notes

- Returns the full result if the task is done
- Returns a status message if still running
- Keep your response brief: "still working" or "done, collecting results" — see `delegate_task` for full guidance
- You will also receive automatic notifications when tasks complete or fail
