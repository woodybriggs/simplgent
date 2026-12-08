local file = args.file
if not file or file == "" then
    result("Error: missing required argument: file (use '.' for all)")
    return
end
local output = exec("git add " .. file)
result(output or "(no output)")
