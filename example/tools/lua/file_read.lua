-- tools/file_read.lua
-- Read file contents with optional line offset and limit.

local io = require("io")
local string = require("string")
local table = require("table")
local pathcheck = require("lib.pathcheck")

local path = args.path
if not path or path == "" then
    result("Error: missing required argument: path")
    return
end

local p, perr = pathcheck.check(path)
if not p then
    result("Error: " .. perr)
    return
end

local f, err = io.open(p, "r")
if not f then
    result("Error: " .. tostring(err))
    return
end

local offset = tonumber(args.offset) or 0
local limit = tonumber(args.limit) or 0

-- Iterate directly with f:lines() to avoid nil issues; skip lines before offset (1-based)
local collected = {}
local line_num = 0
for line in f:lines() do
    line_num = line_num + 1
    if line_num >= offset then
        collected[#collected + 1] = string.format("%4d | %s", line_num, line)
    end
end
f:close()

-- Apply limit if specified
if limit > 0 and #collected > limit then
    local end_idx = limit
    local sliced = {}
    for i = 1, end_idx do
        sliced[i] = collected[i]
    end
    collected = sliced
end

result(table.concat(collected, "\n"))
