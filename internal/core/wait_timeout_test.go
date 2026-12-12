package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// F14: WaitContext returns promptly with a clear error when ctx is done,
// without disturbing the thread.
func TestWaitContextTimesOut(t *testing.T) {
	mt := &ManagedThread{ID: "t1", done: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := mt.WaitContext(ctx)
	if err == nil || !strings.Contains(err.Error(), "waiting for thread t1") {
		t.Fatalf("err = %v, want waiting-for-thread error", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want wrapped DeadlineExceeded", err)
	}
	if res.Content != "" || time.Since(start) > time.Second {
		t.Fatalf("res=%+v elapsed=%v", res, time.Since(start))
	}
	// The thread is untouched: a later Wait still returns its result.
	mt.result = ThreadResult{Content: "ok"}
	close(mt.done)
	if r := mt.Wait(); r.Content != "ok" {
		t.Fatalf("Wait after completion = %+v", r)
	}
}

// WaitContext returns the result normally when the thread completes first.
func TestWaitContextReturnsResultWhenDone(t *testing.T) {
	mt := &ManagedThread{ID: "t2", done: make(chan struct{})}
	mt.result = ThreadResult{Content: "done"}
	close(mt.done)
	res, err := mt.WaitContext(context.Background())
	if err != nil || res.Content != "done" {
		t.Fatalf("res=%+v err=%v, want done/nil", res, err)
	}
}
