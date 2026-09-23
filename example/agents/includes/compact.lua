local meta = args.thread_meta or { total_tokens = 16384 }
local agent = args.agent or { context_length = 131072 }

local function compaction_threshold_reached(threshold)
    return meta.total_tokens >= (agent.context_length * threshold) 
end

local function context_length_hint()
    if compaction_threshold_reached(0.2) then
        print("Conversation is reaching the limit of your capacity.")
        print("Use compact tool at the next natural break in conversation, or before the next topic change.")
    end
end
