---
name: query_knowledge
description: Searches the Canonical Knowledge Base (knowledgebase/) for information related to a given topic or query. It uses glob to find relevant files and file_read to extract context before synthesizing the answer.
args:
  query:
    type: string
    description: The topic or question the user wants information on (e.g., "microservice resiliency" or "Saga pattern").
  limit:
    type: integer
    description: The maximum number of top files to retrieve and analyze (default is 3).
script: lua/query_knowledge.lua
policy:
  modules:
    io: auto
    string: auto
    table: auto
---
## Knowledge Search Tool

This tool performs a guided search across the structured `knowledgebase/` directory.

### Workflow
1. **Search:** The tool attempts to use the `glob` tool to find files containing keywords from the user's query within the `knowledgebase/` directory.
2. **Retrieve:** It retrieves the top N files found using `file_read`.
3. **Synthesize:** It returns a comprehensive summary based *only* on the retrieved file contents, ensuring the answer is canonically accurate.

### Examples
- Search for resilience concepts: `{"query": "resilience", "limit": 5}`
- Search for a specific pattern: `{"query": "CQRS"}`
---