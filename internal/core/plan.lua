-- plan.lua — the durable task plan board (PLAN.md §3), owned by Lua and
-- stored in the kv store: one JSON document per root board under the key
-- "plan:<root>", shaped {"plans":[…],"tasks":[…]} — the same document the
-- TaskBoard era kept in <root>.tasks.json (legacy files are imported
-- verbatim at startup by importLegacyBoards).
--
-- internal/core runs this script three ways, passing:
--   args.root       board owner (root thread id) — scopes every action
--   args.thread_id  acting thread — claim assignee / outcome target
--   args.now        RFC3339Nano UTC stamp for created_at/updated_at
-- plus the LLM's tool args (action, title, tasks, plan_id, task_id,
-- status, result_summary, add_task). new_id() mints record IDs.
--
-- The snapshot JSON {"plan":…,"tasks":[…]} is the cross-language
-- contract with the TUI; Go passes it through verbatim. Mutations run
-- inside a single kv.update so concurrent delegates cannot interleave
-- read-modify-write (claims stay atomic).

-- After every successful action the script re-renders the root's sidebar
-- section via sidebar.set — the TUI's plan panel (plan 2445e040). The
-- tool result text stays Lua-owned and unchanged.

local kv = require("kv")
local json = require("json")
local sidebar = require("sidebar")
local string = require("string")
local table = require("table")

local KEY = "plan:" .. args.root
local TASK_STATUS_LIST = "pending, in_progress, blocked, done, failed, cancelled"
local TASK_STATUS = {
	pending = true, in_progress = true, blocked = true,
	done = true, failed = true, cancelled = true,
}
-- Returned by kv.update's callback when the mutation aborts on a board
-- that does not exist yet: kv.update always writes the returned bytes,
-- so a failing path must echo the old document (or this placeholder)
-- rather than invent state.
local UNCHANGED = '{"plans":{},"tasks":{}}'

local thread_id = args.thread_id or ""
local now = args.now or ""

local function istr(v)
	return type(v) == "string"
end

-- trim mirrors Go's strings.TrimSpace closely enough for required-arg
-- checks (go-lua's string library has no patterns, so no gsub anchors).
local function trim(s)
	if not istr(s) then
		return ""
	end
	local a, b = 1, #s
	local function space(c)
		return c == " " or c == "\t" or c == "\n" or c == "\r"
	end
	while a <= b and space(string.sub(s, a, a)) do
		a = a + 1
	end
	while b >= a and space(string.sub(s, b, b)) do
		b = b - 1
	end
	return string.sub(s, a, b)
end

-- q quotes a title the way Go's %q would for the simple strings that
-- occur in practice; the output is for LLM eyes, nothing parses it.
local function q(s)
	return '"' .. s .. '"'
end

local function encode(v)
	local s, err = json.encode(v)
	if not s then
		error("plan: encoding: " .. tostring(err))
	end
	return s
end

local function normalize(board)
	if type(board.plans) ~= "table" then
		board.plans = {}
	end
	if type(board.tasks) ~= "table" then
		board.tasks = {}
	end
	return board
end

-- load_board reads the root's document; a board that was never written
-- is an empty one (every reader treats "no board" and "empty board"
-- identically).
local function load_board()
	local raw, err = kv.get(KEY)
	if err then
		error("plan: reading board: " .. tostring(err))
	end
	if raw == nil then
		return { plans = {}, tasks = {} }
	end
	local board, derr = json.decode(raw)
	if type(board) ~= "table" then
		error("plan: board corrupt: " .. tostring(derr or "not a JSON object"))
	end
	return normalize(board)
end

local function find_plan(board, id)
	for _, p in ipairs(board.plans) do
		if p.id == id then
			return p
		end
	end
	return nil
end

local function find_task(board, id)
	for _, t in ipairs(board.tasks) do
		if t.id == id then
			return t
		end
	end
	return nil
end

local function plan_tasks(board, plan_id)
	local out = {}
	for _, t in ipairs(board.tasks) do
		if t.plan_id == plan_id then
			out[#out + 1] = t
		end
	end
	return out
end

-- latest_plan picks the same plan GetPlan used to: newest created_at.
-- Timestamps are RFC3339Nano strings; lexicographic order equals time
-- order for distinct seconds (boards gain plans per session, not per
-- nanosecond).
local function latest_plan(board)
	local latest = nil
	for _, p in ipairs(board.plans) do
		if latest == nil or tostring(p.created_at) > tostring(latest.created_at) then
			latest = p
		end
	end
	return latest
end

-- snapshot_json builds {"plan":…,"tasks":…}. An empty Lua table encodes
-- as a JSON object ({}), never an array, so empty task lists are
-- emitted as the literal [] the TUI's decoder requires.
local function snapshot_json(plan, tasks)
	local pjson = "null"
	if plan ~= nil then
		pjson = encode(plan)
	end
	local tjson = "[]"
	if #tasks > 0 then
		tjson = encode(tasks)
	end
	return '{"plan":' .. pjson .. ',"tasks":' .. tjson .. '}'
end

-- glyph mirrors cmd/cli/plan.go's taskGlyph: the same status vocabulary
-- on every surface (a claimed in-progress task shows ⏸, unclaimed ▶).
local function glyph(task)
	local st = task.status
	if st == "in_progress" then
		if task.assignee_thread_id ~= nil and task.assignee_thread_id ~= "" then
			return "⏸"
		end
		return "▶"
	elseif st == "done" then
		return "✓"
	elseif st == "failed" then
		return "✗"
	elseif st == "blocked" or st == "cancelled" then
		return "⊘"
	end
	return "·"
end

-- render_section rebuilds the root's sidebar section from the latest plan:
-- title, status, and a per-task progress list — the TUI's plan panel.
-- Runs once after any successful action (mutations show immediately, reads
-- repopulate the in-memory registry after a restart). Failures never reach
-- the caller: the tail call is wrapped in pcall, because the action's
-- result text is the LLM's contract and a landed mutation must not fail
-- because its UI render did. sidebar.set's nil+err (size cap) likewise
-- leaves the last good section in place.
local function render_section()
	local board = load_board()
	local plan = latest_plan(board)
	if plan == nil then
		sidebar.clear()
		return
	end
	local tasks = plan_tasks(board, plan.id)
	local done = 0
	for _, t in ipairs(tasks) do
		if t.status == "done" then
			done = done + 1
		end
	end
	local lines = {
		"**" .. tostring(plan.title) .. "**",
		"`" .. tostring(plan.status) .. "` · " .. done .. "/" .. #tasks .. " done",
		"",
	}
	for _, t in ipairs(tasks) do
		lines[#lines + 1] = "- " .. glyph(t) .. " " .. tostring(t.title)
	end
	sidebar.set(table.concat(lines, "\n"))
end

-- mutate runs fn inside one atomic kv read-modify-write. fn receives the
-- normalized board, mutates it in place, and returns its result; a fn
-- error (unknown task, invalid transition…) is captured, the old bytes
-- are echoed back unchanged, and the error is re-raised afterwards.
-- Validation must live inside fn because claims race across delegates.
local function mutate(fn)
	local fail_msg, result = nil, nil
	local _, uerr = kv.update(KEY, function(old)
		local board
		if old == nil then
			board = { plans = {}, tasks = {} }
		else
			local decoded, derr = json.decode(old)
			if type(decoded) ~= "table" then
				fail_msg = "plan: board corrupt: " .. tostring(derr or "not a JSON object")
				return UNCHANGED
			end
			board = normalize(decoded)
		end
		local ok, res = pcall(fn, board)
		if not ok then
			fail_msg = tostring(res)
			return old or UNCHANGED
		end
		result = res
		local enc, eerr = json.encode(board)
		if not enc then
			fail_msg = "plan: encoding board: " .. tostring(eerr)
			return old or UNCHANGED
		end
		return enc
	end)
	if uerr then
		error("plan: " .. tostring(uerr))
	end
	if fail_msg then
		error(fail_msg)
	end
	return result
end

-- has_board reports whether the root already has a document, so failure
-- paths on a boardless root error out without creating an empty one.
local function has_board()
	local raw, err = kv.get(KEY)
	if err then
		error("plan: reading board: " .. tostring(err))
	end
	return raw ~= nil
end

local action = args.action
if not istr(action) then
	action = ""
end

local output

if action == "create" then
	local title = trim(args.title)
	if title == "" then
		error('plan create: missing required argument "title"')
	end
	local titles = args.tasks
	if titles == nil then
		titles = {}
	end
	if type(titles) ~= "table" then
		error("plan create: tasks must be an array of strings")
	end
	local plan = {
		id = new_id(),
		title = title,
		owner_thread_id = args.root,
		status = "active",
		created_at = now,
		updated_at = now,
	}
	local tasks = {}
	for _, t in ipairs(titles) do
		if not istr(t) then
			error("plan create: tasks must be an array of strings")
		end
		tasks[#tasks + 1] = {
			id = new_id(),
			plan_id = plan.id,
			title = t,
			status = "pending",
			attempts = 0,
			max_retries = 0,
			created_at = now,
			updated_at = now,
		}
	end
	mutate(function(board)
		board.plans[#board.plans + 1] = plan
		for _, t in ipairs(tasks) do
			board.tasks[#board.tasks + 1] = t
		end
		return true
	end)
	output = "Created plan " .. plan.id .. " (" .. q(title) .. ") with "
		.. #tasks .. " task(s).\n" .. snapshot_json(plan, tasks)

elseif action == "show" then
	local board = load_board()
	local pid = args.plan_id
	if not istr(pid) or pid == "" then
		local latest = latest_plan(board)
		if latest == nil then
			output = "No plan yet — use plan create to start one."
		else
			output = snapshot_json(latest, plan_tasks(board, latest.id))
		end
	else
		local plan = find_plan(board, pid)
		if plan == nil then
			error('plan show: unknown plan_id "' .. pid .. '"')
		end
		output = snapshot_json(plan, plan_tasks(board, pid))
	end

elseif action == "snapshot" then
	-- Read twin of the plan_update event: always the whole-board JSON,
	-- empty board included ({"plan":null,"tasks":[]}), never a friendly
	-- message. Go passes the result through to the TUI verbatim.
	local board = load_board()
	local pid = args.plan_id
	local plan
	if istr(pid) and pid ~= "" then
		plan = find_plan(board, pid)
		if plan == nil then
			error('plan snapshot: unknown plan_id "' .. pid .. '"')
		end
	else
		plan = latest_plan(board)
	end
	if plan == nil then
		output = '{"plan":null,"tasks":[]}'
	else
		output = snapshot_json(plan, plan_tasks(board, plan.id))
	end

elseif action == "list" then
	local board = load_board()
	if #board.plans == 0 then
		output = "No plans on this board."
	else
		local lines = {}
		for _, p in ipairs(board.plans) do
			lines[#lines + 1] = "- " .. tostring(p.id) .. "  status="
				.. tostring(p.status) .. "  " .. q(tostring(p.title))
		end
		output = table.concat(lines, "\n")
	end

elseif action == "update" then
	local add_task = trim(args.add_task)
	if add_task ~= "" then
		-- Append mode: a new pending task on plan_id (or the latest plan).
		local pid = args.plan_id
		if not istr(pid) then
			pid = ""
		end
		if pid == "" then
			if not has_board() then
				error("plan update: no plan exists yet — run plan create first")
			end
			local board = load_board()
			local latest = latest_plan(board)
			if latest == nil then
				error("plan update: no plan exists yet — run plan create first")
			end
			pid = latest.id
		end
		local task = {
			id = new_id(),
			plan_id = pid,
			title = add_task,
			status = "pending",
			attempts = 0,
			max_retries = 0,
			created_at = now,
			updated_at = now,
		}
		mutate(function(board)
			if find_plan(board, pid) == nil then
				error('plan update: unknown plan_id "' .. pid .. '"')
			end
			board.tasks[#board.tasks + 1] = task
			return true
		end)
		output = "Added task " .. task.id .. " to plan " .. pid
			.. " (status=pending): " .. q(add_task)

	else
		local tid = args.task_id
		if not istr(tid) or tid == "" then
			error('plan update: provide "task_id" (mutate a task) or "add_task" (append a new task)')
		end
		local status = args.status
		if not istr(status) then
			status = ""
		end
		local title = args.title
		if not istr(title) then
			title = ""
		end
		local summary = args.result_summary
		if not istr(summary) then
			summary = ""
		end
		if status == "" and title == "" and summary == "" then
			error('plan update: nothing to change — provide at least one of "status", "title", "result_summary"')
		end
		if status ~= "" and not TASK_STATUS[status] then
			error('plan update: invalid status "' .. status .. '" (valid: ' .. TASK_STATUS_LIST .. ")")
		end
		if not has_board() then
			error('plan update: unknown task_id "' .. tid .. '"')
		end
		local updated
		mutate(function(board)
			local task = find_task(board, tid)
			if task == nil then
				error('plan update: unknown task_id "' .. tid .. '"')
			end
			if status ~= "" then
				task.status = status
			end
			if title ~= "" then
				task.title = title
			end
			if summary ~= "" then
				task.result_summary = summary
			end
			task.updated_at = now
			updated = task
			return true
		end)
		output = "Updated task " .. tid .. ": " .. encode(updated)

	end

elseif action == "claim" then
	local tid = args.task_id
	if not istr(tid) then
		tid = ""
	end
	if not has_board() then
		if tid ~= "" then
			error('plan claim: unknown task_id "' .. tid .. '"')
		end
		error("plan claim: no pending task to claim")
	end
	local claimed
	mutate(function(board)
		local task
		if tid ~= "" then
			task = find_task(board, tid)
			if task == nil then
				error('plan claim: unknown task_id "' .. tid .. '"')
			end
			if task.status ~= "pending" then
				error("plan claim: task " .. tid .. " is not pending (only pending tasks can be claimed)")
			end
		else
			for _, t in ipairs(board.tasks) do
				if t.status == "pending" then
					task = t
					break
				end
			end
			if task == nil then
				error("plan claim: no pending task to claim")
			end
		end
		task.status = "in_progress"
		task.assignee_thread_id = thread_id
		task.updated_at = now
		claimed = task
		return true
	end)
	output = "Claimed task " .. claimed.id .. " (status=in_progress, assignee="
		.. thread_id .. "): " .. q(claimed.title)

elseif action == "outcome" then
	-- Wire-back from ThreadManager.notify: stamp status/summary onto the
	-- tasks assigned to the completing thread. Best-effort by contract —
	-- a boardless root or an unassigned thread is a plain "0", never an
	-- error (notify logs failures and moves on).
	local status = args.status
	if not istr(status) then
		status = ""
	end
	local summary = args.summary
	if not istr(summary) then
		summary = ""
	end
	if not has_board() then
		output = "0"
	else
		local count = 0
		mutate(function(board)
			count = 0
			for _, t in ipairs(board.tasks) do
				if t.assignee_thread_id == thread_id then
					if status ~= "" then
						t.status = status
					end
					if summary ~= "" then
						t.result_summary = summary
					end
					t.updated_at = now
					count = count + 1
				end
			end
			return true
		end)
		output = tostring(count)
	end

elseif action == "" then
	error('plan: missing required argument "action" (create|show|list|update|claim)')

else
	error('plan: unknown action "' .. tostring(action) .. '" (valid: create|show|list|update|claim)')
end

-- Refresh the sidebar section (plan 2445e040): best-effort by contract,
-- pcall keeps a render failure from failing an action that succeeded.
pcall(render_section)

result(output)
