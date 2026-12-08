-- tools/glob.lua
-- Glob tool: find files matching a pattern, respecting .gitignore.

local string = require("string")

local pattern = args.pattern
if not pattern or pattern == "" then
    result("Error: missing required argument: pattern")
    return
end

local base = args.path or "."
local show_hidden = args.show_hidden or false
local respect_ignore = args.respect_ignore ~= false

-- Build find command: walk files and directories.
local find_flags = "\\( -type f -o -type d \\)"
if not show_hidden then
    find_flags = find_flags .. " -not -name '.*'"
end

-- Bash script: find, strip base prefix, match pattern, optionally filter ignores.
local script = string.format([==[find '%s' %s 2>/dev/null | while IFS= read -r filepath; do
    rel="${filepath#%s/}"
    [ "$rel" = "." ] && continue
    [[ "$rel" == %s ]] || continue
]==], base, find_flags, base, pattern)

if respect_ignore then
    -- Skip files ignored by git (if in a git repo).
    script = script .. [[    git rev-parse --git-dir >/dev/null 2>&1 && git check-ignore -q "$rel" 2>/dev/null && continue
]]
end

-- Output: directories get a trailing slash.
script = script .. [[    if [ -d "$filepath" ]; then printf '%s/\n' "$rel"
    else printf '%s\n' "$rel"
    fi
done
]]

local output = exec(script)
if not output or output == "" then
    result("(no matches)")
else
    result(output)
end
