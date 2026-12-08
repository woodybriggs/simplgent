local flags = args.flags or ""
local cmd = "git status"
if flags ~= "" then
    cmd = cmd .. " " .. flags
end
local output = exec(cmd)
result(output or "(no output)")
