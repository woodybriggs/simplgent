package simplgent

import (
	"io"
	"simplgent/internal/core"
)

// System is the core agent system.
type System = core.System

// StreamEvent is emitted by HandleMessage for each meaningful occurrence.
type StreamEvent = core.StreamEvent

// ThreadManager manages the lifecycle of all threads.
type ThreadManager = core.ThreadManager

// ManagedThread represents a running or completed thread.
type ManagedThread = core.ManagedThread

// ThreadResult holds the outcome of a managed thread.
type ThreadResult = core.ThreadResult

// ThreadStatus represents the state of a managed thread.
type ThreadStatus = core.ThreadStatus

// Thread status constants.
const (
	StatusRunning = core.StatusRunning
	StatusStopped = core.StatusStopped
)

// Notification is sent when a background thread changes state.
type Notification = core.Notification

// Server is the HTTP server for the agent system.
type Server = core.Server

// NewSystem creates a new agent system from a base directory containing agents/ and tools/.
func NewSystem(baseDir string, storeDir string, logWriter io.Writer) (*System, error) {
	return core.NewSystem(baseDir, storeDir, logWriter)
}

// NewServer creates a new HTTP server for the given system.
func NewServer(system *System) *Server {
	return core.NewServer(system)
}
