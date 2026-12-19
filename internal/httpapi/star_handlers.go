package httpapi

import "net/http"

func (s *Server) handleGetStar(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	starred, count, err := s.repos.StarStatus(r.Context(), repo, state.Actor)
	if err != nil {
		s.writeInternalError(w, "get repository star status", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"starred": starred, "count": count})
}

func (s *Server) handleStarRepo(w http.ResponseWriter, r *http.Request) {
	s.setStar(w, r, true)
}

func (s *Server) handleUnstarRepo(w http.ResponseWriter, r *http.Request) {
	s.setStar(w, r, false)
}

func (s *Server) setStar(w http.ResponseWriter, r *http.Request, starred bool) {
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
	if err := s.repos.SetStar(r.Context(), repo, state.Actor, starred, clientIP(r)); err != nil {
		s.mapError(w, "set repository star", err)
		return
	}
	isStarred, count, err := s.repos.StarStatus(r.Context(), repo, state.Actor)
	if err != nil {
		s.writeInternalError(w, "reload repository star status", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"starred": isStarred, "count": count})
}

func (s *Server) handleStarredRepos(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	repos, err := s.repos.ListStarred(r.Context(), state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "list starred repositories", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repositories": repos})
}
