package httpapi

import (
	"errors"
	"net/http"

	"nexora.dev/nexora/internal/auth"
)

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	currentID := ""
	if state.Session != nil {
		currentID = state.Session.ID
	}
	sessions, err := s.auth.ListSessions(r.Context(), state.Actor.ID, currentID)
	if err != nil {
		s.writeInternalError(w, "list sessions", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

func (s *Server) handleRevokeSession(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	if !s.requireCSRFIfSession(w, r, state) {
		return
	}
	id := r.PathValue("id")
	if err := s.auth.RevokeSession(r.Context(), state.Actor.ID, id); err != nil {
		if errors.Is(err, auth.ErrSessionNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "session not found")
			return
		}
		s.writeInternalError(w, "revoke session", err)
		return
	}
	if state.Session != nil && state.Session.ID == id {
		s.clearSessionCookie(w)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRevokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	if !s.requireCSRFIfSession(w, r, state) {
		return
	}
	keep := ""
	if state.Session != nil {
		keep = state.Session.ID
	}
	revoked, err := s.auth.RevokeOtherSessions(r.Context(), state.Actor.ID, keep)
	if err != nil {
		s.writeInternalError(w, "revoke other sessions", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked": revoked})
}
