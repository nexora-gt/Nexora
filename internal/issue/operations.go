package issue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

// UpdateComment edits an issue comment. The comment author or a repository
// writer may edit it.
func (s *Service) UpdateComment(ctx context.Context, repo repository.Repository, number int, commentID string, actor *identity.Actor, body, ip string) (Comment, error) {
	if actor == nil {
		return Comment{}, permission.ErrForbidden
	}
	if repo.Archived {
		return Comment{}, permission.ErrForbidden
	}
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return Comment{}, err
	}
	issue, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return Comment{}, err
	}
	var comment Comment
	err = s.db.Pool.QueryRow(ctx, `
		SELECT id::text, uri, issue_id::text, author_actor_uri,
		       COALESCE(author_actor_id::text, ''), body, created_at, updated_at
		FROM issue_comments
		WHERE id::text = $1 AND issue_id = $2 AND deleted_at IS NULL`, commentID, issue.ID,
	).Scan(&comment.ID, &comment.URI, &comment.IssueID, &comment.AuthorActorURI, &comment.AuthorActorID, &comment.Body, &comment.CreatedAt, &comment.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Comment{}, storage.ErrNotFound
	}
	if err != nil {
		return Comment{}, err
	}
	if comment.AuthorActorURI != actor.URI && !role.CanWrite() {
		return Comment{}, permission.ErrForbidden
	}
	if strings.TrimSpace(body) == "" || len(body) > maxBodyLength {
		return Comment{}, fmt.Errorf("%w: comment must be 1-%d characters", storage.ErrInvalidInput, maxBodyLength)
	}
	now := time.Now().UTC()
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE issue_comments SET body = $2, updated_at = $3 WHERE id = $1`, comment.ID, body, now); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "issue.comment.update", TargetType: "issue", TargetID: issue.URI,
			Metadata: map[string]any{"commentId": comment.ID}, IPAddress: ip,
		})
	})
	if err != nil {
		return Comment{}, err
	}
	comment.Body = body
	comment.UpdatedAt = now
	return comment, nil
}

// DeleteComment soft-deletes an issue comment. The comment author or a
// repository writer may delete it.
func (s *Service) DeleteComment(ctx context.Context, repo repository.Repository, number int, commentID string, actor *identity.Actor, ip string) error {
	if actor == nil {
		return permission.ErrForbidden
	}
	if repo.Archived {
		return permission.ErrForbidden
	}
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return err
	}
	issue, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return err
	}
	var author string
	err = s.db.Pool.QueryRow(ctx, `
		SELECT author_actor_uri FROM issue_comments
		WHERE id::text = $1 AND issue_id = $2 AND deleted_at IS NULL`, commentID, issue.ID,
	).Scan(&author)
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.ErrNotFound
	}
	if err != nil {
		return err
	}
	if author != actor.URI && !role.CanWrite() {
		return permission.ErrForbidden
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE issue_comments SET deleted_at = now(), updated_at = now() WHERE id = $1`, commentID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "issue.comment.delete", TargetType: "issue", TargetID: issue.URI,
			Metadata: map[string]any{"commentId": commentID}, IPAddress: ip,
		})
	})
}

// UpdateTemplate edits an existing issue template.
func (s *Service) UpdateTemplate(ctx context.Context, repo repository.Repository, actor *identity.Actor, templateID, name, title, body, ip string) (IssueTemplate, error) {
	if actor == nil {
		return IssueTemplate{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return IssueTemplate{}, err
	}
	name = strings.TrimSpace(name)
	title = strings.TrimSpace(title)
	if name == "" || utf8.RuneCountInString(name) > 50 {
		return IssueTemplate{}, fmt.Errorf("%w: template name must be 1-50 characters", storage.ErrInvalidInput)
	}
	if utf8.RuneCountInString(title) > maxTitleLength {
		return IssueTemplate{}, fmt.Errorf("%w: title must be at most %d characters", storage.ErrInvalidInput, maxTitleLength)
	}
	if len(body) > maxBodyLength {
		return IssueTemplate{}, fmt.Errorf("%w: body must be at most %d characters", storage.ErrInvalidInput, maxBodyLength)
	}
	var t IssueTemplate
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			UPDATE issue_templates
			SET name = $3, title = $4, body = $5, updated_at = now()
			WHERE id::text = $1 AND repository_id = $2
			RETURNING id::text, name, title, body, created_at, updated_at`,
			templateID, repo.ID, name, title, body,
		).Scan(&t.ID, &t.Name, &t.Title, &t.Body, &t.CreatedAt, &t.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.ErrNotFound
		}
		if err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "issue_template.update", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"templateId": t.ID, "name": t.Name}, IPAddress: ip,
		})
	})
	if err != nil {
		return IssueTemplate{}, err
	}
	return t, nil
}

// UpdateMilestone edits a milestone's title, description, and due date.
func (s *Service) UpdateMilestone(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, title, description string, dueOn *time.Time, ip string) (Milestone, error) {
	if actor == nil {
		return Milestone{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return Milestone{}, err
	}
	title = strings.TrimSpace(title)
	if title == "" || utf8.RuneCountInString(title) > maxTitleLength {
		return Milestone{}, fmt.Errorf("%w: milestone title must be 1-%d characters", storage.ErrInvalidInput, maxTitleLength)
	}
	if utf8.RuneCountInString(description) > 2000 {
		return Milestone{}, fmt.Errorf("%w: milestone description must be at most 2000 characters", storage.ErrInvalidInput)
	}
	var dueDate any
	if dueOn != nil {
		dueDate = dueOn.UTC().Format("2006-01-02")
	}
	var milestone Milestone
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var err error
		milestone, err = scanMilestone(tx.QueryRow(ctx, milestoneSelect+`
			WHERE repository_id = $1 AND number = $2`, repo.ID, number))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE milestones
			SET title = $2, description = $3, due_on = $4::date, updated_at = now()
			WHERE id = $1`, milestone.ID, title, strings.TrimSpace(description), dueDate); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "milestone.update", TargetType: "milestone", TargetID: milestone.ID,
			Metadata: map[string]any{"number": milestone.Number}, IPAddress: ip,
		})
	})
	if err != nil {
		return Milestone{}, err
	}
	return s.getMilestoneByID(ctx, milestone.ID)
}

// DeleteMilestone removes a milestone and clears it from issues and PRs.
func (s *Service) DeleteMilestone(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, ip string) error {
	if actor == nil {
		return permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return err
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var id string
		err := tx.QueryRow(ctx, `SELECT id::text FROM milestones WHERE repository_id = $1 AND number = $2`, repo.ID, number).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE issues SET milestone_id = NULL WHERE milestone_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE pull_requests SET milestone_id = NULL WHERE milestone_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM milestones WHERE id = $1`, id); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "milestone.delete", TargetType: "milestone", TargetID: id,
			Metadata: map[string]any{"repository": repo.URI, "number": number}, IPAddress: ip,
		})
	})
}
