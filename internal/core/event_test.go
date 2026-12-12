package core

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// --- Event envelope / EventLog primitive ---

func TestEventLogFIFOAcrossKinds(t *testing.T) {
	l := NewEventLog("thread-a")
	l.Append(Event{Kind: EventUserMessage, Text: "first"})
	l.Append(Event{Kind: EventNotification, Notif: &Notification{ThreadID: "child", Agent: "a", Message: "done"}})
	l.Append(Event{Kind: EventCrossThread, Cross: &CrossMessage{From: "child", Type: "done", Content: "ok"}})
	l.Append(Event{Kind: EventUserMessage, Text: "second"})

	evs := l.Drain()
	wantKinds := []EventKind{EventUserMessage, EventNotification, EventCrossThread, EventUserMessage}
	wantTexts := []string{"first", "", "", "second"}
	if len(evs) != len(wantKinds) {
		t.Fatalf("drained %d events, want %d", len(evs), len(wantKinds))
	}
	for i, ev := range evs {
		if ev.Kind != wantKinds[i] {
			t.Errorf("event %d kind = %q, want %q", i, ev.Kind, wantKinds[i])
		}
		if ev.Seq != uint64(i) {
			t.Errorf("event %d Seq = %d, want %d (FIFO by Seq)", i, ev.Seq, i)
		}
		if ev.Time.IsZero() {
			t.Errorf("event %d Time not stamped at enqueue", i)
		}
		if ev.Text != wantTexts[i] {
			t.Errorf("event %d Text = %q, want %q", i, ev.Text, wantTexts[i])
		}
	}
	if evs[1].Notif == nil || evs[1].Notif.Message != "done" {
		t.Errorf("notification payload not preserved: %+v", evs[1].Notif)
	}
	if evs[2].Cross == nil || evs[2].Cross.Content != "ok" {
		t.Errorf("cross payload not preserved: %+v", evs[2].Cross)
	}
}

func TestEventLogDrainClears(t *testing.T) {
	l := NewEventLog("t")
	l.Append(Event{Kind: EventUserMessage, Text: "a"})
	l.Append(Event{Kind: EventUserMessage, Text: "b"})

	if got := l.Drain(); len(got) != 2 {
		t.Fatalf("first drain = %d events, want 2", len(got))
	}
	if got := l.Drain(); len(got) != 0 {
		t.Fatalf("second drain = %d events, want 0 (drain must clear)", len(got))
	}
	if p := l.Pending(); p != 0 {
		t.Fatalf("Pending() = %d after drain, want 0", p)
	}
}

func TestEventLogSeqMonotonicAcrossDrains(t *testing.T) {
	l := NewEventLog("t")
	l.Append(Event{Kind: EventUserMessage, Text: "a"})
	l.Append(Event{Kind: EventUserMessage, Text: "b"})
	first := l.Drain()
	if first[1].Seq != 1 {
		t.Fatalf("Seq of second event = %d, want 1", first[1].Seq)
	}
	l.Append(Event{Kind: EventUserMessage, Text: "c"})
	second := l.Drain()
	if len(second) != 1 || second[0].Seq <= first[1].Seq {
		t.Fatalf("Seq must keep increasing across drains, got %d after %d", second[0].Seq, first[1].Seq)
	}
}

func TestEventLogDrainByKind(t *testing.T) {
	l := NewEventLog("t")
	l.Append(Event{Kind: EventUserMessage, Text: "m1"})
	l.Append(Event{Kind: EventNotification, Notif: &Notification{Message: "n1"}})
	l.Append(Event{Kind: EventUserMessage, Text: "m2"})
	l.Append(Event{Kind: EventNotification, Notif: &Notification{Message: "n2"}})

	msgs := l.DrainByKind(EventUserMessage)
	if len(msgs) != 2 || msgs[0].Text != "m1" || msgs[1].Text != "m2" {
		t.Fatalf("DrainByKind(user) = %+v, want [m1 m2] in order", msgs)
	}
	if p := l.Pending(); p != 2 {
		t.Fatalf("Pending() = %d after kind drain, want 2 (other kinds kept)", p)
	}
	notifs := l.DrainByKind(EventNotification)
	if len(notifs) != 2 || notifs[0].Notif.Message != "n1" || notifs[1].Notif.Message != "n2" {
		t.Fatalf("DrainByKind(notification) = %+v, want [n1 n2]", notifs)
	}
	if got := l.DrainByKind(EventUserMessage); got != nil {
		t.Fatalf("DrainByKind on empty log = %+v, want nil", got)
	}
}

// TestEventLogLosslessUnderConcurrentProducers pins the lossless guarantee:
// concurrent producers appending while a consumer drains concurrently lose
// nothing, duplicates nothing, and every Drain observed by the consumer is
// atomic (run with -race).
func TestEventLogLosslessUnderConcurrentProducers(t *testing.T) {
	l := NewEventLog("t")
	const producers = 8
	const perProducer = 125
	const total = producers * perProducer

	var wg sync.WaitGroup
	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			for i := 0; i < perProducer; i++ {
				kind := EventUserMessage
				if i%3 == 1 {
					kind = EventNotification
				} else if i%3 == 2 {
					kind = EventCrossThread
				}
				l.Append(Event{Kind: kind, Text: fmt.Sprintf("p%d-%d", p, i)})
			}
		}(p)
	}

	// Concurrent drainer: repeatedly drains until every produced event has
	// been observed exactly once.
	var mu sync.Mutex
	got := make(map[string]bool)
	var drained int
	producersDone := make(chan struct{})
	drainedAll := make(chan struct{})
	go func() {
		defer close(drainedAll)
		deadline := time.Now().Add(10 * time.Second)
		for {
			for _, ev := range l.Drain() {
				mu.Lock()
				if got[ev.Text] {
					t.Errorf("duplicate event %q", ev.Text)
				}
				got[ev.Text] = true
				drained++
				mu.Unlock()
			}
			select {
			case <-producersDone:
				// Producers finished; one final drain closes the gap
				// between the loop's last Drain and the final Append.
				mu.Lock()
				remaining := total - drained
				mu.Unlock()
				if remaining == 0 {
					return
				}
				if time.Now().After(deadline) {
					t.Errorf("timed out: %d of %d events lost", remaining, total)
					return
				}
			default:
			}
			if time.Now().After(deadline) {
				t.Errorf("timed out waiting for %d events", total)
				return
			}
		}
	}()

	wg.Wait()
	close(producersDone)
	<-drainedAll

	mu.Lock()
	defer mu.Unlock()
	if len(got) != total {
		t.Fatalf("observed %d distinct events, want %d (events lost)", len(got), total)
	}
}

// TestEventLogWakeCoalescesAndNeverBlocks pins the wake contract: Appends
// never block even with no receiver, and N Appends collapse to exactly one
// pending token (a single receive), with a fresh token after each consume.
func TestEventLogWakeCoalescesAndNeverBlocks(t *testing.T) {
	l := NewEventLog("t")

	// No consumer attached — Appends must not block (cap-1 + default drop).
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 1000; i++ {
			l.Append(Event{Kind: EventUserMessage, Text: fmt.Sprintf("m%d", i)})
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Append blocked with no wake consumer")
	}

	// 1000 Appends → exactly one pending token.
	select {
	case <-l.Wake():
	default:
		t.Fatal("expected a pending wake token after Append")
	}
	select {
	case <-l.Wake():
		t.Fatal("wake must coalesce: 1000 Appends → 1 token")
	default:
	}

	// A consumed wake re-arms on the next Append.
	l.Append(Event{Kind: EventUserMessage, Text: "again"})
	select {
	case <-l.Wake():
	default:
		t.Fatal("expected a fresh wake token after a new Append")
	}
}

// --- Keyed registry (ThreadManager.logs wiring comes later) ---

func TestEventLogStoreLifecycle(t *testing.T) {
	s := NewEventLogStore()

	if s.Get("a") != nil {
		t.Fatal("Get on unknown key must return nil")
	}

	l1 := s.Register("a")
	if l1 == nil {
		t.Fatal("Register must return a log")
	}
	if l1.Key() != "a" {
		t.Fatalf("log key = %q, want %q", l1.Key(), "a")
	}
	if s.Get("a") != l1 {
		t.Fatal("Get must return the same log Register created")
	}
	if l2 := s.Register("a"); l2 != l1 {
		t.Fatal("Register must be get-or-create: same key → same log")
	}

	// Keys are independent: activity on one log is invisible to another.
	other := s.Register("b")
	if other == l1 {
		t.Fatal("different keys must get different logs")
	}
	l1.Append(Event{Kind: EventUserMessage, Text: "for a"})
	if p := other.Pending(); p != 0 {
		t.Fatalf("log b Pending() = %d, want 0 (keys independent)", p)
	}

	s.Unregister("a")
	if s.Get("a") != nil {
		t.Fatal("Get after Unregister must return nil")
	}
	if s.Get("b") != other {
		t.Fatal("Unregister must only remove the named key")
	}

	// Re-register after unregister creates a fresh log.
	if l3 := s.Register("a"); l3 == l1 {
		t.Fatal("Register after Unregister must create a fresh log")
	}
}
