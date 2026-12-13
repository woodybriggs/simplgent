package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"simplgent/internal/llm"
)

// newQuestionTestSystem builds a System wired for direct askAgent/replyTo/
// reconcile/fold tests: durable KV, thread manager, and an LLM handler that
// never gets called (these tests drive the seams directly, not full turns).
func newQuestionTestSystem(t *testing.T) *System {
	t.Helper()
	return newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"choices":[{"delta":{"content":"ok"}}]}`)
		sse(w, "[DONE]")
	}, nil)
}

// questionIDFrom extracts the q_ handle askAgent embeds in its success text
// ("Question ID: q_xxx. ..."). Question IDs never contain dots, so cutting
// at the first one is exact.
func questionIDFrom(t *testing.T, msg string) string {
	t.Helper()
	const marker = "Question ID: "
	i := strings.Index(msg, marker)
	if i < 0 {
		t.Fatalf("no question id marker in %q", msg)
	}
	id, _, _ := strings.Cut(msg[i+len(marker):], ".")
	if !strings.HasPrefix(id, "q_") {
		t.Fatalf("question id %q does not look minted", id)
	}
	return id
}

// TestAskAgentQueuesPendingQuestionForTarget pins the ask_agent happy path:
// the success text carries a minted handle, the record is durable under
// question:<id> with both endpoints, and a snapshot EventQuestion parks in
// the target's inbox with the in-process dedupe key already set (so
// reconcileQuestions cannot double-queue it this process).
func TestAskAgentQueuesPendingQuestionForTarget(t *testing.T) {
	s := newQuestionTestSystem(t)
	registerThread(s, "asker-root", "first", StatusRunning)
	registerThread(s, "target-root", "first", StatusRunning)

	msg, err := s.askAgent("asker-root", "target-root", "what is the airspeed of an unladen swallow?")
	if err != nil {
		t.Fatalf("askAgent: %v", err)
	}
	if !strings.HasPrefix(msg, "Question sent to thread "+shortID("target-root")+".") {
		t.Errorf("success text = %q, want prefix for target %s", msg, shortID("target-root"))
	}
	qID := questionIDFrom(t, msg)

	q, err := s.loadQuestion(qID)
	if err != nil {
		t.Fatalf("question not persisted: %v", err)
	}
	if q.From != "asker-root" || q.To != "target-root" || q.Text != "what is the airspeed of an unladen swallow?" {
		t.Errorf("record = %+v", q)
	}
	if q.Answer != "" {
		t.Errorf("fresh question already has answer %q", q.Answer)
	}
	if q.AskedAt.IsZero() {
		t.Error("AskedAt not set")
	}

	evs := s.logFor("target-root").Drain()
	if len(evs) != 1 || evs[0].Kind != EventQuestion {
		t.Fatalf("target inbox = %+v, want exactly one question event", evs)
	}
	if ev := evs[0].Question; ev.ID != qID || ev.From != "asker-root" || ev.Answer != "" {
		t.Errorf("queued snapshot = %+v", ev)
	}
	if _, ok := s.qSeen.Load(questionSeenPrefix + qID); !ok {
		t.Errorf("dedupe key %s%s not set after ask", questionSeenPrefix, qID)
	}
}

// TestAskAgentAndReplyToRejectSubThreadCallers pins the shared Phase 2 root
// gate: sub-threads talk to parents through forwardChildEvent, never peer
// questions, and the exact contract text is what the model must hear. The
// gate runs before any record is loaded, so reply_to fails even on an
// unknown id.
func TestAskAgentAndReplyToRejectSubThreadCallers(t *testing.T) {
	s := newQuestionTestSystem(t)
	const want = "sub-threads can only respond to parent threads"

	// Dotted sub-thread ID: rootThreadID(threadID) != threadID.
	if _, err := s.askAgent("root-alpha.child", "peer-root", "q?"); err == nil || err.Error() != want {
		t.Errorf("askAgent dotted sub-thread err = %v, want %q", err, want)
	}
	// Root-shaped ID on a registered thread with a parent: the ParentID
	// branch of the gate.
	s.threads.mu.Lock()
	s.threads.threads["child-root"] = &ManagedThread{ID: "child-root", Agent: "first", Status: StatusRunning, ParentID: "root-alpha"}
	s.threads.mu.Unlock()
	if _, err := s.askAgent("child-root", "peer-root", "q?"); err == nil || err.Error() != want {
		t.Errorf("askAgent ParentID sub-thread err = %v, want %q", err, want)
	}
	// reply_to shares the gate, checked before loadQuestion.
	if _, err := s.replyTo("root-alpha.child", "q_missing", "answer"); err == nil || err.Error() != want {
		t.Errorf("replyTo sub-thread err = %v, want %q", err, want)
	}
}

// TestAskAgentTargetAndSizeRejections pins every ask_agent rejection the
// dispatch seam surfaces to the model: self-target, sub-thread target,
// stopped target, unknown target, empty question, and the size cap — and
// that no rejection persists a record.
func TestAskAgentTargetAndSizeRejections(t *testing.T) {
	s := newQuestionTestSystem(t)
	registerThread(s, "ok-root", "first", StatusRunning)
	registerThread(s, "peer-root", "first", StatusRunning)
	registerThread(s, "stopped-root", "first", StatusStopped)
	s.threads.mu.Lock()
	s.threads.threads["sub-root"] = &ManagedThread{ID: "sub-root", Agent: "first", Status: StatusRunning, ParentID: "ok-root"}
	s.threads.mu.Unlock()

	cases := []struct {
		name     string
		caller   string
		target   string
		question string
		want     string
	}{
		{"self target", "ok-root", "ok-root", "q?", "cannot ask yourself"},
		{"sub-thread target", "ok-root", "sub-root", "q?", fmt.Sprintf("target thread %s is not a root thread", shortID("sub-root"))},
		{"stopped target", "ok-root", "stopped-root", "q?", fmt.Sprintf("target thread %s is not running", shortID("stopped-root"))},
		{"unknown target", "ok-root", "ghost-root", "q?", fmt.Sprintf("unknown target thread %s", shortID("ghost-root"))},
		{"empty question", "ok-root", "peer-root", "   ", "question is empty"},
		{"oversized question", "ok-root", "peer-root", strings.Repeat("x", maxQuestionChars+1),
			fmt.Sprintf("question exceeds %d characters (%d)", maxQuestionChars, maxQuestionChars+1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.askAgent(tc.caller, tc.target, tc.question)
			if err == nil {
				t.Fatalf("askAgent accepted %s", tc.name)
			}
			if err.Error() != tc.want {
				t.Errorf("err = %q, want %q", err, tc.want)
			}
		})
	}
	if n := len(s.listQuestions()); n != 0 {
		t.Errorf("rejections persisted %d questions, want 0", n)
	}
}

// TestReplyToDeliversAnswerToAsker pins the reply_to happy path: exact
// success text, the answer durable on the record, and the answer snapshot
// parked in the asking root's inbox.
func TestReplyToDeliversAnswerToAsker(t *testing.T) {
	s := newQuestionTestSystem(t)
	registerThread(s, "asker-root", "first", StatusRunning)
	registerThread(s, "target-root", "first", StatusRunning)

	msg, err := s.askAgent("asker-root", "target-root", "ping?")
	if err != nil {
		t.Fatalf("askAgent setup: %v", err)
	}
	qID := questionIDFrom(t, msg)

	out, err := s.replyTo("target-root", qID, "42")
	if err != nil {
		t.Fatalf("replyTo: %v", err)
	}
	want := fmt.Sprintf("Answer delivered for question %s to thread %s.", qID, shortID("asker-root"))
	if out != want {
		t.Errorf("replyTo text = %q, want %q", out, want)
	}

	q, err := s.loadQuestion(qID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if q.Answer != "42" || q.AnsweredBy != "target-root" || q.AnsweredAt.IsZero() {
		t.Errorf("record after reply = %+v", q)
	}

	evs := s.logFor("asker-root").Drain()
	if len(evs) != 1 || evs[0].Kind != EventQuestion {
		t.Fatalf("asker inbox = %+v, want exactly one answer event", evs)
	}
	if ev := evs[0].Question; ev.ID != qID || ev.Answer != "42" || ev.AnsweredBy != "target-root" {
		t.Errorf("queued answer snapshot = %+v", ev)
	}
	if _, ok := s.qSeen.Load(answerSeenPrefix + qID); !ok {
		t.Errorf("dedupe key %s%s not set after reply", answerSeenPrefix, qID)
	}
}

// TestReplyToRejections pins every reply_to rejection: only the addressee
// may answer, only once, only non-empty and within the size cap — each
// error text is part of the tool contract.
func TestReplyToRejections(t *testing.T) {
	s := newQuestionTestSystem(t)
	registerThread(s, "asker-root", "first", StatusRunning)
	registerThread(s, "target-root", "first", StatusRunning)
	registerThread(s, "stranger-root", "first", StatusRunning)

	ask := func(t *testing.T) string {
		t.Helper()
		msg, err := s.askAgent("asker-root", "target-root", "question?")
		if err != nil {
			t.Fatalf("askAgent setup: %v", err)
		}
		return questionIDFrom(t, msg)
	}

	t.Run("unknown id", func(t *testing.T) {
		_, err := s.replyTo("target-root", "q_missing", "answer")
		want := fmt.Sprintf("unknown question id %q", "q_missing")
		if err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	})

	t.Run("not addressed to replier", func(t *testing.T) {
		qID := ask(t)
		_, err := s.replyTo("stranger-root", qID, "answer")
		want := fmt.Sprintf("question %s was not addressed to this thread", qID)
		if err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	})

	t.Run("empty answer", func(t *testing.T) {
		qID := ask(t)
		if _, err := s.replyTo("target-root", qID, "   "); err == nil || err.Error() != "answer is empty" {
			t.Errorf("err = %v, want %q", err, "answer is empty")
		}
	})

	t.Run("oversized answer", func(t *testing.T) {
		qID := ask(t)
		_, err := s.replyTo("target-root", qID, strings.Repeat("a", maxQuestionChars+1))
		want := fmt.Sprintf("answer exceeds %d characters (%d)", maxQuestionChars, maxQuestionChars+1)
		if err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	})

	t.Run("answered only once", func(t *testing.T) {
		qID := ask(t)
		if _, err := s.replyTo("target-root", qID, "first"); err != nil {
			t.Fatalf("first reply: %v", err)
		}
		_, err := s.replyTo("target-root", qID, "second")
		want := fmt.Sprintf("question %s was already answered", qID)
		if err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	})

	// Only the one successful reply above may exist; rejected replies never
	// write an answer.
	qs := s.listQuestions()
	answered := 0
	for _, q := range qs {
		if q.Answer != "" {
			answered++
		}
	}
	if answered != 1 {
		t.Errorf("%d questions answered, want exactly 1", answered)
	}
}

// TestReplyToKeepsOrphanedAnswerWhenAskerGone pins the delivery-failure
// path: when the asking root is gone (stopped, no event log), the answer
// stays on the record flagged Orphaned instead of being dropped — the
// model still hears success-with-caveat, not an error.
func TestReplyToKeepsOrphanedAnswerWhenAskerGone(t *testing.T) {
	s := newQuestionTestSystem(t)
	registerThread(s, "asker-root", "first", StatusRunning)
	registerThread(s, "target-root", "first", StatusRunning)

	msg, err := s.askAgent("asker-root", "target-root", "are you there?")
	if err != nil {
		t.Fatalf("askAgent setup: %v", err)
	}
	qID := questionIDFrom(t, msg)

	// The asking root stops before the answer lands; it never registered an
	// event log, so Send fails with ErrThreadNotFound.
	s.threads.mu.Lock()
	s.threads.threads["asker-root"].Status = StatusStopped
	s.threads.mu.Unlock()

	out, err := s.replyTo("target-root", qID, "yes")
	if err != nil {
		t.Fatalf("replyTo with gone asker: %v", err)
	}
	if !strings.Contains(out, "no longer running") || !strings.Contains(out, "orphaned") {
		t.Errorf("replyTo text = %q, want orphaned-reply wording", out)
	}
	q, err := s.loadQuestion(qID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !q.Orphaned {
		t.Error("Orphaned flag not set")
	}
	if q.Answer != "yes" || q.AnsweredBy != "target-root" {
		t.Errorf("orphaned record = %+v, want answer kept on record", q)
	}
}

// TestReconcileQuestionsResurfacesLostTargetDelivery pins the restart
// recovery contract for the target side: a durable question with no
// in-memory delivery event re-queues exactly once, the qSeen key dedupes
// within the process, and the durable TargetFolded flag stops re-surfacing
// content the store already holds.
func TestReconcileQuestionsResurfacesLostTargetDelivery(t *testing.T) {
	s := newQuestionTestSystem(t)
	// Restart simulation: durable record only — no EventLog entry, no qSeen.
	q := &Question{ID: "q_lost", From: "asker-root", To: "target-root", Text: "lost question"}
	if err := s.saveQuestion(q); err != nil {
		t.Fatalf("saveQuestion: %v", err)
	}

	s.reconcileQuestions("target-root")
	evs := s.logFor("target-root").Drain()
	if len(evs) != 1 || evs[0].Kind != EventQuestion {
		t.Fatalf("after reconcile: %+v, want exactly one question event", evs)
	}
	if ev := evs[0].Question; ev.ID != "q_lost" || ev.From != "asker-root" || ev.Answer != "" {
		t.Errorf("re-queued snapshot = %+v", ev)
	}

	// In-process dedupe: reconcile must not re-queue what ask/reply already
	// appended (or what it just queued itself).
	s.reconcileQuestions("target-root")
	if evs := s.logFor("target-root").Drain(); len(evs) != 0 {
		t.Errorf("qSeen dedupe failed: re-queued %d events", len(evs))
	}

	// Another restart (deleting the in-process key simulates it): the
	// durable fold mark must stop re-surfacing rendered content.
	s.qSeen.Delete(questionSeenPrefix + "q_lost")
	s.markQuestionFolded("q_lost", true)
	s.reconcileQuestions("target-root")
	if evs := s.logFor("target-root").Drain(); len(evs) != 0 {
		t.Errorf("TargetFolded not honored: re-queued %d events", len(evs))
	}
}

// TestReconcileQuestionsResurfacesLostAnswerForAsker pins the asker side of
// restart recovery plus inbox isolation: an answered question re-queues only
// into the asking root's log (with From rewritten to the replier), never
// into the target's or a bystander's.
func TestReconcileQuestionsResurfacesLostAnswerForAsker(t *testing.T) {
	s := newQuestionTestSystem(t)
	q := &Question{
		ID: "q_done", From: "asker-root", To: "target-root", Text: "ping?",
		Answer: "42", AnsweredBy: "target-root",
	}
	if err := s.saveQuestion(q); err != nil {
		t.Fatalf("saveQuestion: %v", err)
	}

	s.reconcileQuestions("asker-root")
	evs := s.logFor("asker-root").Drain()
	if len(evs) != 1 || evs[0].Kind != EventQuestion {
		t.Fatalf("asker inbox = %+v, want exactly one answer event", evs)
	}
	if ev := evs[0].Question; ev.ID != "q_done" || ev.Answer != "42" {
		t.Errorf("re-queued answer = %+v", ev)
	}
	if evs[0].From != "target-root" {
		t.Errorf("answer event From = %q, want the replier %q", evs[0].From, "target-root")
	}

	// Inbox isolation: an answered record is nobody else's work — not the
	// target's (its unanswered branch is closed) nor a bystander's.
	s.reconcileQuestions("target-root")
	if evs := s.logFor("target-root").Drain(); len(evs) != 0 {
		t.Errorf("target inbox got %d events from an answered question", len(evs))
	}
	s.reconcileQuestions("bystander-root")
	if evs := s.logFor("bystander-root").Drain(); len(evs) != 0 {
		t.Errorf("bystander inbox got %d events", len(evs))
	}

	// qSeen dedupe, then restart + AskerFolded suppression.
	s.reconcileQuestions("asker-root")
	if evs := s.logFor("asker-root").Drain(); len(evs) != 0 {
		t.Errorf("qSeen dedupe failed: re-queued %d events", len(evs))
	}
	s.qSeen.Delete(answerSeenPrefix + "q_done")
	s.markQuestionFolded("q_done", false) // target=false → AskerFolded
	s.reconcileQuestions("asker-root")
	if evs := s.logFor("asker-root").Drain(); len(evs) != 0 {
		t.Errorf("AskerFolded not honored: re-queued %d events", len(evs))
	}
}

// TestFoldOwnLogRendersPendingQuestionDurable pins the fold rendering the
// target's model actually sees: the exact question block lands as one user
// message, is durable in the store before any truncation, the TargetFolded
// mark survives on the record, and a second fold renders nothing.
func TestFoldOwnLogRendersPendingQuestionDurable(t *testing.T) {
	s := newQuestionTestSystem(t)
	registerThread(s, "asker-root", "first", StatusRunning)
	registerThread(s, "target-root", "first", StatusRunning)

	msg, err := s.askAgent("asker-root", "target-root", "what is the answer?")
	if err != nil {
		t.Fatalf("askAgent: %v", err)
	}
	qID := questionIDFrom(t, msg)

	var msgs []llm.Message
	if !s.foldOwnLog("target-root", &msgs) {
		t.Fatal("foldOwnLog reported nothing to fold")
	}
	block := fmt.Sprintf("[Question from %s] %s (question id: %s — answer it with reply_to)",
		shortID("asker-root"), "what is the answer?", qID)
	if len(msgs) != 1 || msgs[0].Role != "user" || !strings.Contains(msgs[0].Content, block) {
		t.Fatalf("folded messages = %+v, want one user message containing %q", msgs, block)
	}
	if n := countStoreMessages(t, s, "target-root", block); n != 1 {
		t.Errorf("store holds the question block %d times, want 1 (durable before truncation)", n)
	}
	q, err := s.loadQuestion(qID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !q.TargetFolded {
		t.Error("TargetFolded not marked by the fold")
	}

	// The event is drained and the durable mark stops reconcile from
	// re-queueing: a second fold must add nothing.
	var again []llm.Message
	if s.foldOwnLog("target-root", &again) {
		t.Error("second fold re-folded the already-surfaced question")
	}
	if n := countStoreMessages(t, s, "target-root", block); n != 1 {
		t.Errorf("after second fold the block appears %d times, want 1", n)
	}
}

// TestFoldOwnLogRendersAnswerForAsker pins the answer rendering on the
// asking side: exact block text, durable once, AskerFolded marked, and no
// duplicate on a second fold.
func TestFoldOwnLogRendersAnswerForAsker(t *testing.T) {
	s := newQuestionTestSystem(t)
	registerThread(s, "asker-root", "first", StatusRunning)
	registerThread(s, "target-root", "first", StatusRunning)

	msg, err := s.askAgent("asker-root", "target-root", "ping?")
	if err != nil {
		t.Fatalf("askAgent: %v", err)
	}
	qID := questionIDFrom(t, msg)
	if _, err := s.replyTo("target-root", qID, "pong"); err != nil {
		t.Fatalf("replyTo: %v", err)
	}

	var msgs []llm.Message
	if !s.foldOwnLog("asker-root", &msgs) {
		t.Fatal("foldOwnLog reported nothing to fold")
	}
	block := fmt.Sprintf("[Answer to your question %s from %s] %s", qID, shortID("target-root"), "pong")
	if len(msgs) != 1 || msgs[0].Role != "user" || !strings.Contains(msgs[0].Content, block) {
		t.Fatalf("folded messages = %+v, want one user message containing %q", msgs, block)
	}
	if n := countStoreMessages(t, s, "asker-root", block); n != 1 {
		t.Errorf("store holds the answer block %d times, want 1", n)
	}
	q, err := s.loadQuestion(qID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !q.AskerFolded {
		t.Error("AskerFolded not marked by the fold")
	}

	var again []llm.Message
	if s.foldOwnLog("asker-root", &again) {
		t.Error("second fold re-folded the already-surfaced answer")
	}
	if n := countStoreMessages(t, s, "asker-root", block); n != 1 {
		t.Errorf("after second fold the block appears %d times, want 1", n)
	}
}

// TestAskAgentPerTurnBudgetRejectsSixthAsk pins the maxAsksPerTurn seam in
// runLoop's dispatch: five successful asks spend the turn's budget, the
// sixth is rejected before ask_agent runs — the rejection never persists a
// question and never spends budget itself.
func TestAskAgentPerTurnBudgetRejectsSixthAsk(t *testing.T) {
	const target = "peer-root"
	var calls int32
	s := newCancelTestSystem(t, func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n <= maxAsksPerTurn+1 {
			args, err := json.Marshal(map[string]string{"target": target, "question": fmt.Sprintf("question %d", n)})
			if err != nil {
				t.Errorf("marshal ask args: %v", err)
				return
			}
			sse(w, fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_%d","type":"function","function":{"name":"ask_agent","arguments":%q}}]}}]}`, n, args))
		} else {
			sse(w, `{"choices":[{"delta":{"content":"done"}}]}`)
		}
		sse(w, "[DONE]")
	}, nil)
	registerThread(s, target, "first", StatusRunning)

	caller := s.store.NewThread()
	events, _ := s.HandleMessageWithContext(context.Background(), "ask six questions", caller)
	seen := waitFor(t, events, "done")
	waitClosed(t, events)

	results := make(map[string]string)
	for _, ev := range seen {
		if ev.Type == "tool_result" {
			results[ev.ToolCallID] = ev.Result
		}
	}
	for i := 1; i <= maxAsksPerTurn; i++ {
		got := results[fmt.Sprintf("call_%d", i)]
		if !strings.Contains(got, "Question sent to thread") {
			t.Errorf("ask %d result = %q, want success text", i, got)
		}
	}
	want := fmt.Sprintf("ask_agent rejected: per-turn ask limit (%d) reached; finish the turn without asking more questions.", maxAsksPerTurn)
	if got := results["call_6"]; got != want {
		t.Errorf("ask 6 result = %q, want %q", got, want)
	}
	if n := len(s.listQuestions()); n != maxAsksPerTurn {
		t.Errorf("persisted %d questions, want %d (rejected ask must not persist)", n, maxAsksPerTurn)
	}
}
