package core

import (
	"testing"
)

// Out-of-band emit safety (design F6/F14): generateTitle can finish after
// runTurn has already closed the events channel (15s generation window vs
// a turn that ends in seconds). The non-blocking send paths must not panic
// or block on a closed channel — a late thread_title_update is display-only
// and the TUI poll repairs the view anyway.
func TestEmitAfterTurnEndDoesNotPanic(t *testing.T) {
	events := make(chan StreamEvent, 1)
	close(events) // what runTurn's defer close(events) does
	s := &System{}

	sendEvent(events, StreamEvent{Type: "thread_title_update", ThreadID: "t1", Title: "Late title"})
	s.emitBounded(events, StreamEvent{Type: "thread_title_update", ThreadID: "t1", Title: "Late title"})
}
