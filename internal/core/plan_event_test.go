package core

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
)

// TestPlanUpdateAfterSuccessfulPlanCall drives the loop end-to-end: the LLM
// calls the `plan` tool, the tool succeeds, and the loop emits a
// plan_update event carrying the whole-board snapshot keyed by the root
// thread (PLAN.md Step 2, phase-1 delta 1).
func TestPlanUpdateAfterSuccessfulPlanCall(t *testing.T) {
	var calls int32
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n%2 == 1 {
			sse(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"plan","arguments":"{\"action\":\"list\"}"}}]}}]}`)
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}, nil)

	root := s.store.NewThread()
	if _, err := s.execPlan(root, map[string]any{"action": "create", "title": "Test plan"}); err != nil {
		t.Fatalf("plan create: %v", err)
	}

	events, _ := s.HandleMessage("hi", root)
	seen := waitFor(t, events, "plan_update")

	var pu *StreamEvent
	for i := range seen {
		if seen[i].Type == "plan_update" {
			pu = &seen[i]
			break
		}
	}
	if pu == nil {
		t.Fatalf("plan_update not found in: %+v", seen)
	}
	if pu.ThreadID != root {
		t.Fatalf("plan_update ThreadID = %q, want root %q", pu.ThreadID, root)
	}
	var snap struct {
		Plan  *Plan  `json:"plan"`
		Tasks []Task `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(pu.Result), &snap); err != nil {
		t.Fatalf("snapshot not valid JSON: %v (%q)", err, pu.Result)
	}
	if snap.Plan == nil || snap.Plan.Title != "Test plan" {
		t.Fatalf("snapshot missing plan: %s", pu.Result)
	}

	waitClosed(t, events)
}

// TestPlanUpdateNotEmittedOnFailedTool ensures the hook only fires on a
// successful plan execution. Here the plan tool errors (unknown plan), so
// no plan_update may appear before done.
func TestPlanUpdateNotEmittedOnFailedTool(t *testing.T) {
	// Register a failing plan stub over the default one for this system.
	var calls int32
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n%2 == 1 {
			sse(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"plan","arguments":"{\"action\":\"show\"}"}}]}}]}`)
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}, nil)
	// Force failure: without a kv store the plan tool itself errors while
	// reading its board, so execErr != nil and plan_update must not fire
	// (emitPlanUpdate would only log its own snapshot failure).
	s.kv = nil

	root := s.store.NewThread()
	events, _ := s.HandleMessage("hi", root)
	for {
		ev, ok := <-events
		if !ok {
			return // stream closed with no plan_update — correct
		}
		if ev.Type == "plan_update" {
			t.Fatalf("unexpected plan_update on failing snapshot: %+v", ev)
		}
	}
}

// TestForwardChildEventRestampsPlanUpdate verifies child-thread plan_update
// events are re-stamped onto the root thread and other event types pass
// through (or are dropped) as before.
func TestForwardChildEventRestampsPlanUpdate(t *testing.T) {
	in := StreamEvent{Type: "plan_update", ThreadID: "root-abc.child-def", Result: `{"plan":null,"tasks":[]}`}
	out, ok := (&System{}).forwardChildEvent(in)
	if !ok {
		t.Fatal("plan_update should be forwarded")
	}
	if out.ThreadID != "root-abc" {
		t.Fatalf("ThreadID = %q, want %q", out.ThreadID, "root-abc")
	}
	if out.Result != in.Result || out.Type != "plan_update" {
		t.Fatalf("event mutated beyond ThreadID: %+v", out)
	}

	// Existing types unchanged.
	for _, typ := range []string{"tool_call", "tool_result", "approval_request"} {
		ev := StreamEvent{Type: typ, ThreadID: "root-abc.child-def", Result: "x"}
		fwd, ok := (&System{}).forwardChildEvent(ev)
		if !ok || fwd.ThreadID != "root-abc.child-def" {
			t.Fatalf("%s: ok=%v fwd=%+v (must pass through unstamped)", typ, ok, fwd)
		}
	}

	// Unknown types dropped.
	if _, ok := (&System{}).forwardChildEvent(StreamEvent{Type: "text", ThreadID: "root"}); ok {
		t.Fatal("text events must not be forwarded")
	}
}
