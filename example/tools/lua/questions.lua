-- tools/questions.lua
-- Stateful question/answer tracker for agent-driven workflows.
-- State is persisted in .questions.json in the current working directory.

local io   = require("io")
local os   = require("os")
local string = require("string")
local table  = require("table")
local math   = require("math")
local json = require("lib.json")

local STATE_FILE = ".questions.json"

-- ── Minimal JSON helpers ──────────────────────────────────────────────
-- Enough for the flat structures we need (objects, arrays, strings,
-- numbers, booleans, null).

-- ── State helpers ─────────────────────────────────────────────────────

local function read_state()
    local f = io.open(STATE_FILE, "r")
    if not f then return { questions = {}, next_id = 1 } end
    local content = f:read("*a")
    f:close()
    if not content or content == "" then return { questions = {}, next_id = 1 } end
    local ok, data = pcall(json.decode, content)
    if not ok or type(data) ~= "table" then return { questions = {}, next_id = 1 } end
    if not data.questions then data.questions = {} end
    if not data.next_id   then data.next_id = 1 end
    return data
end

local function write_state(state)
    local f = io.open(STATE_FILE, "w")
    if not f then
        result("Error: could not write state file " .. STATE_FILE)
        os.exit(1)
    end
    f:write(json.encode(state))
    f:close()
end

-- ── Action handlers ───────────────────────────────────────────────────

local function do_add(state, questions)
    if not questions or type(questions) ~= "table" or #questions == 0 then
        return "Error: 'questions' must be a non-empty array of strings"
    end
    local added = {}
    for _, q in ipairs(questions) do
        if type(q) == "string" and q ~= "" then
            local id = state.next_id
            state.next_id = id + 1
            state.questions[#state.questions + 1] = {
                id     = id,
                text   = q,
                status = "pending",
                answer = nil,
            }
            added[#added + 1] = id
        end
    end
    if #added == 0 then
        return "Error: no valid questions provided"
    end
    return string.format("Added %d question(s) with ids: %s", #added, table.concat(added, ", "))
end

local function do_answer(state, id, answer)
    if not id then return "Error: 'id' is required" end
    if not answer or answer == "" then return "Error: 'answer' is required" end
    for _, q in ipairs(state.questions) do
        if q.id == id then
            q.answer = answer
            q.status = "answered"
            return string.format("Stored answer for question %d", id)
        end
    end
    return string.format("Error: question %d not found", id)
end

local function do_complete(state, id)
    if not id then return "Error: 'id' is required" end
    for _, q in ipairs(state.questions) do
        if q.id == id then
            q.status = "complete"
            return string.format("Marked question %d as complete", id)
        end
    end
    return string.format("Error: question %d not found", id)
end

local function do_status(state)
    if #state.questions == 0 then return "(no questions)" end
    local total    = #state.questions
    local complete = 0
    local answered = 0
    local pending  = 0
    local lines = {}
    for _, q in ipairs(state.questions) do
        if q.status == "complete" then complete = complete + 1
        elseif q.status == "answered" then answered = answered + 1
        else pending = pending + 1
        end
        local marker = q.status == "complete" and "[x]"
                     or q.status == "answered" and "[~]"
                     or "[ ]"
        local ans = ""
        if q.answer then
            ans = " -> " .. q.answer
        end
        lines[#lines + 1] = string.format("%s %d: %s%s", marker, q.id, q.text, ans)
    end
    lines[#lines + 1] = string.format("\n%d/%d complete, %d answered, %d pending",
                                       complete, total, answered, pending)
    return table.concat(lines, "\n")
end

local function do_collect(state)
    if #state.questions == 0 then return "(no questions)" end
    local parts = {}
    parts[#parts + 1] = "# Questions & Answers\n"
    for _, q in ipairs(state.questions) do
        parts[#parts + 1] = string.format("## %d. %s\n", q.id, q.text)
        if q.answer and q.answer ~= "" then
            parts[#parts + 1] = string.format("**Answer:** %s\n", q.answer)
        else
            parts[#parts + 1] = "**Answer:** *(no answer yet)*\n"
        end
        local badge = q.status == "complete" and "COMPLETE"
                    or q.status == "answered"  and "ANSWERED"
                    or "PENDING"
        parts[#parts + 1] = string.format("**Status:** %s\n", badge)
    end
    -- Summary
    local total = #state.questions
    local done  = 0
    for _, q in ipairs(state.questions) do
        if q.status == "complete" then done = done + 1 end
    end
    parts[#parts + 1] = string.format("---\n**Summary:** %d/%d questions complete", done, total)
    return table.concat(parts, "\n")
end

-- ── Main ──────────────────────────────────────────────────────────────

local action = args.action
if not action or action == "" then
    result("Error: missing required argument 'action'")
    return
end

local state = read_state()

local output
if action == "add" then
    output = do_add(state, args.questions)
elseif action == "answer" then
    output = do_answer(state, tonumber(args.id), args.answer)
elseif action == "complete" then
    output = do_complete(state, tonumber(args.id))
elseif action == "collect" then
    output = do_collect(state)
elseif action == "status" then
    output = do_status(state)
elseif action == "reset" then
    os.remove(STATE_FILE)
    output = "All questions cleared"
else
    output = "Error: unknown action '" .. action .. "'. Valid actions: add, answer, complete, collect, status, reset"
end

-- Persist state (skip for read-only actions and reset).
if action ~= "collect" and action ~= "status" and action ~= "reset" then
    write_state(state)
end

result(output)
