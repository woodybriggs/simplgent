local branch = args.branch
if not branch or branch == "" then
    result("Error: missing required argument: branch")
    return
end
local output = exec("git switch " .. branch)
result(output or "(no output)")
