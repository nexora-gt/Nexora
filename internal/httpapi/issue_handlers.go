package httpapi

import (
	"errors"
	"net/http"
	"strconv"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/issue"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

func (s *Server) publishIssueUpdate(r *http.Request, repo repository.Repository, number int, actor *identity.Actor) {
	updated, err := s.issues.Get(r.Context(), repo, number, actor)
	if err != nil {
		s.logger.Error("reload issue for federation event", "repo", repo.URI, "number", number, "error", err)
		return
	}
	if err := s.fed.PublishIssueEvent(r.Context(), "issue.update", repo, updated, actor.URI); err != nil {
		s.logger.Error("publish issue.update event failed", "issue", updated.URI, "error", err)
	}
}

func parsePathInt(w http.ResponseWriter, r *http.Request, key string) (int, bool) {
	n, err := strconv.Atoi(r.PathValue(key))
	if err != nil || n <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "resource not found")
		return 0, false
	}
	return n, true
}

func (s *Server) handleListIssues(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	limit := parsePositiveInt(r.URL.Query().Get("limit"), 30, 100)
	offset := parseNonNegativeInt(r.URL.Query().Get("offset"), 0)
	query := r.URL.Query()
	issues, err := s.issues.ListFiltered(r.Context(), repo, state.Actor, issue.ListFilter{
		State:     query.Get("state"),
		Label:     query.Get("label"),
		Assignee:  query.Get("assignee"),
		Author:    query.Get("author"),
		Milestone: query.Get("milestone"),
		Query:     query.Get("q"),
	}, limit, offset)
	if err != nil {
		s.mapError(w, "list issues", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"issues": issues})
}

func (s *Server) handleCreateIssue(w http.ResponseWriter, r *http.Request) {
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
	var input struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if err := decodeJSON(w, r, &input, 128<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	created, err := s.issues.Create(r.Context(), repo, state.Actor, input.Title, input.Body, clientIP(r))
	if err != nil {
		s.mapError(w, "create issue", err)
		return
	}
	if err := s.fed.PublishIssueEvent(r.Context(), "issue.create", repo, created, state.Actor.URI); err != nil {
		s.logger.Error("publish issue.create event failed", "issue", created.URI, "error", err)
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleGetIssue(w http.ResponseWriter, r *http.Request) {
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
	writeJSON(w, http.StatusOK, found)
}

func (s *Server) handleUpdateIssue(w http.ResponseWriter, r *http.Request) {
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
	var input issue.UpdateInput
	if err := decodeJSON(w, r, &input, 128<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	updated, err := s.issues.Update(r.Context(), repo, number, state.Actor, input, clientIP(r))
	if err != nil {
		s.mapError(w, "update issue", err)
		return
	}
	eventType := "issue.update"
	if input.State != nil {
		if updated.State == "closed" {
			eventType = "issue.close"
		} else {
			eventType = "issue.reopen"
		}
	}
	if err := s.fed.PublishIssueEvent(r.Context(), eventType, repo, updated, state.Actor.URI); err != nil {
		s.logger.Error("publish issue event failed", "issue", updated.URI, "type", eventType, "error", err)
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteIssue(w http.ResponseWriter, r *http.Request) {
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
	deleted, err := s.issues.Delete(r.Context(), repo, number, state.Actor, clientIP(r))
	if err != nil {
		s.mapError(w, "delete issue", err)
		return
	}
	if err := s.fed.PublishIssueEvent(r.Context(), "issue.delete", repo, deleted, state.Actor.URI); err != nil {
		s.logger.Error("publish issue.delete event failed", "issue", deleted.URI, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAddComment(w http.ResponseWriter, r *http.Request) {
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
	comment, err := s.issues.AddComment(r.Context(), repo, number, state.Actor, input.Body, clientIP(r))
	if err != nil {
		s.mapError(w, "add comment", err)
		return
	}
	if issueEntity, getErr := s.issues.Get(r.Context(), repo, number, state.Actor); getErr == nil {
		if err := s.fed.PublishIssueComment(r.Context(), repo, issueEntity, comment); err != nil {
			s.logger.Error("publish issue.comment event failed", "issue", issueEntity.URI, "error", err)
		}
	}
	writeJSON(w, http.StatusCreated, comment)
}

func (s *Server) handleListLabels(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	labels, err := s.issues.ListLabels(r.Context(), repo, state.Actor)
	if err != nil {
		s.mapError(w, "list labels", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"labels": labels})
}

func (s *Server) handleCreateLabel(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	var input struct {
		Name        string `json:"name"`
		Color       string `json:"color"`
		Description string `json:"description"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	label, err := s.issues.CreateLabel(r.Context(), repo, state.Actor, input.Name, input.Color, input.Description, clientIP(r))
	if err != nil {
		if errors.Is(err, storage.ErrConflict) {
			writeError(w, http.StatusConflict, "conflict", "label already exists")
			return
		}
		s.mapError(w, "create label", err)
		return
	}
	writeJSON(w, http.StatusCreated, label)
}

func (s *Server) handleAddLabel(w http.ResponseWriter, r *http.Request) {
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
		LabelID string `json:"labelId"`
	}
	if err := decodeJSON(w, r, &input, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	if err := s.issues.AddLabel(r.Context(), repo, number, state.Actor, input.LabelID, clientIP(r)); err != nil {
		s.mapError(w, "add label", err)
		return
	}
	s.publishIssueUpdate(r, repo, number, state.Actor)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRemoveLabel(w http.ResponseWriter, r *http.Request) {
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
	if err := s.issues.RemoveLabel(r.Context(), repo, number, state.Actor, r.PathValue("labelId"), clientIP(r)); err != nil {
		s.mapError(w, "remove label", err)
		return
	}
	s.publishIssueUpdate(r, repo, number, state.Actor)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAddAssignee(w http.ResponseWriter, r *http.Request) {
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
		Username string `json:"username"`
	}
	if err := decodeJSON(w, r, &input, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	if err := s.issues.AddAssignee(r.Context(), repo, number, state.Actor, input.Username, clientIP(r)); err != nil {
		s.mapError(w, "add assignee", err)
		return
	}
	s.publishIssueUpdate(r, repo, number, state.Actor)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRemoveAssignee(w http.ResponseWriter, r *http.Request) {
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
	if err := s.issues.RemoveAssignee(r.Context(), repo, number, state.Actor, r.PathValue("username"), clientIP(r)); err != nil {
		s.mapError(w, "remove assignee", err)
		return
	}
	s.publishIssueUpdate(r, repo, number, state.Actor)
	w.WriteHeader(http.StatusNoContent)
}
