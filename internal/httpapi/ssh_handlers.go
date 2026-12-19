package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/ssh"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

type sshKeyResponse struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	KeyType     string     `json:"keyType"`
	Fingerprint string     `json:"fingerprint"`
	PublicKey   string     `json:"publicKey"`
	CreatedAt   time.Time  `json:"createdAt"`
	LastUsedAt  *time.Time `json:"lastUsedAt,omitempty"`
}

func (s *Server) handleListSSHKeys(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT id::text, name, key_type, fingerprint, public_key, created_at, last_used_at
		FROM ssh_keys
		WHERE actor_id = $1 AND revoked_at IS NULL
		ORDER BY created_at DESC`, state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "list ssh keys", err)
		return
	}
	defer rows.Close()
	keys := []sshKeyResponse{}
	for rows.Next() {
		var k sshKeyResponse
		if err := rows.Scan(&k.ID, &k.Name, &k.KeyType, &k.Fingerprint, &k.PublicKey, &k.CreatedAt, &k.LastUsedAt); err != nil {
			s.writeInternalError(w, "scan ssh key", err)
			return
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		s.writeInternalError(w, "list ssh keys", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (s *Server) handleCreateSSHKey(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		Name      string `json:"name"`
		PublicKey string `json:"publicKey"`
	}
	if err := decodeJSON(w, r, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 100 {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "key name must be 1-100 characters")
		return
	}
	publicKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(input.PublicKey)))
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "invalid SSH public key")
		return
	}
	fingerprint := ssh.FingerprintSHA256(publicKey)
	canonical := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(publicKey)))
	key := sshKeyResponse{
		ID:          identity.NewID(),
		Name:        input.Name,
		KeyType:     publicKey.Type(),
		Fingerprint: fingerprint,
		PublicKey:   canonical,
		CreatedAt:   time.Now().UTC(),
	}
	// Fingerprint uniqueness prevents the same key from being attached to
	// multiple accounts.
	_, err = s.db.Pool.Exec(r.Context(), `
		INSERT INTO ssh_keys (id, actor_id, name, public_key, fingerprint, key_type, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		key.ID, state.Actor.ID, key.Name, key.PublicKey, key.Fingerprint, key.KeyType, key.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			writeError(w, http.StatusConflict, "conflict", "this SSH key is already registered")
			return
		}
		s.writeInternalError(w, "create ssh key", err)
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "ssh_key.create", TargetType: "ssh_key", TargetID: key.ID,
		Metadata: map[string]any{"fingerprint": key.Fingerprint}, IPAddress: clientIP(r),
	})
	writeJSON(w, http.StatusCreated, key)
}

func (s *Server) handleDeleteSSHKey(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	tag, err := s.db.Pool.Exec(r.Context(), `
		UPDATE ssh_keys SET revoked_at = now()
		WHERE id::text = $1 AND actor_id = $2 AND revoked_at IS NULL`, id, state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "delete ssh key", err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "not_found", "SSH key not found")
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "ssh_key.delete", TargetType: "ssh_key", TargetID: id, IPAddress: clientIP(r),
	})
	w.WriteHeader(http.StatusNoContent)
}
