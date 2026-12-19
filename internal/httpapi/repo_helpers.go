package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

func (s *Server) loadRepo(w http.ResponseWriter, r *http.Request) (repository.Repository, bool) {
	owner := r.PathValue("owner")
	repoName := r.PathValue("repo")
	repo, err := s.repos.GetByOwnerName(r.Context(), s.db.Pool, owner, repoName)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "repository not found")
			return repository.Repository{}, false
		}
		s.writeInternalError(w, "load repository", err)
		return repository.Repository{}, false
	}
	return repo, true
}

func (s *Server) requireCSRFIfSession(w http.ResponseWriter, r *http.Request, state authState) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || state.ViaToken || state.Session == nil {
		return true
	}
	if r.Header.Get("X-CSRF-Token") == "" || r.Header.Get("X-CSRF-Token") != state.Session.CSRFToken {
		writeError(w, http.StatusForbidden, "csrf_failed", "invalid CSRF token")
		return false
	}
	return true
}

func (s *Server) requireRepoRead(w http.ResponseWriter, r *http.Request, repo repository.Repository) (authState, permission.Role, bool) {
	state, ok := s.optionalActorForAPI(w, r)
	if !ok {
		return authState{}, permission.RoleNone, false
	}
	role, err := s.repos.AuthorizeRead(r.Context(), repo, state.Actor)
	if err != nil {
		s.mapError(w, "authorize read", err)
		return authState{}, permission.RoleNone, false
	}
	return state, role, true
}

func (s *Server) requireRepoWrite(w http.ResponseWriter, r *http.Request, repo repository.Repository) (authState, permission.Role, bool) {
	state, ok := s.optionalActorForAPI(w, r)
	if !ok {
		return authState{}, permission.RoleNone, false
	}
	if state.Actor == nil {
		if repo.Visibility == "private" {
			writeError(w, http.StatusNotFound, "not_found", "repository not found")
		} else {
			writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		}
		return authState{}, permission.RoleNone, false
	}
	if !s.requireCSRFIfSession(w, r, state) {
		return authState{}, permission.RoleNone, false
	}
	role, err := s.repos.AuthorizeWrite(r.Context(), repo, state.Actor)
	if err != nil {
		s.mapError(w, "authorize write", err)
		return authState{}, permission.RoleNone, false
	}
	return state, role, true
}

func (s *Server) requireRepoAdmin(w http.ResponseWriter, r *http.Request, repo repository.Repository) (authState, permission.Role, bool) {
	state, ok := s.optionalActorForAPI(w, r)
	if !ok {
		return authState{}, permission.RoleNone, false
	}
	if state.Actor == nil {
		if repo.Visibility == "private" {
			writeError(w, http.StatusNotFound, "not_found", "repository not found")
		} else {
			writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		}
		return authState{}, permission.RoleNone, false
	}
	if !s.requireCSRFIfSession(w, r, state) {
		return authState{}, permission.RoleNone, false
	}
	role, err := s.repos.AuthorizeAdmin(r.Context(), repo, state.Actor)
	if err != nil {
		s.mapError(w, "authorize admin", err)
		return authState{}, permission.RoleNone, false
	}
	return state, role, true
}

func parsePositiveInt(value string, def, max int) int {
	if strings.TrimSpace(value) == "" {
		return def
	}
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 {
		return def
	}
	if max > 0 && n > max {
		return max
	}
	return n
}

func parseNonNegativeInt(value string, def int) int {
	if strings.TrimSpace(value) == "" {
		return def
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return def
	}
	return n
}
