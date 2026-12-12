package core

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"simplgent/internal/store"
)

// Multi-thread suite for the unified EventLog system
// (docs/main-loop-hardening.md §4, plan task 4151d4af): cross-thread
// delivery, wake re-dispatch after an error exit, no-loss under concurrent
// producers, join-on-drain single-flight, and notification keying.

// TestCrossThreadSendDeliversAndSignalsWake covers design §4.4 routing: a
// root thread Send delivers an event into the target thread's exact-key log
// with the payload intact, signals that log's wake channel, and leaves the
// sender's own log untouched.
func TestCrossThreadSendDeliversAndSignalsWake(t *testing.T) {
	s := &System{}
	s.threads = NewThreadManager(s)
	rootA, rootB := "root.thread-a", "root.thread-b"
	s.logFor(rootA)
	s.logFor(rootB)
	bLog := s.eventLogs.Get(rootB)

	if err := s.threads.Send(rootB, Event{
		Kind:  EventCrossThread,
		From:  rootA,
		Cross: &CrossMessage{From: rootA, Type: "text", Content: "ping"},
	}); err != nil {
		t.Fatalf("Send from root A to root B must succeed: %v", err)
	}

	evs := bLog.DrainByKind(EventCrossThread)
	if len(evs) != 1 {
		t.Fatalf("B's log drained %d cross-thread events, want 1", len(evs))
	}
	ev := evs[0]
	if ev.Kind != EventCrossThread {
		t.Errorf("event Kind = %q, want %q", ev.Kind, EventCrossThread)
	}
	if ev.From != rootA {
		t.Errorf("event From = %q, want %q (origin thread preserved)", ev.From, rootA)
	}
	if ev.Cross == nil || ev.Cross.Content != "ping" || ev.Cross.Type != "text" {
		t.Errorf("cross payload not preserved: %+v", ev.Cross)
	}
	if ev.Seq != 0 {
		t.Errorf("first event Seq = %d, want 0", ev.Seq)
	}
	if ev.Time.IsZero() {
		t.Error("event Time not stamped at enqueue")
	}

	// The delivery must signal B's wake channel so an idle loop/supervisor
	// parked on it re-enters without user input (design §4.5).
	select {
	case <-bLog.Wake():
	default:
		t.Fatal("Send to B must signal B's wake channel")
	}

	// A second Send continues B's per-log FIFO.
	if err := s.threads.Send(rootB, Event{
		Kind:  EventCrossThread,
		From:  rootA,
		Cross: &CrossMessage{From: rootA, Type: "done", Content: "bye"},
	}); err != nil {
		t.Fatalf("second Send must succeed: %v", err)
	}
	evs = bLog.Drain()
	if len(evs) != 1 || evs[0].Seq != 1 || evs[0].Cross.Content != "bye" {
		t.Fatalf("second event: got %+v, want Seq=1 'bye'", evs)
	}

	// The sender's log must not have been touched (exact-key routing).
	if p := s.eventLogs.Get(rootA).Pending(); p != 0 {
		t.Fatalf("sender A's log has %d pending events, want 0", p)
	}
}

// failingThenOKHandler fails the first call with 500 (ChatStream returns an
// error → runLoop error exit) and answers every later call normally.
func failingThenOKHandler(bodies *[]string, mu *sync.Mutex, failCalls int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		*bodies = append(*bodies, string(body))
		call := len(*bodies)
		mu.Unlock()
		if call <= failCalls {
			http.Error(w, "upstream exploded", http.StatusInternalServerError)
			return
		}
		sse(w, `{"choices":[{"delta":{"content":"recovered"}}]}`)
		sse(w, "[DONE]")
	}
}

// waitRootQuiet polls until the root reports no turn and no pending events.
func waitRootQuiet(t *testing.T, s *System, tid string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !s.ThreadBusy(tid) && !s.hasWakeableWork(tid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("root never went quiet: busy=%v pending=%d",
		s.ThreadBusy(tid), s.rootLog(tid).Pending())
}

// TestErrorExitReleasesSlotAndWakeRedispatchesQueuedWork pins the error-exit
// contract (design §4.5): a turn that dies on an LLM error releases the
// single-flight slot and closes the stream, and work queued afterwards is
// re-dispatched by the wake supervisor — without any user input (F5).
func TestErrorExitReleasesSlotAndWakeRedispatchesQueuedWork(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	s := newCancelTestSystem(t, failingThenOKHandler(&bodies, &mu, 1), nil)
	tid := s.store.NewThread()

	events, _ := s.HandleMessageWithContext(context.Background(), "first", tid)
	waitFor(t, events, "error")
	waitClosed(t, events) // close runs after FinishTurn ⇒ slot already released

	// Exit gate released: the error exit must not leave the slot held, and
	// a fresh HandleMessage must claim a NEW stream (not join a dead one).
	if s.ThreadBusy(tid) {
		t.Fatal("error exit must release the single-flight slot")
	}
	if s.hasWakeableWork(tid) {
		t.Fatal("nothing queued during the turn; root must be quiet")
	}
	events2, _ := s.HandleMessageWithContext(context.Background(), "probe", tid)
	if events2 == events {
		t.Fatal("post-error HandleMessage must claim a fresh stream, not join the closed one")
	}
	waitFor(t, events2, "done")
	waitClosed(t, events2)

	mu.Lock()
	callsAfterProbe := len(bodies)
	mu.Unlock()
	if callsAfterProbe != 2 {
		t.Fatalf("LLM calls = %d, want 2 (one failing, one probe turn)", callsAfterProbe)
	}

	// Queue work while the root is idle — no user message, no HandleMessage:
	// the wake supervisor must re-dispatch it on its own.
	s.QueueMessage(tid, "left behind")

	waitForCalls(t, &mu, &bodies, 3)
	mu.Lock()
	got := bodies[2]
	mu.Unlock()
	if !strings.Contains(got, "left behind") {
		t.Fatalf("supervisor continuation request missing queued message: %s", got)
	}
	waitRootQuiet(t, s, tid)
	assertNoEmptyUserMessage(t, s, tid)
}

// TestNoLossUnderConcurrentSendersAndDrainers is the losslessness regression
// for the shared log (design §4.3): many goroutines Send/Append to the same
// log while another drains — total sent must equal total drained, with no
// duplicates, no losses, and FIFO order by Seq (run with -race).
func TestNoLossUnderConcurrentSendersAndDrainers(t *testing.T) {
	s := &System{}
	s.threads = NewThreadManager(s)
	const key = "shared-root"
	s.logFor(key)
	log := s.eventLogs.Get(key)

	const senders = 4
	const appenders = 4
	const perProducer = 100
	total := (senders + appenders) * perProducer

	var wg sync.WaitGroup
	for i := 0; i < senders; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < perProducer; j++ {
				content := fmt.Sprintf("send-%d-%d", i, j)
				if err := s.threads.Send(key, Event{
					Kind:  EventCrossThread,
					From:  "root.other",
					Cross: &CrossMessage{From: "root.other", Type: "text", Content: content},
				}); err != nil {
					t.Errorf("Send failed: %v", err)
					return
				}
			}
		}(i)
	}
	for i := 0; i < appenders; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < perProducer; j++ {
				log.Append(Event{Kind: EventUserMessage, Text: fmt.Sprintf("append-%d-%d", i, j)})
			}
		}(i)
	}

	// Concurrent drainer: collects every event exactly once and checks that
	// each atomic drain is internally FIFO by Seq.
	var mu sync.Mutex
	seen := make(map[string]bool)
	var allSeqs []uint64
	var drained int
	var batchSeqErrs int
	producersDone := make(chan struct{})
	drainedAll := make(chan struct{})
	go func() {
		defer close(drainedAll)
		deadline := time.Now().Add(10 * time.Second)
		for {
			for _, ev := range log.Drain() {
				var id string
				switch ev.Kind {
				case EventUserMessage:
					id = ev.Text
				case EventCrossThread:
					if ev.Cross == nil {
						t.Errorf("cross event with nil payload: %+v", ev)
						continue
					}
					id = ev.Cross.Content
				default:
					t.Errorf("unexpected kind %q", ev.Kind)
					continue
				}
				mu.Lock()
				if seen[id] {
					t.Errorf("duplicate event %q", id)
				}
				seen[id] = true
				if len(allSeqs) > 0 && ev.Seq <= allSeqs[len(allSeqs)-1] {
					batchSeqErrs++
				}
				allSeqs = append(allSeqs, ev.Seq)
				drained++
				mu.Unlock()
			}
			select {
			case <-producersDone:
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
	if len(seen) != total {
		t.Fatalf("observed %d distinct events, want %d (events lost)", len(seen), total)
	}
	if drained != total {
		t.Fatalf("drained %d events, want %d", drained, total)
	}
	if batchSeqErrs > 0 {
		t.Fatalf("%d drains were not FIFO by Seq (Seq went backwards across/between drains)", batchSeqErrs)
	}
	// Seqs are assigned under the log lock: the drained set must be exactly
	// 0..total-1 — unique, gapless, globally ordered.
	sorted := make([]bool, total)
	for _, seq := range allSeqs {
		if seq >= uint64(total) {
			t.Fatalf("Seq %d out of range [0,%d)", seq, total)
		}
		if sorted[seq] {
			t.Fatalf("duplicate Seq %d", seq)
		}
		sorted[seq] = true
	}
	for i, ok := range sorted {
		if !ok {
			t.Fatalf("Seq %d never drained (gap in FIFO sequence)", i)
		}
	}
}

// TestJoinOnDrainFoldsQueuedMessageExactlyOnce is the join-on-drain
// regression (design §4.3/§4.5): a message queued while a turn is in flight
// is folded into the in-flight stream at the exit gate — not lost, not
// double-run. Single-flight holds (the second HandleMessage joins the same
// stream) and the queued text appears exactly once in the follow-up request
// and in the persisted history.
func TestJoinOnDrainFoldsQueuedMessageExactlyOnce(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	var bodies []string
	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		block := len(bodies) == 1 // first call blocks until released
		mu.Unlock()
		if block {
			<-release
		}
		sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`)
		sse(w, "[DONE]")
	}
	s := newCancelTestSystem(t, handler, nil)
	tid := s.store.NewThread()

	events1, _ := s.HandleMessageWithContext(context.Background(), "first", tid)
	waitForCalls(t, &mu, &bodies, 1) // first call in flight ⇒ slot held

	// Queue while in flight, and a second HandleMessage must join the same
	// stream — one consumer per root, one turn, no double-run.
	s.QueueMessage(tid, "queued-in-flight")
	events2, _ := s.HandleMessageWithContext(context.Background(), "second", tid)
	if events2 != events1 {
		t.Fatal("HandleMessage during an active turn must return the in-flight stream (single-flight)")
	}

	close(release)
	waitClosed(t, events1)

	mu.Lock()
	callCount := len(bodies)
	var followUp string
	if callCount >= 2 {
		followUp = bodies[1]
	}
	mu.Unlock()
	if callCount != 2 {
		t.Fatalf("LLM calls = %d, want exactly 2 (exit gate folds once; no double-run)", callCount)
	}
	if c := strings.Count(followUp, "queued-in-flight"); c != 1 {
		t.Fatalf("queued text appears %d times in follow-up request, want exactly 1: %s", c, followUp)
	}
	if c := strings.Count(followUp, "second"); c != 1 {
		t.Fatalf("joined message appears %d times in follow-up request, want exactly 1: %s", c, followUp)
	}

	// Slot released and log drained after the gate folded the work.
	if s.ThreadBusy(tid) {
		t.Fatal("stream closed ⇒ the single-flight slot must be released")
	}
	if s.hasWakeableWork(tid) {
		t.Fatal("exit gate must leave no pending events behind")
	}

	// Persisted history: each message exactly once, in FIFO order.
	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	var userJoins []string
	for _, m := range hist {
		if m.Role == "user" && len(m.Content) > 0 {
			userJoins = append(userJoins, m.Content[0].Text)
		}
	}
	if len(userJoins) != 2 {
		t.Fatalf("persisted user messages = %d (%+v), want 2 (first, joined fold)", len(userJoins), userJoins)
	}
	if userJoins[0] != "first" {
		t.Fatalf("first user message = %q, want %q", userJoins[0], "first")
	}
	joined := userJoins[1]
	if c := strings.Count(joined, "queued-in-flight"); c != 1 {
		t.Fatalf("persisted joined message holds 'queued-in-flight' %d times, want 1: %q", c, joined)
	}
	if c := strings.Count(joined, "second"); c != 1 {
		t.Fatalf("persisted joined message holds 'second' %d times, want 1: %q", c, joined)
	}
}

// TestChildLoopDoesNotDrainParentNotifications is the F4.2 regression:
// notifications are appended to the PARENT's root-keyed log (notify path
// normalizes with rootThreadID), so a child loop draining its own exact-key
// log can never swallow them — the child's notification drain stays empty
// while the parent's returns the notification.
func TestChildLoopDoesNotDrainParentNotifications(t *testing.T) {
	release := make(chan struct{})
	sockPath := startGatedLLMServer(t, release, "Done!")
	s := newTestSystem(t, sockPath, "explorer", "You are an explorer.")
	var releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(closeRelease) // unblock the gated handler even on early t.Fatal

	parentID := s.store.NewThread()
	s.logFor(parentID) // HandleMessage-style root registration
	childID := store.ChildThreadID(parentID)

	mt := s.threads.SpawnChild("Do something", "explorer", childID, parentID, true)

	// A notification for the parent lands while the child's loop is live
	// (blocked in its first LLM call — pre-fix, the child's loop drained
	// the global notification channel and stole it).
	s.threads.notify(parentID, childID, "explorer", "done", "task finished")

	// While the child loop runs, its own log must never contain the
	// notification — repeatedly observed, not a one-shot check.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := s.threads.DrainNotifications(childID); len(got) != 0 {
			t.Fatalf("child log stole the parent's notification: %+v", got)
		}
		if log := s.eventLogs.Get(childID); log != nil && log.Pending() > 0 {
			t.Fatalf("child log has %d pending events; it must never hold root-keyed work", log.Pending())
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The parent's drain returns the notification with its payload intact,
	// and clears (drain-all-and-clear).
	var notifs []Notification
	deadline = time.Now().Add(3 * time.Second)
	for {
		notifs = s.threads.DrainNotifications(parentID)
		if len(notifs) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("parent never received the notification")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(notifs) != 1 {
		t.Fatalf("parent drain returned %d notifications, want 1", len(notifs))
	}
	n := notifs[0]
	if n.ThreadID != childID {
		t.Errorf("notification ThreadID = %q, want %q", n.ThreadID, childID)
	}
	if n.Agent != "explorer" {
		t.Errorf("notification Agent = %q, want %q", n.Agent, "explorer")
	}
	if n.Message != "task finished" {
		t.Errorf("notification Message = %q, want %q", n.Message, "task finished")
	}
	if got := s.threads.DrainNotifications(parentID); len(got) != 0 {
		t.Fatalf("parent drain must clear, got %+v", got)
	}

	// Let the child finish; its drain must still be empty afterwards
	// (unregister-on-close; a fresh register would be empty anyway).
	closeRelease()
	select {
	case <-mt.done:
	case <-time.After(10 * time.Second):
		t.Fatal("child did not finish")
	}
	if got := s.threads.DrainNotifications(childID); len(got) != 0 {
		t.Fatalf("child log holds notifications after close: %+v", got)
	}
}
