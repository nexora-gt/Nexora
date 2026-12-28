package httpapi

import (
	"net/http"
	"strings"
	"time"

	"nexora.dev/nexora/internal/issue"
)

func (s *Server) handleListIssueComments(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	number, ok := parsePathInt(w, r, "number")
	if !ok {
		return
	}
	found, err := s.issues.Get(r.Context(), repo, number, state.Actor)
	if err != nil {
		s.mapError(w, "get issue", err)
		return
	}
	comments := found.Comments
	if comments == nil {
		comments = []issue.Comment{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"comments": comments})
}

func (s *Server) handleUpdateIssueComment(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	if state.Actor == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	if !s.requireCSRFIfSession(w, r, state) {
		return
	}
	number, ok := parsePathInt(w, r, "number")
	if !ok {
		return
	}
	var input struct {
		Body string `json:"body"`
	}
	if err := decodeJSON(w, r, &input, 128<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	comment, err := s.issues.UpdateComment(r.Context(), repo, number, r.PathValue("id"), state.Actor, input.Body, clientIP(r))
	if err != nil {
		s.mapError(w, "update issue comment", err)
		return
	}
	writeJSON(w, http.StatusOK, comment)
}

func (s *Server) handleDeleteIssueComment(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	if state.Actor == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	if !s.requireCSRFIfSession(w, r, state) {
		return
	}
	number, ok := parsePathInt(w, r, "number")
	if !ok {
		return
	}
	if err := s.issues.DeleteComment(r.Context(), repo, number, r.PathValue("id"), state.Actor, clientIP(r)); err != nil {
		s.mapError(w, "delete issue comment", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUpdateTemplate(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	var input struct {
		Name  string `json:"name"`
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if err := decodeJSON(w, r, &input, 128<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	updated, err := s.issues.UpdateTemplate(r.Context(), repo, state.Actor, r.PathValue("id"), input.Name, input.Title, input.Body, clientIP(r))
	if err != nil {
		s.mapError(w, "update issue template", err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleUpdateMilestone(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	number, ok := parsePathInt(w, r, "number")
	if !ok {
		return
	}
	var input struct {
		Title       string  `json:"title"`
		Description string  `json:"description"`
		DueOn       *string `json:"dueOn"`
	}
	if err := decodeJSON(w, r, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	var dueOn *time.Time
	if input.DueOn != nil && strings.TrimSpace(*input.DueOn) != "" {
		value := strings.TrimSpace(*input.DueOn)
		parsed, err := time.Parse("2006-01-02", value)
		if err != nil {
			parsed, err = time.Parse(time.RFC3339, value)
		}
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", "dueOn must be YYYY-MM-DD or RFC3339")
			return
		}
		dueOn = &parsed
	}
	updated, err := s.issues.UpdateMilestone(r.Context(), repo, number, state.Actor, input.Title, input.Description, dueOn, clientIP(r))
	if err != nil {
		s.mapError(w, "update milestone", err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteMilestone(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	number, ok := parsePathInt(w, r, "number")
	if !ok {
		return
	}
	if err := s.issues.DeleteMilestone(r.Context(), repo, number, state.Actor, clientIP(r)); err != nil {
		s.mapError(w, "delete milestone", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
