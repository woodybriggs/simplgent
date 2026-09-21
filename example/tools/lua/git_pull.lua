local remote_name = args.remote or "origin"
local branch_name = args.branch or ""
local cmd = "git pull " .. remote_name
if branch_name ~= "" then
    cmd = cmd .. " " .. branch_name
end
local output = exec(cmd)
result(output or "(no output)")
