package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/relay"
	"nexora.dev/nexora/internal/storage"
)

func normalizeRelayAdminURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("relay URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return "", errors.New("relay URL must be a valid http(s) URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("relay URL scheme must be http or https")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("relay URL must not contain a path")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("relay URL must not contain a query or fragment")
	}
	return scheme + "://" + u.Host, nil
}

// loadRelayRuntimeState applies a persisted relay configuration row over the
// config/env defaults. A row with an empty relay_url explicitly disables relay
// federation (even if the config file still names a relay).
func loadRelayRuntimeState(ctx context.Context, db *storage.DB, keyring *identity.Keyring, cfg config.Config) (config.Config, relayRuntimeState, error) {
	state := relayRuntimeState{URL: strings.TrimRight(strings.TrimSpace(cfg.RelayURL), "/"), Source: "none"}
	if state.URL != "" {
		state.Source = "config"
	}
	var relayURL string
	var sealed []byte
	var updatedBy string
	var updatedAt time.Time
	err := db.Pool.QueryRow(ctx, `
		SELECT relay_url, token_ciphertext, updated_by_actor_uri, updated_at
		FROM instance_relay_settings WHERE id = 1`).Scan(&relayURL, &sealed, &updatedBy, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return cfg, state, nil
	}
	if err != nil {
		return cfg, relayRuntimeState{}, fmt.Errorf("load relay settings: %w", err)
	}
	relayURL = strings.TrimRight(strings.TrimSpace(relayURL), "/")
	cfg.RelayURL = relayURL
	cfg.RelayToken = ""
	cfg.RelayTokenFile = ""
	if relayURL == "" {
		return cfg, relayRuntimeState{URL: "", Source: "database", UpdatedAt: &updatedAt, UpdatedBy: updatedBy}, nil
	}
	if len(sealed) > 0 {
		plain, err := keyring.DecryptBytes(sealed)
		if err != nil {
			return cfg, relayRuntimeState{}, fmt.Errorf("decrypt relay token: %w", err)
		}
		cfg.RelayToken = strings.TrimSpace(string(plain))
	}
	return cfg, relayRuntimeState{URL: relayURL, Source: "database", UpdatedAt: &updatedAt, UpdatedBy: updatedBy}, nil
}

func (s *Server) saveRelaySettings(ctx context.Context, actorURI, relayURL, token string) (time.Time, error) {
	var ciphertext []byte
	if token != "" {
		sealed, err := s.keyring.EncryptBytes([]byte(token))
		if err != nil {
			return time.Time{}, fmt.Errorf("encrypt relay token: %w", err)
		}
		ciphertext = sealed
	}
	var updatedAt time.Time
	err := s.db.Pool.QueryRow(ctx, `
		INSERT INTO instance_relay_settings (id, relay_url, token_ciphertext, updated_by_actor_uri, updated_at)
		VALUES (1, $1, $2, $3, now())
		ON CONFLICT (id) DO UPDATE SET
			relay_url = EXCLUDED.relay_url,
			token_ciphertext = EXCLUDED.token_ciphertext,
			updated_by_actor_uri = EXCLUDED.updated_by_actor_uri,
			updated_at = now()
		RETURNING updated_at`, relayURL, ciphertext, actorURI).Scan(&updatedAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("save relay settings: %w", err)
	}
	return updatedAt, nil
}

func (s *Server) relayAdminStatusMap() map[string]any {
	state, _ := s.relayRuntime()
	resp := map[string]any{
		"configured":                  state.URL != "",
		"relayUrl":                    state.URL,
		"tokenConfigured":             state.TokenConfigured,
		"registrationTokenConfigured": strings.TrimSpace(s.cfg.RelayRegistrationToken) != "",
		"source":                      state.Source,
		"instanceOrigin":              s.cfg.ExternalOrigin(),
		"instanceName":                s.cfg.InstanceName,
	}
	if state.UpdatedAt != nil {
		resp["updatedAt"] = state.UpdatedAt.UTC().Format(time.RFC3339)
		resp["updatedBy"] = state.UpdatedBy
	}
	return resp
}

func (s *Server) applyRelaySettings(relayURL, token string, state relayRuntimeState) {
	newCfg := s.cfg
	newCfg.RelayURL = relayURL
	newCfg.RelayToken = token
	newCfg.RelayTokenFile = ""
	s.applyRelayRuntime(newCfg, state)
}

func (s *Server) writeRelayOperationError(w http.ResponseWriter, err error) {
	var relayErr *relay.Error
	if errors.As(err, &relayErr) {
		switch relayErr.Code {
		case "origin_already_registered":
			writeError(w, http.StatusConflict, "origin_already_registered", "this origin is already registered on the relay; use the existing instance token or remove the instance on the relay first")
		case "invalid_registration_token":
			writeError(w, http.StatusForbidden, "invalid_registration_token", "relay registration token was rejected")
		case "instance_disabled":
			writeError(w, http.StatusForbidden, "instance_disabled", relayErr.Message)
		case "unauthorized":
			writeError(w, http.StatusForbidden, "relay_token_invalid", "relay rejected the instance token")
		default:
			writeError(w, http.StatusBadGateway, "relay_error", relayErr.Message)
		}
		return
	}
	writeError(w, http.StatusBadGateway, "relay_unreachable", "could not reach relay: "+err.Error())
}

func (s *Server) handleAdminRelayStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.relayAdminStatusMap())
}

func (s *Server) handleAdminRegisterRelay(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var input struct {
		RelayURL          string `json:"relayUrl"`
		RegistrationToken string `json:"registrationToken"`
		Name              string `json:"name"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	relayURL, err := normalizeRelayAdminURL(input.RelayURL)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
		return
	}
	registrationToken := strings.TrimSpace(input.RegistrationToken)
	if registrationToken == "" {
		registrationToken = s.cfg.RelayRegistrationToken
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = s.cfg.InstanceName
	}
	reg, err := relay.Register(r.Context(), relayURL, s.cfg.ExternalOrigin(), name, registrationToken)
	if err != nil {
		s.writeRelayOperationError(w, err)
		return
	}
	updatedAt, err := s.saveRelaySettings(r.Context(), state.Actor.URI, relayURL, reg.Token)
	if err != nil {
		s.writeInternalError(w, "save relay settings", err)
		return
	}
	s.applyRelaySettings(relayURL, reg.Token, relayRuntimeState{
		URL: relayURL, Source: "database", UpdatedAt: &updatedAt, UpdatedBy: state.Actor.URI,
	})
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "relay.register", TargetType: "instance", TargetID: s.cfg.ExternalOrigin(),
		Metadata:  map[string]any{"relayUrl": relayURL, "instanceId": reg.InstanceID, "name": reg.Name},
		IPAddress: clientIP(r),
	})
	resp := s.relayAdminStatusMap()
	resp["instanceId"] = reg.InstanceID
	resp["relay"] = reg.Relay
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAdminConfigureRelay(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var input struct {
		RelayURL string `json:"relayUrl"`
		Token    string `json:"token"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	relayURL, err := normalizeRelayAdminURL(input.RelayURL)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
		return
	}
	token := strings.TrimSpace(input.Token)
	if token == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "instance token is required")
		return
	}
	updatedAt, err := s.saveRelaySettings(r.Context(), state.Actor.URI, relayURL, token)
	if err != nil {
		s.writeInternalError(w, "save relay settings", err)
		return
	}
	s.applyRelaySettings(relayURL, token, relayRuntimeState{
		URL: relayURL, Source: "database", UpdatedAt: &updatedAt, UpdatedBy: state.Actor.URI,
	})
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "relay.configure", TargetType: "instance", TargetID: s.cfg.ExternalOrigin(),
		Metadata: map[string]any{"relayUrl": relayURL}, IPAddress: clientIP(r),
	})
	writeJSON(w, http.StatusOK, s.relayAdminStatusMap())
}

func (s *Server) handleAdminDisconnectRelay(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	updatedAt, err := s.saveRelaySettings(r.Context(), state.Actor.URI, "", "")
	if err != nil {
		s.writeInternalError(w, "save relay settings", err)
		return
	}
	s.applyRelaySettings("", "", relayRuntimeState{
		URL: "", Source: "database", UpdatedAt: &updatedAt, UpdatedBy: state.Actor.URI,
	})
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "relay.disconnect", TargetType: "instance", TargetID: s.cfg.ExternalOrigin(),
		IPAddress: clientIP(r),
	})
	writeJSON(w, http.StatusOK, s.relayAdminStatusMap())
}

func (s *Server) handleAdminRotateRelayToken(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	current, client := s.relayRuntime()
	if current.URL == "" || client == nil {
		writeError(w, http.StatusConflict, "relay_not_configured", "relay is not configured")
		return
	}
	token, err := client.Token()
	if err != nil {
		writeError(w, http.StatusConflict, "relay_token_missing", "relay instance token is not configured")
		return
	}
	newToken, err := relay.RotateToken(r.Context(), current.URL, token)
	if err != nil {
		s.writeRelayOperationError(w, err)
		return
	}
	updatedAt, err := s.saveRelaySettings(r.Context(), state.Actor.URI, current.URL, newToken)
	if err != nil {
		s.writeInternalError(w, "save relay settings", err)
		return
	}
	s.applyRelaySettings(current.URL, newToken, relayRuntimeState{
		URL: current.URL, Source: "database", UpdatedAt: &updatedAt, UpdatedBy: state.Actor.URI,
	})
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "relay.token_rotate", TargetType: "instance", TargetID: s.cfg.ExternalOrigin(),
		Metadata: map[string]any{"relayUrl": current.URL}, IPAddress: clientIP(r),
	})
	writeJSON(w, http.StatusOK, s.relayAdminStatusMap())
}
