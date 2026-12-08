local ref = args.ref
if not ref or ref == "" then
    result("Error: missing required argument: ref (commit to revert)")
    return
end
local output = exec("git revert " .. ref)
result(output or "(no output)")
