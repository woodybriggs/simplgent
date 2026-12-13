package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"simplgent/internal/llm"
	"simplgent/internal/store"
	"simplgent/internal/tools"
)

// newTitleTestSystem returns a System with a real store, a fresh tool
// registry (no title tool registered yet), and an LLM client pointed at a
// socket that does not exist — any ChatStream attempt fails fast, so the
// failure paths stay silent and leave no sidecar.
func newTitleTestSystem(t *testing.T) *System {
	t.Helper()
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &System{
		store:     st,
		tools:     tools.NewRegistry(),
		llm:       llm.NewClient(filepath.Join(t.TempDir(), "absent.sock")),
		logWriter: os.Stderr,
		autoTitle: true,
	}
}

// titleSource reads the stored (title, source) of root through the store.
func titleSource(t *testing.T, s *System, root string) (string, string) {
	t.Helper()
	return s.store.ThreadTitle(root)
}

func TestSetThreadTitleWrapperTrims(t *testing.T) {
	s := newTitleTestSystem(t)
	root := s.store.NewThread()
	if err := s.SetThreadTitle(root, "  Spaced   Title  ", "explicit"); err != nil {
		t.Fatalf("SetThreadTitle: %v", err)
	}
	got, source := titleSource(t, s, root)
	if got != "Spaced Title" || source != "explicit" {
		t.Fatalf("got (%q, %q), want (Spaced Title, explicit)", got, source)
	}
}

func TestThreadTitlesDelegatesToStore(t *testing.T) {
	s := newTitleTestSystem(t)
	root := s.store.NewThread()
	if err := s.SetThreadTitle(root, "Cache Me", "auto"); err != nil {
		t.Fatalf("SetThreadTitle: %v", err)
	}
	titles := s.ThreadTitles()
	if titles[root] != "Cache Me" {
		t.Fatalf("ThreadTitles()[root] = %q, want Cache Me", titles[root])
	}
}

// The tool must fail loudly when invoked without the dispatch-injected
// thread context — no silent no-op, no title written anywhere.
func TestTitleToolNoThreadMetaFails(t *testing.T) {
	s := newTitleTestSystem(t)
	s.registerTitleTool()
	tool, ok := s.tools.Get("update_thread_title")
	if !ok {
		t.Fatal("update_thread_title not registered")
	}
	_, err := tool.Execute(map[string]any{"title": "Orphan Rename"})
	if err == nil || !strings.Contains(err.Error(), "no calling thread context") {
		t.Fatalf("want no-thread-context error, got %v", err)
	}
	// No root can have been touched: the store cache stays empty.
	if titles := s.ThreadTitles(); len(titles) != 0 {
		t.Fatalf("tool wrote titles without context: %v", titles)
	}
}

// With thread_meta injected (as the dispatch loop does at loop.go), the
// tool persists an explicit title on the root.
func TestTitleToolSetsExplicitTitle(t *testing.T) {
	s := newTitleTestSystem(t)
	s.registerTitleTool()
	tool, ok := s.tools.Get("update_thread_title")
	if !ok {
		t.Fatal("update_thread_title not registered")
	}
	root := s.store.NewThread()

	out, err := tool.Execute(map[string]any{
		"title": "Renamed By Agent",
		// The dispatch injects the already-resolved root (loop.go: RootOf).
		"thread_meta": map[string]any{"root_thread_id": root},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(out, "Renamed By Agent") {
		t.Fatalf("result %q does not confirm the title", out)
	}
	got, source := titleSource(t, s, root)
	if got != "Renamed By Agent" || source != "explicit" {
		t.Fatalf("got (%q, %q), want (Renamed By Agent, explicit)", got, source)
	}
}

// Auto generation must never touch a thread whose stored title is explicit,
// and a child thread's turn must never retitle its root: both gates return
// before any goroutine starts (a nil llm client here would panic inside
// generateTitle if a gate regressed — the test would crash, not pass).
func TestMaybeAutoTitleGating(t *testing.T) {
	s := newTitleTestSystem(t)
	root := s.store.NewThread()
	child := store.ChildThreadID(root)

	// Explicit title: auto generation is refused.
	if err := s.SetThreadTitle(root, "Hands Off", "explicit"); err != nil {
		t.Fatal(err)
	}
	s.maybeAutoTitle(root, "any", "seed", func(StreamEvent) {})
	s.maybeAutoTitle(child, "any", "seed", func(StreamEvent) {})
	time.Sleep(50 * time.Millisecond)
	if got, source := titleSource(t, s, root); got != "Hands Off" || source != "explicit" {
		t.Fatalf("auto overwrote explicit: (%q, %q)", got, source)
	}

	// No stored title + child thread: gated (no goroutine, no panic).
	// Fresh root so the explicit title above cannot mask the assertion.
	root2 := s.store.NewThread()
	child2 := store.ChildThreadID(root2)
	s.maybeAutoTitle(child2, "any", "seed", func(StreamEvent) {})
	time.Sleep(50 * time.Millisecond)
	if got, source := titleSource(t, s, root2); got != "" || source != "" {
		t.Fatalf("child turn titled the root: (%q, %q)", got, source)
	}
}

// An absent title triggers generation: the mock model's answer is
// persisted (source auto) before the thread_title_update event fires, and
// the event carries the root ID plus the stored title. Also exercises the
// lazy titleInFlight map init (bare System literal).
func TestMaybeAutoTitleGeneratesAndEmits(t *testing.T) {
	sock := startLLMServer(t, "Fix Sidebar Poll Race")
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &System{
		store:     st,
		tools:     tools.NewRegistry(),
		llm:       llm.NewClient(sock),
		logWriter: os.Stderr,
	}
	root := s.store.NewThread()

	events := make(chan StreamEvent, 4)
	s.maybeAutoTitle(root, "any", "please title this conversation", func(ev StreamEvent) { events <- ev })

	var ev StreamEvent
	select {
	case ev = <-events:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for thread_title_update")
	}
	if ev.Type != "thread_title_update" || ev.ThreadID != root || ev.Title != "Fix Sidebar Poll Race" {
		t.Fatalf("unexpected event: %+v", ev)
	}
	// Persist-before-emit: by the time the event is seen, the store has it.
	if got, source := titleSource(t, s, root); got != "Fix Sidebar Poll Race" || source != "auto" {
		t.Fatalf("store after emit: (%q, %q)", got, source)
	}
	// Single-flight map cleaned up after the run.
	s.titleMu.Lock()
	_, inflight := s.titleInFlight[root]
	s.titleMu.Unlock()
	if inflight {
		t.Fatal("title still marked in flight after completion")
	}
}

// Single-flight: while a generation is marked in flight, a second call
// returns immediately — no second LLM request, no emit, no store write.
func TestGenerateTitleSingleFlight(t *testing.T) {
	s := newTitleTestSystem(t)
	root := s.store.NewThread()
	s.titleMu.Lock()
	s.titleInFlight = map[string]bool{root: true}
	s.titleMu.Unlock()

	emitted := 0
	s.generateTitle(root, "any", "seed", func(StreamEvent) { emitted++ })
	if emitted != 0 {
		t.Fatalf("in-flight generation emitted %d events, want 0", emitted)
	}
	if got, source := titleSource(t, s, root); got != "" || source != "" {
		t.Fatalf("in-flight generation wrote title: (%q, %q)", got, source)
	}
}

// Failure path: an unreachable LLM socket fails ChatStream — logged and
// dropped, never persisted, never emitted.
func TestGenerateTitleFailureLeavesNoSidecar(t *testing.T) {
	s := newTitleTestSystem(t) // llm client points at an absent socket
	root := s.store.NewThread()

	emitted := 0
	s.generateTitle(root, "any", "seed", func(StreamEvent) { emitted++ })
	if emitted != 0 {
		t.Fatalf("failed generation emitted %d events, want 0", emitted)
	}
	if got, source := titleSource(t, s, root); got != "" || source != "" {
		t.Fatalf("failed generation persisted a title: (%q, %q)", got, source)
	}
}

// firstTitleLine reduces raw model output to one usable line.
func TestFirstTitleLine(t *testing.T) {
	over := strings.Repeat("x", store.TitleMaxLen+50)
	nl := string(rune(10)) // newline, spelled without a source escape
	multi := strings.Join([]string{"", "", "  Beta Title  ", "Second Line"}, nl)
	blank := strings.Join([]string{"  ", " ", ""}, nl)
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"plain", "Fix sidebar race", "Fix sidebar race"},
		{"first non-empty wins", multi, "Beta Title"},
		{"quotes stripped", `"Quoted Title"`, "Quoted Title"},
		{"smart quotes stripped", "“Smart Title”", "Smart Title"},
		{"blank input", blank, ""},
		{"over cap truncated", over, strings.Repeat("x", store.TitleMaxLen)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := firstTitleLine(tt.raw); got != tt.want {
				t.Fatalf("firstTitleLine(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

// emitTitleUpdate reads the stored title back (source of truth) and
// re-stamps a child caller's event onto the root.
func TestEmitTitleUpdateRestampsToRoot(t *testing.T) {
	s := newTitleTestSystem(t)
	root := s.store.NewThread()
	child := store.ChildThreadID(root)
	if err := s.SetThreadTitle(root, "Root Title", "explicit"); err != nil {
		t.Fatal(err)
	}

	var got StreamEvent
	s.emitTitleUpdate(child, func(ev StreamEvent) { got = ev })
	if got.Type != "thread_title_update" || got.ThreadID != root || got.Title != "Root Title" {
		t.Fatalf("unexpected event: %+v", got)
	}
}

// The child-event relay re-stamps thread_title_update onto the root so a
// delegate's rename refreshes the owning conversation's sidebar.
func TestForwardChildEventRestampsTitleUpdate(t *testing.T) {
	s := newTitleTestSystem(t)
	root := s.store.NewThread()
	child := store.ChildThreadID(root)

	ev, ok := s.forwardChildEvent(StreamEvent{Type: "thread_title_update", ThreadID: child, Title: "Child Rename"})
	if !ok {
		t.Fatal("thread_title_update not forwarded")
	}
	if ev.ThreadID != root {
		t.Fatalf("ThreadID = %q, want root %q", ev.ThreadID, root)
	}
	// An unrelated type stays unforwarded.
	if _, ok := s.forwardChildEvent(StreamEvent{Type: "text", ThreadID: child}); ok {
		t.Fatal("text event forwarded")
	}
}
