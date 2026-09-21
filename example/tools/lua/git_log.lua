local count = args.count or ""
local flags = args.flags or ""
local cmd = "git log"
if count ~= "" then
    cmd = cmd .. " -n " .. tostring(count)
end
if flags ~= "" then
    cmd = cmd .. " " .. flags
end
local output = exec(cmd)
result(output or "(no output)")
