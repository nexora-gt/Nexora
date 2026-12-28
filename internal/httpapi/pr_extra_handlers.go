package httpapi

import (
	"net/http"

	"nexora.dev/nexora/internal/pullrequest"
)

func (s *Server) handleListReviews(w http.ResponseWriter, r *http.Request) {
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
	pr, err := s.prs.Get(r.Context(), repo, number, state.Actor)
	if err != nil {
		s.mapError(w, "get pull request", err)
		return
	}
	reviews := pr.Reviews
	if reviews == nil {
		reviews = []pullrequest.Review{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"reviews": reviews})
}

func (s *Server) handleReopenPull(w http.ResponseWriter, r *http.Request) {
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
	pr, err := s.prs.Reopen(r.Context(), repo, number, state.Actor, clientIP(r))
	if err != nil {
		s.mapError(w, "reopen pull request", err)
		return
	}
	if err := s.fed.PublishPullEvent(r.Context(), "pull_request.reopen", repo, pr, state.Actor.URI); err != nil {
		s.logger.Error("publish pull_request.reopen event failed", "pullRequest", pr.URI, "error", err)
	}
	writeJSON(w, http.StatusOK, pr)
}

func (s *Server) handleUpdatePull(w http.ResponseWriter, r *http.Request) {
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
	var input pullrequest.UpdateInput
	if err := decodeJSON(w, r, &input, 128<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	pr, err := s.prs.UpdateLocal(r.Context(), repo, number, state.Actor, input, clientIP(r))
	if err != nil {
		s.mapError(w, "update pull request", err)
		return
	}
	if err := s.fed.PublishPullEvent(r.Context(), "pull_request.update", repo, pr, state.Actor.URI); err != nil {
		s.logger.Error("publish pull_request.update event failed", "pullRequest", pr.URI, "error", err)
	}
	writeJSON(w, http.StatusOK, pr)
}

func (s *Server) handleDismissReview(w http.ResponseWriter, r *http.Request) {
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
	review, err := s.prs.DismissReview(r.Context(), repo, number, r.PathValue("reviewId"), state.Actor, clientIP(r))
	if err != nil {
		s.mapError(w, "dismiss review", err)
		return
	}
	writeJSON(w, http.StatusOK, review)
}

func (s *Server) handleSetPullExtras(w http.ResponseWriter, r *http.Request) {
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
		Labels    *[]string `json:"labels"`
		Assignees *[]string `json:"assignees"`
		Milestone *string   `json:"milestone"`
	}
	if err := decodeJSON(w, r, &input, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	extras := pullrequest.PRExtrasInput{
		Labels:    input.Labels,
		Assignees: input.Assignees,
	}
	if input.Milestone != nil {
		extras.MilestoneSet = true
		extras.Milestone = input.Milestone
	}
	pr, err := s.prs.SetExtras(r.Context(), repo, number, state.Actor, extras, clientIP(r))
	if err != nil {
		s.mapError(w, "set pull request metadata", err)
		return
	}
	if err := s.fed.PublishPullEvent(r.Context(), "pull_request.update", repo, pr, state.Actor.URI); err != nil {
		s.logger.Error("publish pull_request.update event failed", "pullRequest", pr.URI, "error", err)
	}
	writeJSON(w, http.StatusOK, pr)
}

func (s *Server) handleAddPullLabel(w http.ResponseWriter, r *http.Request) {
	s.mutatePullExtras(w, r, func(current []string, ref string, add bool) []string {
		if add {
			return append(current, ref)
		}
		out := make([]string, 0, len(current))
		for _, item := range current {
			if item != ref {
				out = append(out, item)
			}
		}
		return out
	}, "label")
}

func (s *Server) handleRemovePullLabel(w http.ResponseWriter, r *http.Request) {
	s.mutatePullExtras(w, r, func(current []string, ref string, add bool) []string {
		out := make([]string, 0, len(current))
		for _, item := range current {
			if item != ref {
				out = append(out, item)
			}
		}
		return out
	}, "label")
}

func (s *Server) handleAddPullAssignee(w http.ResponseWriter, r *http.Request) {
	s.mutatePullExtras(w, r, func(current []string, ref string, add bool) []string {
		if add {
			return append(current, ref)
		}
		out := make([]string, 0, len(current))
		for _, item := range current {
			if item != ref {
				out = append(out, item)
			}
		}
		return out
	}, "assignee")
}

func (s *Server) handleRemovePullAssignee(w http.ResponseWriter, r *http.Request) {
	s.mutatePullExtras(w, r, func(current []string, ref string, add bool) []string {
		out := make([]string, 0, len(current))
		for _, item := range current {
			if item != ref {
				out = append(out, item)
			}
		}
		return out
	}, "assignee")
}

func (s *Server) mutatePullExtras(w http.ResponseWriter, r *http.Request, mutate func([]string, string, bool) []string, kind string) {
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
	current, err := s.prs.Get(r.Context(), repo, number, state.Actor)
	if err != nil {
		s.mapError(w, "load pull request", err)
		return
	}
	var ref string
	if kind == "label" {
		if r.Method == http.MethodPost {
			var input struct {
				LabelID string `json:"labelId"`
			}
			if err := decodeJSON(w, r, &input, 4<<10); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
				return
			}
			ref = input.LabelID
		} else {
			ref = r.PathValue("labelId")
		}
	} else {
		if r.Method == http.MethodPost {
			var input struct {
				Username string `json:"username"`
			}
			if err := decodeJSON(w, r, &input, 4<<10); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
				return
			}
			ref = input.Username
		} else {
			ref = r.PathValue("username")
		}
	}
	var next []string
	if kind == "label" {
		refs := make([]string, 0, len(current.Labels)+1)
		for _, label := range current.Labels {
			refs = append(refs, label.ID)
		}
		next = mutate(refs, ref, r.Method == http.MethodPost)
	} else {
		next = mutate(current.Assignees, ref, r.Method == http.MethodPost)
	}
	extras := pullrequest.PRExtrasInput{}
	if kind == "label" {
		extras.Labels = &next
	} else {
		extras.Assignees = &next
	}
	pr, err := s.prs.SetExtras(r.Context(), repo, number, state.Actor, extras, clientIP(r))
	if err != nil {
		s.mapError(w, "set pull request metadata", err)
		return
	}
	if err := s.fed.PublishPullEvent(r.Context(), "pull_request.update", repo, pr, state.Actor.URI); err != nil {
		s.logger.Error("publish pull_request.update event failed", "pullRequest", pr.URI, "error", err)
	}
	if r.Method == http.MethodPost {
		writeJSON(w, http.StatusOK, pr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
