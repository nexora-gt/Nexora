package identity

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexora.dev/nexora/internal/storage"
)

type OrganizationMembership struct {
	Organization Actor  `json:"organization"`
	Role         string `json:"role"`
}

type OrganizationMember struct {
	Actor Actor  `json:"actor"`
	Role  string `json:"role"`
}

// CreateOrganization creates an organization actor and makes owner its owner.
func (s *Store) CreateOrganization(ctx context.Context, origin string, owner Actor, slug, displayName, bio string) (Actor, error) {
	if !owner.IsLocal() {
		return Actor{}, fmt.Errorf("%w: organization creator must be local", storage.ErrInvalidInput)
	}
	normalized, err := NormalizeOrganizationSlug(slug)
	if err != nil {
		return Actor{}, fmt.Errorf("%w: %v", storage.ErrInvalidInput, err)
	}
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		displayName = normalized
	}
	if len(displayName) > 100 {
		return Actor{}, fmt.Errorf("%w: display name must be at most 100 characters", storage.ErrInvalidInput)
	}
	if len(bio) > 1000 {
		return Actor{}, fmt.Errorf("%w: bio must be at most 1000 characters", storage.ErrInvalidInput)
	}
	now := time.Now().UTC()
	org := Actor{
		ID:             NewID(),
		URI:            OrganizationURI(origin, normalized),
		Kind:           "organization",
		Username:       normalized,
		InstanceDomain: owner.InstanceDomain,
		DisplayName:    displayName,
		Bio:            strings.TrimSpace(bio),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if err := s.InsertActor(ctx, tx, org); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return storage.ErrConflict
			}
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO organization_members (org_actor_id, actor_id, role)
			VALUES ($1, $2, 'owner')`, org.ID, owner.ID); err != nil {
			return fmt.Errorf("insert organization owner: %w", err)
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: owner.URI, Action: "organization.create", TargetType: "organization", TargetID: org.ID,
			Metadata: map[string]any{"slug": normalized},
		})
	})
	if err != nil {
		return Actor{}, err
	}
	return org, nil
}

// UpdateOrganization edits an organization's display name and bio.
func (s *Store) UpdateOrganization(ctx context.Context, orgID, displayName, bio string, acting Actor, ip string) (Actor, error) {
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		displayName = strings.TrimSpace(acting.Username)
	}
	if len(displayName) > 100 {
		return Actor{}, fmt.Errorf("%w: display name must be at most 100 characters", storage.ErrInvalidInput)
	}
	if len(bio) > 1000 {
		return Actor{}, fmt.Errorf("%w: bio must be at most 1000 characters", storage.ErrInvalidInput)
	}
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE actors SET display_name = $2, bio = $3, updated_at = now()
			WHERE id = $1 AND kind = 'organization' AND deleted_at IS NULL`,
			orgID, displayName, strings.TrimSpace(bio))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return storage.ErrNotFound
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: acting.URI, Action: "organization.update", TargetType: "organization", TargetID: orgID,
			Metadata: map[string]any{"displayName": displayName}, IPAddress: ip,
		})
	})
	if err != nil {
		return Actor{}, err
	}
	return s.GetActorByID(ctx, s.db.Pool, orgID)
}

// DeleteOrganization soft-deletes an organization. It refuses when the
// organization still owns repositories.
func (s *Store) DeleteOrganization(ctx context.Context, orgID string, acting Actor, ip string) error {
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var repoCount int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM repositories
			WHERE owner_actor_id = $1 AND deleted_at IS NULL`, orgID).Scan(&repoCount); err != nil {
			return err
		}
		if repoCount > 0 {
			return fmt.Errorf("%w: organization still owns %d repositories", storage.ErrConflict, repoCount)
		}
		tag, err := tx.Exec(ctx, `
			UPDATE actors SET deleted_at = now(), updated_at = now()
			WHERE id = $1 AND kind = 'organization' AND deleted_at IS NULL`, orgID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return storage.ErrNotFound
		}
		if _, err := tx.Exec(ctx, `DELETE FROM organization_members WHERE org_actor_id = $1`, orgID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: acting.URI, Action: "organization.delete", TargetType: "organization", TargetID: orgID,
			IPAddress: ip,
		})
	})
}

func (s *Store) GetOrganizationBySlug(ctx context.Context, q storage.DBTX, domain, slug string) (Actor, error) {
	a, err := scanActor(q.QueryRow(ctx, `SELECT `+actorColumns+`
		FROM actors WHERE instance_domain = $1 AND username = $2 AND kind = 'organization' AND deleted_at IS NULL`,
		domain, strings.ToLower(strings.TrimSpace(slug))))
	if err != nil {
		return Actor{}, fmt.Errorf("get organization: %w", err)
	}
	return a, nil
}

func (s *Store) ListOrganizationsForActor(ctx context.Context, q storage.DBTX, domain, actorID string) ([]OrganizationMembership, error) {
	rows, err := q.Query(ctx, `
		SELECT m.role, a.id::text, a.uri, a.kind, a.username, a.instance_domain,
		       a.display_name, a.bio, a.avatar_url, a.is_admin,
		       a.created_at, a.updated_at, a.deleted_at
		FROM organization_members m
		JOIN actors a ON a.id = m.org_actor_id
		WHERE m.actor_id = $1 AND a.instance_domain = $2
		  AND a.kind = 'organization' AND a.deleted_at IS NULL
		ORDER BY a.username`, actorID, domain)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	memberships := []OrganizationMembership{}
	for rows.Next() {
		var m OrganizationMembership
		if err := rows.Scan(&m.Role,
			&m.Organization.ID, &m.Organization.URI, &m.Organization.Kind, &m.Organization.Username, &m.Organization.InstanceDomain,
			&m.Organization.DisplayName, &m.Organization.Bio, &m.Organization.AvatarURL, &m.Organization.IsAdmin,
			&m.Organization.CreatedAt, &m.Organization.UpdatedAt, &m.Organization.DeletedAt,
		); err != nil {
			return nil, err
		}
		memberships = append(memberships, m)
	}
	return memberships, rows.Err()
}

func (s *Store) ListOrganizationMembers(ctx context.Context, q storage.DBTX, orgID string) ([]OrganizationMember, error) {
	rows, err := q.Query(ctx, `
		SELECT m.role, a.id::text, a.uri, a.kind, a.username, a.instance_domain,
		       a.display_name, a.bio, a.avatar_url, a.is_admin,
		       a.created_at, a.updated_at, a.deleted_at
		FROM organization_members m
		JOIN actors a ON a.id = m.actor_id
		WHERE m.org_actor_id = $1 AND a.deleted_at IS NULL
		ORDER BY a.username`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []OrganizationMember{}
	for rows.Next() {
		var m OrganizationMember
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

func (s *Store) GetOrganizationRole(ctx context.Context, q storage.DBTX, orgID, actorID string) (string, error) {
	var role string
	err := q.QueryRow(ctx, `
		SELECT role FROM organization_members WHERE org_actor_id = $1 AND actor_id = $2`, orgID, actorID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return role, nil
}

// UpsertOrganizationMember adds or changes an organization member. Last-owner
// demotion is rejected. Authorization of the caller is performed by the API.
func (s *Store) UpsertOrganizationMember(ctx context.Context, orgID string, target Actor, role string, acting Actor, ip string) error {
	if !target.IsLocal() {
		return fmt.Errorf("%w: organization members must be local users", storage.ErrInvalidInput)
	}
	if role != "owner" && role != "admin" && role != "member" {
		return fmt.Errorf("%w: role must be owner, admin, or member", storage.ErrInvalidInput)
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var existingRole string
		err := tx.QueryRow(ctx, `
			SELECT role FROM organization_members WHERE org_actor_id = $1 AND actor_id = $2 FOR UPDATE`,
			orgID, target.ID).Scan(&existingRole)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if existingRole == "owner" && role != "owner" {
			var owners int
			if err := tx.QueryRow(ctx, `
				SELECT count(*) FROM organization_members WHERE org_actor_id = $1 AND role = 'owner'`, orgID).Scan(&owners); err != nil {
				return err
			}
			if owners <= 1 {
				return fmt.Errorf("%w: cannot demote the last organization owner", storage.ErrInvalidInput)
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO organization_members (org_actor_id, actor_id, role)
			VALUES ($1, $2, $3)
			ON CONFLICT (org_actor_id, actor_id) DO UPDATE SET role = EXCLUDED.role`,
			orgID, target.ID, role); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: acting.URI, Action: "organization.member.set", TargetType: "organization", TargetID: orgID,
			Metadata: map[string]any{"member": target.Username, "role": role}, IPAddress: ip,
		})
	})
}

func (s *Store) RemoveOrganizationMember(ctx context.Context, orgID string, target Actor, acting Actor, ip string) error {
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var existingRole string
		err := tx.QueryRow(ctx, `
			SELECT role FROM organization_members WHERE org_actor_id = $1 AND actor_id = $2 FOR UPDATE`,
			orgID, target.ID).Scan(&existingRole)
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.ErrNotFound
		}
		if err != nil {
			return err
		}
		if existingRole == "owner" {
			var owners int
			if err := tx.QueryRow(ctx, `
				SELECT count(*) FROM organization_members WHERE org_actor_id = $1 AND role = 'owner'`, orgID).Scan(&owners); err != nil {
				return err
			}
			if owners <= 1 {
				return fmt.Errorf("%w: cannot remove the last organization owner", storage.ErrInvalidInput)
			}
		}
		if _, err := tx.Exec(ctx, `
			DELETE FROM organization_members WHERE org_actor_id = $1 AND actor_id = $2`, orgID, target.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: acting.URI, Action: "organization.member.remove", TargetType: "organization", TargetID: orgID,
			Metadata: map[string]any{"member": target.Username}, IPAddress: ip,
		})
	})
}
