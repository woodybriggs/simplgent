---
name: questions
description: Manage a set of questions to collect answers from the user
args:
  action:
    type: string
    description: >
      The action to perform. One of:
      - "add": Add one or more questions (provide "questions" array)
      - "answer": Store an answer for a question by id (provide "id" and "answer")
      - "complete": Mark a question as complete by id (provide "id")
      - "collect": Return all questions and answers as a formatted markdown string
      - "status": Return the current status of all questions
      - "reset": Clear all questions and start fresh
  questions:
    type: array
    description: Array of question strings (used with action "add")
  id:
    type: integer
    description: The numeric id of a question (used with "answer" or "complete")
  answer:
    type: string
    description: The answer text (used with action "answer")
script: lua/questions.lua
policy:
  modules:
    io: auto
    string: auto
    table: auto
    math: auto
    os: auto
    json: auto
    lib.json: auto
---

## Questions Tool

A stateful tool that you build up a set of questions, collect answers
from the user, mark them complete, and finally retrieve everything as a single
formatted markdown string.

### Workflow

1. **add** questions with the `questions` argument.
2. **answer** each question as the user provides input, then **complete** it.
3. When every question is complete, call **collect** to get a markdown report.

### Examples

```
# Add questions
{"action": "add", "questions": ["What framework should we use?", "What database?"]}

# Store an answer
{"action": "answer", "id": 1, "answer": "Gin"}

# Mark it complete
{"action": "complete", "id": 1}

# Check progress
{"action": "status"}

# Get the formatted report
{"action": "collect"}
```

### Notes

- State is persisted in `.questions.json` in the current working directory.
- Calling **reset** deletes the state file and clears everything.
- Calling **add** again appends to the existing list.
