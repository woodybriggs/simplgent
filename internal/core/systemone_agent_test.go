package core

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"simplgent/internal/llm"
	"simplgent/internal/markdown"
	"simplgent/internal/tools"
)

// startSystemOneServer starts a Unix socket server that answers /v1/systemone
// with responseBody and captures the request body into gotBody.
func startSystemOneServer(t *testing.T, responseBody string, gotBody *map[string]any) string {
	t.Helper()
	// Short path: unix sockets cap at ~104 bytes on macOS, and t.TempDir()
	// paths (which embed the test name) can exceed that.
	short, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	sockPath := filepath.Join(short, "systemone.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("failed to create unix socket: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/systemone", func(w http.ResponseWriter, r *http.Request) {
		if gotBody != nil {
			json.NewDecoder(r.Body).Decode(gotBody)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, responseBody)
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { server.Close(); os.Remove(sockPath) })
	return sockPath
}

const routerAgentMD = `---
name: router
system: 1
model: laya
description: Classify user requests and route them to the right department
state:
  message:
    type: string
    description: The user's message to classify
  days_waiting:
    type: integer
    description: How many days the user has been waiting
questions:
  routing_department:
    type: choice
    options: [billing, technical, sales]
  urgency_level:
    type: score
    scale: [low, medium, high, critical]
  is_angry:
    type: noul
---
You are a support request router. Classify the request.
`

func TestScanAgents_SystemOneRegistersTool(t *testing.T) {
	var gotReq map[string]any
	sockPath := startSystemOneServer(t,
		`{"routing_department": "billing", "urgency_level": "high", "is_angry": true}`, &gotReq)

	agentsDir := t.TempDir()
	os.MkdirAll(filepath.Join(agentsDir, "agents"), 0755)
	firstMD := "---\nname: first\nmodel: any\ntools: []\n---\nRoot agent.\n"
	os.WriteFile(filepath.Join(agentsDir, "agents", "first.md"), []byte(firstMD), 0644)
	os.WriteFile(filepath.Join(agentsDir, "agents", "router.md"), []byte(routerAgentMD), 0644)

	s := &System{
		baseDir:   agentsDir,
		agents:    make(map[string]string),
		tools:     tools.NewRegistry(),
		llm:       llm.NewClient(sockPath),
		logWriter: os.Stderr,
	}

	if err := s.scanAgents(); err != nil {
		t.Fatalf("scanAgents: %v", err)
	}

	// System:1 agent must NOT be in the conversational agent list.
	if _, ok := s.agents["router"]; ok {
		t.Error("system:1 agent should not be registered as a conversational agent")
	}
	if _, ok := s.agents["first"]; !ok {
		t.Error("system:2 agent should be registered")
	}

	tool, ok := s.tools.Get("ask_router")
	if !ok {
		t.Fatal("ask_router tool not registered")
	}
	if _, ok := tool.Args["message"]; !ok {
		t.Error("missing state arg: message")
	}
	if _, ok := tool.Args["days_waiting"]; !ok {
		t.Error("missing state arg: days_waiting")
	}

	result, err := tool.Execute(map[string]any{
		"message":      "my payment failed three times",
		"days_waiting": 3,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var answers map[string]any
	if err := json.Unmarshal([]byte(result), &answers); err != nil {
		t.Fatalf("result is not JSON: %v (%s)", err, result)
	}
	if answers["routing_department"] != "billing" {
		t.Errorf("routing_department: got %v", answers["routing_department"])
	}
	if answers["urgency_level"] != "high" {
		t.Errorf("urgency_level: got %v", answers["urgency_level"])
	}
	if answers["is_angry"] != true {
		t.Errorf("is_angry: got %v", answers["is_angry"])
	}

	// Verify the request shape sent to systemone.
	if gotReq["model"] != "laya" {
		t.Errorf("request model: got %v, want laya", gotReq["model"])
	}
	state := gotReq["state"].(map[string]any)
	if state["message"] != "my payment failed three times" {
		t.Errorf("state.message: got %v", state["message"])
	}
	if state["days_waiting"] != float64(3) {
		t.Errorf("state.days_waiting: got %v", state["days_waiting"])
	}
	if state["preamble"] != "You are a support request router. Classify the request." {
		t.Errorf("state.preamble: got %q", state["preamble"])
	}
	questions := gotReq["questions"].(map[string]any)
	if questions["routing_department"].(map[string]any)["type"] != "choice" {
		t.Errorf("question type: %v", questions["routing_department"])
	}
}

func TestScanAgents_SystemOneValidation(t *testing.T) {
	agentsDir := t.TempDir()
	os.MkdirAll(filepath.Join(agentsDir, "agents"), 0755)
	firstMD := "---\nname: first\nmodel: any\ntools: []\n---\nRoot.\n"
	os.WriteFile(filepath.Join(agentsDir, "agents", "first.md"), []byte(firstMD), 0644)

	// Missing model.
	bad1 := "---\nname: broken1\nsystem: 1\nquestions:\n  q:\n    type: noul\n---\nNo model.\n"
	os.WriteFile(filepath.Join(agentsDir, "agents", "broken1.md"), []byte(bad1), 0644)

	s := &System{
		baseDir:   agentsDir,
		agents:    make(map[string]string),
		tools:     tools.NewRegistry(),
		logWriter: os.Stderr,
	}
	if err := s.scanAgents(); err == nil {
		t.Error("expected error for system:1 agent without model")
	}

	// Missing questions.
	os.Remove(filepath.Join(agentsDir, "agents", "broken1.md"))
	bad2 := "---\nname: broken2\nsystem: 1\nmodel: laya\n---\nNo questions.\n"
	os.WriteFile(filepath.Join(agentsDir, "agents", "broken2.md"), []byte(bad2), 0644)
	if err := s.scanAgents(); err == nil {
		t.Error("expected error for system:1 agent without questions")
	}
}

func TestFrontMatter_SystemOneFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "router.md")
	os.WriteFile(path, []byte(routerAgentMD), 0644)
	fm, _, err := markdown.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if fm.System != 1 {
		t.Errorf("System: got %d, want 1", fm.System)
	}
	if fm.Model != "laya" {
		t.Errorf("Model: got %q", fm.Model)
	}
	if len(fm.State) != 2 {
		t.Errorf("State: got %d fields, want 2", len(fm.State))
	}
	if len(fm.Questions) != 3 {
		t.Errorf("Questions: got %d, want 3", len(fm.Questions))
	}
	q := fm.Questions["routing_department"]
	if q.Type != "choice" || len(q.Options) != 3 {
		t.Errorf("routing_department: %+v", q)
	}
	s := fm.Questions["urgency_level"]
	if s.Type != "score" || len(s.Scale) != 4 {
		t.Errorf("urgency_level: %+v", s)
	}
	n := fm.Questions["is_angry"]
	if n.Type != "noul" {
		t.Errorf("is_angry: %+v", n)
	}
}
