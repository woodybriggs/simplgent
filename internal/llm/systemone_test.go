package llm

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// startUnixHTTPServer runs a minimal HTTP server on a Unix socket and
// returns the socket path plus the server for shutdown.
func startUnixHTTPServer(t *testing.T, handler http.HandlerFunc) (string, *http.Server) {
	t.Helper()
	// Short path: unix sockets cap at ~104 bytes on macOS, and t.TempDir()
	// paths (which embed the test name) can exceed that.
	short, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	sockPath := filepath.Join(short, "test.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); os.Remove(sockPath) })
	return sockPath, srv
}

func TestSystemOne_Routing(t *testing.T) {
	var gotReq map[string]any
	sockPath, _ := startUnixHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&gotReq)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"agent": "coder"}`)
	})

	c := NewClient(sockPath)
	answers, err := c.SystemOne("laya", map[string]any{"message": "edit hello.c"},
		map[string]SystemOneQuestion{
			"agent": {Type: SystemOneChoice, Options: []string{"coder", "explorer"}},
		}, "thread-123")
	if err != nil {
		t.Fatalf("SystemOne: %v", err)
	}
	if answers["agent"] != "coder" {
		t.Errorf("agent answer: got %v, want coder", answers["agent"])
	}

	// Verify request shape.
	if gotReq["model"] != "laya" {
		t.Errorf("model: got %v", gotReq["model"])
	}
	if gotReq["session_id"] != "thread-123" {
		t.Errorf("session_id: got %v", gotReq["session_id"])
	}
	state := gotReq["state"].(map[string]any)
	if state["message"] != "edit hello.c" {
		t.Errorf("state.message: got %v", state["message"])
	}
	questions := gotReq["questions"].(map[string]any)
	q := questions["agent"].(map[string]any)
	if q["type"] != "choice" {
		t.Errorf("question type: got %v", q["type"])
	}
	options := q["options"].([]any)
	if len(options) != 2 || options[0] != "coder" {
		t.Errorf("options: got %v", options)
	}
}

func TestSystemOne_Noul(t *testing.T) {
	sockPath, _ := startUnixHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"is_angry": null, "agent": null}`)
	})

	c := NewClient(sockPath)
	answers, err := c.SystemOne("laya", map[string]any{"message": "hi"},
		map[string]SystemOneQuestion{
			"is_angry": {Type: SystemOneNoul},
			"agent":    {Type: SystemOneChoice, Options: []string{"coder"}},
		}, "")
	if err != nil {
		t.Fatalf("SystemOne: %v", err)
	}
	if answers["is_angry"] != nil {
		t.Errorf("is_angry: got %v, want nil", answers["is_angry"])
	}

	choice, err := c.SystemOneChoice("laya", "agent", []string{"coder"},
		map[string]any{"message": "hi"}, "")
	if err != nil {
		t.Fatalf("SystemOneChoice: %v", err)
	}
	if choice != "" {
		t.Errorf("choice: got %q, want empty (noul)", choice)
	}
}

func TestSystemOne_Error(t *testing.T) {
	sockPath, _ := startUnixHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error": {"message": "model not found"}}`)
	})

	c := NewClient(sockPath)
	_, err := c.SystemOne("missing", map[string]any{"m": 1},
		map[string]SystemOneQuestion{"a": {Type: SystemOneNoul}}, "")
	if err == nil {
		t.Fatal("expected error for bad status")
	}
}
