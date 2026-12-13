package core

import (
	"os"
	"testing"
	"time"

	"simplgent/internal/llm"
	"simplgent/internal/store"
	"simplgent/internal/tools"
)

// newTitleRefreshTestSystem returns a System wired to a live mock LLM so a
// regressed gate would actually persist a title (an absent socket would
// swallow the regression silently). autoTitle is set explicitly per test.
func newTitleRefreshTestSystem(t *testing.T, autoTitle bool) *System {
	t.Helper()
	sock := startLLMServer(t, "Post Compaction Title")
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &System{
		store:     st,
		tools:     tools.NewRegistry(),
		llm:       llm.NewClient(sock),
		logWriter: os.Stderr,
		autoTitle: autoTitle,
	}
}

// A compaction with a real summary must re-run title generation: the mock
// model's answer is persisted (source auto) and thread_title_update fires.
// This is the exact contract the four compactThread call sites depend on.
func TestMaybeRefreshTitleAfterCompactionFires(t *testing.T) {
	s := newTitleRefreshTestSystem(t, true)
	root := s.store.NewThread()

	events := make(chan StreamEvent, 4)
	s.maybeRefreshTitleAfterCompaction(root, "any", "Compacted summary seed", func(ev StreamEvent) { events <- ev })

	var ev StreamEvent
	select {
	case ev = <-events:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for thread_title_update")
	}
	if ev.Type != "thread_title_update" || ev.ThreadID != root || ev.Title != "Post Compaction Title" {
		t.Fatalf("unexpected event: %+v", ev)
	}
	if got, source := titleSource(t, s, root); got != "Post Compaction Title" || source != "auto" {
		t.Fatalf("store after emit: (%q, %q)", got, source)
	}
}

// Gate cases: autoTitle off, or a compaction skip path passing an empty
// seed — neither may start a generation. The mock LLM is live here, so a
// dropped gate would write a title within the sleep window and fail the
// assertion.
func TestMaybeRefreshTitleAfterCompactionGates(t *testing.T) {
	cases := []struct {
		name      string
		autoTitle bool
		seed      string
	}{
		{"autoTitle disabled", false, "Compacted summary seed"},
		{"empty seed (compaction skipped)", true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTitleRefreshTestSystem(t, tc.autoTitle)
			root := s.store.NewThread()

			emitted := 0
			s.maybeRefreshTitleAfterCompaction(root, "any", tc.seed, func(StreamEvent) { emitted++ })
			time.Sleep(50 * time.Millisecond)

			if emitted != 0 {
				t.Fatalf("gated call emitted %d events, want 0", emitted)
			}
			if got, source := titleSource(t, s, root); got != "" || source != "" {
				t.Fatalf("gated call wrote title: (%q, %q)", got, source)
			}
		})
	}
}

// The helper must not bypass maybeAutoTitle's guards: an explicit title is
// never overwritten by a post-compaction refresh.
func TestMaybeRefreshTitleAfterCompactionSparesExplicitTitle(t *testing.T) {
	s := newTitleRefreshTestSystem(t, true)
	root := s.store.NewThread()
	if err := s.SetThreadTitle(root, "Hands Off", "explicit"); err != nil {
		t.Fatal(err)
	}

	s.maybeRefreshTitleAfterCompaction(root, "any", "Compacted summary seed", func(StreamEvent) {})
	time.Sleep(50 * time.Millisecond)

	if got, source := titleSource(t, s, root); got != "Hands Off" || source != "explicit" {
		t.Fatalf("refresh overwrote explicit title: (%q, %q)", got, source)
	}
}

// compactThread's skip paths return an empty summary — the signal that
// tells every call site NOT to trigger a title refresh.
func TestCompactThreadSkipPathsReturnEmptySummary(t *testing.T) {
	s := newTitleRefreshTestSystem(t, true)
	root := s.store.NewThread()
	// A single message is below any keepLast, hitting the "already short
	// enough" skip before any summarizer call.
	if err := s.store.Append(root, store.StoredMessage{Role: "user", Content: store.PartsFromUser("hi")}); err != nil {
		t.Fatal(err)
	}

	_, summary, msgs, err := s.compactThread(t.Context(), root, "main", "any", 10, "")
	if err != nil {
		t.Fatalf("compactThread: %v", err)
	}
	if summary != "" {
		t.Fatalf("skip path returned summary %q, want empty", summary)
	}
	if len(msgs) == 0 {
		t.Fatal("skip path dropped history")
	}
}
