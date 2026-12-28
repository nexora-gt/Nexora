package httpapi

import (
	"errors"
	"net/http"
	"time"

	"nexora.dev/nexora/internal/auth"
	"nexora.dev/nexora/internal/storage"
)

func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	if err := s.auth.DeleteAccount(r.Context(), state.Actor.ID, input.Password, state.Actor.URI, clientIP(r)); err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			writeError(w, http.StatusUnauthorized, "invalid_credentials", "password is incorrect")
			return
		}
		if errors.Is(err, storage.ErrInvalidInput) {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
			return
		}
		s.mapError(w, "delete account", err)
		return
	}
	if err := s.fed.PublishActorEvent(r.Context(), "actor.delete", *state.Actor, map[string]any{
		"deletedAt": time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		s.logger.Error("publish actor.delete event failed", "actor", state.Actor.URI, "error", err)
	}
	s.clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}
