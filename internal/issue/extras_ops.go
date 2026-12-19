package issue

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

// ExtrasInput replaces an issue's labels/assignees and optionally changes its
// milestone. Used by federated issue.update activities and local extras APIs.
type ExtrasInput struct {
	Labels       *[]string
	Assignees    *[]string
	Milestone    *string // nil = unchanged; "" = clear; otherwise milestone title or number
	MilestoneSet bool
}

// SetExtras applies label, assignee, and milestone changes atomically. The
// issue author or a repository writer may change them.
func (s *Service) SetExtras(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, input ExtrasInput, ip string) (Issue, error) {
	if actor == nil {
		return Issue{}, permission.ErrForbidden
	}
	if repo.Archived {
		return Issue{}, permission.ErrForbidden
	}
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return Issue{}, err
	}
	current, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return Issue{}, err
	}
	if current.AuthorActorURI != actor.URI && !role.CanWrite() {
		return Issue{}, permission.ErrForbidden
	}

	var labelIDs []string
	if input.Labels != nil {
		labelIDs, err = s.resolveLabelRefs(ctx, repo.ID, *input.Labels)
		if err != nil {
			return Issue{}, err
		}
	}
	var assigneeURIs []string
	if input.Assignees != nil {
		assigneeURIs, err = s.resolveAssigneeRefs(ctx, *input.Assignees)
		if err != nil {
			return Issue{}, err
		}
	}
	var milestoneID *string
	if input.MilestoneSet && input.Milestone != nil {
		ref := strings.TrimSpace(*input.Milestone)
		if ref == "" {
			milestoneID = nil
		} else {
			id, resolveErr := s.resolveMilestoneRef(ctx, repo.ID, ref)
			if resolveErr != nil {
				return Issue{}, resolveErr
			}
			milestoneID = &id
		}
	}

	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if input.Labels != nil {
			if _, err := tx.Exec(ctx, `DELETE FROM issue_labels WHERE issue_id = $1`, current.ID); err != nil {
				return err
			}
			for _, labelID := range labelIDs {
				if _, err := tx.Exec(ctx, `
					INSERT INTO issue_labels (issue_id, label_id) VALUES ($1, $2)
					ON CONFLICT DO NOTHING`, current.ID, labelID); err != nil {
					return err
				}
			}
		}
		if input.Assignees != nil {
			if _, err := tx.Exec(ctx, `DELETE FROM issue_assignees WHERE issue_id = $1`, current.ID); err != nil {
				return err
			}
			for _, uri := range assigneeURIs {
				if _, err := tx.Exec(ctx, `
					INSERT INTO issue_assignees (issue_id, actor_uri) VALUES ($1, $2)
					ON CONFLICT DO NOTHING`, current.ID, uri); err != nil {
					return err
				}
			}
		}
		if input.MilestoneSet {
			if _, err := tx.Exec(ctx, `
				UPDATE issues SET milestone_id = $2::uuid, updated_at = now() WHERE id = $1`,
				current.ID, milestoneID); err != nil {
				return err
			}
		}
		if input.Labels != nil || input.Assignees != nil || input.MilestoneSet {
			if _, err := tx.Exec(ctx, `UPDATE issues SET updated_at = now() WHERE id = $1`, current.ID); err != nil {
				return err
			}
		}
		metadata := map[string]any{}
		if input.Labels != nil {
			metadata["labels"] = labelIDs
		}
		if input.Assignees != nil {
			metadata["assignees"] = assigneeURIs
		}
		if input.MilestoneSet {
			if milestoneID != nil {
				metadata["milestone"] = *milestoneID
			} else {
				metadata["milestone"] = ""
			}
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "issue.extras", TargetType: "issue", TargetID: current.URI,
			Metadata: metadata, IPAddress: ip,
		})
	})
	if err != nil {
		return Issue{}, err
	}
	updated, err := s.Get(ctx, repo, number, actor)
	if err != nil {
		return Issue{}, err
	}
	s.notifyEvent(ctx, repo, updated, actor.URI, "issue.update", "")
	return updated, nil
}

func (s *Service) resolveLabelRefs(ctx context.Context, repoID string, refs []string) ([]string, error) {
	ids := make([]string, 0, len(refs))
	seen := map[string]bool{}
	for _, raw := range refs {
		ref := strings.TrimSpace(raw)
		if ref == "" {
			continue
		}
		var id string
		err := s.db.Pool.QueryRow(ctx, `
			SELECT id::text FROM labels
			WHERE repository_id = $1 AND (id::text = $2 OR lower(name) = lower($2))
			LIMIT 1`, repoID, ref).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: unknown label %q", storage.ErrInvalidInput, ref)
		}
		if err != nil {
			return nil, err
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (s *Service) resolveAssigneeRefs(ctx context.Context, refs []string) ([]string, error) {
	uris := make([]string, 0, len(refs))
	seen := map[string]bool{}
	for _, raw := range refs {
		ref := strings.TrimSpace(raw)
		if ref == "" {
			continue
		}
		var target identity.Actor
		var err error
		if strings.Contains(ref, "://") {
			target, err = s.actors.GetActorByURI(ctx, s.db.Pool, ref)
		} else {
			username := ref
			if at := strings.LastIndex(username, "@"); at > 0 {
				domain := username[at+1:]
				if !strings.EqualFold(domain, s.cfg.Domain()) {
					return nil, fmt.Errorf("%w: remote assignees must be referenced by actor URI", storage.ErrInvalidInput)
				}
				username = username[:at]
			}
			target, err = s.actors.GetActorByUsername(ctx, s.db.Pool, s.cfg.Domain(), strings.ToLower(username))
		}
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				return nil, fmt.Errorf("%w: unknown assignee %q", storage.ErrInvalidInput, ref)
			}
			return nil, err
		}
		if !seen[target.URI] {
			seen[target.URI] = true
			uris = append(uris, target.URI)
		}
	}
	return uris, nil
}

func (s *Service) resolveMilestoneRef(ctx context.Context, repoID, ref string) (string, error) {
	var id string
	err := s.db.Pool.QueryRow(ctx, `
		SELECT id::text FROM milestones
		WHERE repository_id = $1 AND (lower(title) = lower($2) OR number::text = $2)
		LIMIT 1`, repoID, ref).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: unknown milestone %q", storage.ErrInvalidInput, ref)
	}
	if err != nil {
		return "", err
	}
	return id, nil
}
