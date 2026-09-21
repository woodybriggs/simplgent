-- todo_manager.lua
-- A robust, persistent state machine for a todo manager.

local state_file = ".todo_state.json"

-- --- Utility Functions ---

-- Simple serialization/deserialization (assuming minimal environment)
-- In a real app, use cjson or similar. Here we simulate basic state saving.
local function serialize(state)
    return table.concat({
        "tasks=", table.concat(state.tasks, ","),
        ";index=", state.current_index,
        ";status=", state.status
    }, ";")
end

local function deserialize(data)
    local tasks_str, index_str, status_str = data:match("tasks=(.-);index=(.-);status=(.-)")
    
    local tasks = {}
    if tasks_str then
        for task_str in tasks_str:gmatch("([^;]+)") do
            table.insert(tasks, {
                description = task_str,
                status = "pending",
                created = os.time()
            })
        end
    end
    
    return {
        tasks = tasks,
        current_index = tonumber(index_str) or 1,
        status = status_str or "pending"
    }
end

local function load_state()
    local file = io.open(state_file, "r")
    if not file then
        -- State file does not exist, return default state
        return { tasks = {}, current_index = 1, status = "pending" }
    end
    
    local content = file:read("*a")
    file:close()
    
    if content then
        return deserialize(content)
    else
        -- File is empty
        return { tasks = {}, current_index = 1, status = "pending" }
    end
end

local function save_state(state)
    local content = serialize(state)
    local file = io.open(state_file, "w")
    if file then
        file:write(content)
        file:close()
    else
        -- Handle I/O error
        return false, "Error: Could not save state to " .. state_file
    end
    return true
end

-- --- State Machine Core ---

local state = load_state()

-- Function: add(tasks)
function todo_manager_add(new_tasks_table)
    if not new_tasks_table or type(new_tasks_table) ~= "table" then
        return false, "Error: Must provide a table of new tasks."
    end
    
    for _, task in ipairs(new_tasks_table) do
        local new_task = {
            description = task.description or "Untitled Task",
            status = "pending",
            created = os.time()
        }
        table.insert(state.tasks, new_task)
    end
    
    -- Ensure index doesn't exceed bounds after adding
    if state.current_index > #state.tasks and #state.tasks > 0 then
        state.current_index = #state.tasks
    end
    
    local success, err = save_state(state)
    if success then
        return true, "Successfully added " .. #new_tasks_table .. " tasks."
    else
        return false, err
    end
end

-- Function: read_current()
function todo_manager_read_current()
    if #state.tasks == 0 then
        return nil, "No tasks currently in the todo list."
    end
    
    local index = state.current_index
    local total = #state.tasks
    
    if index < 1 or index > total then
        state.current_index = 1
        return state.tasks[1], "Warning: Invalid index. Resetting to Task 1."
    end
    
    return state.tasks[index], nil
end

-- Function: advance(state, notes)
function todo_manager_advance(notes)
    local current_task = state.tasks[state.current_index]
    if not current_task then
        return false, "Internal Error: Current task not found."
    end
    
    -- Update status
    if notes and notes ~= "" then
        current_task.notes = notes
    end
    
    -- Mark current task as complete or updated
    if current_task.status == "pending" then
        current_task.status = "complete"
    end

    -- Advance index
    local next_index = state.current_index + 1
    
    if next_index > #state.tasks then
        -- All tasks done, reset index (or keep pointing to the last one)
        state.current_index = 1 
        return true, "All tasks completed. Starting over."
    else
        state.current_index = next_index
        return true, "Task marked as complete. Advancing to next task."
    end
    
    local success, err = save_state(state)
    if success then
        return true, err or "Task advanced successfully."
    else
        return false, err
    end
end

-- Function: status()
function todo_manager_status()
    local total_tasks = #state.tasks
    local completed_tasks = 0
    
    if total_tasks == 0 then
        return "--- Todo Manager Status ---\n[INFO] No tasks recorded yet. Use add() to begin."
    end

    for _, task in ipairs(state.tasks) do
        if task.status == "complete" then
            completed_tasks = completed_tasks + 1
        end
    end
    
    local progress = math.floor((completed_tasks / total_tasks) * 100)
    
    local status_report = {
        "=========================================",
        "           TODO MANAGER STATUS",
        "=========================================",
        "Total Tasks: " .. total_tasks,
        "Completed:   " .. completed_tasks,
        "Progress:    " .. progress .. "%",
        "Current Task Index: " .. state.current_index .. "/" .. total_tasks,
        "-----------------------------------------",
    }
    
    -- Report current task details
    local current_task = state.tasks[state.current_index]
    local current_details = string.format(
        "[%s] Task %d: %s\n\tStatus: %s\n\tNotes: %s", 
        state.current_index, state.current_index, 
        current_task.description, current_task.status, 
        current_task.notes or "None"
    )
    
    table.insert(status_report, current_details)
    
    table.insert(status_report, "\n--- Full Task List ---")
    for i, task in ipairs(state.tasks) do
        local line = string.format("%d. [%s] %s", i, task.status, task.description)
        if task.notes then
            line = line .. " (Notes: " .. task.notes .. ")"
        end
        table.insert(status_report, line)
    end
    
    return table.concat(status_report, "\n")
end

-- Function: reset()
function todo_manager_reset()
    state.tasks = {}
    state.current_index = 1
    state.status = "pending"
    
    local success, err = save_state(state)
    if success then
        return true, "State successfully reset. Todo list cleared."
    else
        return false, err
    end
end

-- Expose functions for external use
return {
    add = todo_manager_add,
    read_current = todo_manager_read_current,
    advance = todo_manager_advance,
    status = todo_manager_status,
    reset = todo_manager_reset
}