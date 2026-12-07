-- lib/pathcheck.lua
-- Sandbox-safe path normalizer / containment checker.
--
-- The Simplgent sandbox only exposes: args, result, exec, print, require, runtime.
-- go-lua ships an incomplete string library: match / sub-find variants like
-- match, gsub and gmatch are NOT available. We therefore rely ONLY on
--   string.sub, string.find, string.format
-- and do all splitting / scanning manually with a while loop.

local string = require("string")

local M = {}

-- Strip trailing whitespace (spaces, tabs, CR, LF) from a string.
-- Used to clean up the output of exec("pwd"), which normally ends in "\n".
-- We cannot use string.match/gsub, so we scan backwards with string.sub.
local function rstrip(s)
    if not s then
        return nil
    end
    local i = #s
    while i > 0 do
        local c = string.sub(s, i, i)
        if c == "\n" or c == "\r" or c == " " or c == "\t" then
            i = i - 1
        else
            break
        end
    end
    return string.sub(s, 1, i)
end

-- Determine the current working directory.
-- Preference order:
--   1. runtime.working_directory, if the `runtime` global exists and has it.
--      Probed inside pcall because `runtime` may be nil, or reading the field
--      may raise inside the sandbox.
--   2. exec("pwd"). exec can fail and return (nil, err), so we capture BOTH
--      return values and report the error if it does.
-- Returns cwd, or nil + error message.
local function get_cwd()
    -- Probe the `runtime` global defensively.
    local ok, rt = pcall(function()
        return runtime
    end)
    if ok and rt ~= nil then
        local ok2, wd = pcall(function()
            return rt.working_directory
        end)
        if ok2 and type(wd) == "string" and wd ~= "" then
            -- Normalize: strip any trailing newline (defensive).
            wd = rstrip(wd)
            if wd ~= "" then
                return wd
            end
        end
    end

    -- Fallback: ask the shell. Capture both returns (output, err).
    local ok3, out, err = pcall(function()
        local o, e = exec("pwd")
        return o, e
    end)
    if not ok3 then
        return nil, "pwd failed: " .. tostring(out)
    end
    if out == nil then
        -- exec reported failure; `err` carries the reason.
        return nil, "pwd failed: " .. tostring(err)
    end

    out = rstrip(out)
    if out == "" then
        return nil, "pwd returned empty output"
    end
    return out
end

-- Join cwd and a possibly-relative path into one absolute path.
local function join(cwd, path)
    if string.sub(path, 1, 1) == "/" then
        -- Already absolute: use as-is.
        return path
    end
    return cwd .. "/" .. path
end

-- Normalize an absolute path by splitting on "/" and processing segments
-- manually. We cannot use string.split (not guaranteed) or gmatch, so we walk
-- the string with string.find, finding each "/" in turn via a while loop.
--
-- Rules per segment:
--   * ""    (empty, from "//" or a trailing slash) -> drop
--   * "."   (current dir)                          -> drop
--   * ".."  (parent dir)                           -> pop last segment if any
--                                                     (never above root)
--   * anything else                                -> keep
local function normalize(p)
    local segments = {} -- stack of kept segments
    local len = #p
    local start = 1 -- start of the current segment

    while start <= len + 1 do
        -- string.find(s, init) with no pattern -> plain search from `start`.
        -- Returns nil at end of string, which ends the loop.
        local slash = string.find(p, "/", start)
        local seg
        if slash then
            seg = string.sub(p, start, slash - 1)
        else
            -- Last segment runs to the end of the string.
            seg = string.sub(p, start, len)
        end

        if seg == ".." then
            -- Pop one level, but never climb above the root.
            if #segments > 0 then
                segments[#segments] = nil
            end
        elseif seg ~= "." and seg ~= "" then
            segments[#segments + 1] = seg
        end

        if slash then
            start = slash + 1
        else
            break
        end
    end

    -- Reassemble with "/" separators, keeping the leading root slash.
    local out = ""
    for i = 1, #segments do
        out = out .. "/" .. segments[i]
    end
    if out == "" then
        -- Path collapsed to nothing -> the root itself.
        out = "/"
    end
    return out
end

-- Check a path: make it absolute, normalize it, and ensure it stays within
-- the working directory.
--
-- Returns:
--   normalized_path       on success
--   nil, "empty path"                 if path is nil or ""
--   nil, "path escapes ..."           if normalized path leaves cwd
--   nil, "..."                        if the cwd itself could not be determined
function M.check(path)
    -- Reject empty / missing input.
    if path == nil or path == "" then
        return nil, "empty path"
    end

    local cwd, err = get_cwd()
    if not cwd then
        return nil, err or "unable to determine working directory"
    end

    -- Make absolute, then normalize segments.
    local joined = join(cwd, path)
    local normalized = normalize(joined)

    -- Containment test: exact match, or strictly under cwd.
    -- (Note: comparing against cwd .. "/" avoids /foo matching /foobar.)
    if normalized == cwd or string.sub(normalized, 1, #cwd + 1) == cwd .. "/" then
        return normalized
    end

    return nil, "path escapes working directory: " .. normalized
end

return M
