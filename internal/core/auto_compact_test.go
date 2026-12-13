package core

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"simplgent/internal/llm"
	"simplgent/internal/store"
	"simplgent/internal/tools"
)

const taskCompleteAgentMD = `---
name: task_complete
system: 1
model: laya
description: Detect natural task-completion breaks for auto-compaction
state:
  task:
    type: string
    description: The current task
  message:
    type: string
    description: The most recent message
questions:
  task_complete:
    type: noul
---
You determine whether a task has reached a natural stopping point.
`

func TestScanAgents_CapturesTaskClassifier(t *testing.T) {
	agentsDir := t.TempDir()
	os.MkdirAll(filepath.Join(agentsDir, "agents"), 0755)
	firstMD := "---\nname: first\nmodel: any\ntools: []\n---\nRoot.\n"
	os.WriteFile(filepath.Join(agentsDir, "agents", "first.md"), []byte(firstMD), 0644)
	os.WriteFile(filepath.Join(agentsDir, "agents", "task_complete.md"), []byte(taskCompleteAgentMD), 0644)

	s := &System{
		baseDir:   agentsDir,
		agents:    make(map[string]string),
		tools:     tools.NewRegistry(),
		logWriter: os.Stderr,
	}
	if err := s.scanAgents(); err != nil {
		t.Fatalf("scanAgents: %v", err)
	}

	if s.taskClassifier == nil {
		t.Fatal("taskClassifier not captured")
	}
	if s.taskClassifier.model != "laya" {
		t.Errorf("model: got %q, want laya", s.taskClassifier.model)
	}
	if _, ok := s.taskClassifier.questions["task_complete"]; !ok {
		t.Error("missing task_complete question")
	}
	// Also registered as a tool.
	if _, ok := s.tools.Get("ask_task_complete"); !ok {
		t.Error("ask_task_complete tool not registered")
	}
}

func TestClassifyTaskComplete_Answers(t *testing.T) {
	tests := []struct {
		name     string
		response string
		want     bool
	}{
		{"bool true", `{"task_complete": true}`, true},
		{"bool false", `{"task_complete": false}`, false},
		{"null", `{"task_complete": null}`, false},
		{"probability high", `{"task_complete": 0.95}`, true},
		{"probability low", `{"task_complete": 0.3}`, false},
		{"string true", `{"task_complete": "true"}`, true},
		{"string false", `{"task_complete": "false"}`, false},
		{"missing key", `{}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sockPath := startSystemOneServer(t, tt.response, nil)
			s := &System{
				llm:            llm.NewClient(sockPath),
				taskClassifier: &taskClassifier{model: "laya", questions: map[string]llm.SystemOneQuestion{"task_complete": {Type: llm.SystemOneNoul}}},
				logWriter:      os.Stderr,
			}
			got := s.classifyTaskComplete("task", "message", "thread-1")
			if got != tt.want {
				t.Errorf("classifyTaskComplete = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestClassifyTaskComplete_NoClassifier(t *testing.T) {
	s := &System{logWriter: os.Stderr}
	if s.classifyTaskComplete("t", "m", "id") {
		t.Error("should return false with no classifier")
	}
}

func TestMaybeAutoCompact_Gating(t *testing.T) {
	// Seed a store with enough messages to compact.
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	threadID := "test-thread-compact"
	for i := 0; i < 20; i++ {
		st.Append(threadID, store.StoredMessage{
			Role:    "user",
			Content: store.PartsFromUser("working on task step with some content to summarize here"),
		})
	}

	// Classifier says complete; summarizer mock returns text.
	sockPath := startSystemOneServer(t, `{"task_complete": true}`, nil)
	// Also need chat completions for the summarizer — use the systemone socket
	// for classification only; compactThread's ChatStream will fail without a
	// chat endpoint, which exercises the error path gracefully.
	s := &System{
		store:          st,
		llm:            llm.NewClient(sockPath),
		taskClassifier: &taskClassifier{model: "laya", questions: map[string]llm.SystemOneQuestion{"task_complete": {Type: llm.SystemOneNoul}}},
		logWriter:      os.Stderr,
	}

	// Below threshold: no classification, messages unchanged.
	msgs := []llm.Message{{Role: "user", Content: "hi"}}
	out := s.maybeAutoCompact(context.Background(), threadID, "first", "any", "task", "msg", 1000, msgs, func(StreamEvent) {})
	if len(out) != 1 {
		t.Errorf("below threshold: got %d messages, want 1", len(out))
	}

	// Above threshold + classifier says complete: compaction attempted.
	// ChatStream fails (no chat endpoint on this socket) → error path returns
	// original messages.
	out2 := s.maybeAutoCompact(context.Background(), threadID, "first", "any", "task", "msg", 30000, msgs, func(StreamEvent) {})
	if len(out2) != 1 {
		t.Errorf("above threshold, chat fails: got %d messages, want 1 (original)", len(out2))
	}
}

func TestMaybeAutoCompact_NoClassifierSkips(t *testing.T) {
	s := &System{logWriter: os.Stderr}
	msgs := []llm.Message{{Role: "user", Content: "hi"}}
	out := s.maybeAutoCompact(context.Background(), "t", "first", "any", "task", "msg", 999999, msgs, func(StreamEvent) {})
	if len(out) != 1 {
		t.Errorf("got %d messages, want 1", len(out))
	}
}
