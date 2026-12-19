package httpapi

import "net/http"

func (s *Server) handleListMergeQueue(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	entries, err := s.prs.ListMergeQueue(r.Context(), repo, state.Actor)
	if err != nil {
		s.mapError(w, "list merge queue", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleAddMergeQueue(w http.ResponseWriter, r *http.Request) {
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
		Method string `json:"method"`
	}
	if err := decodeJSON(w, r, &input, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	entry, err := s.prs.EnqueueMerge(r.Context(), repo, number, state.Actor, input.Method, clientIP(r))
	if err != nil {
		s.mapError(w, "enqueue merge", err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

func (s *Server) handleRemoveMergeQueue(w http.ResponseWriter, r *http.Request) {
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
	if err := s.prs.RemoveFromMergeQueue(r.Context(), repo, number, state.Actor, clientIP(r)); err != nil {
		s.mapError(w, "remove from merge queue", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
