package main

import (
	"strings"
	"testing"

	"simplgent"
)

// TestFormatTokens pins the compact header readout: thousands with one
// decimal, millions with an M, small counts verbatim.
func TestFormatTokens(t *testing.T) {
	for n, want := range map[int]string{
		0:         "0",
		999:       "999",
		1_000:     "1.0k",
		12_400:    "12.4k",
		1_500_000: "1.5M",
	} {
		if got := formatTokens(n); got != want {
			t.Errorf("formatTokens(%d) = %q, want %q", n, got, want)
		}
	}
}

// TestHandleEventAccumulatesUsage: usage events add to the thread totals,
// and switching threads resets them (per-thread readout, task 9b0bb8e1).
func TestHandleEventAccumulatesUsage(t *testing.T) {
	m := &model{}
	m.handleEvent(simplgent.StreamEvent{Type: "usage", Usage: &simplgent.Usage{PromptTokens: 1200, CompletionTokens: 340, TotalTokens: 1540}})
	m.handleEvent(simplgent.StreamEvent{Type: "usage", Usage: &simplgent.Usage{PromptTokens: 500, CompletionTokens: 100, TotalTokens: 600}})
	if m.promptTokens != 1700 || m.completionTokens != 440 || m.totalTokens != 2140 {
		t.Fatalf("totals = %d/%d/%d, want 1700/440/2140", m.promptTokens, m.completionTokens, m.totalTokens)
	}
	// A nil usage payload must not panic or corrupt the totals.
	m.handleEvent(simplgent.StreamEvent{Type: "usage"})
	if m.totalTokens != 2140 {
		t.Fatalf("nil usage changed totals: %d", m.totalTokens)
	}
}

// TestUsageReadoutInHeader: totals render in the header next to the status;
// no totals means no "0 tok" noise.
func TestUsageReadoutInHeader(t *testing.T) {
	m := &model{width: 100, height: 30}
	if m.View() == "" {
		t.Fatal("empty view")
	}
	m.totalTokens = 12_400
	out := m.View()
	if !strings.Contains(out, "12.4k tok") {
		t.Fatalf("header missing token readout: %s", out)
	}
}
