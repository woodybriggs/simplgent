local dir = args.path or ""
local cmd = "git init"
if dir ~= "" then
    cmd = cmd .. " " .. dir
end
local output = exec(cmd)
result(output or "(no output)")
