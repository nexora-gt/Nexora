package permission

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

type Role string

const (
	RoleNone  Role = ""
	RoleRead  Role = "read"
	RoleWrite Role = "write"
	RoleAdmin Role = "admin"
	RoleOwner Role = "owner"
)

var ErrForbidden = errors.New("forbidden")

func Rank(role Role) int {
	switch role {
	case RoleRead:
		return 1
	case RoleWrite:
		return 2
	case RoleAdmin:
		return 3
	case RoleOwner:
		return 4
	default:
		return 0
	}
}

func (r Role) AtLeast(required Role) bool {
	return Rank(r) >= Rank(required)
}

func (r Role) CanRead(visibility string) bool {
	if visibility == "public" {
		return true
	}
	return r.AtLeast(RoleRead)
}

func (r Role) CanWrite() bool {
	return r.AtLeast(RoleWrite)
}

func (r Role) CanAdmin(isLocal bool) bool {
	return isLocal && r.AtLeast(RoleAdmin)
}

// Allowed implements the generic action checks used by the conformance vector.
func Allowed(role Role, visibility, action string) bool {
	switch action {
	case "repo.read", "issue.read", "git.fetch":
		return role.CanRead(visibility)
	case "git.push", "issue.update", "issue.close", "issue.delete", "pull_request.merge":
		return role.CanWrite()
	case "repo.admin", "repository.grant", "repository.revoke":
		return role.AtLeast(RoleAdmin)
	default:
		return false
	}
}

// EffectiveRole resolves the actor's role for a repository. Nil actor means
// anonymous. Private repositories return RoleNone when no access exists.
func EffectiveRole(ctx context.Context, q storage.DBTX, repositoryID, ownerActorID, visibility string, actor *identity.Actor) (Role, error) {
	if actor == nil {
		return RoleNone, nil
	}
	if actor.ID == ownerActorID {
		return RoleOwner, nil
	}
	if actor.Kind == "remote" {
		var role string
		err := q.QueryRow(ctx, `
			SELECT role FROM repository_grants
			WHERE repository_id = $1 AND actor_uri = $2
			  AND revoked_at IS NULL
			  AND (expires_at IS NULL OR expires_at > now())
			ORDER BY created_at DESC
			LIMIT 1`, repositoryID, actor.URI,
		).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) {
			return RoleNone, nil
		}
		if err != nil {
			return RoleNone, err
		}
		if role == string(RoleWrite) {
			return RoleWrite, nil
		}
		return RoleRead, nil
	}

	best := RoleNone
	var ownerKind string
	if err := q.QueryRow(ctx, `SELECT kind FROM actors WHERE id = $1`, ownerActorID).Scan(&ownerKind); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return RoleNone, err
	}
	if ownerKind == "organization" && actor.Kind == "local" {
		var orgRole string
		err := q.QueryRow(ctx, `
			SELECT role FROM organization_members WHERE org_actor_id = $1 AND actor_id = $2`,
			ownerActorID, actor.ID).Scan(&orgRole)
		switch {
		case err == nil:
			switch orgRole {
			case "owner":
				best = RoleOwner
			case "admin":
				best = RoleAdmin
			default:
				best = RoleRead
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return RoleNone, err
		}
	}

	var role string
	err := q.QueryRow(ctx, `
		SELECT role FROM repository_members
		WHERE repository_id = $1 AND actor_id = $2`, repositoryID, actor.ID,
	).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return best, nil
	}
	if err != nil {
		return RoleNone, err
	}
	memberRole := Role(role)
	switch memberRole {
	case RoleAdmin, RoleWrite, RoleRead:
		if Rank(memberRole) > Rank(best) {
			return memberRole, nil
		}
		return best, nil
	default:
		return best, nil
	}
}
