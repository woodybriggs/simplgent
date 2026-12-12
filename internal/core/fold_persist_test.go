package core

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"simplgent/internal/store"
)

// foldPushTarget is the seam between the fake LLM handler and the thread's
// EventLog: the handler injects notification/cross-thread work mid-turn,
// while the test goroutine sets the target before the turn starts. The
// mutex keeps the race detector happy across the HTTP handler goroutine
// and the test goroutine.
type foldPushTarget struct {
	mu  sync.Mutex
	sys *System
	tid string
}

func (p *foldPushTarget) set(sys *System, tid string) {
	p.mu.Lock()
	p.sys, p.tid = sys, tid
	p.mu.Unlock()
}

// push appends one notification and one cross-thread message to the
// thread's own exact-key EventLog — the same shape ThreadManager.notify
// and Send produce.
func (p *foldPushTarget) push() {
	p.mu.Lock()
	sys, tid := p.sys, p.tid
	p.mu.Unlock()
	if sys == nil {
		return
	}
	log := sys.logFor(tid)
	log.Append(Event{
		Kind: EventNotification,
		Notif: &Notification{
			ThreadID: "deadbeef-1234-5678-9abc-def012345678",
			Agent:    "worker",
			Message:  "finished the widget",
		},
	})
	log.Append(Event{
		Kind: EventCrossThread,
		From: "child-thread-x",
		Cross: &CrossMessage{
			From:    "child-thread-x",
			Type:    "done",
			Content: "built the widget",
		},
	})
}

// notifBlock is the exact text foldOwnLog builds for the notification above.
const notifBlock = "[Notification] Background task deadbeef (worker) stopped: finished the widget"

// crossBlock is the exact text foldOwnLog builds for the cross-thread
// "done" event above (shortID("child-thread-x") == "child-th").
const crossBlock = "[Task child-th] completed: built the widget"

// countStoreMessages returns how many stored messages contain substr.
func countStoreMessages(t *testing.T, s *System, tid, substr string) int {
	t.Helper()
	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatalf("loading store: %v", err)
	}
	n := 0
	for _, m := range hist {
		text, _, _ := store.PartsToLLM(m.Content)
		if strings.Contains(text, substr) {
			n++
		}
	}
	return n
}

// storeText concatenates every stored message's text in store order —
// for ordering assertions across message boundaries. The separator mirrors
// foldOwnLog's nl convention (string([]byte{10})).
func storeText(t *testing.T, s *System, tid string) string {
	t.Helper()
	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatalf("loading store: %v", err)
	}
	nl := string([]byte{10})
	var b strings.Builder
	for _, m := range hist {
		text, _, _ := store.PartsToLLM(m.Content)
		b.WriteString(text)
		b.WriteString(nl)
	}
	return b.String()
}

// TestFoldedNotificationsPersistAcrossHardCompaction is the F4.3/P1-7
// regression test: a notification and a cross-thread message drained by
// foldOwnLog must be durable in the store before hard compaction rewrites
// it from Load in the same iteration.
//
// Sequence:
//  1. 20 seeded messages so keepLast=10 has real work to do.
//  2. First model call (handler) injects the notification + cross-thread
//     events into the thread's EventLog while the turn is active, and
//     reports usage above hardCompactPct.
//  3. Next loop iteration: foldOwnLog drains and folds the events, then
//     hard compaction runs — fold and truncation in the same pass, the
//     exact seam F4.3 describes.
//
// Asserts: (1) the notification block is in the store after compaction,
// (2) the model-visible post-compaction prompt still contains it, (3) a
// fresh reload of the thread reproduces both blocks — and each appears
// exactly once (no double-persist).
func TestFoldedNotificationsPersistAcrossHardCompaction(t *testing.T) {
	var mu sync.Mutex
	var mainBodies []string
	summaryCalls := 0

	target := &foldPushTarget{}

	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "conversation summarizer") {
			mu.Lock()
			summaryCalls++
			mu.Unlock()
			sse(w, `{"choices":[{"delta":{"content":"EARLIER-WORK-SUMMARY"}}]}`)
			sse(w, "[DONE]")
			return
		}
		mu.Lock()
		mainBodies = append(mainBodies, string(body))
		n := len(mainBodies)
		mu.Unlock()
		if n == 1 {
			// Inject the events mid-turn: the fold that drains them runs in
			// the next iteration, immediately before hard compaction.
			target.push()
			// Usage already above hardCompactPct (115200 of the default
			// 128000 window): the next iteration must compact.
			sse(w, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"slow","arguments":"{}"}}]}}],"usage":{"prompt_tokens":120000,"completion_tokens":1,"total_tokens":120001}}`)
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}],"usage":{"prompt_tokens":500,"completion_tokens":1,"total_tokens":501}}`)
		}
		sse(w, "[DONE]")
	}

	release := make(chan struct{})
	close(release) // the "slow" tool returns immediately
	s := newCancelTestSystem(t, handler, release)
	tid := seedStoredThread(t, s, 20)
	target.set(s, tid)

	events, _ := s.HandleMessage("go", tid)
	waitFor(t, events, "done")
	waitClosed(t, events)

	mu.Lock()
	if summaryCalls != 1 {
		mu.Unlock()
		t.Fatalf("summarizer calls = %d, want 1 (hard compaction must run)", summaryCalls)
	}
	if len(mainBodies) != 2 {
		mu.Unlock()
		t.Fatalf("main model calls = %d, want 2", len(mainBodies))
	}
	firstPrompt := mainBodies[0]
	postCompaction := mainBodies[1]
	mu.Unlock()

	// The events are injected during the first request, so the first prompt
	// cannot contain them — guards that we test the mid-turn fold seam and
	// not events queued before the turn.
	if strings.Contains(firstPrompt, notifBlock) {
		t.Error("notification appeared in the first prompt; events were injected mid-turn and must fold later")
	}

	// Compaction actually truncated the store (ReplaceMessages ran).
	hist, err := s.store.Load(tid)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) == 0 {
		t.Fatal("store empty after turn")
	}
	firstText, _, _ := store.PartsToLLM(hist[0].Content)
	if !strings.Contains(firstText, store.CompactionPrefix) {
		t.Errorf("history not compacted; first message %q", truncate(firstText, 80))
	}

	// (1) The notification block is durable in the store after compaction.
	if n := countStoreMessages(t, s, tid, notifBlock); n != 1 {
		t.Errorf("store notification blocks = %d, want 1 (present after compaction, persisted exactly once)", n)
	}
	// The cross-thread block must be durable too.
	if n := countStoreMessages(t, s, tid, crossBlock); n != 1 {
		t.Errorf("store cross-thread blocks = %d, want 1 (present after compaction, persisted exactly once)", n)
	}

	// Store order matches fold order: notification before cross-thread.
	if storeOrder := storeText(t, s, tid); strings.Index(storeOrder, notifBlock) > strings.Index(storeOrder, crossBlock) {
		t.Error("store order: notification block must precede cross-thread block (fold sequence)")
	}

	// (2) The model-visible prompt after compaction still contains both
	// blocks — they survived the store rewrite into the rebuilt messages.
	if !strings.Contains(postCompaction, notifBlock) {
		t.Error("post-compaction prompt missing the notification block")
	}
	if !strings.Contains(postCompaction, crossBlock) {
		t.Error("post-compaction prompt missing the cross-thread block")
	}
	if strings.Index(postCompaction, notifBlock) > strings.Index(postCompaction, crossBlock) {
		t.Error("prompt order: notification block must precede cross-thread block (fold sequence)")
	}

	// (3) A fresh reload of the thread reproduces the notifications: a new
	// turn loads history from the store and must carry both blocks into
	// the prompt, still exactly once each.
	events2, _ := s.HandleMessage("check again", tid)
	waitFor(t, events2, "done")
	waitClosed(t, events2)

	mu.Lock()
	if len(mainBodies) != 3 {
		mu.Unlock()
		t.Fatalf("main model calls after reload turn = %d, want 3", len(mainBodies))
	}
	reloadPrompt := mainBodies[2]
	mu.Unlock()

	if !strings.Contains(reloadPrompt, notifBlock) {
		t.Error("reloaded thread lost the notification block")
	}
	if !strings.Contains(reloadPrompt, crossBlock) {
		t.Error("reloaded thread lost the cross-thread block")
	}
	if n := countStoreMessages(t, s, tid, notifBlock); n != 1 {
		t.Errorf("store notification blocks after reload turn = %d, want 1 (no double-persist)", n)
	}
	if n := countStoreMessages(t, s, tid, crossBlock); n != 1 {
		t.Errorf("store cross-thread blocks after reload turn = %d, want 1 (no double-persist)", n)
	}
}
