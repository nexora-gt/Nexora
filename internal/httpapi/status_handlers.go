package httpapi

import "net/http"

func (s *Server) handleSetCommitStatus(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	var input struct {
		State       string `json:"state"`
		Context     string `json:"context"`
		Description string `json:"description"`
		TargetURL   string `json:"targetUrl"`
	}
	if err := decodeJSON(w, r, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	status, err := s.statuses.Set(r.Context(), repo, state.Actor, r.PathValue("sha"), input.Context, input.State, input.Description, input.TargetURL, clientIP(r))
	if err != nil {
		s.mapError(w, "set commit status", err)
		return
	}
	if status.State == "success" {
		if _, mergeErr := s.prs.TryAutoMerge(r.Context(), repo, status.SHA, clientIP(r)); mergeErr != nil {
			s.logger.Error("auto-merge trigger failed", "repo", repo.URI, "sha", status.SHA, "error", mergeErr)
		}
	}
	if status.State == "success" {
		if _, queueErr := s.prs.ProcessMergeQueue(r.Context(), repo, clientIP(r)); queueErr != nil {
			s.logger.Error("merge queue processing failed", "repo", repo.URI, "error", queueErr)
		}
	}
	writeJSON(w, http.StatusCreated, status)
}

func (s *Server) handleGetCombinedStatus(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	combined, err := s.statuses.Combined(r.Context(), repo, state.Actor, r.PathValue("sha"))
	if err != nil {
		s.mapError(w, "get combined status", err)
		return
	}
	writeJSON(w, http.StatusOK, combined)
}
