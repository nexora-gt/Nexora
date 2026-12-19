package httpapi

import "net/http"

func (s *Server) handleSetAutoMerge(w http.ResponseWriter, r *http.Request) {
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
		Enabled bool   `json:"enabled"`
		Method  string `json:"method"`
	}
	if err := decodeJSON(w, r, &input, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	pr, err := s.prs.SetAutoMerge(r.Context(), repo, number, state.Actor, input.Enabled, input.Method, clientIP(r))
	if err != nil {
		s.mapError(w, "set pull request auto-merge", err)
		return
	}
	writeJSON(w, http.StatusOK, pr)
}
