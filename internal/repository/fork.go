package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexora.dev/nexora/internal/git"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

// ForkInput describes a local fork repository.
type ForkInput struct {
	Name       string `json:"name"`
	Visibility string `json:"visibility"`
}

// Fork creates a new repository owned by actor sharing Git objects with source
// through Git alternates.
func (s *Service) Fork(ctx context.Context, actor identity.Actor, source Repository, input ForkInput, ip string) (Repository, error) {
	if !actor.IsLocal() {
		return Repository{}, fmt.Errorf("%w: fork owner must be a local actor", storage.ErrInvalidInput)
	}
	if _, err := s.AuthorizeRead(ctx, source, &actor); err != nil {
		return Repository{}, err
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = source.Name
	}
	normalizedName, err := identity.NormalizeRepositoryName(name)
	if err != nil {
		return Repository{}, fmt.Errorf("%w: %v", storage.ErrInvalidInput, err)
	}
	visibility := strings.ToLower(strings.TrimSpace(input.Visibility))
	if visibility == "" {
		visibility = source.Visibility
	}
	if visibility != "public" && visibility != "private" {
		return Repository{}, fmt.Errorf("%w: visibility must be public or private", storage.ErrInvalidInput)
	}
	if source.Visibility == "private" && visibility == "public" {
		return Repository{}, fmt.Errorf("%w: a fork of a private repository cannot be public", storage.ErrInvalidInput)
	}
	now := time.Now().UTC()
	fork := Repository{
		ID:                        identity.NewID(),
		URI:                       identity.RepositoryURI(s.cfg.ExternalOrigin(), actor.Username, normalizedName),
		OwnerActorID:              actor.ID,
		Name:                      normalizedName,
		Description:               "Fork of " + source.URI,
		Visibility:                visibility,
		DefaultBranch:             source.DefaultBranch,
		ForkedFromURI:             source.URI,
		AcceptRemoteContributions: true,
		CreatedAt:                 now,
		UpdatedAt:                 now,
		Owner:                     actor,
	}
	fork.CloneURL = identity.RepositoryCloneURL(s.cfg.ExternalOrigin(), actor.Username, normalizedName)

	destDir := s.RepoDir(fork.ID)
	if _, err := git.ForkBare(ctx, s.RepoDir(source.ID), destDir); err != nil {
		return Repository{}, fmt.Errorf("fork bare repository: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(destDir)
		}
	}()

	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO repositories (
				id, uri, owner_actor_id, name, description, visibility, default_branch,
				forked_from_uri, accept_remote_contributions, created_at, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,true,$9,$10)`,
			fork.ID, fork.URI, fork.OwnerActorID, fork.Name, fork.Description, fork.Visibility,
			fork.DefaultBranch, fork.ForkedFromURI, fork.CreatedAt, fork.UpdatedAt,
		)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return storage.ErrConflict
			}
			return fmt.Errorf("insert fork: %w", err)
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "repository.fork", TargetType: "repository", TargetID: fork.ID,
			Metadata: map[string]any{"source": source.URI, "visibility": fork.Visibility}, IPAddress: ip,
		})
	})
	if err != nil {
		return Repository{}, err
	}
	cleanup = false
	return fork, nil
}
