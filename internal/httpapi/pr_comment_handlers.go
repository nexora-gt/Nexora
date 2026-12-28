package httpapi

import "net/http"

func (s *Server) handleListPRComments(w http.ResponseWriter, r *http.Request) {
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
	comments, err := s.prs.ListComments(r.Context(), repo, number, state.Actor)
	if err != nil {
		s.mapError(w, "list pull request comments", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"comments": comments})
}

func (s *Server) handleCreatePRComment(w http.ResponseWriter, r *http.Request) {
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
		Path string `json:"path"`
		Line *int   `json:"line"`
		Side string `json:"side"`
	}
	if err := decodeJSON(w, r, &input, 128<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	comment, err := s.prs.CreateComment(r.Context(), repo, number, state.Actor, input.Body, input.Path, input.Line, input.Side, clientIP(r))
	if err != nil {
		s.mapError(w, "create pull request comment", err)
		return
	}
	if pr, getErr := s.prs.Get(r.Context(), repo, number, state.Actor); getErr == nil {
		if err := s.fed.PublishPullComment(r.Context(), repo, pr, comment); err != nil {
			s.logger.Error("publish pull_request.comment event failed", "pullRequest", pr.URI, "error", err)
		}
	}
	writeJSON(w, http.StatusCreated, comment)
}

func (s *Server) handleUpdatePRComment(w http.ResponseWriter, r *http.Request) {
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
	comment, err := s.prs.UpdateComment(r.Context(), repo, number, r.PathValue("id"), state.Actor, input.Body, clientIP(r))
	if err != nil {
		s.mapError(w, "update pull request comment", err)
		return
	}
	writeJSON(w, http.StatusOK, comment)
}

func (s *Server) handleDeletePRComment(w http.ResponseWriter, r *http.Request) {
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
	if err := s.prs.DeleteComment(r.Context(), repo, number, r.PathValue("id"), state.Actor, clientIP(r)); err != nil {
		s.mapError(w, "delete pull request comment", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
