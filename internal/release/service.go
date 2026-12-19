// Package release manages repository releases attached to Git tags.
package release

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/git"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

const (
	maxTagLength   = 100
	maxNameLength  = 150
	maxBodyLength  = 65536
	maxTagFetchLen = 120
)

type Release struct {
	ID             string     `json:"id"`
	RepositoryID   string     `json:"repositoryId"`
	TagName        string     `json:"tagName"`
	Name           string     `json:"name"`
	Body           string     `json:"body"`
	AuthorActorURI string     `json:"author"`
	Draft          bool       `json:"draft"`
	Prerelease     bool       `json:"prerelease"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	PublishedAt    *time.Time `json:"publishedAt,omitempty"`
	Assets         []Asset    `json:"assets"`
}

type Asset struct {
	ID            string    `json:"id"`
	ReleaseID     string    `json:"releaseId"`
	Name          string    `json:"name"`
	ContentType   string    `json:"contentType"`
	Size          int64     `json:"size"`
	DownloadCount int       `json:"downloadCount"`
	UploadedBy    string    `json:"uploadedBy"`
	CreatedAt     time.Time `json:"createdAt"`
	StoragePath   string    `json:"-"`
}

type CreateInput struct {
	TagName    string `json:"tagName"`
	Name       string `json:"name"`
	Body       string `json:"body"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

type UpdateInput struct {
	Name       *string `json:"name"`
	Body       *string `json:"body"`
	Draft      *bool   `json:"draft"`
	Prerelease *bool   `json:"prerelease"`
}

// Notifier receives best-effort notifications for release events.
type Notifier interface {
	ReleaseEvent(ctx context.Context, repo repository.Repository, rel Release, actorURI, eventType string) error
}

type Service struct {
	db       *storage.DB
	cfg      config.Config
	repos    *repository.Service
	actors   *identity.Store
	notifier Notifier
}

func NewService(db *storage.DB, cfg config.Config, repos *repository.Service, actors *identity.Store) *Service {
	return &Service{db: db, cfg: cfg, repos: repos, actors: actors}
}

// SetNotifier installs the notification/webhook fan-out implementation.
func (s *Service) SetNotifier(notifier Notifier) {
	s.notifier = notifier
}

func (s *Service) notifyEvent(ctx context.Context, repo repository.Repository, rel Release, actorURI, eventType string) {
	if s.notifier == nil {
		return
	}
	_ = s.notifier.ReleaseEvent(ctx, repo, rel, actorURI, eventType)
}

const releaseSelect = `
	SELECT id::text, repository_id::text, tag_name, name, body, author_actor_uri,
	       draft, prerelease, created_at, updated_at, published_at
	FROM releases`

func scanRelease(row pgx.Row) (Release, error) {
	var r Release
	err := row.Scan(&r.ID, &r.RepositoryID, &r.TagName, &r.Name, &r.Body, &r.AuthorActorURI,
		&r.Draft, &r.Prerelease, &r.CreatedAt, &r.UpdatedAt, &r.PublishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Release{}, storage.ErrNotFound
	}
	if err != nil {
		return Release{}, err
	}
	return r, nil
}

func (s *Service) List(ctx context.Context, repo repository.Repository, actor *identity.Actor, includeDrafts bool) ([]Release, error) {
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return nil, err
	}
	if includeDrafts && !role.CanWrite() {
		return nil, permission.ErrForbidden
	}
	query := releaseSelect + ` WHERE repository_id = $1`
	if !includeDrafts {
		query += ` AND draft = false`
	}
	query += ` ORDER BY COALESCE(published_at, created_at) DESC, created_at DESC`
	rows, err := s.db.Pool.Query(ctx, query, repo.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Release{}
	for rows.Next() {
		r, err := scanRelease(rows)
		if err != nil {
			return nil, err
		}
		assets, err := s.loadAssets(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		r.Assets = assets
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) get(ctx context.Context, repoID, id string) (Release, error) {
	r, err := scanRelease(s.db.Pool.QueryRow(ctx, releaseSelect+` WHERE repository_id = $1 AND id::text = $2`, repoID, id))
	if err != nil {
		return Release{}, err
	}
	assets, err := s.loadAssets(ctx, r.ID)
	if err != nil {
		return Release{}, err
	}
	r.Assets = assets
	return r, nil
}

func (s *Service) Get(ctx context.Context, repo repository.Repository, id string, actor *identity.Actor) (Release, error) {
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return Release{}, err
	}
	r, err := s.get(ctx, repo.ID, id)
	if err != nil {
		return Release{}, err
	}
	if r.Draft && !role.CanWrite() {
		return Release{}, storage.ErrNotFound
	}
	return r, nil
}

func (s *Service) GetByTag(ctx context.Context, repo repository.Repository, tag string, actor *identity.Actor) (Release, error) {
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return Release{}, err
	}
	r, err := scanRelease(s.db.Pool.QueryRow(ctx, releaseSelect+` WHERE repository_id = $1 AND tag_name = $2`, repo.ID, strings.TrimSpace(tag)))
	if err != nil {
		return Release{}, err
	}
	if r.Draft && !role.CanWrite() {
		return Release{}, storage.ErrNotFound
	}
	return r, nil
}

func validateReleaseFields(name, body string) error {
	if utf8.RuneCountInString(name) > maxNameLength {
		return fmt.Errorf("%w: release name must be at most %d characters", storage.ErrInvalidInput, maxNameLength)
	}
	if len(body) > maxBodyLength {
		return fmt.Errorf("%w: release body must be at most %d characters", storage.ErrInvalidInput, maxBodyLength)
	}
	return nil
}

func (s *Service) Create(ctx context.Context, repo repository.Repository, actor *identity.Actor, input CreateInput, ip string) (Release, error) {
	if actor == nil {
		return Release{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return Release{}, err
	}
	tag := strings.TrimSpace(input.TagName)
	if tag == "" || len(tag) > maxTagLength {
		return Release{}, fmt.Errorf("%w: tagName must be 1-%d characters", storage.ErrInvalidInput, maxTagLength)
	}
	if err := git.ValidateBranchName(ctx, tag); err != nil {
		return Release{}, fmt.Errorf("%w: invalid tag name: %v", storage.ErrInvalidInput, err)
	}
	// A release must reference an existing tag in the repository.
	bare := s.repos.BareRepo(repo.ID)
	if _, err := bare.ResolveRef(ctx, "refs/tags/"+tag); err != nil {
		if errors.Is(err, git.ErrRefNotFound) || errors.Is(err, git.ErrRevisionNotFound) {
			return Release{}, fmt.Errorf("%w: tag %q does not exist", storage.ErrInvalidInput, tag)
		}
		return Release{}, err
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = tag
	}
	body := input.Body
	if err := validateReleaseFields(name, body); err != nil {
		return Release{}, err
	}
	now := time.Now().UTC()
	r := Release{
		ID:             identity.NewID(),
		RepositoryID:   repo.ID,
		TagName:        tag,
		Name:           name,
		Body:           body,
		AuthorActorURI: actor.URI,
		Draft:          input.Draft,
		Prerelease:     input.Prerelease,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if !r.Draft {
		r.PublishedAt = &now
	}
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO releases (id, repository_id, tag_name, name, body, author_actor_uri, author_actor_id, draft, prerelease, created_at, updated_at, published_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			r.ID, r.RepositoryID, r.TagName, r.Name, r.Body, r.AuthorActorURI, actor.ID,
			r.Draft, r.Prerelease, r.CreatedAt, r.UpdatedAt, r.PublishedAt); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return storage.ErrConflict
			}
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "release.create", TargetType: "release", TargetID: r.ID,
			Metadata: map[string]any{"repository": repo.URI, "tag": r.TagName, "draft": r.Draft}, IPAddress: ip,
		})
	})
	if err != nil {
		return Release{}, err
	}
	s.notifyEvent(ctx, repo, r, actor.URI, "release.create")
	return r, nil
}

func (s *Service) Update(ctx context.Context, repo repository.Repository, id string, actor *identity.Actor, input UpdateInput, ip string) (Release, error) {
	if actor == nil {
		return Release{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return Release{}, err
	}
	current, err := s.get(ctx, repo.ID, id)
	if err != nil {
		return Release{}, err
	}
	name := current.Name
	body := current.Body
	draft := current.Draft
	prerelease := current.Prerelease
	if input.Name != nil {
		name = strings.TrimSpace(*input.Name)
		if name == "" {
			name = current.TagName
		}
	}
	if input.Body != nil {
		body = *input.Body
	}
	if input.Draft != nil {
		draft = *input.Draft
	}
	if input.Prerelease != nil {
		prerelease = *input.Prerelease
	}
	if err := validateReleaseFields(name, body); err != nil {
		return Release{}, err
	}
	now := time.Now().UTC()
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE releases
			SET name = $2, body = $3, draft = $4, prerelease = $5,
			    published_at = CASE
			        WHEN $4 = true THEN NULL
			        WHEN published_at IS NULL THEN $6
			        ELSE published_at
			    END,
			    updated_at = $6
			WHERE id = $1`, current.ID, name, body, draft, prerelease, now); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "release.update", TargetType: "release", TargetID: current.ID,
			Metadata: map[string]any{"tag": current.TagName, "draft": draft}, IPAddress: ip,
		})
	})
	if err != nil {
		return Release{}, err
	}
	updated, err := s.get(ctx, repo.ID, current.ID)
	if err != nil {
		return Release{}, err
	}
	eventType := "release.update"
	if updated.Draft && !draft {
		eventType = "release.update"
	}
	if current.Draft && !updated.Draft {
		eventType = "release.publish"
	}
	s.notifyEvent(ctx, repo, updated, actor.URI, eventType)
	return updated, nil
}

func (s *Service) Delete(ctx context.Context, repo repository.Repository, id string, actor *identity.Actor, ip string) error {
	if actor == nil {
		return permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return err
	}
	current, err := s.get(ctx, repo.ID, id)
	if err != nil {
		return err
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM releases WHERE id = $1 AND repository_id = $2`, current.ID, repo.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return storage.ErrNotFound
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "release.delete", TargetType: "release", TargetID: current.ID,
			Metadata: map[string]any{"tag": current.TagName}, IPAddress: ip,
		})
	})
	if err != nil {
		return err
	}
	if s.cfg.DataDir != "" {
		_ = os.RemoveAll(filepath.Join(s.cfg.DataDir, "release-assets", current.ID))
	}
	s.notifyEvent(ctx, repo, current, actor.URI, "release.delete")
	return nil
}
