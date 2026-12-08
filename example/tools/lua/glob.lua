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

-- Defensive validation: reject shell metacharacters before interpolating
-- pattern/base into the shell command (prevents command injection).
local BAD_CHARS = { "'", '"', "`", "$", ";", "|", "&", "<", ">", "\\", "\n" }

local function has_bad_chars(value)
    for i = 1, #BAD_CHARS do
        if string.find(value, BAD_CHARS[i], 1, true) then
            return true
        end
    end
    return false
end

if has_bad_chars(pattern) then
    result("Error: pattern contains unsupported characters")
    return
end

if has_bad_chars(base) then
    result("Error: path contains unsupported characters")
    return
end

if #pattern > 512 then
    result("Error: pattern too long (max 512 characters)")
    return
end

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

-- Post-filter: when hidden entries are not wanted, drop any relative path
-- that has a segment starting with "." (find's -not -name only checks
-- basenames, so .git/** would otherwise leak through).
if not show_hidden and output and output ~= "" then
    local function has_hidden_segment(path)
        local start = 1
        while true do
            local i = string.find(path, "/", start, true)
            local seg
            if i then
                seg = string.sub(path, start, i - 1)
                start = i + 1
            else
                seg = string.sub(path, start)
            end
            if seg ~= "" and string.sub(seg, 1, 1) == "." then
                return true
            end
            if not i then
                break
            end
        end
        return false
    end

    local lines = {}
    local pos = 1
    local ends_with_nl = string.sub(output, -1) == "\n"
    while pos <= #output do
        local nl = string.find(output, "\n", pos, true)
        local line
        if nl then
            line = string.sub(output, pos, nl - 1)
            pos = nl + 1
        else
            line = string.sub(output, pos)
            pos = #output + 1
        end
        if not has_hidden_segment(line) then
            lines[#lines + 1] = line
        end
    end
    output = table.concat(lines, "\n")
    if ends_with_nl and #lines > 0 then
        output = output .. "\n"
    end
end

if not output or output == "" then
    result("(no matches)")
else
    result(output)
end
