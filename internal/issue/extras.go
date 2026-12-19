package issue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

// ListTemplates returns issue templates for a repository.
func (s *Service) ListTemplates(ctx context.Context, repo repository.Repository, actor *identity.Actor) ([]IssueTemplate, error) {
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT id::text, name, title, body, created_at, updated_at
		FROM issue_templates WHERE repository_id = $1 ORDER BY name`, repo.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	templates := []IssueTemplate{}
	for rows.Next() {
		var t IssueTemplate
		if err := rows.Scan(&t.ID, &t.Name, &t.Title, &t.Body, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		templates = append(templates, t)
	}
	return templates, rows.Err()
}

func (s *Service) CreateTemplate(ctx context.Context, repo repository.Repository, actor *identity.Actor, name, title, body, ip string) (IssueTemplate, error) {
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
	now := time.Now().UTC()
	t := IssueTemplate{ID: identity.NewID(), Name: name, Title: title, Body: body, CreatedAt: now, UpdatedAt: now}
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO issue_templates (id, repository_id, name, title, body, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			t.ID, repo.ID, t.Name, t.Title, t.Body, t.CreatedAt, t.UpdatedAt); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return storage.ErrConflict
			}
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "issue_template.create", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"name": t.Name}, IPAddress: ip,
		})
	})
	if err != nil {
		return IssueTemplate{}, err
	}
	return t, nil
}

func (s *Service) DeleteTemplate(ctx context.Context, repo repository.Repository, actor *identity.Actor, templateID, ip string) error {
	if actor == nil {
		return permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return err
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM issue_templates WHERE id::text = $1 AND repository_id = $2`, templateID, repo.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return storage.ErrNotFound
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "issue_template.delete", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"templateId": templateID}, IPAddress: ip,
		})
	})
}

func scanMilestone(row pgx.Row) (Milestone, error) {
	var m Milestone
	var due string
	err := row.Scan(&m.ID, &m.Number, &m.Title, &m.Description, &m.State, &due, &m.CreatedAt, &m.UpdatedAt, &m.ClosedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Milestone{}, storage.ErrNotFound
	}
	if err != nil {
		return Milestone{}, err
	}
	if due != "" {
		if parsed, parseErr := time.Parse("2006-01-02", due); parseErr == nil {
			m.DueOn = &parsed
		}
	}
	return m, nil
}

const milestoneSelect = `
	SELECT id::text, number, title, description, state,
	       COALESCE(to_char(due_on, 'YYYY-MM-DD'), ''), created_at, updated_at, closed_at
	FROM milestones`

func (s *Service) getMilestoneByID(ctx context.Context, id string) (Milestone, error) {
	return scanMilestone(s.db.Pool.QueryRow(ctx, milestoneSelect+` WHERE id::text = $1`, id))
}

// ListMilestones returns milestones for a repository (open first, then closed).
func (s *Service) ListMilestones(ctx context.Context, repo repository.Repository, actor *identity.Actor) ([]Milestone, error) {
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.Pool.Query(ctx, milestoneSelect+`
		WHERE repository_id = $1
		ORDER BY CASE WHEN state = 'open' THEN 0 ELSE 1 END, number`, repo.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	milestones := []Milestone{}
	for rows.Next() {
		m, err := scanMilestone(rows)
		if err != nil {
			return nil, err
		}
		milestones = append(milestones, m)
	}
	return milestones, rows.Err()
}

func (s *Service) CreateMilestone(ctx context.Context, repo repository.Repository, actor *identity.Actor, title, description string, dueOn *time.Time, ip string) (Milestone, error) {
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
	now := time.Now().UTC()
	m := Milestone{
		ID: identity.NewID(), Title: title, Description: strings.TrimSpace(description),
		State: "open", DueOn: dueOn, CreatedAt: now, UpdatedAt: now,
	}
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			UPDATE repositories SET milestone_counter = milestone_counter + 1, updated_at = now()
			WHERE id = $1 AND deleted_at IS NULL
			RETURNING milestone_counter`, repo.ID).Scan(&m.Number); err != nil {
			return fmt.Errorf("allocate milestone number: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO milestones (id, repository_id, number, title, description, state, due_on, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, 'open', $6::date, $7, $8)`,
			m.ID, repo.ID, m.Number, m.Title, m.Description, dueDate, m.CreatedAt, m.UpdatedAt); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "milestone.create", TargetType: "milestone", TargetID: m.ID,
			Metadata: map[string]any{"repository": repo.URI, "number": m.Number}, IPAddress: ip,
		})
	})
	if err != nil {
		return Milestone{}, err
	}
	return m, nil
}

func (s *Service) SetMilestoneState(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, state, ip string) (Milestone, error) {
	if actor == nil {
		return Milestone{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return Milestone{}, err
	}
	state = strings.ToLower(strings.TrimSpace(state))
	if state != "open" && state != "closed" {
		return Milestone{}, fmt.Errorf("%w: milestone state must be open or closed", storage.ErrInvalidInput)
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
			SET state = $2,
			    closed_at = CASE WHEN $2 = 'closed' THEN COALESCE(closed_at, now()) ELSE NULL END,
			    updated_at = now()
			WHERE id = $1`, milestone.ID, state); err != nil {
			return err
		}
		milestone.State = state
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "milestone.state", TargetType: "milestone", TargetID: milestone.ID,
			Metadata: map[string]any{"state": state}, IPAddress: ip,
		})
	})
	if err != nil {
		return Milestone{}, err
	}
	return s.getMilestoneByID(ctx, milestone.ID)
}

// SetIssueMilestone assigns or clears an issue's milestone.
func (s *Service) SetIssueMilestone(ctx context.Context, repo repository.Repository, issueNumber int, actor *identity.Actor, milestoneID, ip string) (Issue, error) {
	if actor == nil {
		return Issue{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return Issue{}, err
	}
	current, err := s.getRaw(ctx, s.db.Pool, repo.ID, issueNumber)
	if err != nil {
		return Issue{}, err
	}
	milestoneID = strings.TrimSpace(milestoneID)
	var milestoneValue any
	if milestoneID != "" {
		var milestoneRepo string
		err := s.db.Pool.QueryRow(ctx, `SELECT repository_id::text FROM milestones WHERE id::text = $1`, milestoneID).Scan(&milestoneRepo)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && milestoneRepo != repo.ID) {
			return Issue{}, storage.ErrNotFound
		}
		if err != nil {
			return Issue{}, err
		}
		milestoneValue = milestoneID
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE issues SET milestone_id = $2::uuid, updated_at = now()
			WHERE id = $1`, current.ID, milestoneValue); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "issue.milestone", TargetType: "issue", TargetID: current.URI,
			Metadata: map[string]any{"milestoneId": milestoneID}, IPAddress: ip,
		})
	})
	if err != nil {
		return Issue{}, err
	}
	updated, err := s.Get(ctx, repo, issueNumber, actor)
	if err != nil {
		return Issue{}, err
	}
	s.notifyEvent(ctx, repo, updated, actor.URI, "issue.update", "")
	return updated, nil
}
