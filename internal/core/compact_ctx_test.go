package core

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"simplgent/internal/llm"
	"simplgent/internal/store"
)

// F11: compactThread must run on a cancellable context. The fake LLM
// endpoint accepts connections but never answers, so only a ctx threaded
// into ChatStream can make compaction return promptly — a regression to
// context.Background() hangs the goroutine and fails the test.
func TestCompactThreadHonorsCanceledContext(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	threadID := "compact-ctx-thread"
	for i := 0; i < 20; i++ {
		st.Append(threadID, store.StoredMessage{
			Role:    "user",
			Content: store.PartsFromUser("working on task step with some content to summarize here"),
		})
	}

	// Short path: unix sockets cap at ~104 bytes on macOS.
	dir, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := dir + "/hang.sock"
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	// Nothing ever accepts: the request is written into the backlog and no
	// response ever arrives, so an unthreaded context would block forever.

	s := &System{store: st, llm: llm.NewClient(sock), logWriter: os.Stderr}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	type out struct{ err error }
	done := make(chan out, 1)
	go func() {
		_, _, _, err := s.compactThread(ctx, threadID, "first", "any", 10, "")
		done <- out{err}
	}()
	select {
	case o := <-done:
		if o.err == nil || !strings.Contains(o.err.Error(), "context canceled") {
			t.Fatalf("want context-canceled error, got %v", o.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("compactThread did not honor the canceled context (context.Background() regression?)")
	}
}
