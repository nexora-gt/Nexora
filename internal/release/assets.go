package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

const maxAssetBytes = 100 << 20

const assetSelect = `
	SELECT id::text, release_id::text, name, content_type, size, download_count, uploaded_by_actor_uri, created_at, storage_path
	FROM release_assets`

func scanAsset(row pgx.Row) (Asset, error) {
	var asset Asset
	err := row.Scan(&asset.ID, &asset.ReleaseID, &asset.Name, &asset.ContentType, &asset.Size,
		&asset.DownloadCount, &asset.UploadedBy, &asset.CreatedAt, &asset.StoragePath)
	if errors.Is(err, pgx.ErrNoRows) {
		return Asset{}, storage.ErrNotFound
	}
	if err != nil {
		return Asset{}, err
	}
	return asset, nil
}

func (s *Service) loadAssets(ctx context.Context, releaseID string) ([]Asset, error) {
	rows, err := s.db.Pool.Query(ctx, assetSelect+` WHERE release_id = $1 ORDER BY name`, releaseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	assets := []Asset{}
	for rows.Next() {
		asset, err := scanAsset(rows)
		if err != nil {
			return nil, err
		}
		assets = append(assets, asset)
	}
	return assets, rows.Err()
}

func sanitizeAssetName(raw string) (string, error) {
	name := filepath.Base(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "", fmt.Errorf("%w: asset name is required", storage.ErrInvalidInput)
	}
	if len(name) > 255 || strings.ContainsAny(name, "\r\n\x00") {
		return "", fmt.Errorf("%w: asset name must be at most 255 characters", storage.ErrInvalidInput)
	}
	return name, nil
}

// UploadAsset stores a release asset file and its metadata.
func (s *Service) UploadAsset(ctx context.Context, repo repository.Repository, releaseID string, actor *identity.Actor, filename, contentType string, data io.Reader, ip string) (Asset, error) {
	if actor == nil {
		return Asset{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return Asset{}, err
	}
	rel, err := s.get(ctx, repo.ID, releaseID)
	if err != nil {
		return Asset{}, err
	}
	name, err := sanitizeAssetName(filename)
	if err != nil {
		return Asset{}, err
	}
	contentType = strings.TrimSpace(contentType)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	if len(contentType) > 200 {
		contentType = "application/octet-stream"
	}
	if s.cfg.DataDir == "" {
		return Asset{}, errors.New("data directory is not configured")
	}
	assetID := identity.NewID()
	dir := filepath.Join(s.cfg.DataDir, "release-assets", rel.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Asset{}, fmt.Errorf("create release asset directory: %w", err)
	}
	finalPath := filepath.Join(dir, assetID)
	tmp, err := os.CreateTemp(dir, ".asset-*")
	if err != nil {
		return Asset{}, err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	written, err := io.Copy(tmp, io.LimitReader(data, maxAssetBytes+1))
	if err != nil {
		cleanup()
		return Asset{}, err
	}
	if written > maxAssetBytes {
		cleanup()
		return Asset{}, fmt.Errorf("%w: release asset exceeds the %d MB limit", storage.ErrInvalidInput, maxAssetBytes>>20)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return Asset{}, err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return Asset{}, err
	}
	now := time.Now().UTC()
	asset := Asset{
		ID:          assetID,
		ReleaseID:   rel.ID,
		Name:        name,
		ContentType: contentType,
		Size:        written,
		UploadedBy:  actor.URI,
		CreatedAt:   now,
		StoragePath: finalPath,
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO release_assets (id, release_id, name, content_type, size, uploaded_by_actor_uri, storage_path, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			asset.ID, asset.ReleaseID, asset.Name, asset.ContentType, asset.Size, asset.UploadedBy, asset.StoragePath, asset.CreatedAt); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return storage.ErrConflict
			}
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "release.asset.upload", TargetType: "release", TargetID: rel.ID,
			Metadata: map[string]any{"name": asset.Name, "size": asset.Size}, IPAddress: ip,
		})
	})
	if err != nil {
		_ = os.Remove(finalPath)
		return Asset{}, err
	}
	return asset, nil
}

// OpenAsset opens a release asset for download, honoring draft visibility and
// incrementing the download counter.
func (s *Service) OpenAsset(ctx context.Context, repo repository.Repository, releaseID, assetID string, actor *identity.Actor) (*Asset, *os.File, error) {
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return nil, nil, err
	}
	rel, err := s.get(ctx, repo.ID, releaseID)
	if err != nil {
		return nil, nil, err
	}
	if rel.Draft && !role.CanWrite() {
		return nil, nil, storage.ErrNotFound
	}
	asset, err := scanAsset(s.db.Pool.QueryRow(ctx, assetSelect+`
		WHERE release_id = $1 AND id::text = $2`, rel.ID, assetID))
	if err != nil {
		return nil, nil, err
	}
	file, err := os.Open(asset.StoragePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, storage.ErrNotFound
		}
		return nil, nil, err
	}
	_, _ = s.db.Pool.Exec(ctx, `UPDATE release_assets SET download_count = download_count + 1 WHERE id = $1`, asset.ID)
	asset.DownloadCount++
	return &asset, file, nil
}

// DeleteAsset removes a release asset and its stored file.
func (s *Service) DeleteAsset(ctx context.Context, repo repository.Repository, releaseID, assetID string, actor *identity.Actor, ip string) error {
	if actor == nil {
		return permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return err
	}
	rel, err := s.get(ctx, repo.ID, releaseID)
	if err != nil {
		return err
	}
	asset, err := scanAsset(s.db.Pool.QueryRow(ctx, assetSelect+`
		WHERE release_id = $1 AND id::text = $2`, rel.ID, assetID))
	if err != nil {
		return err
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM release_assets WHERE id = $1`, asset.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "release.asset.delete", TargetType: "release", TargetID: rel.ID,
			Metadata: map[string]any{"name": asset.Name}, IPAddress: ip,
		})
	})
	if err != nil {
		return err
	}
	_ = os.Remove(asset.StoragePath)
	return nil
}
