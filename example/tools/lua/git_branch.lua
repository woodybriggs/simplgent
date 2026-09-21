local name = args.name
local ref = args.ref
local delete = args.delete

if delete and delete ~= "" then
    local output = exec("git branch -d " .. delete)
    result(output or "(no output)")
elseif name and name ~= "" then
    local cmd = "git branch " .. name
    if ref and ref ~= "" then
        cmd = cmd .. " " .. ref
    end
    local output = exec(cmd)
    result(output or "(no output)")
else
    local output = exec("git branch -a")
    result(output or "(no output)")
end
