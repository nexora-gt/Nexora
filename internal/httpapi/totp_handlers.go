package httpapi

import (
	"errors"
	"net/http"

	"nexora.dev/nexora/internal/auth"
	"nexora.dev/nexora/internal/storage"
)

func (s *Server) handleTOTPStatus(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	enabled, err := s.auth.TOTPStatus(r.Context(), state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "totp status", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": enabled})
}

func (s *Server) handleTOTPSetup(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	secret, uri, err := s.auth.SetupTOTP(r.Context(), state.Actor)
	if err != nil {
		s.writeInternalError(w, "totp setup", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"secret": secret, "otpauthUri": uri})
}

func (s *Server) handleTOTPEnable(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(w, r, &input, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	codes, err := s.auth.EnableTOTP(r.Context(), state.Actor, input.Code, clientIP(r))
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", "invalid authenticator code")
			return
		}
		if errors.Is(err, storage.ErrInvalidInput) {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
			return
		}
		s.writeInternalError(w, "enable totp", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "recoveryCodes": codes})
}

func (s *Server) handleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(w, r, &input, 4<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	if err := s.auth.DisableTOTP(r.Context(), state.Actor, input.Code, clientIP(r)); err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) || errors.Is(err, auth.ErrTOTPRequired) {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", "invalid authenticator code")
			return
		}
		s.writeInternalError(w, "disable totp", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
