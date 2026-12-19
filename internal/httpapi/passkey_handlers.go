package httpapi

import (
	"errors"
	"net/http"

	"nexora.dev/nexora/internal/auth"
)

func (s *Server) handlePasskeyRegistrationOptions(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	options, err := s.auth.PasskeyRegistrationOptions(r.Context(), state.Actor)
	if err != nil {
		s.writeInternalError(w, "passkey registration options", err)
		return
	}
	writeJSON(w, http.StatusOK, options)
}

func (s *Server) handlePasskeyRegister(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		Name       string                      `json:"name"`
		Credential auth.PasskeyCredentialInput `json:"credential"`
		Transports string                      `json:"transports"`
	}
	if err := decodeJSON(w, r, &input, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	if input.Transports != "" && input.Credential.Transports == "" {
		input.Credential.Transports = input.Transports
	}
	passkey, err := s.auth.FinishPasskeyRegistration(r.Context(), state.Actor, input.Name, input.Credential, clientIP(r))
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrPasskeyVerification), errors.Is(err, auth.ErrPasskeyChallenge):
			writeError(w, http.StatusUnprocessableEntity, "passkey_verification_failed", "passkey verification failed; try again")
		case errors.Is(err, auth.ErrPasskeyExists):
			writeError(w, http.StatusConflict, "passkey_exists", "this passkey is already registered")
		default:
			s.writeInternalError(w, "register passkey", err)
		}
		return
	}
	writeJSON(w, http.StatusCreated, passkey)
}

func (s *Server) handleListPasskeys(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	passkeys, err := s.auth.ListPasskeys(r.Context(), state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "list passkeys", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"passkeys": passkeys})
}

func (s *Server) handleDeletePasskey(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	if err := s.auth.DeletePasskey(r.Context(), state.Actor, r.PathValue("id"), clientIP(r)); err != nil {
		if errors.Is(err, auth.ErrPasskeyNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "passkey not found")
			return
		}
		s.writeInternalError(w, "delete passkey", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePasskeyLoginOptions(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Username string `json:"username"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	options, err := s.auth.PasskeyLoginOptions(r.Context(), input.Username)
	if err != nil {
		if errors.Is(err, auth.ErrPasskeyUnavailable) || errors.Is(err, auth.ErrInvalidCredentials) {
			writeError(w, http.StatusUnprocessableEntity, "passkey_unavailable", "no passkey is available for that account")
			return
		}
		s.writeInternalError(w, "passkey login options", err)
		return
	}
	writeJSON(w, http.StatusOK, options)
}

func (s *Server) handlePasskeyLogin(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Username   string                      `json:"username"`
		Credential auth.PasskeyCredentialInput `json:"credential"`
	}
	if err := decodeJSON(w, r, &input, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	raw, session, actor, err := s.auth.LoginWithPasskey(r.Context(), input.Username, input.Credential, userAgent(r), clientIP(r))
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) || errors.Is(err, auth.ErrPasskeyChallenge) || errors.Is(err, auth.ErrPasskeyVerification) {
			writeError(w, http.StatusUnauthorized, "unauthorized", "passkey sign-in failed")
			return
		}
		s.writeInternalError(w, "passkey login", err)
		return
	}
	s.setSessionCookie(w, raw, session.ExpiresAt)
	writeJSON(w, http.StatusOK, map[string]any{
		"actor":     actorDTO(actor),
		"csrfToken": session.CSRFToken,
		"expiresAt": session.ExpiresAt,
	})
}
