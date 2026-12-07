---
name: file_edit
description: Modify a file using standard unified diff format
args:
    path:
        type: string
        description: The absolute or relative path to the file that needs to be edited.
        required: true
    diff_content:
        type: string
        description: >-
            The changes to apply to the file formatted as a valid unified diff (unified diff syntax). 
            Include original lines with a space prefix, deletions with a '-' prefix,
            and additions with a '+' prefix. Ensure enough surrounding context lines
            are provided to uniquely identify the location of the change.
        required: true
script: lua/file_edit.lua
policy:
    modules:
        math: auto
        table: auto
        string: auto
        io: auto
---

## File Edit Tool

Modifies a file using standard unified diff format. The diff must include hunk headers (`@@ -line,count +line,count @@`) and matching context lines so the file can be patched accurately.

The tool computes the full result in memory and writes atomically — no partial edits on failure. If the patch fails to match (e.g., the file has changed since you last read it), it will return an error.

### Workflow

1. Read the file first (via `file_read`) to see its current contents and line numbers
2. Construct a unified diff with enough context to uniquely locate each change
3. Call `file_edit` with the path and diff

### Diff format

A unified diff consists of:

- **Hunk header**: `@@ -start,count +start,count @@` — describes where the change applies
- **Context lines** (space prefix): lines that must match exactly, used to locate the hunk
- **Deletions** (`-` prefix): lines to remove
- **Additions** (`+` prefix): lines to insert

### Examples

**Replace a line:**

```json
{
  "path": "config.yaml",
  "diff_content": "@@ -3,3 +3,3 @@\n server:\n-  port: 8080\n+  port: 9090\n   host: localhost\n"
}
```

**Insert a new function above an existing one:**

```json
{
  "path": "main.go",
  "diff_content": "@@ -10,4 +10,10 @@\n package main\n \n+func initConfig() {\n+\tcfg = loadConfig()\n+\n+}\n+\n func main() {"
}
```

**Delete a block:**

```json
{
  "path": "utils.js",
  "diff_content": "@@ -15,6 +15,2 @@\n export function helper() {\n-  console.log('debug');\n-  return null;\n-}\n+  return null;\n}"
}
```

### Tips

- Always read the file before editing to ensure your context lines match
- Include at least 3 lines of context around each change for reliable matching
- Multiple hunks can be included in a single diff by concatenating `@@` blocks
- If the patch fails, re-read the file — the content may have changed
