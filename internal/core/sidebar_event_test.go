package core

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"

	"simplgent/internal/tools"
)

// TestSidebarUpdateAfterDirtyToolCall drives the loop end-to-end: a dispatched
// tool call writes its sidebar section through the stamped setter (the same
// path luasbox's require("sidebar") takes), and the loop emits a
// sidebar_update event carrying the whole snapshot keyed by the root thread
// (plan 2445e040).
func TestSidebarUpdateAfterDirtyToolCall(t *testing.T) {
	var calls int32
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n%2 == 1 {
			sse(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"render","arguments":"{}"}}]}}]}`)
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}, nil)

	// Stand-in for a Lua tool calling sidebar.set: same setter, same
	// thread_meta scoping, no Lua needed to prove the dispatch wiring.
	s.tools.Register(&tools.Tool{
		Name: "render",
		Execute: func(args map[string]any) (string, error) {
			meta, _ := args["thread_meta"].(map[string]any)
			tid, _ := meta["thread_id"].(string)
			if err := s.SetSidebarSection(tid, "render", "## hello sidebar"); err != nil {
				return "", err
			}
			return "rendered", nil
		},
	})

	root := s.store.NewThread()
	events, _ := s.HandleMessage("hi", root)
	seen := waitFor(t, events, "sidebar_update")

	var su *StreamEvent
	for i := range seen {
		if seen[i].Type == "sidebar_update" {
			su = &seen[i]
			break
		}
	}
	if su == nil {
		t.Fatalf("sidebar_update not found in: %+v", seen)
	}
	if su.ThreadID != root {
		t.Fatalf("sidebar_update ThreadID = %q, want root %q", su.ThreadID, root)
	}
	var snap struct {
		Sections []struct {
			Tool     string `json:"tool"`
			Markdown string `json:"markdown"`
		} `json:"sections"`
	}
	if err := json.Unmarshal([]byte(su.Result), &snap); err != nil {
		t.Fatalf("snapshot not valid JSON: %v (%q)", err, su.Result)
	}
	if len(snap.Sections) != 1 || snap.Sections[0].Tool != "render" ||
		snap.Sections[0].Markdown != "## hello sidebar" {
		t.Fatalf("snapshot missing render section: %s", su.Result)
	}

	waitClosed(t, events)
}

// TestSidebarUpdateNotEmittedWhenClean ensures the dirty flag is the gate: a
// tool call that never touches the sidebar must not produce sidebar_update
// before done.
func TestSidebarUpdateNotEmittedWhenClean(t *testing.T) {
	var calls int32
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n%2 == 1 {
			sse(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"noop","arguments":"{}"}}]}}]}`)
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}, nil)

	s.tools.Register(&tools.Tool{
		Name:    "noop",
		Execute: func(map[string]any) (string, error) { return "ok", nil },
	})

	root := s.store.NewThread()
	events, _ := s.HandleMessage("hi", root)
	for {
		ev, ok := <-events
		if !ok {
			return // stream closed with no sidebar_update — correct
		}
		if ev.Type == "sidebar_update" {
			t.Fatalf("unexpected sidebar_update for a clean tool call: %+v", ev)
		}
	}
}

// TestForwardChildEventRestampsSidebarUpdate verifies child-thread
// sidebar_update events are re-stamped onto the root thread (sidebar
// sections are root-keyed) and pass through otherwise unchanged.
func TestForwardChildEventRestampsSidebarUpdate(t *testing.T) {
	in := StreamEvent{Type: "sidebar_update", ThreadID: "root-abc.child-def", Result: `{"sections":[],"delegates":[]}`}
	out, ok := (&System{}).forwardChildEvent(in)
	if !ok {
		t.Fatal("sidebar_update should be forwarded")
	}
	if out.ThreadID != "root-abc" {
		t.Fatalf("ThreadID = %q, want %q", out.ThreadID, "root-abc")
	}
	if out.Result != in.Result || out.Type != "sidebar_update" {
		t.Fatalf("event mutated beyond ThreadID: %+v", out)
	}
}
