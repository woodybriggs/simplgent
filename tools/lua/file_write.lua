-- tools/file_write.lua
-- Write content to a file (overwrite or append), creating parent dirs as needed.

local io = require("io")
local string = require("string")
local pathcheck = require("lib.pathcheck")

local path = args.path
if not path or path == "" then
    result("Error: missing required argument: path")
    return
end

local content = args.content or ""
local mode = args.mode or "overwrite" -- "overwrite" (default) or "append"

-- pathcheck normalizes the path and enforces containment in the working dir.
local p, perr = pathcheck.check(path)
if not p then
    result("Error: " .. perr)
    return
end

-- Reject single quotes so the mkdir command line can't be broken out of.
if string.find(p, "'", 1, true) then
    result("Error: path contains a single quote, refusing to run shell command")
    return
end

-- Last "/" via plain find (go-lua has no gmatch); parent = everything before it.
local last, i = nil, 1
while true do
    local s = string.find(p, "/", i, true)
    if not s then break end
    last, i = s, s + 1
end
local parent = last and string.sub(p, 1, last - 1) or ""

-- Create the parent directory if it doesn't already exist.
if parent ~= "" then
    local probe = io.open(parent, "r")
    if probe then
        probe:close()
    else
        local out, err = exec("mkdir -p '" .. parent .. "'")
        if err then
            result("Error: " .. tostring(err))
            return
        end
    end
end

-- Truncate on overwrite, append on append; report open/write failures.
local f, err = io.open(p, mode == "append" and "a" or "w")
if not f then
    result("Error: " .. tostring(err))
    return
end
local ok, werr = f:write(content)
f:close()
if not ok then
    result("Error: " .. tostring(werr))
    return
end

result("Wrote " .. tostring(#content) .. " bytes to " .. p)
