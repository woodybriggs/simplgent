package core

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// httpPostDecision POSTs a decision to /approvals/{id} and returns the status.
func httpPostDecision(t *testing.T, base, id, body string) int {
	t.Helper()
	resp, err := http.Post(base+"/approvals/"+id, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /approvals/%s: %v", id, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// TestServerApprovalsLifecycle exercises the HTTP approval endpoints end to
// end: NewServer enables approvals, GET /approvals lists the pending request,
// POST /approvals/{id} resolves it, and the gated tool then runs.
func TestServerApprovalsLifecycle(t *testing.T) {
	s, ran := newApprovalTestSystem(t)
	ts := httptest.NewServer(NewServer(s).Handler()) // NewServer enables approvals
	defer ts.Close()

	events, _ := s.HandleMessage("build", "")
	seen := waitFor(t, events, "approval_request")
	req := seen[len(seen)-1].Approval
	if req == nil {
		t.Fatal("approval_request event missing approval payload")
	}

	// List: exactly one pending request, matching the event.
	resp, err := http.Get(ts.URL + "/approvals")
	if err != nil {
		t.Fatalf("GET /approvals: %v", err)
	}
	var pending []ApprovalRequest
	if err := json.NewDecoder(resp.Body).Decode(&pending); err != nil {
		resp.Body.Close()
		t.Fatalf("decoding /approvals: %v", err)
	}
	resp.Body.Close()
	if len(pending) != 1 || pending[0].ID != req.ID {
		t.Fatalf("pending = %+v, want exactly [%s]", pending, req.ID)
	}

	// Bad decision → 400; unknown id → 404.
	if got := httpPostDecision(t, ts.URL, req.ID, `{"decision":"maybe"}`); got != http.StatusBadRequest {
		t.Errorf("bad decision: status %d, want 400", got)
	}
	if got := httpPostDecision(t, ts.URL, "approval-999", `{"decision":"allow"}`); got != http.StatusNotFound {
		t.Errorf("unknown id: status %d, want 404", got)
	}

	// Resolve for real; answering again is a 404 (no longer pending).
	if got := httpPostDecision(t, ts.URL, req.ID, `{"decision":"allow"}`); got != http.StatusOK {
		t.Fatalf("resolve: status %d, want 200", got)
	}
	if got := httpPostDecision(t, ts.URL, req.ID, `{"decision":"allow"}`); got != http.StatusNotFound {
		t.Errorf("double resolve: status %d, want 404", got)
	}

	seen = waitFor(t, events, "done")
	waitClosed(t, events)
	if got := toolResultFor(seen, "call_1"); got != "finished" || ran.Load() != 1 {
		t.Fatalf("tool result %q, ran %d", got, ran.Load())
	}
}

// TestServerApprovalDeny checks the deny mapping: the tool must not run and
// the agent gets a denial as the tool result.
func TestServerApprovalDeny(t *testing.T) {
	s, ran := newApprovalTestSystem(t)
	ts := httptest.NewServer(NewServer(s).Handler())
	defer ts.Close()

	events, _ := s.HandleMessage("build", "")
	seen := waitFor(t, events, "approval_request")
	id := seen[len(seen)-1].Approval.ID

	if got := httpPostDecision(t, ts.URL, id, `{"decision":"deny"}`); got != http.StatusOK {
		t.Fatalf("deny: status %d, want 200", got)
	}
	seen = waitFor(t, events, "done")
	waitClosed(t, events)
	if got := toolResultFor(seen, "call_1"); !strings.Contains(got, "denied") || ran.Load() != 0 {
		t.Fatalf("tool result %q, ran %d", got, ran.Load())
	}
}

// jsonWriter is an http.ResponseWriter without http.Flusher, forcing
// handleChat onto its JSON fallback path.
type jsonWriter struct {
	header http.Header
	code   int
	body   strings.Builder
}

func (w *jsonWriter) Header() http.Header         { return w.header }
func (w *jsonWriter) Write(b []byte) (int, error) { return w.body.Write(b) }
func (w *jsonWriter) WriteHeader(code int)        { w.code = code }

// TestHandleChatSSEStreamsUntilQuiet pins the SSE path of handleChat: a
// happy-path turn streams text and done events, then the response closes
// (the attach-or-resume loop finds no work and returns).
func TestHandleChatSSEStreamsUntilQuiet(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	s := newCancelTestSystem(t, captureLLMHandler(&bodies, &mu, "answer"), nil)
	ts := httptest.NewServer(NewServer(s).Handler())
	defer ts.Close()

	resp, err := http.Post(ts.URL+"/chat", "application/json", strings.NewReader(`{"message":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading SSE body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body := string(raw)
	if !strings.Contains(body, `"type":"text"`) || !strings.Contains(body, "event: done") {
		t.Fatalf("SSE body missing text/done events: %s", body)
	}
}

// TestHandleChatJSONFallback drives handleChat through a non-Flusher
// writer: the JSON path must accumulate the turn's text and return 200
// with the response.
func TestHandleChatJSONFallback(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	s := newCancelTestSystem(t, captureLLMHandler(&bodies, &mu, "answer"), nil)

	w := &jsonWriter{header: make(http.Header)}
	req := httptest.NewRequest(http.MethodPost, "/chat", strings.NewReader(`{"message":"hello"}`))
	NewServer(s).handleChat(w, req)

	if w.code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", w.code, w.body.String())
	}
	var got MessageResponse
	if err := json.Unmarshal([]byte(w.body.String()), &got); err != nil {
		t.Fatalf("response is not JSON: %v (%q)", err, w.body.String())
	}
	if got.Response != "answer" || got.Error != "" {
		t.Fatalf("response = %+v, want Response %q with no error", got, "answer")
	}
}

// TestHandleChatJSONRecoversAfterError: an LLM failure with a message
// queued behind it must re-enter through the exit gate (F1), succeed on
// retry, and return 200 — the JSON path reports the final state, not the
// first error event.
func TestHandleChatJSONRecoversAfterError(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	var sys *System
	var tid string
	handler := func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		n := len(bodies)
		mu.Unlock()
		if n == 1 {
			// Work lands while the failing turn still holds the slot: the
			// exit gate re-enters instead of stranding it.
			sys.QueueMessage(tid, "retry fodder")
			http.Error(w, "llm exploded", http.StatusInternalServerError)
			return
		}
		sse(w, `{"choices":[{"delta":{"content":"recovered"}}]}`)
		sse(w, "[DONE]")
	}
	s := newCancelTestSystem(t, handler, nil)
	sys = s
	tid = s.store.NewThread()

	w := &jsonWriter{header: make(http.Header)}
	// The request must target the test's thread: the handler queues its
	// retry fodder there, and handleChat must resume that same root.
	req := httptest.NewRequest(http.MethodPost, "/chat", strings.NewReader(fmt.Sprintf(`{"message":"hello","thread_id":%q}`, tid)))
	NewServer(s).handleChat(w, req)

	var got MessageResponse
	if err := json.Unmarshal([]byte(w.body.String()), &got); err != nil {
		t.Fatalf("response is not JSON: %v (%q)", err, w.body.String())
	}
	if got.Error != "" {
		t.Fatalf("the bounded retry must recover; got error %q (code %d, body %q)", got.Error, w.code, w.body.String())
	}
	if got.Response != "recovered" {
		t.Fatalf("response = %q, want %q", got.Response, "recovered")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 || !strings.Contains(bodies[1], "retry fodder") {
		t.Fatalf("retry request = %d call(s); the second must fold the queued work: %v", len(bodies), bodies)
	}
}
