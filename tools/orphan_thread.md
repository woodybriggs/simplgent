---
name: orphan_thread
description: Detach a child thread from its parent and make it the root of its own conversation
args:
  thread_id:
    type: string
    description: The thread ID to detach (a child of this conversation)
---

## Orphan Thread Tool

Detach a child thread from its parent and durably flag it as the root of
its own conversation. The thread keeps running and keeps its ID, but after
the orphan it no longer answers to the old parent: `stop_task` and cancel
sweeps keyed on the parent no longer see it, and it appears in the
thread sidebar as its own conversation.

### When to use

- A delegated thread has outlived the work it was spawned for and should
  continue independently
- You want to promote a sub-thread's context into a standalone conversation
- A child thread must survive cancellation of its parent

### Examples

```
{"thread_id": "abc123.def456"}
```

### Notes

- Root threads only: sub-threads cannot orphan threads
- The target must be a child of *your* conversation; you cannot detach
  threads belonging to another conversation
- The thread keeps running; orphaning does not stop or restart it
- The orphan is durable: the root flag is written to the kv store before
  the detach, so it survives restarts
- After orphaning, resume it from the thread sidebar like any root thread
