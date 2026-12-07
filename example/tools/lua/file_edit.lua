local io = require('io')
local math = require('math')
local table = require('table')
local string = require('string')
local pathcheck = require('lib.pathcheck')

if not args.path or args.path == "" then
    result("Error: path is required")
    return
end

if not args.diff_content or args.diff_content == "" then
    result("Error: diff_content is required")
    return
end

local p, perr = pathcheck.check(args.path)
if not p then
    result("Error: " .. perr)
    return
end

local function file_exists(path)
    local f = io.open(path, "r")
    if f then
        f:close()
        return true
    end
    return false
end

local function split_lines(str)
    local lines = {}
    local pos = 1
    while true do
        local nl = string.find(str, "\n", pos, true)
        if nl then
            local line = string.sub(str, pos, nl - 1)
            -- Strip trailing \r
            if #line > 0 and string.sub(line, -1) == "\r" then
                line = string.sub(line, 1, -2)
            end
            table.insert(lines, line)
            pos = nl + 1
        else
            local rest = string.sub(str, pos)
            if rest ~= "" then
                table.insert(lines, rest)
            end
            break
        end
    end
    return lines
end

-- Extract two comma-or-space-separated integers from a @@ header line.
-- Parses manually since string.match is unavailable.
local function parse_hunk_header(line)
    -- Only a real hunk header may be parsed; anything else falls through.
    if string.sub(line, 1, 2) ~= "@@" then return nil, nil, nil, nil end
    -- Expected format: "@@ -OLD_START[,OLD_LEN] +NEW_START[,NEW_LEN] @@"
    local dash_pos = string.find(line, "-", 1, true)
    if not dash_pos then return nil, nil, nil, nil end

    local plus_pos = string.find(line, "+", dash_pos + 1, true)
    if not plus_pos then return nil, nil, nil, nil end

    -- Extract old_start: digits after the '-' up to ',' or ' '
    local old_start_str = ""
    local i = dash_pos + 1
    while i <= #line do
        local ch = string.sub(line, i, i)
        if ch >= "0" and ch <= "9" then
            old_start_str = old_start_str .. ch
            i = i + 1
        else
            break
        end
    end

    -- Skip separator (comma or space)
    if i <= #line and (string.sub(line, i, i) == "," or string.sub(line, i, i) == " ") then
        i = i + 1
    end

    -- Extract old_len: digits after separator up to ' '
    local old_len_str = ""
    while i <= #line do
        local ch = string.sub(line, i, i)
        if ch >= "0" and ch <= "9" then
            old_len_str = old_len_str .. ch
            i = i + 1
        else
            break
        end
    end

    -- Extract new_start: digits after '+' up to ',' or ' '
    local new_start_str = ""
    i = plus_pos + 1
    while i <= #line do
        local ch = string.sub(line, i, i)
        if ch >= "0" and ch <= "9" then
            new_start_str = new_start_str .. ch
            i = i + 1
        else
            break
        end
    end

    -- Skip separator
    if i <= #line and (string.sub(line, i, i) == "," or string.sub(line, i, i) == " ") then
        i = i + 1
    end

    -- Extract new_len
    local new_len_str = ""
    while i <= #line do
        local ch = string.sub(line, i, i)
        if ch >= "0" and ch <= "9" then
            new_len_str = new_len_str .. ch
            i = i + 1
        else
            break
        end
    end

    local old_start = tonumber(old_start_str)
    local old_len = tonumber(old_len_str) or 1
    local new_start = tonumber(new_start_str)
    local new_len = tonumber(new_len_str) or 1

    return old_start, old_len, new_start, new_len
end

local function match_context(file_lines, start_idx, expected_context)
    if (start_idx + #expected_context - 1) > #file_lines then return false end
    for i = 1, #expected_context do
        if file_lines[start_idx + i - 1] ~= expected_context[i] then
            return false
        end
    end
    return true
end

local function find_hunk_location(file_lines, original_line_start, expected_context)
    if #expected_context == 0 then return original_line_start end

    if match_context(file_lines, original_line_start, expected_context) then
        return original_line_start
    end

    local max_distance = math.max(original_line_start, #file_lines - original_line_start)
    for dist = 1, max_distance do
        local up_pos = original_line_start - dist
        if up_pos >= 1 and match_context(file_lines, up_pos, expected_context) then
            return up_pos
        end
        local down_pos = original_line_start + dist
        if down_pos <= #file_lines and match_context(file_lines, down_pos, expected_context) then
            return down_pos
        end
    end

    return nil
end

local function apply_patch(file_content, diff_content)
    local file_lines = split_lines(file_content)
    local diff_lines = split_lines(diff_content)

    local i = 1
    while i <= #diff_lines do
        local line = diff_lines[i]

        local old_start, old_len = parse_hunk_header(line)
        if old_start then
            local expected_context = {}
            local actions = {}

            i = i + 1
            while i <= #diff_lines do
                local h_line = diff_lines[i]
                if string.sub(h_line, 1, 2) == "@@" then break end

                local prefix = string.sub(h_line, 1, 1)
                local content = string.sub(h_line, 2)

                if prefix == " " then
                    table.insert(expected_context, content)
                    table.insert(actions, { type = "context", line = content })
                elseif prefix == "-" then
                    table.insert(expected_context, content)
                    table.insert(actions, { type = "delete", line = content })
                elseif prefix == "+" then
                    table.insert(actions, { type = "add", line = content })
                end
                i = i + 1
            end

            local actual_start = find_hunk_location(file_lines, old_start, expected_context)
            if not actual_start then
                return nil, "Hunk matching failed: Patch content does not match target file layout."
            end

            local current_ptr = actual_start
            for _, action in ipairs(actions) do
                if action.type == "context" then
                    current_ptr = current_ptr + 1
                elseif action.type == "delete" then
                    table.remove(file_lines, current_ptr)
                elseif action.type == "add" then
                    table.insert(file_lines, current_ptr, action.line)
                    current_ptr = current_ptr + 1
                end
            end
        else
            i = i + 1
        end
    end

    local result_str = table.concat(file_lines, "\n")
    if string.sub(file_content, -1) == "\n" then
        result_str = result_str .. "\n"
    end
    return result_str
end

local function execute(file_path, diff_content)
    if not file_exists(file_path) then
        return "Error: Target file does not exist at path " .. tostring(file_path)
    end

    local f = io.open(file_path, "r")
    local old_content = f:read("*a")
    f:close()

    local new_content, err = apply_patch(old_content, diff_content)
    if not new_content then
        return "Failed to edit file '" .. file_path .. "': " .. tostring(err)
    end

    local w = io.open(file_path, "w")
    if not w then
        return "Error: Could not open file for writing: " .. file_path
    end
    w:write(new_content)
    w:close()

    return "Successfully edited file '" .. file_path .. "'"
end

result(execute(p, args.diff_content))
