package llm

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"testing"
	"time"
)

// watchdogTestServer serves handler over a fresh unix socket, closed on test
// cleanup. The path stays short: unix sockets cap at ~104 bytes on macOS.
func watchdogTestServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := dir + "/s.sock"
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
}

func chatStreamForTest(c *Client) (<-chan StreamChunk, error) {
	return c.ChatStream(context.Background(), "model", []Message{{Role: "user", Content: "hi"}}, nil, "", "")
}

// F2: no first byte within the idle window aborts the request instead of
// hanging the caller forever.
func TestChatStreamAbortsStalledFirstByte(t *testing.T) {
	sock := watchdogTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // never write headers
	})
	c := NewClient(sock)
	c.idleTimeout = 100 * time.Millisecond

	start := time.Now()
	if _, err := chatStreamForTest(c); err == nil {
		t.Fatal("want error when the first byte never arrives")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("first-byte deadline not enforced: took %v", elapsed)
	}
}

// F2: a stream that goes quiet after the first chunk is cut off by the
// watchdog; the channel closes with a truncation error (P0-5) instead of
func TestChatStreamWatchdogAbortsMidStreamStall(t *testing.T) {
	sock := watchdogTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		f := w.(http.Flusher)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"one"}}]}`)
		fmt.Fprintln(w)
		f.Flush()
		<-r.Context().Done() // stall forever after one chunk
	})
	c := NewClient(sock)
	c.idleTimeout = 100 * time.Millisecond

	ch, err := chatStreamForTest(c)
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	start := time.Now()
	var gotErr error
	n := 0
	for chunk := range ch {
		if chunk.Err != nil {
			gotErr = chunk.Err
		} else {
			n++
		}
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("stream not aborted by the watchdog: took %v", elapsed)
	}
	if n != 1 {
		t.Fatalf("got %d content chunks, want 1", n)
	}
	// P0-5: the watchdog cut the stream — that must surface as truncation,
	// not as a clean end the caller could mistake for a final answer.
	if !errors.Is(gotErr, ErrTruncatedStream) {
		t.Fatalf("err = %v, want ErrTruncatedStream", gotErr)
	}
}

// F2: the deadline resets on every chunk — a steady stream whose total
// duration exceeds the idle window still completes (a total cap would
// cut it off around the idle mark).
func TestChatStreamWatchdogResetsBetweenChunks(t *testing.T) {
	const chunks = 10
	sock := watchdogTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		f := w.(http.Flusher)
		for i := 0; i < chunks; i++ {
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"x"}}]}`)
			fmt.Fprintln(w)
			f.Flush()
			select {
			case <-time.After(50 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprintln(w, "data: [DONE]")
		fmt.Fprintln(w)
		f.Flush()
	})
	c := NewClient(sock)
	// Window (200ms) is longer than each gap (50ms) but far shorter than
	// the total stream (~500ms): only a per-chunk reset lets this finish.
	c.idleTimeout = 200 * time.Millisecond

	ch, err := chatStreamForTest(c)
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	n := 0
	for range ch {
		n++
	}
	if n != chunks {
		t.Fatalf("got %d chunks, want %d (stream cut early — idle window not resetting?)", n, chunks)
	}
}
