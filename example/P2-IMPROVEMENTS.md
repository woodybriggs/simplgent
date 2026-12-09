# P2 — Security & Hardening Improvements

Deferred from the July 2026 agent/tool review. These are hardening items that were set aside while broken tools were removed and P1 consistency fixes were applied.

## 1. Working-directory boundaries are prompt-only
- [x] `agents/coder.md:110-114` and `agents/function_caller.md:32-38` claim file access is confined to the working directory, but `tools/lua/file_read.lua` and `tools/lua/file_edit.lua` accepted any absolute path with no check (done — enforced via tools/lua/lib/pathcheck.lua)
- [x] `file_write` now dispatches to Lua (`tools/lua/file_write.lua` + `pathcheck` containment) via `script:` frontmatter; the Go builtin is marked Deprecated in `internal/tools/tool.go` (done)
- [x] Fix: enforce rejection of paths outside `runtime.working_directory`, or soften the prompt language so agents don't believe a guardrail that doesn't exist (done — enforced via tools/lua/lib/pathcheck.lua)
- [x] `tools/file_read.md:27` example now uses a relative in-workspace path (was `/etc/hosts`) (done)

## 2. glob.lua correctness & security
- [x] Command injection: `pattern` and `base` are interpolated raw into a bash script (`tools/lua/glob.lua:23-27`); a pattern containing `]]` or quotes can break out of the `[[ ... ]]` construct; a `base` containing `'` breaks `find '%s'`. (done — pattern/path validated, shell metacharacters rejected)
- [x] Hidden-directory leak: `-not -name '.*'` only excludes entries whose own name is hidden — `find` still walks `.git/` and emits `.git/objects/...`. `show_hidden: false` does not do what `tools/glob.md:14-16` promises. (done — excludes any path with a hidden segment)
- [x] `respect_ignore` claims `.gitignore` AND `.ignore` support (`tools/glob.md:27-28`) but only runs `git check-ignore` per entry: slow on big trees, no `.ignore` support, no effect outside a git repo, and `$rel` is relative to `base` not the repo root (wrong results when `path != "."`). (done — docs corrected to match actual git-only support; .ignore support not implemented)

## 3. file_edit.md vs file_edit.lua
- [x] `tools/file_edit.md:30` claims "performs a dry run before applying changes" — the script computes in memory and writes directly; reword. (done — reworded)
- [x] Hunk-header bug: `parse_hunk_header` (`tools/lua/file_edit.lua:51-125`) doesn't require the line to start with `@@`, and the outer loop (line 167) runs it on every diff line — a deleted line containing digits (e.g. removing `2 + 2`) is misparsed as a hunk header and corrupts the file. Fix: `if string.sub(line,1,2) ~= "@@" then skip`. (done — @@ prefix required)
- [x] `apply_patch` (`tools/lua/file_edit.lua:213`) always appends a trailing `\n`, silently modifying files that intentionally lack one. (done — preserves original)
- [x] `tools/file_read.md:32` says "Large files may be truncated" but `file_read.lua` reads the entire file before applying `limit` — no truncation, unbounded memory/context. The `N | ` line-number format is undocumented in the md (tests in `internal/tools/tool_lua_test.go` depend on it). (done — streaming read + format documented)

## 4. Verification
- [ ] Add table-driven tests in `internal/tools/` (existing pattern in `tool_lua_test.go`) covering the git tools and file tools once testing policy allows. Every P0 item from the review would fail these tests today and pass after fixes.
