package issue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

// UpdateLabelInput holds optional label changes.
type UpdateLabelInput struct {
	Name        *string `json:"name"`
	Color       *string `json:"color"`
	Description *string `json:"description"`
}

func validateLabel(name, color, description string) (string, string, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 50 || strings.ContainsAny(name, "\x00\r\n") {
		return "", "", "", fmt.Errorf("%w: label name must be 1-50 characters", storage.ErrInvalidInput)
	}
	color = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(color), "#"))
	if color == "" {
		color = "6366f1"
	}
	if len(color) != 6 || !isHex(color) {
		return "", "", "", fmt.Errorf("%w: label color must be a 6-character hex value", storage.ErrInvalidInput)
	}
	description = strings.TrimSpace(description)
	if utf8.RuneCountInString(description) > 200 {
		return "", "", "", fmt.Errorf("%w: label description must be at most 200 characters", storage.ErrInvalidInput)
	}
	return name, color, description, nil
}

// UpdateLabel updates a repository label. The caller must have write access.
func (s *Service) UpdateLabel(ctx context.Context, repo repository.Repository, actor *identity.Actor, labelID string, input UpdateLabelInput, ip string) (Label, error) {
	if actor == nil {
		return Label{}, permission.ErrForbidden
	}
	if repo.Archived {
		return Label{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return Label{}, err
	}
	var current Label
	err := s.db.Pool.QueryRow(ctx, `
		SELECT id::text, name, color, description FROM labels
		WHERE repository_id = $1 AND id::text = $2`, repo.ID, labelID).Scan(
		&current.ID, &current.Name, &current.Color, &current.Description)
	if errors.Is(err, pgx.ErrNoRows) {
		return Label{}, storage.ErrNotFound
	}
	if err != nil {
		return Label{}, err
	}
	name, color, description := current.Name, current.Color, current.Description
	if input.Name != nil {
		name = *input.Name
	}
	if input.Color != nil {
		color = *input.Color
	}
	if input.Description != nil {
		description = *input.Description
	}
	name, color, description, err = validateLabel(name, color, description)
	if err != nil {
		return Label{}, err
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE labels SET name = $2, color = $3, description = $4
			WHERE id = $1 AND repository_id = $5`,
			current.ID, name, color, description, repo.ID); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return storage.ErrConflict
			}
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "label.update", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"labelId": current.ID, "name": name, "color": color}, IPAddress: ip,
		})
	})
	if err != nil {
		return Label{}, err
	}
	current.Name = name
	current.Color = color
	current.Description = description
	return current, nil
}

// DeleteLabel removes a repository label and its issue associations.
func (s *Service) DeleteLabel(ctx context.Context, repo repository.Repository, actor *identity.Actor, labelID, ip string) error {
	if actor == nil {
		return permission.ErrForbidden
	}
	if repo.Archived {
		return permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return err
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var name string
		err := tx.QueryRow(ctx, `SELECT name FROM labels WHERE id::text = $1 AND repository_id = $2`, labelID, repo.ID).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM labels WHERE id::text = $1 AND repository_id = $2`, labelID, repo.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "label.delete", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"labelId": labelID, "name": name}, IPAddress: ip,
		})
	})
}
