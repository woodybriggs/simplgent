---
name: todo_manager
args:
  action:
    type: string
    description: "The action to perform. One of: - 'add': Add a new task (requires 'tasks' array) - 'status': Show current list and state - 'read': Retrieve details of the current task - 'advance': Advance the current task to the next state (requires 'state' and 'notes') - 'reset': Clear all tasks and state"
  tasks:
    type: array
    description: An array of task strings (used with 'add').
  state:
    type: string
    description: "The state to move the current task to. Valid states: 'PLANED', 'DONE', 'NEED_REVIEW'."
  notes:
    type: string
    description: Notes or results from the task execution (used with 'advance').
script: lua/todo_manager.lua
policy:
  modules:
    io: auto
    lib.json: auto
---
## ToDo Manager

This tool enforces a structured, focused workflow for the AI. By operating on a persistent state file (`.todo_state.json`), it ensures that the agent does not jump between tasks or lose context, guiding the conversation through a reliable cycle: **Read -> Plan -> Do -> Verify -> Mark Complete -> Next.**

### Workflow Lifecycle
1. **Initialization/Adding:** Use `add` to populate the list of goals.
2. **Reading:** Use `read` to understand the current goal.
3. **Execution:** The agent executes the task, and then calls `advance` with the required `state` and `notes` to confirm completion or indicate required review.
4. **Cycling:** Calling `advance` automatically moves the focus to the next task if one exists.

### Examples
- Initialize the list: `{"action": "add", "tasks": ["Implement the Saga Pattern knowledge base article.", "Refactor the git_add tool." ]}`
- Check progress: `{"action": "status"}`
- Complete a task: `{"action": "advance", "state": "DONE", "notes": "Saga article complete and validated."}`
