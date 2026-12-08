package core

import (
	"encoding/json"
	"fmt"
	"net/http"
)

type Server struct {
	system *System
}

// NewServer wraps system in an HTTP server. It enables approvals so that
// prompt-policy tool calls wait for GET/POST /approvals instead of being
// denied outright — the server owns the whole approval flow.
func NewServer(system *System) *Server {
	system.EnableApprovals()
	return &Server{system: system}
}

// Handler returns the server's HTTP routes (Go 1.22+ mux patterns).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /chat", s.handleChat)
	mux.HandleFunc("GET /agents", s.handleAgents)
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /approvals", s.handleApprovalsList)
	mux.HandleFunc("POST /approvals/{id}", s.handleApprovalsResolve)
	return mux
}

func (s *Server) Listen(addr string) error {
	return http.ListenAndServe(addr, s.Handler())
}

type MessageRequest struct {
	Message  string `json:"message"`
	ThreadID string `json:"thread_id"`
}

type MessageResponse struct {
	ThreadID string `json:"thread_id"`
	Response string `json:"response"`
	Error    string `json:"error,omitempty"`
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	var req MessageRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, MessageResponse{Error: "invalid request"})
		return
	}

	events, threadID := s.system.HandleMessage(req.Message, req.ThreadID)

	flusher, ok := w.(http.Flusher)
	if !ok {
		var last string
		for event := range events {
			if event.Type == "text" {
				last += event.Content
			}
			if event.Type == "error" {
				writeJSON(w, http.StatusInternalServerError, MessageResponse{Error: event.Error, ThreadID: threadID})
				return
			}
		}
		writeJSON(w, http.StatusOK, MessageResponse{ThreadID: threadID, Response: last})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	for event := range events {
		data, _ := json.Marshal(event)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Type, string(data))
		flusher.Flush()
	}
}

func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.system.Agents())
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleApprovalsList returns the tool calls waiting on a decision, oldest
// first. Background tasks stream no events, so clients that care must poll
// this endpoint as well as watch the /chat stream.
func (s *Server) handleApprovalsList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.system.PendingApprovals())
}

type approvalDecisionRequest struct {
	Decision string `json:"decision"`
}

// handleApprovalsResolve answers one pending approval. The body is
// {"decision":"allow"|"deny"|"allow_session"}. A request that is no longer
// pending (already answered, or its turn ended) is a 404.
func (s *Server) handleApprovalsResolve(w http.ResponseWriter, r *http.Request) {
	var req approvalDecisionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	var d ApprovalDecision
	switch req.Decision {
	case "allow":
		d = Allow
	case "deny":
		d = Deny
	case "allow_session":
		d = AllowSession
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": `decision must be "allow", "deny", or "allow_session"`})
		return
	}
	if !s.system.ResolveApproval(r.PathValue("id"), d) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "approval not pending"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "resolved"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
