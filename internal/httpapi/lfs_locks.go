package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

type lfsLock struct {
	ID            string    `json:"-"`
	RepositoryID  string    `json:"-"`
	Path          string    `json:"path"`
	OwnerActorURI string    `json:"-"`
	OwnerName     string    `json:"-"`
	LockedAt      time.Time `json:"-"`
}

type lfsLockOwner struct {
	Name string `json:"name"`
}

type lfsLockDTO struct {
	ID       string       `json:"id"`
	Path     string       `json:"path"`
	Owner    lfsLockOwner `json:"owner"`
	LockedAt string       `json:"locked_at"`
}

func (l lfsLock) dto() lfsLockDTO {
	return lfsLockDTO{
		ID:       l.ID,
		Path:     l.Path,
		Owner:    lfsLockOwner{Name: l.OwnerName},
		LockedAt: l.LockedAt.UTC().Format(time.RFC3339),
	}
}

func scanLFSLock(row pgx.Row) (lfsLock, error) {
	var lock lfsLock
	err := row.Scan(&lock.ID, &lock.RepositoryID, &lock.Path, &lock.OwnerActorURI, &lock.OwnerName, &lock.LockedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return lfsLock{}, storage.ErrNotFound
	}
	return lock, err
}

func normalizeLFSLockPath(raw string) (string, error) {
	path := strings.TrimSpace(raw)
	path = strings.TrimPrefix(path, "/")
	if path == "" || len(path) > 1024 {
		return "", fmt.Errorf("%w: lock path must be 1-1024 characters", storage.ErrInvalidInput)
	}
	if strings.ContainsAny(path, "\x00\r\n\\") {
		return "", fmt.Errorf("%w: lock path contains invalid characters", storage.ErrInvalidInput)
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == ".." {
			return "", fmt.Errorf("%w: lock path must not contain ..", storage.ErrInvalidInput)
		}
	}
	return path, nil
}

func (s *Server) handleLFSLocks(w http.ResponseWriter, r *http.Request, repo repository.Repository, actor *identity.Actor, suffix string, requireRead, requireWrite func() bool) {
	if suffix == "/info/lfs/locks" {
		switch r.Method {
		case http.MethodGet:
			if !requireRead() {
				return
			}
			s.handleLFSListLocks(w, r, repo)
		case http.MethodPost:
			if !requireWrite() {
				return
			}
			s.handleLFSCreateLock(w, r, repo, actor)
		default:
			writeLFSError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}

	rest := strings.TrimPrefix(suffix, "/info/lfs/locks/")
	if rest == "verify" {
		if r.Method != http.MethodPost {
			writeLFSError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !requireRead() {
			return
		}
		s.handleLFSVerifyLocks(w, r, repo, actor)
		return
	}
	if strings.HasSuffix(rest, "/unlock") {
		lockID := strings.TrimSuffix(rest, "/unlock")
		if lockID == "" || strings.Contains(lockID, "/") {
			writeLFSError(w, http.StatusNotFound, "not found")
			return
		}
		if r.Method != http.MethodPost {
			writeLFSError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if !requireWrite() {
			return
		}
		s.handleLFSUnlock(w, r, repo, actor, lockID)
		return
	}
	writeLFSError(w, http.StatusNotFound, "not found")
}

func (s *Server) handleLFSListLocks(w http.ResponseWriter, r *http.Request, repo repository.Repository) {
	args := []any{repo.ID}
	where := []string{"repository_id = $1"}
	if rawPath := strings.TrimSpace(r.URL.Query().Get("path")); rawPath != "" {
		lockPath, err := normalizeLFSLockPath(rawPath)
		if err != nil {
			writeLFSError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		args = append(args, lockPath)
		where = append(where, fmt.Sprintf("path = $%d", len(args)))
	}
	if lockID := strings.TrimSpace(r.URL.Query().Get("id")); lockID != "" {
		args = append(args, lockID)
		where = append(where, fmt.Sprintf("id::text = $%d", len(args)))
	}
	limit := 100
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil || parsed <= 0 {
			writeLFSError(w, http.StatusUnprocessableEntity, "limit must be a positive integer")
			return
		}
		limit = parsed
	}
	if limit > 1000 {
		limit = 1000
	}
	offset, ok := decodeLFSCursor(r.URL.Query().Get("cursor"))
	if !ok {
		writeLFSError(w, http.StatusUnprocessableEntity, "invalid cursor")
		return
	}
	args = append(args, limit+1, offset)
	query := `SELECT id::text, repository_id::text, path, owner_actor_uri, owner_name, locked_at
		FROM lfs_locks WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY locked_at, id LIMIT $` + strconv.Itoa(len(args)-1) + ` OFFSET $` + strconv.Itoa(len(args))
	rows, err := s.db.Pool.Query(r.Context(), query, args...)
	if err != nil {
		s.writeInternalError(w, "list lfs locks", err)
		return
	}
	defer rows.Close()
	locks := make([]lfsLockDTO, 0)
	for rows.Next() {
		lock, err := scanLFSLock(rows)
		if err != nil {
			s.writeInternalError(w, "scan lfs lock", err)
			return
		}
		locks = append(locks, lock.dto())
	}
	if err := rows.Err(); err != nil {
		s.writeInternalError(w, "scan lfs locks", err)
		return
	}
	resp := map[string]any{"locks": locks}
	if len(locks) > limit {
		locks = locks[:limit]
		resp["locks"] = locks
		resp["next_cursor"] = encodeLFSCursor(offset + limit)
	}
	writeLFSJSON(w, http.StatusOK, resp)
}

func (s *Server) handleLFSCreateLock(w http.ResponseWriter, r *http.Request, repo repository.Repository, actor *identity.Actor) {
	if actor == nil {
		writeLFSError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var input struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeLFSError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	lockPath, err := normalizeLFSLockPath(input.Path)
	if err != nil {
		writeLFSError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	now := time.Now().UTC()
	lock := lfsLock{
		ID:            identity.NewID(),
		RepositoryID:  repo.ID,
		Path:          lockPath,
		OwnerActorURI: actor.URI,
		OwnerName:     actor.Username,
		LockedAt:      now,
	}
	if lock.OwnerName == "" {
		lock.OwnerName = actor.URI
	}
	err = storage.WithTx(r.Context(), s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), `
			INSERT INTO lfs_locks (id, repository_id, path, owner_actor_uri, owner_actor_id, owner_name, locked_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			lock.ID, lock.RepositoryID, lock.Path, lock.OwnerActorURI, actor.ID, lock.OwnerName, lock.LockedAt); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return storage.ErrConflict
			}
			return err
		}
		return storage.Audit(r.Context(), tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "lfs.lock.create", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"path": lock.Path, "lockId": lock.ID}, IPAddress: clientIP(r),
		})
	})
	if errors.Is(err, storage.ErrConflict) {
		existing, lookupErr := scanLFSLock(s.db.Pool.QueryRow(r.Context(), `
			SELECT id::text, repository_id::text, path, owner_actor_uri, owner_name, locked_at
			FROM lfs_locks WHERE repository_id = $1 AND path = $2`, repo.ID, lock.Path))
		if lookupErr == nil {
			writeLFSJSON(w, http.StatusConflict, map[string]any{"message": "lock already exists", "lock": existing.dto()})
			return
		}
		writeLFSError(w, http.StatusConflict, "lock already exists")
		return
	}
	if err != nil {
		s.writeInternalError(w, "create lfs lock", err)
		return
	}
	writeLFSJSON(w, http.StatusCreated, map[string]any{"lock": lock.dto()})
}

func (s *Server) handleLFSVerifyLocks(w http.ResponseWriter, r *http.Request, repo repository.Repository, actor *identity.Actor) {
	var input struct {
		Cursor string `json:"cursor"`
		Limit  int    `json:"limit"`
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 8<<10))
	if err != nil {
		writeLFSError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &input); err != nil {
			writeLFSError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	limit := input.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	offset, ok := decodeLFSCursor(input.Cursor)
	if !ok {
		writeLFSError(w, http.StatusUnprocessableEntity, "invalid cursor")
		return
	}
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT id::text, repository_id::text, path, owner_actor_uri, owner_name, locked_at
		FROM lfs_locks WHERE repository_id = $1
		ORDER BY locked_at, id LIMIT $2 OFFSET $3`, repo.ID, limit+1, offset)
	if err != nil {
		s.writeInternalError(w, "verify lfs locks", err)
		return
	}
	defer rows.Close()
	ours := make([]lfsLockDTO, 0)
	theirs := make([]lfsLockDTO, 0)
	total := 0
	for rows.Next() {
		lock, err := scanLFSLock(rows)
		if err != nil {
			s.writeInternalError(w, "scan lfs lock", err)
			return
		}
		total++
		if total > limit {
			continue
		}
		item := lock.dto()
		if actor != nil && (lock.OwnerActorURI == actor.URI || (actor.Username != "" && lock.OwnerName == actor.Username)) {
			ours = append(ours, item)
		} else {
			theirs = append(theirs, item)
		}
	}
	if err := rows.Err(); err != nil {
		s.writeInternalError(w, "scan lfs locks", err)
		return
	}
	resp := map[string]any{"ours": ours, "theirs": theirs}
	if total > limit {
		resp["next_cursor"] = encodeLFSCursor(offset + limit)
	}
	writeLFSJSON(w, http.StatusOK, resp)
}

func (s *Server) handleLFSUnlock(w http.ResponseWriter, r *http.Request, repo repository.Repository, actor *identity.Actor, lockID string) {
	if actor == nil {
		writeLFSError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var input struct {
		Force bool `json:"force"`
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 8<<10))
	if err != nil {
		writeLFSError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &input); err != nil {
			writeLFSError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	lock, err := scanLFSLock(s.db.Pool.QueryRow(r.Context(), `
		SELECT id::text, repository_id::text, path, owner_actor_uri, owner_name, locked_at
		FROM lfs_locks WHERE repository_id = $1 AND id::text = $2`, repo.ID, lockID))
	if errors.Is(err, storage.ErrNotFound) {
		writeLFSError(w, http.StatusNotFound, "lock not found")
		return
	}
	if err != nil {
		s.writeInternalError(w, "load lfs lock", err)
		return
	}
	role, err := s.repos.AuthorizeWrite(r.Context(), repo, actor)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) || errors.Is(err, permission.ErrForbidden) {
			writeLFSError(w, http.StatusForbidden, "access denied")
		} else {
			writeLFSError(w, http.StatusInternalServerError, "internal error")
		}
		return
	}
	isOwner := lock.OwnerActorURI == actor.URI || (actor.Username != "" && lock.OwnerName == actor.Username)
	if !isOwner && !(input.Force && role.CanAdmin(actor.IsLocal())) {
		writeLFSError(w, http.StatusForbidden, "lock belongs to another user")
		return
	}
	err = storage.WithTx(r.Context(), s.db.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(r.Context(), `DELETE FROM lfs_locks WHERE id = $1 AND repository_id = $2`, lock.ID, repo.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return storage.ErrNotFound
		}
		return storage.Audit(r.Context(), tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "lfs.lock.unlock", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"path": lock.Path, "lockId": lock.ID, "force": input.Force}, IPAddress: clientIP(r),
		})
	})
	if errors.Is(err, storage.ErrNotFound) {
		writeLFSError(w, http.StatusNotFound, "lock not found")
		return
	}
	if err != nil {
		s.writeInternalError(w, "unlock lfs lock", err)
		return
	}
	writeLFSJSON(w, http.StatusOK, map[string]any{"lock": lock.dto()})
}

func encodeLFSCursor(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(offset)))
}

func decodeLFSCursor(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, true
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, false
	}
	offset, err := strconv.Atoi(string(decoded))
	if err != nil || offset < 0 {
		return 0, false
	}
	return offset, true
}
