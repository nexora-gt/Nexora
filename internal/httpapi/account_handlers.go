package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"nexora.dev/nexora/internal/auth"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Email    string `json:"email"`
	}
	if err := decodeJSON(w, r, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	registered, err := s.auth.Register(r.Context(), input.Username, input.Password, input.Email)
	if err != nil {
		s.mapError(w, "register", err)
		return
	}
	if err := s.fed.PublishActorEvent(r.Context(), "actor.create", registered, nil); err != nil {
		s.logger.Error("publish actor.create event failed", "actor", registered.URI, "error", err)
	}
	raw, session, actor, err := s.auth.Login(r.Context(), input.Username, input.Password, userAgent(r), clientIP(r))
	if err != nil {
		s.mapError(w, "login after register", err)
		return
	}
	s.setSessionCookie(w, raw, session.ExpiresAt)
	writeJSON(w, http.StatusCreated, map[string]any{
		"actor":     actorDTO(actor),
		"csrfToken": session.CSRFToken,
		"expiresAt": session.ExpiresAt,
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := decodeJSON(w, r, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	raw, session, actor, err := s.auth.LoginWithCode(r.Context(), input.Username, input.Password, input.Code, userAgent(r), clientIP(r))
	if err != nil {
		if errors.Is(err, auth.ErrTOTPRequired) {
			writeError(w, http.StatusUnauthorized, "totp_required", "two-factor authentication code required")
			return
		}
		s.mapError(w, "login", err)
		return
	}
	s.setSessionCookie(w, raw, session.ExpiresAt)
	writeJSON(w, http.StatusOK, map[string]any{
		"actor":     actorDTO(actor),
		"csrfToken": session.CSRFToken,
		"expiresAt": session.ExpiresAt,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(s.cfg.SessionCookieName); err == nil && cookie.Value != "" {
		_ = s.auth.Logout(r.Context(), cookie.Value)
	}
	s.clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	resp := map[string]any{
		"actor":    actorDTO(*state.Actor),
		"viaToken": state.ViaToken,
	}
	if email, err := s.auth.GetEmail(r.Context(), state.Actor.ID); err == nil {
		resp["email"] = email
		if verified, verifyErr := s.auth.EmailVerified(r.Context(), state.Actor.ID); verifyErr == nil {
			resp["emailVerified"] = verified
		}
	}
	if state.Session != nil {
		resp["csrfToken"] = state.Session.CSRFToken
		resp["expiresAt"] = state.Session.ExpiresAt
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSetEmail(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		Email string `json:"email"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	email, err := s.auth.SetEmail(r.Context(), state.Actor.ID, input.Email, state.Actor.URI, clientIP(r))
	if err != nil {
		s.mapError(w, "set email", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"email": email})
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := decodeJSON(w, r, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	keepSession := ""
	if state.Session != nil {
		keepSession = state.Session.ID
	}
	if err := s.auth.ChangePassword(r.Context(), state.Actor.ID, input.CurrentPassword, input.NewPassword, keepSession, state.Actor.URI, clientIP(r)); err != nil {
		s.mapError(w, "change password", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRequestPasswordReset(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Email string `json:"email"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	rawToken, actorURI, err := s.auth.RequestPasswordReset(r.Context(), input.Email)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "invalid email address")
		return
	}
	response := map[string]any{
		"message": "If an account with that email exists, a password reset link has been sent.",
	}
	if rawToken != "" {
		if s.auth.SMTPConfigured() {
			if err := s.auth.SendPasswordResetEmail(input.Email, rawToken); err != nil {
				s.logger.Error("send password reset email", "actor", actorURI, "error", err)
			}
		} else if !s.cfg.PasswordResetReturnToken {
			s.logger.Warn("password reset token created but SMTP is not configured", "actor", actorURI)
		}
		if s.cfg.PasswordResetReturnToken {
			response["resetToken"] = rawToken
		}
	}
	writeJSON(w, http.StatusAccepted, response)
}

func (s *Server) handleConfirmPasswordReset(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Token       string `json:"token"`
		NewPassword string `json:"newPassword"`
	}
	if err := decodeJSON(w, r, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	if err := s.auth.ResetPassword(r.Context(), input.Token, input.NewPassword, clientIP(r)); err != nil {
		if errors.Is(err, auth.ErrInvalidToken) {
			writeError(w, http.StatusUnprocessableEntity, "invalid_token", "reset link is invalid or has expired")
			return
		}
		s.mapError(w, "confirm password reset", err)
		return
	}
	s.clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleInstance(w http.ResponseWriter, r *http.Request) {
	relayState, _ := s.relayRuntime()
	writeJSON(w, http.StatusOK, map[string]any{
		"name":                 s.effectiveInstanceName(),
		"domain":               s.cfg.Domain(),
		"origin":               s.cfg.ExternalOrigin(),
		"version":              Version,
		"protocol":             "np/1",
		"registrationEnabled":  s.effectiveRegistrationEnabled(),
		"relayUrl":             relayState.URL,
		"relayEnabled":         relayState.URL != "",
		"relayTokenConfigured": relayState.TokenConfigured,
	})
}

func (s *Server) handleUserProfile(w http.ResponseWriter, r *http.Request) {
	username := strings.ToLower(strings.TrimSpace(r.PathValue("username")))
	actor, err := s.actors.GetActorByUsername(r.Context(), s.db.Pool, s.cfg.Domain(), username)
	if err != nil || actor.Kind != "local" || actor.DeletedAt != nil {
		writeError(w, http.StatusNotFound, "not_found", "user not found")
		return
	}
	state, ok := s.optionalActorForAPI(w, r)
	if !ok {
		return
	}
	repos, err := s.repos.ListOwnedByUsernameForViewer(r.Context(), username, state.Actor)
	if err != nil {
		s.writeInternalError(w, "list user repositories", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"actor":        actorDTO(actor),
		"repositories": repos,
	})
}

func (s *Server) handleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		DisplayName string `json:"displayName"`
		Bio         string `json:"bio"`
		AvatarURL   string `json:"avatarUrl"`
	}
	if err := decodeJSON(w, r, &input, 32<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	input.DisplayName = strings.TrimSpace(input.DisplayName)
	input.Bio = strings.TrimSpace(input.Bio)
	input.AvatarURL = strings.TrimSpace(input.AvatarURL)
	if utf8.RuneCountInString(input.DisplayName) > 100 {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "display name must be at most 100 characters")
		return
	}
	if utf8.RuneCountInString(input.Bio) > 1000 {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "bio must be at most 1000 characters")
		return
	}
	if input.AvatarURL != "" {
		if len(input.AvatarURL) > 500 {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", "avatar URL is too long")
			return
		}
		u, err := url.Parse(input.AvatarURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", "avatar URL must be an http(s) URL")
			return
		}
	}
	if input.DisplayName == "" {
		input.DisplayName = state.Actor.Username
	}
	if err := s.actors.UpdateProfile(r.Context(), s.db.Pool, state.Actor.ID, input.DisplayName, input.Bio, input.AvatarURL); err != nil {
		s.writeInternalError(w, "update profile", err)
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "actor.update_profile", TargetType: "actor", TargetID: state.Actor.ID,
		IPAddress: clientIP(r),
	})
	updated, err := s.actors.GetActorByID(r.Context(), s.db.Pool, state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "reload profile", err)
		return
	}
	if err := s.fed.PublishActorEvent(r.Context(), "actor.update", updated, nil); err != nil {
		s.logger.Error("publish actor.update event failed", "actor", updated.URI, "error", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"actor": actorDTO(updated)})
}

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	tokens, err := s.auth.ListAPITokens(r.Context(), state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "list tokens", err)
		return
	}
	if tokens == nil {
		tokens = []auth.APIToken{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		Name          string   `json:"name"`
		Scopes        []string `json:"scopes"`
		ExpiresInDays int      `json:"expiresInDays"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	raw, token, err := s.auth.CreateAPIToken(r.Context(), state.Actor.ID, input.Name, input.Scopes, input.ExpiresInDays)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "token.create", TargetType: "api_token", TargetID: token.ID, IPAddress: clientIP(r),
	})
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":    raw,
		"metadata": token,
	})
}

func (s *Server) handleRevokeToken(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.auth.RevokeAPIToken(r.Context(), state.Actor.ID, id); err != nil {
		if errors.Is(err, auth.ErrTokenNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "token not found")
			return
		}
		s.writeInternalError(w, "revoke token", err)
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "token.revoke", TargetType: "api_token", TargetID: id, IPAddress: clientIP(r),
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDashboardRepos(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	repos, err := s.repos.ListAccessible(r.Context(), state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "list dashboard repositories", err)
		return
	}
	for i := range repos {
		role, _ := s.repos.RoleFor(r.Context(), s.db.Pool, repos[i], state.Actor)
		repos[i].ViewerRole = string(role)
	}
	writeJSON(w, http.StatusOK, map[string]any{"repositories": repos})
}

func (s *Server) handleExploreRepos(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	var (
		repos []repository.Repository
		err   error
	)
	if query != "" {
		repos, err = s.repos.SearchPublic(r.Context(), query, limit, offset)
	} else {
		repos, err = s.repos.ListPublic(r.Context(), limit, offset)
	}
	if err != nil {
		s.writeInternalError(w, "list public repositories", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repositories": repos, "query": query})
}
