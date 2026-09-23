---
name: compact_history
description: Compact conversation history by summarizing older messages to free up context space
args:
  keep_last:
    type: integer
    description: Number of recent messages to preserve verbatim (default 10)
  focus:
    type: string
    description: Optional emphasis for the summary (e.g. "file paths and API decisions")
---

## Compact History Tool

Summarizes older conversation messages and replaces them with a concise summary,
freeing context window space while preserving important information.

### When to use

Call this at natural checkpoints:
- After completing a significant task
- Before starting a new planning session
- When you receive a notification that context usage is approaching the soft threshold

### What gets preserved

The summary preserves:
- Key decisions and their rationale
- File paths, function names, and technical specifics
- Open questions and pending tasks
- Important constraints or requirements

### Parameters

- **keep_last** (default: 10): How many recent messages to keep verbatim.
  These are your most recent exchanges and won't be summarized.
- **focus** (optional): Direct the summarizer to emphasize certain topics.

### Examples

```
{"keep_last": 10}
```

```
{"keep_last": 5, "focus": "the authentication system changes"}
```

### Notes

- The summary replaces older messages in the conversation history
- Recent messages (last N) are preserved exactly as they are
- Returns a confirmation with the old vs new token estimate
- Use this proactively when context feels bloated — don't wait for errors
