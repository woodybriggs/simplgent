-- tools/file_read.lua
-- Read file contents with optional line offset and limit.

local io = require("io")
local table = require("table")

local path = args.path
if not path or path == "" then
    result("Error: missing required argument: path")
    return
end

local f, err = io.open(path, "r")
if not f then
    result("Error: " .. tostring(err))
    return
end

local offset = tonumber(args.offset) or 0
local limit = tonumber(args.limit) or 0

-- Full file read.
if offset == 0 and limit == 0 then
    local content = f:read("*a")
    f:close()
    result(content)
    return
end

-- Line-range read: offset is 1-based, limit is max lines.
local start = offset
if start < 1 then start = 1 end

local collected = {}
local line_num = 0
for line in f:lines() do
    line_num = line_num + 1
    if line_num >= start then
        collected[#collected + 1] = line
        if limit > 0 and #collected >= limit then
            break
        end
    end
end
f:close()

result(table.concat(collected, "\n"))
