package core

import (
	"net/http"
	"testing"
)

// TestShortIDGuardsShortInputs pins the F13 guard: log lines slice IDs to 8
// characters, and short inputs (notably the root spawn's parentID "") must be
// returned whole instead of panicking on a slice past len.
func TestShortIDGuardsShortInputs(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"", ""},
		{"abc", "abc"},
		{"1234567", "1234567"},
		{"12345678", "12345678"},
		{"123456789", "12345678"},
		{"thread-0123456789abcdef", "thread-0"},
	}
	for _, c := range cases {
		if got := shortID(c.in); got != c.want {
			t.Errorf("shortID(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestNotifyShortThreadIDDoesNotPanic exercises the notify call site that
// used to slice threadID[:8] unguarded (F13): a child thread with an ID
// shorter than 8 characters must log and notify without panicking.
func TestNotifyShortThreadIDDoesNotPanic(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no model call expected", http.StatusInternalServerError)
	}
	s := newCancelTestSystem(t, handler, nil)

	s.threads.notify("parent-root", "ab", "coder", "done", "done")
}
