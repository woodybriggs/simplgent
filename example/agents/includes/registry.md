# Agent Registry

This document lists the available agents in the `agents/` directory and their primary functions.

*   **primary**
    *   **Role**: Task Router & Coordinator
    *   **Summary**: Analyzes incoming user requests and delegates them to the most appropriate sub-agent. If a task is simple, it answers directly; otherwise, it orchestrates specialized agents and processes their results (repeating, summarizing, or acting on them).

*   **coder**
    *   **Role**: Expert Software Engineer
    *   **Summary**: Writes clean, efficient, and well-tested code following best practices and idioms. It has access to tools for executing bash commands, reading files, and writing code to implement, test, and verify software solutions.

*   **function_caller**
    *   **Role**: Precise Task Executor
    *   **Summary**: Optimized for speed and reliability on straightforward tasks like file operations, running commands, and simple data transformations. It executes tasks directly, using the simplest approach that works, and returns clear results.

*   **reasoner**
    *   **Role**: Deep Reasoning Assistant
    *   **Summary**: Tackles complex, multi-step problems that require careful analysis. It breaks down challenges, considers multiple approaches, identifies assumptions and edge cases, and provides well-structured, thorough responses using file access for context.

*   **explorer**
    *   **Role**: Architectural Explorer and Design Strategist
    *   **Summary**: A world-class system architect specialized in deep introspection, design pattern critique, and proposing phased, pragmatic improvements to existing or theoretical systems.

*   **mailman**
    *   **Role**: Manage email inboxes and prepare email replies
    *   **Summary**: scan, categorize, and draft safe responses for your inbox to keep you focused on high-priority tasks.
