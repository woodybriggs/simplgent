local target = args.ref or "HEAD"
local flags = args.flags or ""
local cmd = "git reset"
if flags ~= "" then
    cmd = cmd .. " " .. flags
end
cmd = cmd .. " " .. target
local output = exec(cmd)
result(output or "(no output)")
