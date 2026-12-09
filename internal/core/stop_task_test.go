package core

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// blockingHandler holds every completion request open until the client gives up.
func blockingHandler(w http.ResponseWriter, r *http.Request) {
	<-r.Context().Done()
}

func TestStopTaskCancelsRunningChild(t *testing.T) {
	s := newCancelTestSystem(t, blockingHandler, make(chan struct{}))
	parent := s.store.NewThread()
	child := s.threads.SpawnChild("work", "first", parent+"-child", parent, false)

	result := s.stopTask(t.Context(), parent, child.ID)
	if !strings.Contains(result, "stopped") {
		t.Fatalf("stop_task result = %q, want stopped", result)
	}
	if res := child.Wait(); res.Error == nil {
		t.Fatalf("child result has no error after stop: %+v", res)
	}
	if status, _ := s.threads.GetStatus(child.ID); status != StatusStopped {
		t.Fatalf("status = %q, want %q", status, StatusStopped)
	}
}

func TestStopTaskRejectsOtherParentsTask(t *testing.T) {
	s := newCancelTestSystem(t, blockingHandler, make(chan struct{}))
	parent := s.store.NewThread()
	child := s.threads.SpawnChild("work", "first", parent+"-child", parent, false)
	t.Cleanup(func() { child.Cancel(); child.Wait() })

	result := s.stopTask(t.Context(), "someone-else", child.ID)
	if !strings.HasPrefix(result, "Unknown task ID") {
		t.Fatalf("result = %q, want Unknown task ID", result)
	}
	if status, _ := s.threads.GetStatus(child.ID); status != StatusRunning {
		t.Fatalf("status = %q, want running", status)
	}
}

func TestStopTaskAlreadyFinished(t *testing.T) {
	s := newCancelTestSystem(t, blockingHandler, make(chan struct{}))
	parent := s.store.NewThread()
	child := s.threads.SpawnChild("work", "first", parent+"-child", parent, false)
	child.Cancel()
	select {
	case <-child.done:
	case <-time.After(3 * time.Second):
		t.Fatal("child did not finish")
	}

	result := s.stopTask(t.Context(), parent, child.ID)
	if !strings.HasPrefix(result, "Task already stopped") {
		t.Fatalf("result = %q, want already stopped", result)
	}
}
