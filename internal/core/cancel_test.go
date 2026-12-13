package core

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"simplgent/internal/llm"
	"simplgent/internal/tools"
)

// newCancelTestSystem builds a System whose LLM is served by handler and whose
// root agent may call a "slow" tool that blocks until release is closed.
func newCancelTestSystem(t *testing.T, handler http.HandlerFunc, release <-chan struct{}) *System {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "agents"), 0755)
	os.WriteFile(filepath.Join(dir, "agents", "first.md"),
		[]byte("---\nname: first\nmodel: any\ntools:\n  - slow\n---\nRoot agent.\n"), 0644)

	s, err := NewSystem(dir, filepath.Join(dir, "threads"), io.Discard)
	if err != nil {
		t.Fatalf("NewSystem: %v", err)
	}
	s.autoTitle = false // background title calls would desync the parity mock above

	// Short path: unix sockets cap at ~104 bytes on macOS, and t.TempDir()
	// paths (which embed the test name) can exceed that.
	short, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	sock := filepath.Join(short, "llm.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", handler)
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	s.llm = llm.NewClient(sock)

	s.tools.Register(&tools.Tool{
		Name: "slow",
		Execute: func(map[string]any) (string, error) {
			<-release
			return "finished", nil
		},
	})
	return s
}

func sse(w http.ResponseWriter, data string) {
	fmt.Fprintf(w, "data: %s\n\n", data)
	w.(http.Flusher).Flush()
}

// waitFor reads events until one of type typ arrives, then drains the rest.
func waitFor(t *testing.T, events <-chan StreamEvent, typ string) []StreamEvent {
	t.Helper()
	var seen []StreamEvent
	timeout := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatalf("stream closed before %q event; saw %+v", typ, seen)
			}
			seen = append(seen, ev)
			if ev.Type == typ {
				return seen
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %q event; saw %+v", typ, seen)
		}
	}
}

func waitClosed(t *testing.T, events <-chan StreamEvent) {
	t.Helper()
	timeout := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-events:
			if !ok {
				return
			}
		case <-timeout:
			t.Fatal("stream not closed after cancel")
		}
	}
}

func TestCancelDuringStreamKeepsPartialText(t *testing.T) {
	aborted := make(chan struct{})
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"choices":[{"delta":{"content":"Hel"}}]}`)
		<-r.Context().Done() // never finishes on its own
		close(aborted)
	}, nil)

	ctx, cancel := context.WithCancel(context.Background())
	events, tid := s.HandleMessageWithContext(ctx, "hi", "")
	waitFor(t, events, "text")
	cancel()
	waitFor(t, events, "canceled")
	waitClosed(t, events)

	select {
	case <-aborted:
	case <-time.After(3 * time.Second):
		t.Fatal("LLM request was not aborted")
	}

	hist, _ := s.store.Load(tid)
	last := hist[len(hist)-1]
	if last.Role != "assistant" || last.Content[0].Text != "Hel" {
		t.Fatalf("partial text not kept: %+v", hist)
	}
}

func TestCancelDuringToolRecordsResult(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"slow","arguments":"{}"}}]}}]}`)
		sse(w, "[DONE]")
	}, release)

	ctx, cancel := context.WithCancel(context.Background())
	events, tid := s.HandleMessageWithContext(ctx, "go", "")
	waitFor(t, events, "tool_call")
	cancel()
	seen := waitFor(t, events, "canceled")
	waitClosed(t, events)

	var gotResult bool
	for _, ev := range seen {
		if ev.Type == "tool_result" && ev.ToolCallID == "call_1" && ev.Result == canceledToolResult {
			gotResult = true
		}
	}
	if !gotResult {
		t.Fatalf("no canceled tool_result event: %+v", seen)
	}

	hist, _ := s.store.Load(tid)
	last := hist[len(hist)-1]
	if last.Role != "tool" || last.Content[0].ID != "call_1" || last.Content[0].Text != canceledToolResult {
		t.Fatalf("canceled tool result not stored: %+v", last)
	}
}
