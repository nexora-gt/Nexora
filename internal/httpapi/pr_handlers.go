package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"nexora.dev/nexora/internal/pullrequest"
)

func (s *Server) handleListPulls(w http.ResponseWriter, r *http.Request) {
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
	pulls, err := s.prs.ListFiltered(r.Context(), repo, state.Actor, pullrequest.ListFilter{
		State:     query.Get("state"),
		Label:     query.Get("label"),
		Assignee:  query.Get("assignee"),
		Author:    query.Get("author"),
		Milestone: query.Get("milestone"),
		Query:     query.Get("q"),
	}, limit, offset)
	if err != nil {
		s.mapError(w, "list pull requests", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pulls": pulls})
}

func (s *Server) handleCreatePull(w http.ResponseWriter, r *http.Request) {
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
	var input pullrequest.CreateInput
	if err := decodeJSON(w, r, &input, 128<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	created, err := s.prs.Create(r.Context(), repo, state.Actor, input, clientIP(r))
	if err != nil {
		s.mapError(w, "create pull request", err)
		return
	}
	if err := s.fed.PublishPullEvent(r.Context(), "pull_request.create", repo, created, state.Actor.URI); err != nil {
		s.logger.Error("publish pull_request.create event failed", "pullRequest", created.URI, "error", err)
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleGetPull(w http.ResponseWriter, r *http.Request) {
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
	writeJSON(w, http.StatusOK, pr)
}

func (s *Server) handleCreateReview(w http.ResponseWriter, r *http.Request) {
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
		State string `json:"state"`
		Body  string `json:"body"`
	}
	if err := decodeJSON(w, r, &input, 128<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	review, err := s.prs.CreateReview(r.Context(), repo, number, state.Actor, input.State, input.Body, clientIP(r))
	if err != nil {
		s.mapError(w, "create review", err)
		return
	}
	if pr, getErr := s.prs.Get(r.Context(), repo, number, state.Actor); getErr == nil {
		if err := s.fed.PublishPullReview(r.Context(), repo, pr, review); err != nil {
			s.logger.Error("publish pull_request.review event failed", "pullRequest", pr.URI, "error", err)
		}
		if strings.EqualFold(input.State, "approved") {
			if _, mergeErr := s.prs.TryAutoMerge(r.Context(), repo, pr.HeadSHA, clientIP(r)); mergeErr != nil {
				s.logger.Error("auto-merge trigger after review failed", "pullRequest", pr.URI, "error", mergeErr)
			}
		}
	}
	writeJSON(w, http.StatusCreated, review)
}

func (s *Server) handleClosePull(w http.ResponseWriter, r *http.Request) {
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
	pr, err := s.prs.Close(r.Context(), repo, number, state.Actor, clientIP(r))
	if err != nil {
		s.mapError(w, "close pull request", err)
		return
	}
	if err := s.fed.PublishPullEvent(r.Context(), "pull_request.close", repo, pr, state.Actor.URI); err != nil {
		s.logger.Error("publish pull_request.close event failed", "pullRequest", pr.URI, "error", err)
	}
	writeJSON(w, http.StatusOK, pr)
}

func (s *Server) handleMergePull(w http.ResponseWriter, r *http.Request) {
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
		Method string `json:"method"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	pr, err := s.prs.Merge(r.Context(), repo, number, state.Actor, input.Method, clientIP(r))
	if err != nil {
		s.mapError(w, "merge pull request", err)
		return
	}
	if err := s.fed.PublishPullEvent(r.Context(), "pull_request.merge", repo, pr, state.Actor.URI); err != nil {
		s.logger.Error("publish pull_request.merge event failed", "pullRequest", pr.URI, "error", err)
	}
	writeJSON(w, http.StatusOK, pr)
}

func (s *Server) handleMarkPullReady(w http.ResponseWriter, r *http.Request) {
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
	pr, err := s.prs.MarkReady(r.Context(), repo, number, state.Actor, clientIP(r))
	if err != nil {
		s.mapError(w, "mark pull request ready", err)
		return
	}
	if err := s.fed.PublishPullEvent(r.Context(), "pull_request.update", repo, pr, state.Actor.URI); err != nil {
		s.logger.Error("publish pull_request.update event failed", "pullRequest", pr.URI, "error", err)
	}
	writeJSON(w, http.StatusOK, pr)
}

func (s *Server) handlePullDiff(w http.ResponseWriter, r *http.Request) {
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
		s.mapError(w, "load pull request diff", err)
		return
	}
	bare := s.repos.BareRepo(repo.ID)
	files, err := bare.DiffNumStat(r.Context(), pr.BaseSHA, pr.HeadSHA)
	if err != nil {
		s.mapError(w, "pull request diff files", err)
		return
	}
	patch, err := bare.DiffPatch(r.Context(), pr.BaseSHA, pr.HeadSHA, 2<<20)
	if err != nil {
		s.mapError(w, "pull request diff patch", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"baseSha": pr.BaseSHA,
		"headSha": pr.HeadSHA,
		"files":   files,
		"patch":   patch,
	})
}
