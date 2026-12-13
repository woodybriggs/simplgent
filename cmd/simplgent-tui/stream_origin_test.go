package main

import (
	"testing"

	"simplgent"
)

// TestStampOrigin pins the relay's origin contract: events the producers
// left unattributed (text/thinking/tool deltas) take the turn's thread ID,
// and events that already carry an origin (root-keyed updates, loop-stamped
// terminal events) keep it.
func TestStampOrigin(t *testing.T) {
	if got := stampOrigin(simplgent.StreamEvent{Type: "text", Content: "hi"}, "turn-a").ThreadID; got != "turn-a" {
		t.Errorf("empty origin = %q, want turn-a", got)
	}
	if got := stampOrigin(simplgent.StreamEvent{Type: "sidebar_update", ThreadID: "root-b"}, "turn-a").ThreadID; got != "root-b" {
		t.Errorf("existing origin = %q, want root-b preserved", got)
	}
}

// TestHandleEventDropsForeignStream: streaming text/thinking stamped for
// another thread must not render in the viewed thread's transcript — the
// mid-turn switch bug where a turn's stream appeared in every view. The
// same events stamped for the viewed thread render normally.
func TestHandleEventDropsForeignStream(t *testing.T) {
	m := &model{threadID: "viewed"}
	m.handleEvent(simplgent.StreamEvent{Type: "text", ThreadID: "other", Content: "leak"})
	m.handleEvent(simplgent.StreamEvent{Type: "thinking", ThreadID: "other", Content: "leak"})
	if len(m.messages) != 0 {
		t.Fatalf("foreign stream rendered %d message(s), want 0", len(m.messages))
	}
	m.handleEvent(simplgent.StreamEvent{Type: "text", ThreadID: "viewed", Content: "ok"})
	if len(m.messages) != 1 || m.messages[0].content != "ok" {
		t.Fatalf("viewed-thread stream not rendered: %+v", m.messages)
	}
}
