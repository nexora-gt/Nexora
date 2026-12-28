package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"nexora.dev/nexora/internal/storage"
)

type instanceSettingsDTO struct {
	InstanceName        string    `json:"instanceName"`
	RegistrationEnabled bool      `json:"registrationEnabled"`
	UpdatedAt           time.Time `json:"updatedAt,omitempty"`
	UpdatedBy           string    `json:"updatedBy,omitempty"`
}

func (s *Server) effectiveInstanceName() string {
	s.instanceMu.RLock()
	defer s.instanceMu.RUnlock()
	if s.instanceName != "" {
		return s.instanceName
	}
	return s.cfg.InstanceName
}

func (s *Server) effectiveRegistrationEnabled() bool {
	s.instanceMu.RLock()
	defer s.instanceMu.RUnlock()
	return s.registrationOn
}

func (s *Server) loadInstanceSettings(ctx context.Context) error {
	var name string
	var reg *bool
	var updatedAt time.Time
	var updatedBy string
	err := s.db.Pool.QueryRow(ctx, `
		SELECT instance_name, registration_enabled, updated_at, updated_by_actor_uri
		FROM instance_settings WHERE id = 1`).Scan(&name, &reg, &updatedAt, &updatedBy)
	if err != nil {
		return nil
	}
	s.instanceMu.Lock()
	if strings.TrimSpace(name) != "" {
		s.instanceName = strings.TrimSpace(name)
	}
	if reg != nil {
		s.registrationOn = *reg
	}
	s.instanceMu.Unlock()
	if reg != nil {
		s.auth.SetRegistrationEnabled(*reg)
	}
	return nil
}

func (s *Server) handleGetInstanceSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	dto := instanceSettingsDTO{
		InstanceName:        s.effectiveInstanceName(),
		RegistrationEnabled: s.effectiveRegistrationEnabled(),
	}
	_ = s.db.Pool.QueryRow(r.Context(), `
		SELECT updated_at, updated_by_actor_uri FROM instance_settings WHERE id = 1`).Scan(&dto.UpdatedAt, &dto.UpdatedBy)
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) handleUpdateInstanceSettings(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var input struct {
		InstanceName        *string `json:"instanceName"`
		RegistrationEnabled *bool   `json:"registrationEnabled"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	name := s.effectiveInstanceName()
	registration := s.effectiveRegistrationEnabled()
	if input.InstanceName != nil {
		name = strings.TrimSpace(*input.InstanceName)
		if name == "" || len(name) > 100 {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", "instanceName must be 1-100 characters")
			return
		}
	}
	if input.RegistrationEnabled != nil {
		registration = *input.RegistrationEnabled
	}
	if _, err := s.db.Pool.Exec(r.Context(), `
		INSERT INTO instance_settings (id, instance_name, registration_enabled, updated_by_actor_uri, updated_at)
		VALUES (1, $1, $2, $3, now())
		ON CONFLICT (id) DO UPDATE SET
			instance_name = EXCLUDED.instance_name,
			registration_enabled = EXCLUDED.registration_enabled,
			updated_by_actor_uri = EXCLUDED.updated_by_actor_uri,
			updated_at = now()`,
		name, registration, state.Actor.URI); err != nil {
		s.writeInternalError(w, "save instance settings", err)
		return
	}
	s.instanceMu.Lock()
	s.instanceName = name
	s.registrationOn = registration
	s.instanceMu.Unlock()
	s.auth.SetRegistrationEnabled(registration)
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "instance.settings.update", TargetType: "instance", TargetID: s.cfg.ExternalOrigin(),
		Metadata: map[string]any{"instanceName": name, "registrationEnabled": registration}, IPAddress: clientIP(r),
	})
	writeJSON(w, http.StatusOK, instanceSettingsDTO{
		InstanceName:        name,
		RegistrationEnabled: registration,
		UpdatedAt:           time.Now().UTC(),
		UpdatedBy:           state.Actor.URI,
	})
}
