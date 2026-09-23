package luasbox

import (
	"os"
	"testing"
)

func TestThreadMetaArgs(t *testing.T) {
	sb := NewSandbox(nil, nil)
	defer sb.Close()

	script := `
local string = require("string")
local meta = args.thread_meta or { total_tokens = 16384 }
local agent = args.agent or { context_length = 131072 }

local function compaction_threshold_reached(threshold)
    return meta.total_tokens >= (agent.context_length * threshold) 
end

if compaction_threshold_reached(0.2) then
    result(string.format("REACHED: %d / %d tokens (%.0f%%)", meta.total_tokens, agent.context_length, meta.total_tokens * 100.0 / agent.context_length))
else
    result("OK: under threshold")
end
`
	f, err := os.CreateTemp("", "compact_test_*.lua")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.WriteString(script)
	f.Close()

	// Over threshold: 30000 tokens
	args := map[string]any{
		"thread_meta": map[string]any{
			"prompt_tokens":     30000,
			"completion_tokens": 500,
			"total_tokens":      30000,
		},
		"agent": map[string]any{
			"context_length": 131072,
		},
	}

	out, err := sb.Execute(f.Name(), args)
	if err != nil {
		t.Fatal(err)
	}
	if out != "REACHED: 30000 / 131072 tokens (23%)" {
		t.Fatalf("unexpected output: %q", out)
	}

	// Under threshold: 10000 tokens
	args["thread_meta"].(map[string]any)["total_tokens"] = 10000
	args["thread_meta"].(map[string]any)["prompt_tokens"] = 10000

	out, err = sb.Execute(f.Name(), args)
	if err != nil {
		t.Fatal(err)
	}
	if out != "OK: under threshold" {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestThreadMetaAsGlobal(t *testing.T) {
	sb := NewSandbox(nil, nil)
	defer sb.Close()

	// Verify thread_meta is accessible as a top-level global too
	script := `result(tostring(thread_meta.total_tokens))`
	f, err := os.CreateTemp("", "meta_test_*.lua")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.WriteString(script)
	f.Close()

	args := map[string]any{
		"thread_meta": map[string]any{
			"total_tokens": 42,
		},
	}

	out, err := sb.Execute(f.Name(), args)
	if err != nil {
		t.Fatal(err)
	}
	if out != "42" {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestAgentAsGlobal(t *testing.T) {
	sb := NewSandbox(nil, nil)
	defer sb.Close()

	script := `result(tostring(agent.context_length))`
	f, err := os.CreateTemp("", "agent_test_*.lua")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.WriteString(script)
	f.Close()

	args := map[string]any{
		"agent": map[string]any{
			"context_length": 131072,
		},
	}

	out, err := sb.Execute(f.Name(), args)
	if err != nil {
		t.Fatal(err)
	}
	if out != "131072" {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestNoArgsFallsBack(t *testing.T) {
	sb := NewSandbox(nil, nil)
	defer sb.Close()

	// Your compact.lua uses `or { ... }` fallback — verify it works with nil args
	script := `
local string = require("string")
local meta = args.thread_meta or { total_tokens = 16384 }
local agent = args.agent or { context_length = 131072 }
result(string.format("%d/%d", meta.total_tokens, agent.context_length))
`
	f, err := os.CreateTemp("", "fallback_test_*.lua")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	f.WriteString(script)
	f.Close()

	// No args at all
	out, err := sb.Execute(f.Name(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if out != "16384/131072" {
		t.Fatalf("unexpected output: %q", out)
	}
}
