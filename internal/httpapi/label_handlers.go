package httpapi

import (
	"net/http"

	"nexora.dev/nexora/internal/issue"
)

func (s *Server) handleUpdateLabel(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	var input issue.UpdateLabelInput
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	label, err := s.issues.UpdateLabel(r.Context(), repo, state.Actor, r.PathValue("id"), input, clientIP(r))
	if err != nil {
		s.mapError(w, "update label", err)
		return
	}
	writeJSON(w, http.StatusOK, label)
}

func (s *Server) handleDeleteLabel(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	if err := s.issues.DeleteLabel(r.Context(), repo, state.Actor, r.PathValue("id"), clientIP(r)); err != nil {
		s.mapError(w, "delete label", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
