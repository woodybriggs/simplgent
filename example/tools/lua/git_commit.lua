local message = args.message
if not message or message == "" then
    result("Error: missing required argument: message")
    return
end
local safe_msg = message:gsub("'", "'\\''")
local output = exec("git commit -m '" .. safe_msg .. "'")
result(output or "(no output)")
