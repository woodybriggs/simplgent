package core

import (
	"context"
	"fmt"
	"log"
	"runtime"

	"simplgent/internal/store"
)

// forwardUntilDone relays a child thread's events until its stream closes.
// It returns false if ctx is canceled first. It is a method so the relay
// re-stamps key events through the root registry (RootOf).
func (s *System) forwardUntilDone(ctx context.Context, mt *ManagedThread, emit func(StreamEvent)) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case event, ok := <-mt.Events:
			if !ok {
				return true
			}
			if fwd, ok := s.forwardChildEvent(event); ok {
				emit(fwd)
			}
		}
	}
}

// executeCancelable runs a tool but stops waiting if ctx is canceled; ok is
// false in that case. Each run has its own sandbox, so an abandoned run
// finishes (or times out) on its own without touching later turns.
func executeCancelable(ctx context.Context, exec func(map[string]any) (string, error), args map[string]any) (result string, err error, ok bool) {
	type out struct {
		result string
		err    error
	}
	done := make(chan out, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				// Panic containment (F3/P0-4): a panicking tool becomes an
				// error result instead of killing the goroutine/process, so
				// the model sees the failure ("Error: panic: ...") and can
				// adapt. The stack goes to the log for postmortems.
				stack := make([]byte, 64<<10)
				stack = stack[:runtime.Stack(stack, false)]
				log.Printf("panic in tool execution: %v %s", r, stack)
				done <- out{err: fmt.Errorf("panic: %v", r)}
			}
		}()
		r, e := exec(args)
		done <- out{r, e}
	}()
	select {
	case o := <-done:
		return o.result, o.err, true
	case <-ctx.Done():
		return "", nil, false
	}
}

// canceledToolResult is recorded for a tool call cut short by a cancel.
const canceledToolResult = "Canceled by the user before this tool call finished."

// storeCanceledToolResult records the result of a tool call interrupted by a
// cancel, so the history stays well formed.
func (s *System) storeCanceledToolResult(threadID, toolCallID string, emit func(StreamEvent)) {
	emit(StreamEvent{Type: "tool_result", ToolCallID: toolCallID, Result: canceledToolResult})
	s.store.Append(threadID, store.StoredMessage{
		Role:    "tool",
		Content: store.PartsFromToolResult(toolCallID, canceledToolResult),
	})
}

// forwardChildEvent reports whether a child thread's event should be relayed
// to the parent's stream. Only tool activity is shown, as progress. The
// child's text is its answer to the parent: it comes back as the tool result,
// and the parent decides what to tell the user. Forwarding it as well made
// the user see the answer twice (child text, then the parent's summary).
// The child's done/error/agent_swap events would also end or relabel the
// parent's turn early; a child error reaches the parent in its tool result.
// plan_update and sidebar_update are relayed so a delegate's mutations
// refresh the owning root's sidebar; both are re-stamped onto the root
// thread below, since plans, sidebar sections, and titles are keyed by root
// (PLAN.md §5, phase-1 delta 3; plan 2445e040).
// It is a method so the re-stamp goes through RootOf, not the structural rule.
func (s *System) forwardChildEvent(event StreamEvent) (StreamEvent, bool) {
	switch event.Type {
	case "tool_call", "tool_result", "approval_request":
		return event, true
	case "plan_update", "sidebar_update", "thread_title_update":
		event.ThreadID = s.RootOf(event.ThreadID)
		return event, true
	}
	return event, false
}
