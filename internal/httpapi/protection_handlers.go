package httpapi

import (
	"net/http"
	"strings"
)

func (s *Server) handleListBranchProtections(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	protections, err := s.prs.ListBranchProtections(r.Context(), repo, state.Actor)
	if err != nil {
		s.mapError(w, "list branch protections", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"protections": protections})
}

func (s *Server) handleSetBranchProtection(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	var input struct {
		Pattern           string   `json:"pattern"`
		RequiredApprovals int      `json:"requiredApprovals"`
		RequiredChecks    []string `json:"requiredChecks"`
		RequiredReviewers []string `json:"requiredReviewers"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	protection, err := s.prs.SetBranchProtection(r.Context(), repo, state.Actor, input.Pattern, input.RequiredApprovals, input.RequiredChecks, input.RequiredReviewers, clientIP(r))
	if err != nil {
		s.mapError(w, "set branch protection", err)
		return
	}
	writeJSON(w, http.StatusOK, protection)
}

func (s *Server) handleDeleteBranchProtection(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	pattern := strings.TrimSpace(r.URL.Query().Get("pattern"))
	if pattern == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "pattern query parameter is required")
		return
	}
	if err := s.prs.DeleteBranchProtection(r.Context(), repo, state.Actor, pattern, clientIP(r)); err != nil {
		s.mapError(w, "delete branch protection", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListTagProtections(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	protections, err := s.prs.ListTagProtections(r.Context(), repo, state.Actor)
	if err != nil {
		s.mapError(w, "list tag protections", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"protections": protections})
}

func (s *Server) handleSetTagProtection(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	var input struct {
		Pattern string `json:"pattern"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	protection, err := s.prs.SetTagProtection(r.Context(), repo, state.Actor, input.Pattern, clientIP(r))
	if err != nil {
		s.mapError(w, "set tag protection", err)
		return
	}
	writeJSON(w, http.StatusOK, protection)
}

func (s *Server) handleDeleteTagProtection(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	pattern := strings.TrimSpace(r.URL.Query().Get("pattern"))
	if pattern == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "pattern query parameter is required")
		return
	}
	if err := s.prs.DeleteTagProtection(r.Context(), repo, state.Actor, pattern, clientIP(r)); err != nil {
		s.mapError(w, "delete tag protection", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
