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

type deployKeyDTO struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Fingerprint string     `json:"fingerprint"`
	ReadOnly    bool       `json:"readOnly"`
	CreatedBy   string     `json:"createdBy"`
	CreatedAt   time.Time  `json:"createdAt"`
	LastUsedAt  *time.Time `json:"lastUsedAt,omitempty"`
}

func (s *Server) handleListDeployKeys(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoAdmin(w, r, repo); !ok {
		return
	}
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT id::text, name, fingerprint, read_only, created_by_actor_uri, created_at, last_used_at
		FROM deploy_keys WHERE repository_id = $1 ORDER BY created_at`, repo.ID)
	if err != nil {
		s.writeInternalError(w, "list deploy keys", err)
		return
	}
	defer rows.Close()
	keys := []deployKeyDTO{}
	for rows.Next() {
		var k deployKeyDTO
		if err := rows.Scan(&k.ID, &k.Name, &k.Fingerprint, &k.ReadOnly, &k.CreatedBy, &k.CreatedAt, &k.LastUsedAt); err != nil {
			s.writeInternalError(w, "scan deploy key", err)
			return
		}
		keys = append(keys, k)
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (s *Server) handleCreateDeployKey(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	var input struct {
		Name      string `json:"name"`
		PublicKey string `json:"publicKey"`
		ReadOnly  *bool  `json:"readOnly"`
	}
	if err := decodeJSON(w, r, &input, 32<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	name := strings.TrimSpace(input.Name)
	if name == "" || len(name) > 100 {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "name must be 1-100 characters")
		return
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(input.PublicKey))
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "invalid OpenSSH public key")
		return
	}
	fingerprint := ssh.FingerprintSHA256(pub)
	readOnly := true
	if input.ReadOnly != nil {
		readOnly = *input.ReadOnly
	}
	id := identity.NewID()
	now := time.Now().UTC()
	_, err = s.db.Pool.Exec(r.Context(), `
		INSERT INTO deploy_keys (id, repository_id, name, public_key, fingerprint, read_only, created_by_actor_uri, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		id, repo.ID, name, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), fingerprint, readOnly, state.Actor.URI, now)
	if err != nil {
		var keyErr *pgconn.PgError
		if errors.As(err, &keyErr) && keyErr.Code == "23505" {
			writeError(w, http.StatusConflict, "deploy_key_exists", "this deploy key is already registered")
			return
		}
		s.writeInternalError(w, "create deploy key", err)
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "deploy_key.create", TargetType: "repository", TargetID: repo.ID,
		Metadata: map[string]any{"name": name, "fingerprint": fingerprint, "readOnly": readOnly}, IPAddress: clientIP(r),
	})
	writeJSON(w, http.StatusCreated, deployKeyDTO{ID: id, Name: name, Fingerprint: fingerprint, ReadOnly: readOnly, CreatedBy: state.Actor.URI, CreatedAt: now})
}

func (s *Server) handleDeleteDeployKey(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	tag, err := s.db.Pool.Exec(r.Context(), `DELETE FROM deploy_keys WHERE id::text = $1 AND repository_id = $2`, r.PathValue("id"), repo.ID)
	if err != nil {
		s.writeInternalError(w, "delete deploy key", err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "not_found", "deploy key not found")
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "deploy_key.delete", TargetType: "repository", TargetID: repo.ID,
		Metadata: map[string]any{"id": r.PathValue("id")}, IPAddress: clientIP(r),
	})
	w.WriteHeader(http.StatusNoContent)
}
