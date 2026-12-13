package core

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"simplgent/internal/kv"
)

// Phase 2 — agent-to-agent questions: a root thread poses a question to
// another root thread with ask_agent; the target answers with reply_to and
// the answer travels back to the asker's inbox. Both directions are
// durable: the Question record lives in the KV store under question:<id>
// so a restart never loses a pending question or a recorded answer, while
// the per-thread EventLog carries the live wake/surface signal into the
// target's (or asker's) event stream.
//
// Two delivery guards keep the two planes consistent:
//   - qSeen (in-process, on System): the event askAgent/replyTo just
//     appended is already queued — reconcileQuestions must not queue it a
//     second time within this process.
//   - TargetFolded / AskerFolded (durable, on the record): the event was
//     rendered into that side's conversation — after a restart the
//     in-memory EventLog is gone but these flags stop a re-surface of
//     content the store already holds.
const (
	// maxQuestionChars caps ask_agent questions and reply_to answers —
	// the guardrail against dumping an entire context window into one ask.
	maxQuestionChars = 4000

	// maxAsksPerTurn bounds how many questions one turn may send: the
	// ask_agent analogue of maxSwaps. An agent that needs more can finish
	// the turn and ask again, so a single turn cannot spray every peer root.
	maxAsksPerTurn = 5
)

// questionKeyPrefix namespaces question records in the KV store.
const questionKeyPrefix = "question:"

// qSeen prefixes for the in-process delivery dedupe keys on System.qSeen.
const (
	questionSeenPrefix = "q:" // question queued for its target
	answerSeenPrefix   = "a:" // answer queued for its asker
)

// Question is one cross-root question and its answer. Serialized under
// question:<id>; every field round-trips through JSON so the record is the
// single durable source of truth (plain-text KV, inspectable with the
// rest of the store).
type Question struct {
	ID           string    `json:"id"`
	From         string    `json:"from"` // asking root thread ID
	To           string    `json:"to"`   // target root thread ID
	Text         string    `json:"text"` // the question itself
	AskedAt      time.Time `json:"asked_at"`
	Answer       string    `json:"answer,omitempty"`        // "" until replied
	AnsweredAt   time.Time `json:"answered_at,omitempty"`   // zero until replied
	AnsweredBy   string    `json:"answered_by,omitempty"`   // replier thread ID
	Orphaned     bool      `json:"orphaned,omitempty"`      // reply recorded, asker root gone
	TargetFolded bool      `json:"target_folded,omitempty"` // question folded into target's conversation
	AskerFolded  bool      `json:"asker_folded,omitempty"`  // answer folded into asker's conversation
}

// snapshot returns a copy safe to hand to an EventLog: the queued event
// must not observe later mutations (replyTo writing Answer onto the very
// record a pending snapshot of which the target has queued).
func (q Question) snapshot() *Question {
	c := q
	return &c
}

// newQuestionID mints the handle reply_to quotes back: "q_" plus
// crypto/rand.Text() (base32, no dots — rootThreadID-safe).
func newQuestionID() string {
	return "q_" + rand.Text()
}

// saveQuestion persists q under question:<id>.
func (s *System) saveQuestion(q *Question) error {
	if s.kv == nil {
		return errors.New("question store unavailable")
	}
	data, err := json.Marshal(q)
	if err != nil {
		return fmt.Errorf("encoding question: %w", err)
	}
	return s.kv.Set(questionKeyPrefix+q.ID, data)
}

// loadQuestion reads one record; a missing key surfaces as the model-facing
// "unknown question id" error, anything else wraps the store failure.
func (s *System) loadQuestion(id string) (*Question, error) {
	if s.kv == nil {
		return nil, errors.New("question store unavailable")
	}
	data, err := s.kv.Get(questionKeyPrefix + id)
	if errors.Is(err, kv.ErrNotFound) {
		return nil, fmt.Errorf("unknown question id %q", id)
	}
	if err != nil {
		return nil, fmt.Errorf("reading question store: %w", err)
	}
	var q Question
	if err := json.Unmarshal(data, &q); err != nil {
		return nil, fmt.Errorf("decoding question %q: %w", id, err)
	}
	return &q, nil
}

// listQuestions returns every persisted question (byte-lex by key). A
// store failure is logged and yields nothing — reconcile then simply
// relies on events already queued, never dropping delivered work.
func (s *System) listQuestions() []*Question {
	if s.kv == nil {
		return nil
	}
	keys, err := s.kv.List(questionKeyPrefix)
	if err != nil {
		s.logMsg("[QUESTION] list failed: %v", err)
		return nil
	}
	out := make([]*Question, 0, len(keys))
	for _, key := range keys {
		data, err := s.kv.Get(key)
		if err != nil {
			s.logMsg("[QUESTION] read %s failed: %v", key, err)
			continue
		}
		var q Question
		if err := json.Unmarshal(data, &q); err != nil {
			s.logMsg("[QUESTION] decode %s failed: %v", key, err)
			continue
		}
		out = append(out, &q)
	}
	return out
}

// markQuestionFolded durably records that one side has the event folded
// into its conversation. Atomic read-modify-write under the key's stripe:
// the target fold and the asker fold mark different flags on the same
// record concurrently, and a plain load-then-save would lose one.
func (s *System) markQuestionFolded(id string, target bool) {
	if s.kv == nil {
		return
	}
	err := s.kv.Update(questionKeyPrefix+id, func(old []byte, exists bool) ([]byte, error) {
		if !exists {
			return nil, kv.ErrNotFound // deleted underneath us: nothing to mark
		}
		var q Question
		if err := json.Unmarshal(old, &q); err != nil {
			return nil, err
		}
		if target {
			q.TargetFolded = true
		} else {
			q.AskerFolded = true
		}
		return json.Marshal(&q)
	})
	if err != nil {
		s.logMsg("[QUESTION] mark folded %s failed: %v", id, err)
	}
}

// requireRootThread is the Phase 2 root gate, shared by ask_agent and
// reply_to: sub-threads talk to their parent through the existing
// forwardChildEvent relay, never through peer questions. The exact error
// text is part of the tool contract.
func (s *System) requireRootThread(threadID string) error {
	if !s.IsRootThread(threadID) {
		return errors.New("sub-threads can only respond to parent threads")
	}
	if parent, ok := s.threads.ParentOf(threadID); ok && parent != "" {
		return errors.New("sub-threads can only respond to parent threads")
	}
	return nil
}

// askAgent implements the ask_agent tool: a root thread poses a question
// to another root thread. Every rejection returns a model-actionable error:
// the sub-thread root gate (exact contract text), self-target, a target
// that is unknown / stopped / not a root, and the size cap. On success the
// record is persisted first (so even a delivery race leaves durable work
// reconcileQuestions can re-surface), then a snapshot EventQuestion is
// appended to the target's event log — the pending question its next fold
// renders.
func (s *System) askAgent(callerID, target, question string) (string, error) {
	if err := s.requireRootThread(callerID); err != nil {
		return "", err
	}
	if target == callerID {
		return "", errors.New("cannot ask yourself")
	}
	mt, inThreads := s.threads.Get(target)
	parent, _ := s.threads.ParentOf(target)
	switch {
	case inThreads && parent != "":
		return "", fmt.Errorf("target thread %s is not a root thread", shortID(target))
	case inThreads && mt.Status == StatusStopped:
		return "", fmt.Errorf("target thread %s is not running", shortID(target))
	case !inThreads && s.eventLogs.Get(target) == nil:
		// Not a managed thread and never ran a turn: nothing can wake it.
		return "", fmt.Errorf("unknown target thread %s", shortID(target))
	}
	if strings.TrimSpace(question) == "" {
		return "", errors.New("question is empty")
	}
	if len(question) > maxQuestionChars {
		return "", fmt.Errorf("question exceeds %d characters (%d)", maxQuestionChars, len(question))
	}
	q := &Question{
		ID:      newQuestionID(),
		From:    s.RootOf(callerID),
		To:      target,
		Text:    question,
		AskedAt: time.Now(),
	}
	if err := s.saveQuestion(q); err != nil {
		return "", fmt.Errorf("persisting question: %w", err)
	}
	// Queue the delivery before Send: if Send races the target stopping,
	// the Delete below re-opens reconcile as the only remaining path.
	s.qSeen.Store(questionSeenPrefix+q.ID, struct{}{})
	ev := Event{Kind: EventQuestion, From: q.From, Question: q.snapshot()}
	if err := s.threads.Send(target, ev); err != nil {
		s.qSeen.Delete(questionSeenPrefix + q.ID)
		// The durable record stays pending — honest state for "asked, but
		// the target died before delivery" — while the model hears about
		// the race now instead of assuming the question landed.
		return "", fmt.Errorf("delivering question to %s: %w", shortID(target), err)
	}
	s.logMsg("[QUESTION] %s -> %s: %s (%s)", shortID(q.From), shortID(q.To), truncate(question, 120), q.ID)
	return fmt.Sprintf(
		"Question sent to thread %s. Question ID: %s. The target sees it as pending work and answers with reply_to; the answer will arrive back in your inbox.",
		shortID(target), q.ID), nil
}

// replyTo implements the reply_to tool: the addressee of a question
// records its answer. Only the thread the question was addressed to may
// answer, only once, and only within maxQuestionChars. The answer is
// persisted first, then delivered to the asking root's event log; when
// that root is gone (stopped / unregistered), the reply is kept on the
// record and flagged orphaned instead of being dropped.
func (s *System) replyTo(callerID, questionID, answer string) (string, error) {
	if err := s.requireRootThread(callerID); err != nil {
		return "", err
	}
	q, err := s.loadQuestion(questionID)
	if err != nil {
		return "", err
	}
	if q.To != callerID {
		return "", fmt.Errorf("question %s was not addressed to this thread", questionID)
	}
	if q.Answer != "" {
		return "", fmt.Errorf("question %s was already answered", questionID)
	}
	if strings.TrimSpace(answer) == "" {
		return "", errors.New("answer is empty")
	}
	if len(answer) > maxQuestionChars {
		return "", fmt.Errorf("answer exceeds %d characters (%d)", maxQuestionChars, len(answer))
	}
	q.Answer = answer
	q.AnsweredAt = time.Now()
	q.AnsweredBy = callerID
	if err := s.saveQuestion(q); err != nil {
		return "", fmt.Errorf("persisting answer: %w", err)
	}
	// Same queue-before-send ordering as askAgent.
	s.qSeen.Store(answerSeenPrefix+q.ID, struct{}{})
	ev := Event{Kind: EventQuestion, From: callerID, Question: q.snapshot()}
	if err := s.threads.Send(q.From, ev); err != nil {
		s.qSeen.Delete(answerSeenPrefix + q.ID)
		q.Orphaned = true
		if serr := s.saveQuestion(q); serr != nil {
			s.logMsg("[QUESTION] flag orphaned %s failed: %v", q.ID, serr)
		}
		s.logMsg("[QUESTION] answer for %s orphaned (asker %s gone): %v", q.ID, shortID(q.From), err)
		return fmt.Sprintf(
			"Answer recorded for question %s, but the asking root %s is no longer running — kept as an orphaned reply.",
			q.ID, shortID(q.From)), nil
	}
	s.logMsg("[QUESTION] %s answered %s -> %s", shortID(callerID), q.ID, shortID(q.From))
	return fmt.Sprintf("Answer delivered for question %s to thread %s.", q.ID, shortID(q.From)), nil
}

// reconcileQuestions re-surfaces durable questions whose delivery event
// did not survive (the EventLog is in-memory: a restart between ask and
// fold loses it). Called at the top of foldOwnLog so the same drain picks
// the re-queued events up. TargetFolded/AskerFolded stop re-surfacing
// content already folded into the store; qSeen stops double-queueing an
// event that askAgent/replyTo already appended in this process.
func (s *System) reconcileQuestions(threadID string) {
	for _, q := range s.listQuestions() {
		switch {
		case q.To == threadID && q.Answer == "" && !q.TargetFolded:
			if _, ok := s.qSeen.Load(questionSeenPrefix + q.ID); ok {
				continue
			}
			s.qSeen.Store(questionSeenPrefix+q.ID, struct{}{})
			s.logFor(threadID).Append(Event{Kind: EventQuestion, From: q.From, Question: q.snapshot()})
		case q.From == threadID && q.Answer != "" && !q.AskerFolded:
			if _, ok := s.qSeen.Load(answerSeenPrefix + q.ID); ok {
				continue
			}
			s.qSeen.Store(answerSeenPrefix+q.ID, struct{}{})
			s.logFor(threadID).Append(Event{Kind: EventQuestion, From: q.To, Question: q.snapshot()})
		}
	}
}
