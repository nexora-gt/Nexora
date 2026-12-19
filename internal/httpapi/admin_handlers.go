package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

func (s *Server) handleRotateMasterKey(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	newKeyID, backupPath, err := s.keyring.Rotate()
	if err != nil {
		s.writeInternalError(w, "rotate master key", err)
		return
	}
	reencrypted, err := identity.ReencryptStoredKeys(r.Context(), s.db, s.keyring)
	if err != nil {
		s.logger.Error("master key rotated but stored key re-encryption failed; old keys remain in the keyring", "newKeyId", newKeyID, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error": map[string]any{
				"code":    "reencrypt_failed",
				"message": "master key rotated; re-encryption failed and will be retried on the next rotation",
			},
			"keyId": newKeyID,
		})
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "instance.master_key.rotate", TargetType: "instance", TargetID: s.cfg.ExternalOrigin(),
		Metadata: map[string]any{"keyId": newKeyID, "reencrypted": reencrypted}, IPAddress: clientIP(r),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"keyId":       newKeyID,
		"backupPath":  backupPath,
		"reencrypted": reencrypted,
	})
}

type adminUser struct {
	ID          string    `json:"id"`
	URI         string    `json:"uri"`
	Username    string    `json:"username"`
	DisplayName string    `json:"displayName"`
	IsAdmin     bool      `json:"isAdmin"`
	Disabled    bool      `json:"disabled"`
	CreatedAt   time.Time `json:"createdAt"`
}

func (s *Server) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT id::text, uri, username, display_name, is_admin, deleted_at IS NOT NULL, created_at
		FROM actors
		WHERE kind = 'local'
		ORDER BY created_at`)
	if err != nil {
		s.writeInternalError(w, "list admin users", err)
		return
	}
	defer rows.Close()
	users := []adminUser{}
	for rows.Next() {
		var u adminUser
		if err := rows.Scan(&u.ID, &u.URI, &u.Username, &u.DisplayName, &u.IsAdmin, &u.Disabled, &u.CreatedAt); err != nil {
			s.writeInternalError(w, "scan admin user", err)
			return
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		s.writeInternalError(w, "list admin users", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

func (s *Server) handleAdminUpdateUser(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	username := strings.ToLower(strings.TrimSpace(r.PathValue("username")))
	var input struct {
		IsAdmin  *bool `json:"isAdmin"`
		Disabled *bool `json:"disabled"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	if input.IsAdmin == nil && input.Disabled == nil {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "isAdmin or disabled is required")
		return
	}
	var result map[string]any
	err := storage.WithTx(r.Context(), s.db.Pool, func(tx pgx.Tx) error {
		var targetID, targetURI string
		var isAdmin bool
		var deletedAt *time.Time
		err := tx.QueryRow(r.Context(), `
			SELECT id::text, uri, is_admin, deleted_at
			FROM actors
			WHERE instance_domain = $1 AND username = $2 AND kind = 'local'
			FOR UPDATE`, s.cfg.Domain(), username).Scan(&targetID, &targetURI, &isAdmin, &deletedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.ErrNotFound
		}
		if err != nil {
			return err
		}
		newAdmin := isAdmin
		if input.IsAdmin != nil {
			newAdmin = *input.IsAdmin
		}
		newDisabled := deletedAt != nil
		if input.Disabled != nil {
			newDisabled = *input.Disabled
		}
		if targetID == state.Actor.ID {
			if newDisabled {
				return fmt.Errorf("%w: you cannot disable your own account", storage.ErrInvalidInput)
			}
			if !newAdmin {
				return fmt.Errorf("%w: you cannot remove your own administrator role", storage.ErrInvalidInput)
			}
		}
		if isAdmin && (!newAdmin || newDisabled) {
			var others int
			if err := tx.QueryRow(r.Context(), `
				SELECT count(*) FROM actors
				WHERE kind = 'local' AND is_admin AND deleted_at IS NULL AND instance_domain = $1 AND id <> $2`,
				s.cfg.Domain(), targetID).Scan(&others); err != nil {
				return err
			}
			if others == 0 {
				return fmt.Errorf("%w: at least one active instance administrator is required", storage.ErrInvalidInput)
			}
		}
		if _, err := tx.Exec(r.Context(), `
			UPDATE actors
			SET is_admin = $2,
			    deleted_at = CASE WHEN $3 THEN COALESCE(deleted_at, now()) ELSE NULL END,
			    updated_at = now()
			WHERE id = $1`, targetID, newAdmin, newDisabled); err != nil {
			return err
		}
		if newDisabled {
			if _, err := tx.Exec(r.Context(), `DELETE FROM sessions WHERE actor_id = $1`, targetID); err != nil {
				return err
			}
			if _, err := tx.Exec(r.Context(), `
				UPDATE api_tokens SET revoked_at = now() WHERE actor_id = $1 AND revoked_at IS NULL`, targetID); err != nil {
				return err
			}
		}
		if err := storage.Audit(r.Context(), tx, storage.AuditEntry{
			ActorURI: state.Actor.URI, Action: "admin.user.update", TargetType: "actor", TargetID: targetURI,
			Metadata:  map[string]any{"username": username, "isAdmin": newAdmin, "disabled": newDisabled},
			IPAddress: clientIP(r),
		}); err != nil {
			return err
		}
		result = map[string]any{
			"id":       targetID,
			"uri":      targetURI,
			"username": username,
			"isAdmin":  newAdmin,
			"disabled": newDisabled,
		}
		return nil
	})
	if err != nil {
		s.mapError(w, "update admin user", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": result})
}

type adminAuditEntry struct {
	ID         string          `json:"id"`
	ActorURI   string          `json:"actor"`
	Action     string          `json:"action"`
	TargetType string          `json:"targetType"`
	TargetID   string          `json:"targetId"`
	Metadata   json.RawMessage `json:"metadata"`
	IPAddress  string          `json:"ipAddress,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
}

func (s *Server) handleAdminAudit(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	limit := parsePositiveInt(r.URL.Query().Get("limit"), 50, 200)
	query := `SELECT id::text, actor_uri, action, target_type, target_id, metadata, ip_address, created_at FROM audit_logs`
	args := []any{}
	if action := strings.TrimSpace(r.URL.Query().Get("action")); action != "" {
		args = append(args, action)
		query += ` WHERE action = $` + itoa(len(args))
	}
	args = append(args, limit)
	query += ` ORDER BY created_at DESC LIMIT $` + itoa(len(args))
	rows, err := s.db.Pool.Query(r.Context(), query, args...)
	if err != nil {
		s.writeInternalError(w, "list audit logs", err)
		return
	}
	defer rows.Close()
	entries := []adminAuditEntry{}
	for rows.Next() {
		var e adminAuditEntry
		var metadata []byte
		if err := rows.Scan(&e.ID, &e.ActorURI, &e.Action, &e.TargetType, &e.TargetID, &metadata, &e.IPAddress, &e.CreatedAt); err != nil {
			s.writeInternalError(w, "scan audit log", err)
			return
		}
		if json.Valid(metadata) {
			e.Metadata = json.RawMessage(metadata)
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		s.writeInternalError(w, "list audit logs", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

type adminDelivery struct {
	ID             string     `json:"id"`
	EventID        string     `json:"eventId"`
	EventType      string     `json:"eventType"`
	Kind           string     `json:"kind"`
	Actor          string     `json:"actor"`
	Origin         string     `json:"origin"`
	Object         string     `json:"object"`
	Visibility     string     `json:"visibility"`
	TargetOrigin   string     `json:"targetOrigin"`
	Status         string     `json:"status"`
	Attempts       int        `json:"attempts"`
	NextAttemptAt  time.Time  `json:"nextAttemptAt"`
	LastStatusCode *int       `json:"lastStatusCode,omitempty"`
	LastError      string     `json:"lastError,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	DeliveredAt    *time.Time `json:"deliveredAt,omitempty"`
}

func (s *Server) handleAdminDeliveries(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	limit := parsePositiveInt(r.URL.Query().Get("limit"), 50, 200)
	query := `
		SELECT d.id::text, o.event_id, o.event_type, o.kind, o.actor_uri, o.origin,
		       o.object_uri, o.visibility, d.target_origin, d.status, d.attempts,
		       d.next_attempt_at, d.last_status_code, d.last_error,
		       d.created_at, d.updated_at, d.delivered_at
		FROM deliveries d
		JOIN outbox_events o ON o.id = d.event_id`
	args := []any{}
	if status := strings.TrimSpace(r.URL.Query().Get("status")); status != "" {
		args = append(args, status)
		query += ` WHERE d.status = $` + itoa(len(args))
	}
	args = append(args, limit)
	query += ` ORDER BY d.updated_at DESC LIMIT $` + itoa(len(args))
	rows, err := s.db.Pool.Query(r.Context(), query, args...)
	if err != nil {
		s.writeInternalError(w, "list deliveries", err)
		return
	}
	defer rows.Close()
	deliveries := []adminDelivery{}
	for rows.Next() {
		var d adminDelivery
		if err := rows.Scan(&d.ID, &d.EventID, &d.EventType, &d.Kind, &d.Actor, &d.Origin,
			&d.Object, &d.Visibility, &d.TargetOrigin, &d.Status, &d.Attempts,
			&d.NextAttemptAt, &d.LastStatusCode, &d.LastError,
			&d.CreatedAt, &d.UpdatedAt, &d.DeliveredAt); err != nil {
			s.writeInternalError(w, "scan delivery", err)
			return
		}
		deliveries = append(deliveries, d)
	}
	if err := rows.Err(); err != nil {
		s.writeInternalError(w, "list deliveries", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": deliveries})
}

func (s *Server) handleAdminRetryDelivery(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if _, err := uuid.Parse(id); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "invalid delivery id")
		return
	}
	tag, err := s.db.Pool.Exec(r.Context(), `
		UPDATE deliveries
		SET status = 'pending', attempts = 0, next_attempt_at = now(),
		    last_error = '', updated_at = now()
		WHERE id = $1 AND status IN ('dead', 'failed')`, id)
	if err != nil {
		s.writeInternalError(w, "retry delivery", err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "not_found", "retryable delivery not found")
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "federation.delivery.retry", TargetType: "delivery", TargetID: id,
		IPAddress: clientIP(r),
	})
	s.fed.Wake()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAdminStats(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var (
		users, publicRepos, privateRepos, issues, openPRs, mergedPRs    int
		pendingDeliveries, deadDeliveries, processedInbox, activeGrants int
	)
	err := s.db.Pool.QueryRow(r.Context(), `
		SELECT
			(SELECT count(*) FROM actors WHERE kind = 'local' AND deleted_at IS NULL),
			(SELECT count(*) FROM repositories WHERE deleted_at IS NULL AND visibility = 'public'),
			(SELECT count(*) FROM repositories WHERE deleted_at IS NULL AND visibility = 'private'),
			(SELECT count(*) FROM issues WHERE deleted_at IS NULL),
			(SELECT count(*) FROM pull_requests WHERE state = 'open'),
			(SELECT count(*) FROM pull_requests WHERE state = 'merged'),
			(SELECT count(*) FROM deliveries WHERE status = 'pending'),
			(SELECT count(*) FROM deliveries WHERE status = 'dead'),
			(SELECT count(*) FROM inbox_events WHERE status = 'processed'),
			(SELECT count(*) FROM remote_repository_grants
			 WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()))`,
	).Scan(&users, &publicRepos, &privateRepos, &issues, &openPRs, &mergedPRs,
		&pendingDeliveries, &deadDeliveries, &processedInbox, &activeGrants)
	if err != nil {
		s.writeInternalError(w, "admin stats", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"users":               users,
		"publicRepositories":  publicRepos,
		"privateRepositories": privateRepos,
		"issues":              issues,
		"openPullRequests":    openPRs,
		"mergedPullRequests":  mergedPRs,
		"pendingDeliveries":   pendingDeliveries,
		"deadDeliveries":      deadDeliveries,
		"processedInbox":      processedInbox,
		"activeRemoteGrants":  activeGrants,
	})
}
