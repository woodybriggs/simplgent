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

-- Stream line-by-line: skip lines before offset (1-based), collect up to limit,
-- and stop reading as soon as the limit is reached (don't load the rest).
local collected = {}
local line_num = 0
for line in f:lines() do
    line_num = line_num + 1
    if line_num >= offset then
        collected[#collected + 1] = string.format("%4d | %s", line_num, line)
        if limit > 0 and #collected >= limit then
            break
        end
    end
end
f:close()

result(table.concat(collected, "\n"))
