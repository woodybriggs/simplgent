package core

import (
	"encoding/json"
	"fmt"
	"net/http"
)

type Server struct {
	system *System
}

func NewServer(system *System) *Server {
	return &Server{system: system}
}

func (s *Server) Listen(addr string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /chat", s.handleChat)
	mux.HandleFunc("GET /agents", s.handleAgents)
	mux.HandleFunc("GET /health", s.handleHealth)
	return http.ListenAndServe(addr, mux)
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

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
