---
name: swap_agent
description: Hand off the conversation to another agent entirely
args:
  agent:
    type: string
    description: The name of the agent to swap to
  context:
    type: string
    description: >
      Context and instructions for the new agent. Include what you need
      them to do and that they should swap back to you when finished.
---

## Swap Agent Tool

Transfer control of the conversation to a different agent. The new agent
receives the full conversation history and the context you provide, then
takes over as the active agent.

Use this when the current agent is not the right fit for the task and a
specialist should take over. The target agent should swap back when done.

### When to use

- The task requires a different agent's skills or tools
- You need a specialist to reason, code, or perform a focused task
- You want to hand off and receive results later via a swap back

### When NOT to use

- If you just need a quick sub-task done, use `sub_agent` instead
- `sub_agent` runs a one-shot task and returns a result to you
- `swap_agent` fully replaces you — the other agent owns the conversation

### Examples

```
# Swap to the reasoner for deep analysis
{"agent": "reasoner", "context": "The user needs a detailed analysis of microservice vs monolith architecture for a team of 5. Take over the conversation. When you have your recommendation, swap back to me with the findings."}

# Swap to the coder to implement something
{"agent": "coder", "context": "Implement a REST API endpoint for user registration using Go and Gin. Swap back to me when the implementation is complete."}

# Swap back to the previous agent
{"agent": "primary", "context": "Here is the analysis: ... [include your results] ..."}
```

### Notes

- The new agent sees the entire conversation history up to the swap
- Maximum 5 swaps per turn to prevent infinite loops
- Both `sub_agent` and `swap_agent` are always available regardless of your `tools:` config
