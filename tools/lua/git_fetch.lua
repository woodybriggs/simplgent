local remote_name = args.remote or ""
local cmd = "git fetch"
if remote_name ~= "" then
    cmd = cmd .. " " .. remote_name
end
local output = exec(cmd)
result(output or "(no output)")
