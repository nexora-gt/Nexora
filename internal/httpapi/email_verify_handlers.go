package httpapi

import (
	"errors"
	"net/http"

	"nexora.dev/nexora/internal/auth"
)

func (s *Server) handleRequestEmailVerification(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	rawToken, email, err := s.auth.RequestEmailVerification(r.Context(), state.Actor.ID, state.Actor.URI, clientIP(r))
	if err != nil {
		if errors.Is(err, auth.ErrInvalidEmail) {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", "no email address is configured")
			return
		}
		s.writeInternalError(w, "request email verification", err)
		return
	}
	sent := false
	if s.auth.SMTPConfigured() {
		if err := s.auth.SendEmailVerification(email, rawToken); err != nil {
			s.logger.Error("send verification email", "actor", state.Actor.ID, "error", err)
		} else {
			sent = true
		}
	} else if !s.cfg.PasswordResetReturnToken {
		s.logger.Warn("email verification token created but SMTP is not configured", "actor", state.Actor.ID)
	}
	resp := map[string]any{"message": "Verification email sent if SMTP is configured.", "sent": sent}
	if s.cfg.PasswordResetReturnToken {
		resp["verificationToken"] = rawToken
	}
	writeJSON(w, http.StatusAccepted, resp)
}

func (s *Server) handleVerifyEmail(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	if err := s.auth.VerifyEmail(r.Context(), input.Token, clientIP(r)); err != nil {
		if errors.Is(err, auth.ErrInvalidToken) {
			writeError(w, http.StatusUnprocessableEntity, "invalid_token", "verification link is invalid or has expired")
			return
		}
		s.writeInternalError(w, "verify email", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
