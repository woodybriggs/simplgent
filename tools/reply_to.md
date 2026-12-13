---
name: reply_to
description: Answer a question another root agent asked you; the answer travels back to the asker
args:
  question_id:
    type: string
    description: The Question ID from the pending question you are answering
    required: true
  answer:
    type: string
    description: The answer text, max 4000 characters
    required: true
---

## Reply To Tool

Answer a pending question that another root agent sent you with
`ask_agent`. The answer is persisted with the question and delivered back
to the asking root's inbox as an event.

### When to use

- Your event stream contains a `[Question from ...]` block with a
  question id — this is how you answer it
- Another root agent asked you something and you owe them a response

### When NOT to use

- You are reporting task completion — that happens automatically when
  your turn finishes
- You are a sub-thread responding to your parent — use your normal child
  event relay instead; sub-threads cannot use this tool

### Examples

```
{"question_id": "q_mfrg3q3j6c7k2x9", "answer": "Migration finished; the PR is up and CI is green."}
{"question_id": "q_mfrg3q3j6c7k2x9", "answer": "API shape: ledger entries with idempotency keys."}
```

### Notes

- Only the thread the question was addressed to can answer, and only
  once — a second reply, a reply from any other thread, or an unknown
  question id is rejected with the reason in the tool result
- Answers are capped at 4000 characters
- If the asking root is no longer running, the answer is kept as an
  orphaned reply on the question record instead of being dropped
- Answer promptly: the asker may already have finished its turn; it
  picks your answer up the next time its events are folded
