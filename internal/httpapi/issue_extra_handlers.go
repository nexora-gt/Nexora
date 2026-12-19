package httpapi

import (
	"net/http"
	"strings"
	"time"
)

func (s *Server) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	templates, err := s.issues.ListTemplates(r.Context(), repo, state.Actor)
	if err != nil {
		s.mapError(w, "list issue templates", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": templates})
}

func (s *Server) handleCreateTemplate(w http.ResponseWriter, r *http.Request) {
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
	created, err := s.issues.CreateTemplate(r.Context(), repo, state.Actor, input.Name, input.Title, input.Body, clientIP(r))
	if err != nil {
		s.mapError(w, "create issue template", err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleDeleteTemplate(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	if err := s.issues.DeleteTemplate(r.Context(), repo, state.Actor, r.PathValue("id"), clientIP(r)); err != nil {
		s.mapError(w, "delete issue template", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListMilestones(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	milestones, err := s.issues.ListMilestones(r.Context(), repo, state.Actor)
	if err != nil {
		s.mapError(w, "list milestones", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"milestones": milestones})
}

func (s *Server) handleCreateMilestone(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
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
	created, err := s.issues.CreateMilestone(r.Context(), repo, state.Actor, input.Title, input.Description, dueOn, clientIP(r))
	if err != nil {
		s.mapError(w, "create milestone", err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleMilestoneState(w http.ResponseWriter, r *http.Request) {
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
		State string `json:"state"`
	}
	if err := decodeJSON(w, r, &input, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	updated, err := s.issues.SetMilestoneState(r.Context(), repo, number, state.Actor, input.State, clientIP(r))
	if err != nil {
		s.mapError(w, "update milestone state", err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleSetIssueMilestone(w http.ResponseWriter, r *http.Request) {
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
		MilestoneID string `json:"milestoneId"`
	}
	if err := decodeJSON(w, r, &input, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	updated, err := s.issues.SetIssueMilestone(r.Context(), repo, number, state.Actor, input.MilestoneID, clientIP(r))
	if err != nil {
		s.mapError(w, "set issue milestone", err)
		return
	}
	if err := s.fed.PublishIssueEvent(r.Context(), "issue.update", repo, updated, state.Actor.URI); err != nil {
		s.logger.Error("publish issue.update event failed", "issue", updated.URI, "error", err)
	}
	writeJSON(w, http.StatusOK, updated)
}
