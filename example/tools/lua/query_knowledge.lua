--[[
    File: tools/lua/query_knowledge.lua
    Description: Searches for canonical knowledge documents based on a user query.

    Pragmatic Policy Adherence:
    - Ownership: Explicitly declares dependencies (Tools.glob, Tools.file_read).
    - Orthogonality: Separates search logic from data access logic.
    - Automation: Provides a clear, repeatable mechanism for knowledge retrieval.
--]]

-- =========================================================================
-- 🏗 Dependency Interface
-- We assume the external runtime environment provides the necessary tools
-- through a predefined 'Tools' object, ensuring explicit dependency management.
-- =========================================================================

local Tools = Tools or {} -- Fallback for local testing/mocking

-- =========================================================================
-- 🔍 Retrieval Logic
-- =========================================================================

local function execute_query(query, limit)
    local results = {}
    
    -- Define the search paths for canonical knowledge sources
    local search_paths = {
        "knowledgebase/patterns/**",
        "knowledgebase/principles/**"
    }

    -- 1. Iterate through defined search patterns
    for _, pattern in ipairs(search_paths) do
        -- Use the explicitly defined glob function
        local files = Tools.glob(pattern)
        
        -- If glob fails or returns no files, continue
        if not files or #files == 0 then
            -- NOTE: In a production system, this warning would be logged centrally.
            -- For this agent, we simply skip the path.
            goto continue_paths
        end

        for _, file_path in ipairs(files) do
            -- Stop processing if we have reached the limit
            if #results >= limit then
                break
            end

            -- Simplified relevance check: Checks if file_path contains the query
            -- (In a real system, this would be a semantic search/indexing query)
            if string.find(file_path, query:lower(), 1, true) then
                
                -- Use the explicitly defined file_read function
                local content = Tools.file_read(file_path)
                
                if content then
                    table.insert(results, {path = file_path, content = content})
                else
                    -- Log error context for diagnosis without halting execution
                    print(string.format("Error: Could not read file content for: %s", file_path))
                end
            end
        end
        ::continue_paths::
    end

    return results
end

-- =========================================================================
-- 🖥 Main Execution
-- =========================================================================

-- Retrieve arguments from the execution context
local query = args.query or ""
local limit = tonumber(args.limit) or 3

if #query == 0 then
    print("Error: Query parameter is missing. Please provide a search term.")
    return
end

local results = execute_query(query, limit)

-- 2. Synthesize and print the results to standard output
if #results > 0 then
    print("=============================================================")
    print(string.format("🧠 Knowledge Base Retrieval: Query for '%s' (%d results found)", query, #results))
    print("=============================================================\n")
    
    for i, result in ipairs(results) do
        print(string.format("--- 📄 Source %d: %s ---\n", i, result.path))
        print(result.content)
        print("\n-------------------------------------------------------------\n")
    end
else
    print("=============================================================")
    print(string.format("🔎 Search Complete: No canonical documents found matching the query: '%s'.", query))
    print("Hint: Please try broader terms or check the knowledgebase structure.")
    print("=============================================================")
end