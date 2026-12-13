---
name: ask_agent
description: Ask another root agent a question and get its answer back in your inbox
args:
  target:
    type: string
    description: Thread ID of the root agent to ask
    required: true
  question:
    type: string
    description: The question text, max 4000 characters
    required: true
---

## Ask Agent Tool

Ask a question of another root agent — an independent peer conversation —
without waiting for its answer in this turn. The question is delivered as
pending work in the target's event stream; when the target answers with
`reply_to`, the answer arrives back in your inbox as an event you see the
next time your events are folded.

### When to use

- You need information or a decision from another root agent's
  conversation (its context, its progress, its choices)
- The answer can come back asynchronously — you can finish your turn and
  pick the answer up when it lands

### When NOT to use

- You need the result within this turn — use `do_task` (sub-task) or
  `await_task`
- You want to hand off work rather than ask a question — use
  `summon_agent` or `delegate_task`
- You are a sub-thread: sub-threads can only respond to parent threads
  (through your normal child event relay), never ask peer roots

### Examples

```
{"target": "9f2c1a7b-0e5d-4a21-9c3f-77a1b2c3d4e5", "question": "Did the migration finish on your side, or should I wait for your PR?"}
{"target": "9f2c1a7b-0e5d-4a21-9c3f-77a1b2c3d4e5", "question": "What API shape did you settle on for the ledger?"}
```

### Notes

- Root threads only: a sub-thread calling this tool is rejected with
  `sub-threads can only respond to parent threads`
- Questions are capped at 4000 characters; each turn may send at most 5
  questions — a rejected call does not spend budget
- Self-targets, unknown/stopped/non-root targets are rejected with the
  reason in the tool result
- The result carries the Question ID — quote it when you later reference
  the answer, and keep it handy in case you are the one who must reply
- Questions persist across restarts: a pending question survives until
  the target answers (or is gone — replies to a gone asker are kept as
  orphaned replies on the question record)
