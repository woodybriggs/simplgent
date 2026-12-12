package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"simplgent/internal/kv"
	"simplgent/internal/markdown"
)

// --- helpers ----------------------------------------------------------------

// installLuaTool drops a Lua-backed tool (md + script) into the system's
// tools/ dir and rebuilds the registry so scanTools' post-build stamping
// (agent enums, KV) runs exactly as it does in production.
func installLuaTool(t *testing.T, s *System, name, script string) {
	t.Helper()
	toolsDir := filepath.Join(s.baseDir, "tools")
	if err := os.MkdirAll(toolsDir, 0755); err != nil {
		t.Fatal(err)
	}
	md := fmt.Sprintf("---\nname: %s\ndescription: test tool\nscript: %s.lua\n---\n", name, name)
	if err := os.WriteFile(filepath.Join(toolsDir, name+".md"), []byte(md), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(toolsDir, name+".lua"), []byte(script), 0644); err != nil {
		t.Fatal(err)
	}
	if err := s.scanTools(); err != nil {
		t.Fatalf("scanTools: %v", err)
	}
}

// --- 11: dispatch thread_meta injection -------------------------------------

// TestDispatchInjectsThreadMeta drives runLoop end-to-end with a stub LLM
// (plan_tool_test.go pattern): a Lua tool prints thread_meta, and the
// result must carry the child thread's ID, its root, the agent, and the
// tool name — with args.thread_meta ≡ the promoted global.
func TestDispatchInjectsThreadMeta(t *testing.T) {
	var calls int32
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1)%2 == 1 {
			quoted, _ := json.Marshal("{}")
			sse(w, fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"showmeta","arguments":%s}}]}}]}`, quoted))
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}, nil)

	installLuaTool(t, s, "showmeta", `
local string = require("string")
local m = thread_meta
local equiv = args.thread_meta ~= nil
  and args.thread_meta.thread_id == m.thread_id
  and args.thread_meta.root_thread_id == m.root_thread_id
  and args.thread_meta.agent == m.agent
  and args.thread_meta.tool == m.tool
result(string.format("thread=%s root=%s agent=%s tool=%s equiv=%s",
  m.thread_id, m.root_thread_id, m.agent, m.tool, tostring(equiv)))
`)

	root := s.store.NewThread()
	child := root + ".child"
	events, _ := s.HandleMessage("hi", child)
	seen := waitFor(t, events, "tool_result")

	var result string
	for i := range seen {
		if seen[i].Type == "tool_result" {
			result = seen[i].Result
			break
		}
	}
	waitClosed(t, events)

	for _, want := range []string{
		"thread=" + child,
		"root=" + root,
		"agent=first",
		"tool=showmeta",
		"equiv=true",
	} {
		if !strings.Contains(result, want) {
			t.Fatalf("tool result missing %q: %q", want, result)
		}
	}
}

// --- 12: luaRunner args passthrough -----------------------------------------

// TestLuaRunnerForwardsArgs is the regression for the include path: an
// ![[lua:...]] include receives thread_meta via the resolver, and
// luaRunner.Execute must forward args into the sandbox (it previously
// dropped them).
func TestLuaRunnerForwardsArgs(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "meta.lua")
	if err := os.WriteFile(script, []byte(`local string = require("string")
result(string.format("tokens=%d", thread_meta.prompt_tokens))`), 0644); err != nil {
		t.Fatal(err)
	}

	out, err := markdown.NewResolver(luaRunner{}).
		WithMeta(&markdown.ThreadMeta{PromptTokens: 4242, CompletionTokens: 7, TotalTokens: 4249}).
		Resolve("T=![[lua:meta.lua]]", dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if out != "T=tokens=4242" {
		t.Fatalf("include output = %q, want %q", out, "T=tokens=4242")
	}
}

// --- 13: System lifecycle ----------------------------------------------------

// TestSystemKVLifecycle: NewSystem → kv write → Close (idempotent) →
// NewSystem on the same storeDir sees the value; a concurrent second
// System on a held storeDir fails at startup with the in-use wrap.
func TestSystemKVLifecycle(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "agents"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents", "first.md"),
		[]byte("---\nname: first\nmodel: any\ntools: []\n---\nRoot agent.\n"), 0644); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(dir, "threads")

	s1, err := NewSystem(dir, storeDir, io.Discard)
	if err != nil {
		t.Fatalf("NewSystem: %v", err)
	}
	if err := s1.kv.Set("lifecycle", []byte("v1")); err != nil {
		t.Fatalf("kv.Set: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := s1.Close(); err != nil {
		t.Fatalf("second Close must be idempotent: %v", err)
	}

	s2, err := NewSystem(dir, storeDir, io.Discard)
	if err != nil {
		t.Fatalf("NewSystem after Close: %v", err)
	}
	defer s2.Close()
	got, err := s2.kv.Get("lifecycle")
	if err != nil || string(got) != "v1" {
		t.Fatalf("kv value not visible after reopen: %q, %v", got, err)
	}

	// A second System on the SAME storeDir while s2 holds it must fail at
	// startup — two Systems sharing a storeDir is an error by design.
	if other, err := NewSystem(dir, storeDir, io.Discard); err == nil {
		other.Close()
		t.Fatal("second concurrent System on the same storeDir must fail")
	} else if !strings.Contains(err.Error(), "already in use by another simplgent process") {
		t.Fatalf("startup error should name the in-use storeDir: %v", err)
	}
}

// --- 14: cross-thread shared root-scoped key --------------------------------

// TestKVCrossThreadSharedKey: root and child threads share a root-scoped
// key. Concurrent Update increments must not lose updates (race-clean), and
// a blob written under one goroutine is never observed torn by readers.
func TestKVCrossThreadSharedKey(t *testing.T) {
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("LLM must not be called in a direct kv test")
	}, nil)
	defer s.Close()

	root := s.store.NewThread()
	child := root + ".child"
	counterKey := "thread/" + root + "/counter" // root-scoped: both threads share it
	blobKey := "thread/" + root + "/blob"
	pattern := bytes.Repeat([]byte("Z"), 4096)

	var wg sync.WaitGroup
	for _, tid := range []string{root, child} {
		tid := tid
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 300; i++ {
				err := s.kv.Update(counterKey, func(old []byte, exists bool) ([]byte, error) {
					n := 0
					if exists {
						n, _ = strconv.Atoi(string(old))
					}
					return []byte(strconv.Itoa(n + 1)), nil
				})
				if err != nil {
					t.Errorf("%s Update: %v", tid, err)
					return
				}
			}
		}()
	}

	// Blob writer + readers: a read must see either the empty/absent state
	// or the complete pattern — never a torn value.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 300; i++ {
			if err := s.kv.Set(blobKey, pattern); err != nil {
				t.Errorf("blob Set: %v", err)
				return
			}
		}
	}()
	for r := 0; r < 2; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 300; i++ {
				v, err := s.kv.Get(blobKey)
				if err != nil && !errors.Is(err, kv.ErrNotFound) {
					t.Errorf("blob Get: %v", err)
					return
				}
				if v != nil && !bytes.Equal(v, pattern) {
					t.Errorf("torn read: len=%d", len(v))
					return
				}
			}
		}()
	}
	wg.Wait()

	got, err := s.kv.Get(counterKey)
	if err != nil {
		t.Fatalf("counter Get: %v", err)
	}
	if n, err := strconv.Atoi(string(got)); err != nil || n != 600 {
		t.Fatalf("counter = %q (err %v), want 600 (2 threads × 300)", got, err)
	}
}
