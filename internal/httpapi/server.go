package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"searchswitch/internal/rollout"
)

type Server struct {
	router *rollout.Router
	mux    *http.ServeMux
}

func New(router *rollout.Router) *Server {
	server := &Server{router: router, mux: http.NewServeMux()}
	server.mux.HandleFunc("/search", server.handleSearch)
	server.mux.HandleFunc("/status", server.handleStatus)
	server.mux.HandleFunc("/admin/rollback", server.handleRollback)
	server.mux.HandleFunc("/healthz", server.handleHealth)
	return server
}

func (s *Server) Handler() http.Handler { return s.mux }

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	requestID := r.URL.Query().Get("request_id")
	query := r.URL.Query().Get("q")
	if requestID == "" || query == "" {
		writeError(w, http.StatusBadRequest, "request_id and q are required")
		return
	}
	limit, err := parseLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	response, err := s.router.Query(ctx, rollout.QueryRequest{
		RequestID: requestID,
		Query:     query,
		Limit:     limit,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func parseLimit(raw string) (int, error) {
	if raw == "" {
		return 20, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 || limit > 1000 {
		return 0, errors.New("limit must be in [1, 1000]")
	}
	return limit, nil
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, s.router.Status())
}

func (s *Server) handleRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := s.router.Rollback(); err != nil {
		status := http.StatusConflict
		if errors.Is(err, rollout.ErrRetentionExpired) {
			status = http.StatusGone
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.router.Status())
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
