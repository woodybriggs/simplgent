package luasbox

import (
	"errors"
	"strings"
	"testing"
)

// TestSidebarBridgeSemantics pins the sidebar.* surface: writes are
// self-scoped through the thread_meta global, success is (true, nil),
// failures are (nil, "sidebar: …") — no raises — and without the option
// require("sidebar") fails at require time.
func TestSidebarBridgeSemantics(t *testing.T) {
	type call struct{ threadID, tool, markdown string }
	var got []call

	set := func(threadID, tool, markdown string) error {
		got = append(got, call{threadID, tool, markdown})
		return nil
	}
	sb := NewSandbox(nil, nil, WithSidebar(set))
	defer sb.Close()

	out, err := sb.ExecuteCode(`
local sidebar = require("sidebar")

local ok, e = sidebar.set("# Hello\nfrom plan")
assert(ok == true and e == nil, "set: " .. tostring(e))

local cok, ce = sidebar.clear()
assert(cok == true and ce == nil, "clear: " .. tostring(ce))

result("ok")
`, map[string]any{
		"thread_meta": map[string]any{
			"thread_id":      "t-42",
			"root_thread_id": "t-1",
			"agent":          "first",
			"tool":           "plan",
		},
	})
	if err != nil {
		t.Fatalf("ExecuteCode: %v", err)
	}
	if out != "ok" {
		t.Fatalf("unexpected output: %q", out)
	}
	want := []call{
		{"t-42", "plan", "# Hello\nfrom plan"},
		{"t-42", "plan", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("setter called %d times, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("call %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestSidebarErrorsAreNilErr verifies the failure convention: a missing
// thread_meta scope, a setter error (propagated with its prefix intact,
// unprefixed errors get tagged), and a sandbox without WithSidebar all
// return nil+err instead of raising.
func TestSidebarErrorsAreNilErr(t *testing.T) {
	meta := map[string]any{"thread_meta": map[string]any{"thread_id": "t", "tool": "plan"}}

	t.Run("missing thread_meta", func(t *testing.T) {
		sb := NewSandbox(nil, nil, WithSidebar(func(_, _, _ string) error { return nil }))
		defer sb.Close()
		out, err := sb.ExecuteCode(`
local sidebar = require("sidebar")
local ok, e = sidebar.set("x")
assert(ok == nil, "must fail")
result(e)
`, nil)
		if err != nil {
			t.Fatalf("ExecuteCode: %v", err)
		}
		if out != "sidebar: missing thread_meta" {
			t.Fatalf("err = %q", out)
		}
	})

	t.Run("setter error propagated", func(t *testing.T) {
		cases := []struct{ in, want string }{
			{"section exceeds cap", "sidebar: section exceeds cap"},
			{"sidebar: already prefixed", "sidebar: already prefixed"},
		}
		for _, c := range cases {
			sb := NewSandbox(nil, nil, WithSidebar(func(_, _, _ string) error { return errors.New(c.in) }))
			out, err := sb.ExecuteCode(`
local sidebar = require("sidebar")
local ok, e = sidebar.set("x")
assert(ok == nil, "must fail")
result(e)
`, meta)
			if err != nil {
				t.Fatalf("ExecuteCode: %v", err)
			}
			if out != c.want {
				t.Errorf("err = %q, want %q", out, c.want)
			}
			sb.Close()
		}
	})

	t.Run("not configured", func(t *testing.T) {
		sb := NewSandbox(nil, nil)
		defer sb.Close()
		out, err := sb.ExecuteCode(`
local m, e = require("sidebar")
assert(m == nil, "module must be nil")
result(tostring(e))
`, nil)
		if err != nil {
			t.Fatalf("ExecuteCode: %v", err)
		}
		if !strings.Contains(out, `module "sidebar" not found`) {
			t.Fatalf("require err = %q", out)
		}
	})

	t.Run("argument type errors raise", func(t *testing.T) {
		sb := NewSandbox(nil, nil, WithSidebar(func(_, _, _ string) error { return nil }))
		defer sb.Close()
		_, err := sb.ExecuteCode(`
local sidebar = require("sidebar")
sidebar.set({})
`, meta)
		if err == nil {
			t.Fatal("table argument must raise")
		}
	})
}
