package core

import (
	"fmt"
	"sync"
	"testing"
)

// P2-13: concurrent Senders to one thread must not lose events, must keep
// per-sender FIFO order, and the log's Seq must be monotonic overall.
func TestCrossThreadInterleavingNoLossOrdered(t *testing.T) {
	s := &System{}
	s.threads = NewThreadManager(s)
	const senders, perSender = 8, 50
	tid := "interleave"
	log := s.logFor(tid) // registered up front so the exact key is used

	var wg sync.WaitGroup
	for g := 0; g < senders; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			from := fmt.Sprintf("s%d", g)
			for i := 0; i < perSender; i++ {
				ev := Event{Kind: EventCrossThread, From: from,
					Cross: &CrossMessage{From: from, Type: "text", Content: fmt.Sprintf("%d", i)}}
				if err := s.threads.Send(tid, ev); err != nil {
					t.Errorf("send: %v", err)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	evs := log.Drain()
	if len(evs) != senders*perSender {
		t.Fatalf("drained %d events, want %d (loss)", len(evs), senders*perSender)
	}
	for i := 1; i < len(evs); i++ {
		if evs[i].Seq <= evs[i-1].Seq {
			t.Fatalf("Seq not monotonic at %d: %d <= %d", i, evs[i].Seq, evs[i-1].Seq)
		}
	}
	// Per-sender FIFO: sender g's k-th message must arrive before its (k+1)-th.
	next := make([]int, senders)
	for _, ev := range evs {
		var g, got int
		fmt.Sscanf(ev.From, "s%d", &g)
		fmt.Sscanf(ev.Cross.Content, "%d", &got)
		if got != next[g] {
			t.Fatalf("sender %s: message %d arrived after %d", ev.From, got, next[g])
		}
		next[g] = got + 1
	}
}
