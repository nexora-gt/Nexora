package repository

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/git"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/storage"
)

// Repository is a hosted repository and its metadata.
type Repository struct {
	ID                        string         `json:"id"`
	URI                       string         `json:"uri"`
	OwnerActorID              string         `json:"ownerActorId"`
	Name                      string         `json:"name"`
	Description               string         `json:"description"`
	HomepageURL               string         `json:"homepageUrl"`
	Visibility                string         `json:"visibility"`
	DefaultBranch             string         `json:"defaultBranch"`
	ForkedFromURI             string         `json:"forkedFrom,omitempty"`
	AcceptRemoteContributions bool           `json:"acceptRemoteContributions"`
	IssueCounter              int            `json:"-"`
	PullRequestCounter        int            `json:"-"`
	Archived                  bool           `json:"archived"`
	Stars                     int            `json:"stars"`
	Topics                    []string       `json:"topics"`
	CreatedAt                 time.Time      `json:"createdAt"`
	UpdatedAt                 time.Time      `json:"updatedAt"`
	DeletedAt                 *time.Time     `json:"deletedAt,omitempty"`
	Owner                     identity.Actor `json:"owner"`
	CloneURL                  string         `json:"cloneUrl"`
	ViewerRole                string         `json:"viewerRole,omitempty"`
	ViewerStarred             bool           `json:"viewerStarred,omitempty"`
}

// Service manages repositories, ACLs, and bare Git storage.
type Service struct {
	db        *storage.DB
	cfg       config.Config
	actors    *identity.Store
	reposRoot string
}

func NewService(db *storage.DB, cfg config.Config, actors *identity.Store) *Service {
	return &Service{
		db:        db,
		cfg:       cfg,
		actors:    actors,
		reposRoot: filepath.Join(cfg.DataDir, "repos"),
	}
}

func (s *Service) ReposRoot() string {
	return s.reposRoot
}

func (s *Service) RepoDir(repoID string) string {
	return git.RepoDir(s.reposRoot, repoID)
}

func (s *Service) BareRepo(repoID string) *git.Repo {
	return &git.Repo{Dir: s.RepoDir(repoID)}
}

const repoSelect = `
	SELECT r.id::text, r.uri, r.owner_actor_id::text, r.name, r.description, r.homepage_url,
	       r.visibility, r.default_branch, COALESCE(r.forked_from_uri, ''),
	       r.accept_remote_contributions, r.issue_counter, r.pull_request_counter, r.archived,
	       (SELECT count(*) FROM repository_stars rs WHERE rs.repository_id = r.id),
	       COALESCE((SELECT array_agg(rt.topic ORDER BY rt.topic) FROM repository_topics rt WHERE rt.repository_id = r.id), '{}'::text[]),
	       r.created_at, r.updated_at, r.deleted_at,
	       a.id::text, a.uri, a.kind, a.username, a.instance_domain,
	       a.display_name, a.bio, a.avatar_url, a.is_admin,
	       a.created_at, a.updated_at, a.deleted_at
	FROM repositories r
	JOIN actors a ON a.id = r.owner_actor_id`

func scanRepository(row pgx.Row, origin string) (Repository, error) {
	var r Repository
	err := row.Scan(
		&r.ID, &r.URI, &r.OwnerActorID, &r.Name, &r.Description, &r.HomepageURL,
		&r.Visibility, &r.DefaultBranch, &r.ForkedFromURI,
		&r.AcceptRemoteContributions, &r.IssueCounter, &r.PullRequestCounter, &r.Archived,
		&r.Stars, &r.Topics,
		&r.CreatedAt, &r.UpdatedAt, &r.DeletedAt,
		&r.Owner.ID, &r.Owner.URI, &r.Owner.Kind, &r.Owner.Username, &r.Owner.InstanceDomain,
		&r.Owner.DisplayName, &r.Owner.Bio, &r.Owner.AvatarURL, &r.Owner.IsAdmin,
		&r.Owner.CreatedAt, &r.Owner.UpdatedAt, &r.Owner.DeletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Repository{}, storage.ErrNotFound
	}
	if err != nil {
		return Repository{}, err
	}
	if r.Topics == nil {
		r.Topics = []string{}
	}
	r.CloneURL = identity.RepositoryCloneURL(origin, r.Owner.Username, r.Name)
	return r, nil
}

func (s *Service) GetByID(ctx context.Context, q storage.DBTX, id string) (Repository, error) {
	r, err := scanRepository(q.QueryRow(ctx, repoSelect+` WHERE r.id = $1 AND r.deleted_at IS NULL`, id), s.cfg.ExternalOrigin())
	if err != nil {
		return Repository{}, fmt.Errorf("get repository by id: %w", err)
	}
	return r, nil
}

func (s *Service) GetByOwnerName(ctx context.Context, q storage.DBTX, ownerUsername, repoName string) (Repository, error) {
	ownerUsername = strings.ToLower(strings.TrimSpace(ownerUsername))
	repoName = strings.ToLower(strings.TrimSpace(repoName))
	r, err := scanRepository(q.QueryRow(ctx, repoSelect+`
		WHERE a.username = $1 AND a.instance_domain = $2 AND r.name = $3 AND r.deleted_at IS NULL`,
		ownerUsername, s.cfg.Domain(), repoName), s.cfg.ExternalOrigin())
	if err != nil {
		return Repository{}, fmt.Errorf("get repository by name: %w", err)
	}
	return r, nil
}

func (s *Service) ListPublic(ctx context.Context, limit, offset int) ([]Repository, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.Pool.Query(ctx, repoSelect+`
		WHERE r.visibility = 'public' AND r.deleted_at IS NULL
		ORDER BY r.updated_at DESC
		LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list public repositories: %w", err)
	}
	defer rows.Close()
	return s.scanRepositories(rows)
}

// SearchPublic searches public repositories by name, description, or owner.
func (s *Service) SearchPublic(ctx context.Context, query string, limit, offset int) ([]Repository, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}
	pattern := "%" + escapeLikePattern(strings.ToLower(strings.TrimSpace(query))) + "%"
	rows, err := s.db.Pool.Query(ctx, repoSelect+`
		WHERE r.visibility = 'public' AND r.deleted_at IS NULL
		  AND (lower(r.name) LIKE $1 ESCAPE '\'
		       OR lower(r.description) LIKE $1 ESCAPE '\'
		       OR lower(a.username) LIKE $1 ESCAPE '\'
		       OR EXISTS (SELECT 1 FROM repository_topics rt WHERE rt.repository_id = r.id AND rt.topic LIKE $1 ESCAPE '\'))
		ORDER BY r.updated_at DESC
		LIMIT $2 OFFSET $3`, pattern, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("search public repositories: %w", err)
	}
	defer rows.Close()
	return s.scanRepositories(rows)
}

func escapeLikePattern(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `%`, `\%`)
	value = strings.ReplaceAll(value, `_`, `\_`)
	return value
}

// Search returns repositories matching query that the actor can read. An empty
// actorID searches public repositories only.
func (s *Service) Search(ctx context.Context, actorID, query string, limit, offset int) ([]Repository, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}
	pattern := "%" + escapeLikePattern(strings.ToLower(strings.TrimSpace(query))) + "%"
	rows, err := s.db.Pool.Query(ctx, repoSelect+`
		WHERE r.deleted_at IS NULL
		  AND (r.visibility = 'public'
		       OR (NULLIF($2, '') IS NOT NULL AND (
		           r.owner_actor_id = NULLIF($2, '')::uuid
		           OR EXISTS (SELECT 1 FROM repository_members m WHERE m.repository_id = r.id AND m.actor_id = NULLIF($2, '')::uuid)
		           OR r.owner_actor_id IN (SELECT org_actor_id FROM organization_members WHERE actor_id = NULLIF($2, '')::uuid)
		       )))
		  AND (lower(r.name) LIKE $1 ESCAPE '\'
		       OR lower(r.description) LIKE $1 ESCAPE '\'
		       OR lower(a.username) LIKE $1 ESCAPE '\'
		       OR EXISTS (SELECT 1 FROM repository_topics rt WHERE rt.repository_id = r.id AND rt.topic LIKE $1 ESCAPE '\'))
		ORDER BY r.updated_at DESC
		LIMIT $3 OFFSET $4`, pattern, actorID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("search repositories: %w", err)
	}
	defer rows.Close()
	return s.scanRepositories(rows)
}

func (s *Service) ListAccessible(ctx context.Context, actorID string) ([]Repository, error) {
	rows, err := s.db.Pool.Query(ctx, repoSelect+`
		WHERE r.deleted_at IS NULL
		  AND (r.owner_actor_id = $1
		       OR EXISTS (SELECT 1 FROM repository_members m WHERE m.repository_id = r.id AND m.actor_id = $1)
		       OR r.owner_actor_id IN (SELECT org_actor_id FROM organization_members WHERE actor_id = $1))
		ORDER BY r.updated_at DESC`, actorID)
	if err != nil {
		return nil, fmt.Errorf("list accessible repositories: %w", err)
	}
	defer rows.Close()
	return s.scanRepositories(rows)
}

func (s *Service) ListOwnedByUsername(ctx context.Context, username string) ([]Repository, error) {
	rows, err := s.db.Pool.Query(ctx, repoSelect+`
		WHERE a.username = $1 AND a.instance_domain = $2
		  AND r.deleted_at IS NULL AND r.visibility = 'public'
		ORDER BY r.updated_at DESC`, strings.ToLower(username), s.cfg.Domain())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return s.scanRepositories(rows)
}

// ListOwnedByUsernameForViewer returns public repositories plus private
// repositories the viewer can read (owner, organization member, or explicit
// repository member).
func (s *Service) ListOwnedByUsernameForViewer(ctx context.Context, username string, viewer *identity.Actor) ([]Repository, error) {
	if viewer == nil {
		return s.ListOwnedByUsername(ctx, username)
	}
	rows, err := s.db.Pool.Query(ctx, repoSelect+`
		WHERE a.username = $1 AND a.instance_domain = $2
		  AND r.deleted_at IS NULL
		  AND (r.visibility = 'public'
		       OR r.owner_actor_id = $3
		       OR EXISTS (SELECT 1 FROM repository_members m WHERE m.repository_id = r.id AND m.actor_id = $3)
		       OR r.owner_actor_id IN (SELECT org_actor_id FROM organization_members WHERE actor_id = $3))
		ORDER BY r.updated_at DESC`, strings.ToLower(username), s.cfg.Domain(), viewer.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return s.scanRepositories(rows)
}

func (s *Service) scanRepositories(rows pgx.Rows) ([]Repository, error) {
	origin := s.cfg.ExternalOrigin()
	repos := make([]Repository, 0)
	for rows.Next() {
		r, err := scanRepository(rows, origin)
		if err != nil {
			return nil, err
		}
		repos = append(repos, r)
	}
	return repos, rows.Err()
}

// CreateInput describes a new repository.
type CreateInput struct {
	Name          string `json:"name"`
	Description   string `json:"description"`
	Visibility    string `json:"visibility"`
	DefaultBranch string `json:"defaultBranch"`
	ForkedFromURI string `json:"forkedFrom"`
	Owner         string `json:"owner"`
}

func (s *Service) Create(ctx context.Context, owner identity.Actor, input CreateInput, ip string) (Repository, error) {
	if !owner.CanOwnRepositories() {
		return Repository{}, fmt.Errorf("%w: repository owner must be a local user or organization", storage.ErrInvalidInput)
	}
	name, err := identity.NormalizeRepositoryName(input.Name)
	if err != nil {
		return Repository{}, fmt.Errorf("%w: %v", storage.ErrInvalidInput, err)
	}
	visibility := strings.ToLower(strings.TrimSpace(input.Visibility))
	if visibility == "" {
		visibility = "public"
	}
	if visibility != "public" && visibility != "private" {
		return Repository{}, fmt.Errorf("%w: visibility must be public or private", storage.ErrInvalidInput)
	}
	description := strings.TrimSpace(input.Description)
	if len(description) > 2000 {
		return Repository{}, fmt.Errorf("%w: description must be at most 2000 characters", storage.ErrInvalidInput)
	}
	defaultBranch := strings.TrimSpace(input.DefaultBranch)
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	if err := git.ValidateBranchName(ctx, defaultBranch); err != nil {
		return Repository{}, err
	}

	now := time.Now().UTC()
	repo := Repository{
		ID:                        identity.NewID(),
		URI:                       identity.RepositoryURI(s.cfg.ExternalOrigin(), owner.Username, name),
		OwnerActorID:              owner.ID,
		Name:                      name,
		Description:               description,
		Visibility:                visibility,
		DefaultBranch:             defaultBranch,
		ForkedFromURI:             strings.TrimSpace(input.ForkedFromURI),
		AcceptRemoteContributions: true,
		CreatedAt:                 now,
		UpdatedAt:                 now,
		Owner:                     owner,
	}
	repo.CloneURL = identity.RepositoryCloneURL(s.cfg.ExternalOrigin(), owner.Username, name)

	repoDir := s.RepoDir(repo.ID)
	if _, err := git.InitBare(ctx, repoDir, defaultBranch); err != nil {
		return Repository{}, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(repoDir)
		}
	}()

	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO repositories (id, uri, owner_actor_id, name, description, visibility, default_branch,
			                          forked_from_uri, accept_remote_contributions, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), true, $9, $10)`,
			repo.ID, repo.URI, repo.OwnerActorID, repo.Name, repo.Description, repo.Visibility, repo.DefaultBranch,
			repo.ForkedFromURI, repo.CreatedAt, repo.UpdatedAt,
		)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return storage.ErrConflict
			}
			return fmt.Errorf("insert repository: %w", err)
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI:   owner.URI,
			Action:     "repository.create",
			TargetType: "repository",
			TargetID:   repo.ID,
			Metadata:   map[string]any{"name": repo.Name, "visibility": repo.Visibility},
			IPAddress:  ip,
		})
	})
	if err != nil {
		return Repository{}, err
	}
	cleanup = false
	return repo, nil
}

// UpdateInput holds optional repository settings.
type UpdateInput struct {
	Description               *string   `json:"description"`
	HomepageURL               *string   `json:"homepageUrl"`
	Visibility                *string   `json:"visibility"`
	DefaultBranch             *string   `json:"defaultBranch"`
	AcceptRemoteContributions *bool     `json:"acceptRemoteContributions"`
	Topics                    *[]string `json:"topics"`
	Archived                  *bool     `json:"archived"`
	Name                      *string   `json:"name"`
	Owner                     *string   `json:"owner"`
}

func (s *Service) Update(ctx context.Context, actor identity.Actor, repo Repository, input UpdateInput, ip string) (Repository, error) {
	if _, err := s.AuthorizeAdmin(ctx, repo, &actor); err != nil {
		return Repository{}, err
	}
	description := repo.Description
	homepageURL := repo.HomepageURL
	visibility := repo.Visibility
	defaultBranch := repo.DefaultBranch
	acceptRemote := repo.AcceptRemoteContributions
	archived := repo.Archived
	topics := repo.Topics
	if topics == nil {
		topics = []string{}
	}
	name := repo.Name
	owner := repo.Owner
	if input.Name != nil {
		normalized, err := identity.NormalizeRepositoryName(*input.Name)
		if err != nil {
			return Repository{}, fmt.Errorf("%w: %v", storage.ErrInvalidInput, err)
		}
		name = normalized
	}
	if input.Owner != nil && strings.TrimSpace(*input.Owner) != "" {
		ownerSlug := strings.ToLower(strings.TrimSpace(*input.Owner))
		if ownerSlug != repo.Owner.Username {
			var target identity.Actor
			var err error
			if ownerSlug == strings.ToLower(actor.Username) {
				target = actor
			} else {
				target, err = s.actors.GetOrganizationBySlug(ctx, s.db.Pool, s.cfg.Domain(), ownerSlug)
				if err != nil {
					return Repository{}, fmt.Errorf("%w: target owner must be you or an organization you administer", storage.ErrInvalidInput)
				}
				role, roleErr := s.actors.GetOrganizationRole(ctx, s.db.Pool, target.ID, actor.ID)
				if roleErr != nil {
					return Repository{}, roleErr
				}
				if role != "owner" && role != "admin" {
					return Repository{}, permission.ErrForbidden
				}
			}
			owner = target
		}
	}

	if input.Description != nil {
		description = strings.TrimSpace(*input.Description)
		if len(description) > 2000 {
			return Repository{}, fmt.Errorf("%w: description must be at most 2000 characters", storage.ErrInvalidInput)
		}
	}
	if input.HomepageURL != nil {
		homepageURL = strings.TrimSpace(*input.HomepageURL)
		if len(homepageURL) > 500 {
			return Repository{}, fmt.Errorf("%w: homepage URL is too long", storage.ErrInvalidInput)
		}
		if homepageURL != "" {
			u, parseErr := url.Parse(homepageURL)
			if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return Repository{}, fmt.Errorf("%w: homepage URL must be an http(s) URL", storage.ErrInvalidInput)
			}
		}
	}
	if input.Visibility != nil {
		visibility = strings.ToLower(strings.TrimSpace(*input.Visibility))
		if visibility != "public" && visibility != "private" {
			return Repository{}, fmt.Errorf("%w: visibility must be public or private", storage.ErrInvalidInput)
		}
	}
	if input.DefaultBranch != nil {
		defaultBranch = strings.TrimSpace(*input.DefaultBranch)
		if err := git.ValidateBranchName(ctx, defaultBranch); err != nil {
			return Repository{}, err
		}
	}
	if input.AcceptRemoteContributions != nil {
		acceptRemote = *input.AcceptRemoteContributions
	}
	if input.Topics != nil {
		normalized, err := NormalizeTopics(*input.Topics)
		if err != nil {
			return Repository{}, err
		}
		topics = normalized
	}
	if input.Archived != nil {
		archived = *input.Archived
	}

	if defaultBranch != repo.DefaultBranch {
		bare := s.BareRepo(repo.ID)
		if err := bare.SetDefaultBranch(ctx, defaultBranch); err != nil {
			return Repository{}, err
		}
	}

	newURI := identity.RepositoryURI(s.cfg.ExternalOrigin(), owner.Username, name)
	renamed := newURI != repo.URI
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE repositories
			SET description = $2, homepage_url = $3, visibility = $4, default_branch = $5,
			    accept_remote_contributions = $6, archived = $7, name = $8, owner_actor_id = $9,
			    uri = $10, updated_at = now()
			WHERE id = $1 AND deleted_at IS NULL`,
			repo.ID, description, homepageURL, visibility, defaultBranch, acceptRemote, archived, name, owner.ID, newURI)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return storage.ErrConflict
			}
			return err
		}
		if renamed {
			oldPrefix := repo.URI + "/"
			newPrefix := newURI + "/"
			if _, err := tx.Exec(ctx, `
				UPDATE issues SET uri = $2 || substr(uri, $3::int)
				WHERE repository_id = $1 AND uri LIKE $4`, repo.ID, newPrefix, len(oldPrefix)+1, oldPrefix+"%"); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				UPDATE pull_requests SET uri = $2 || substr(uri, $3::int)
				WHERE repository_id = $1 AND uri LIKE $4`, repo.ID, newPrefix, len(oldPrefix)+1, oldPrefix+"%"); err != nil {
				return err
			}
		}
		if input.Topics != nil {
			if _, err := tx.Exec(ctx, `DELETE FROM repository_topics WHERE repository_id = $1`, repo.ID); err != nil {
				return err
			}
			for _, topic := range topics {
				if _, err := tx.Exec(ctx, `
					INSERT INTO repository_topics (repository_id, topic) VALUES ($1, $2)
					ON CONFLICT DO NOTHING`, repo.ID, topic); err != nil {
					return err
				}
			}
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI:   actor.URI,
			Action:     "repository.update",
			TargetType: "repository",
			TargetID:   repo.ID,
			Metadata: map[string]any{
				"visibility":    visibility,
				"defaultBranch": defaultBranch,
				"topics":        topics,
				"archived":      archived,
			},
			IPAddress: ip,
		})
	})
	if err != nil {
		return Repository{}, err
	}
	if archived != repo.Archived {
		if err := s.BareRepo(repo.ID).SetArchived(archived); err != nil {
			return Repository{}, err
		}
	}
	repo.Description = description
	repo.HomepageURL = homepageURL
	repo.Visibility = visibility
	repo.DefaultBranch = defaultBranch
	repo.AcceptRemoteContributions = acceptRemote
	repo.Topics = topics
	repo.Archived = archived
	repo.Name = name
	repo.Owner = owner
	repo.OwnerActorID = owner.ID
	repo.URI = newURI
	repo.CloneURL = identity.RepositoryCloneURL(s.cfg.ExternalOrigin(), owner.Username, name)
	repo.UpdatedAt = time.Now().UTC()
	return repo, nil
}

// NormalizeTopics validates and canonicalizes repository topics.
func NormalizeTopics(raw []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		topic := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(item), "#")))
		if topic == "" {
			continue
		}
		if len(topic) > 35 || !validTopic(topic) {
			return nil, fmt.Errorf("%w: topic %q must match [a-z0-9][a-z0-9-]{0,34}", storage.ErrInvalidInput, item)
		}
		if !seen[topic] {
			seen[topic] = true
			out = append(out, topic)
		}
	}
	if len(out) > 10 {
		return nil, fmt.Errorf("%w: at most 10 topics are allowed", storage.ErrInvalidInput)
	}
	return out, nil
}

func validTopic(topic string) bool {
	if len(topic) == 0 {
		return false
	}
	for i, r := range topic {
		isNum := r >= '0' && r <= '9'
		isLower := r >= 'a' && r <= 'z'
		if i == 0 {
			if !isNum && !isLower {
				return false
			}
			continue
		}
		if !isNum && !isLower && r != '-' {
			return false
		}
	}
	return true
}

// StarStatus returns whether actor starred the repository and the total count.
func (s *Service) StarStatus(ctx context.Context, repo Repository, actor *identity.Actor) (bool, int, error) {
	var count int
	if err := s.db.Pool.QueryRow(ctx, `SELECT count(*) FROM repository_stars WHERE repository_id = $1`, repo.ID).Scan(&count); err != nil {
		return false, 0, err
	}
	starred := false
	if actor != nil && actor.IsLocal() {
		if err := s.db.Pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM repository_stars WHERE repository_id = $1 AND actor_id = $2)`,
			repo.ID, actor.ID).Scan(&starred); err != nil {
			return false, 0, err
		}
	}
	return starred, count, nil
}

// SetStar adds or removes a local actor's star.
func (s *Service) SetStar(ctx context.Context, repo Repository, actor *identity.Actor, starred bool, ip string) error {
	if actor == nil || !actor.IsLocal() {
		return permission.ErrForbidden
	}
	if _, err := s.AuthorizeRead(ctx, repo, actor); err != nil {
		return err
	}
	if starred {
		_, err := s.db.Pool.Exec(ctx, `
			INSERT INTO repository_stars (repository_id, actor_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, repo.ID, actor.ID)
		return err
	}
	_, err := s.db.Pool.Exec(ctx, `DELETE FROM repository_stars WHERE repository_id = $1 AND actor_id = $2`, repo.ID, actor.ID)
	return err
}

// ListStarred returns repositories starred by a local actor.
func (s *Service) ListStarred(ctx context.Context, actorID string) ([]Repository, error) {
	rows, err := s.db.Pool.Query(ctx, repoSelect+`
		JOIN repository_stars rs ON rs.repository_id = r.id AND rs.actor_id = $1
		WHERE r.deleted_at IS NULL
		  AND (r.visibility = 'public'
		       OR r.owner_actor_id = $1
		       OR EXISTS (SELECT 1 FROM repository_members m WHERE m.repository_id = r.id AND m.actor_id = $1)
		       OR r.owner_actor_id IN (SELECT org_actor_id FROM organization_members WHERE actor_id = $1))
		ORDER BY rs.created_at DESC`, actorID)
	if err != nil {
		return nil, fmt.Errorf("list starred repositories: %w", err)
	}
	defer rows.Close()
	return s.scanRepositories(rows)
}

func (s *Service) Delete(ctx context.Context, actor identity.Actor, repo Repository, ip string) error {
	if _, err := s.AuthorizeAdmin(ctx, repo, &actor); err != nil {
		return err
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE repositories SET deleted_at = now(), updated_at = now() WHERE id = $1`, repo.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI:   actor.URI,
			Action:     "repository.delete",
			TargetType: "repository",
			TargetID:   repo.ID,
			IPAddress:  ip,
		})
	})
}

func (s *Service) RoleFor(ctx context.Context, q storage.DBTX, repo Repository, actor *identity.Actor) (permission.Role, error) {
	return permission.EffectiveRole(ctx, q, repo.ID, repo.OwnerActorID, repo.Visibility, actor)
}

func (s *Service) AuthorizeRead(ctx context.Context, repo Repository, actor *identity.Actor) (permission.Role, error) {
	role, err := s.RoleFor(ctx, s.db.Pool, repo, actor)
	if err != nil {
		return permission.RoleNone, err
	}
	if !role.CanRead(repo.Visibility) {
		return permission.RoleNone, storage.ErrNotFound
	}
	return role, nil
}

func (s *Service) AuthorizeWrite(ctx context.Context, repo Repository, actor *identity.Actor) (permission.Role, error) {
	if actor == nil {
		return permission.RoleNone, permission.ErrForbidden
	}
	role, err := s.RoleFor(ctx, s.db.Pool, repo, actor)
	if err != nil {
		return permission.RoleNone, err
	}
	if !role.CanRead(repo.Visibility) {
		return permission.RoleNone, storage.ErrNotFound
	}
	if !role.CanWrite() {
		return permission.RoleNone, permission.ErrForbidden
	}
	if repo.Archived {
		return permission.RoleNone, permission.ErrForbidden
	}
	return role, nil
}

func (s *Service) AuthorizeAdmin(ctx context.Context, repo Repository, actor *identity.Actor) (permission.Role, error) {
	if actor == nil {
		return permission.RoleNone, permission.ErrForbidden
	}
	role, err := s.RoleFor(ctx, s.db.Pool, repo, actor)
	if err != nil {
		return permission.RoleNone, err
	}
	if !role.CanRead(repo.Visibility) {
		return permission.RoleNone, storage.ErrNotFound
	}
	if !role.CanAdmin(actor.IsLocal()) {
		return permission.RoleNone, permission.ErrForbidden
	}
	return role, nil
}

// Member is a local collaborator with a repository role.
type Member struct {
	Actor identity.Actor `json:"actor"`
	Role  string         `json:"role"`
}

func (s *Service) ListMembers(ctx context.Context, repo Repository) ([]Member, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT m.role, a.id::text, a.uri, a.kind, a.username, a.instance_domain,
		       a.display_name, a.bio, a.avatar_url, a.is_admin,
		       a.created_at, a.updated_at, a.deleted_at
		FROM repository_members m
		JOIN actors a ON a.id = m.actor_id
		WHERE m.repository_id = $1
		ORDER BY a.username`, repo.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.Role,
			&m.Actor.ID, &m.Actor.URI, &m.Actor.Kind, &m.Actor.Username, &m.Actor.InstanceDomain,
			&m.Actor.DisplayName, &m.Actor.Bio, &m.Actor.AvatarURL, &m.Actor.IsAdmin,
			&m.Actor.CreatedAt, &m.Actor.UpdatedAt, &m.Actor.DeletedAt,
		); err != nil {
			return nil, err
		}
		members = append(members, m)
	}
	return members, rows.Err()
}

func (s *Service) AddMember(ctx context.Context, admin identity.Actor, repo Repository, username, role, ip string) error {
	if _, err := s.AuthorizeAdmin(ctx, repo, &admin); err != nil {
		return err
	}
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "read" && role != "write" && role != "admin" {
		return fmt.Errorf("%w: role must be read, write, or admin", storage.ErrInvalidInput)
	}
	username = strings.ToLower(strings.TrimSpace(username))
	target, err := s.actors.GetActorByUsername(ctx, s.db.Pool, s.cfg.Domain(), username)
	if err != nil {
		return err
	}
	if target.ID == repo.OwnerActorID {
		return fmt.Errorf("%w: cannot change the owner's role", storage.ErrInvalidInput)
	}
	if !target.IsLocal() {
		return fmt.Errorf("%w: local membership requires a local actor", storage.ErrInvalidInput)
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO repository_members (repository_id, actor_id, role, created_by_actor_id)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (repository_id, actor_id) DO UPDATE SET role = EXCLUDED.role`,
			repo.ID, target.ID, role, admin.ID)
		if err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI:   admin.URI,
			Action:     "repository.member.set",
			TargetType: "repository",
			TargetID:   repo.ID,
			Metadata:   map[string]any{"member": target.Username, "role": role},
			IPAddress:  ip,
		})
	})
}

func (s *Service) RemoveMember(ctx context.Context, admin identity.Actor, repo Repository, username, ip string) error {
	if _, err := s.AuthorizeAdmin(ctx, repo, &admin); err != nil {
		return err
	}
	username = strings.ToLower(strings.TrimSpace(username))
	target, err := s.actors.GetActorByUsername(ctx, s.db.Pool, s.cfg.Domain(), username)
	if err != nil {
		return err
	}
	if target.ID == repo.OwnerActorID {
		return fmt.Errorf("%w: cannot remove the repository owner", storage.ErrInvalidInput)
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM repository_members WHERE repository_id = $1 AND actor_id = $2`, repo.ID, target.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return storage.ErrNotFound
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI:   admin.URI,
			Action:     "repository.member.remove",
			TargetType: "repository",
			TargetID:   repo.ID,
			Metadata:   map[string]any{"member": target.Username},
			IPAddress:  ip,
		})
	})
}
