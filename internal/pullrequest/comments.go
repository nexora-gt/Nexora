package pullrequest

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

type PRComment struct {
	ID            string    `json:"id"`
	PullRequestID string    `json:"pullRequestId"`
	Author        string    `json:"author"`
	Body          string    `json:"body"`
	FilePath      string    `json:"path"`
	Line          *int      `json:"line,omitempty"`
	Side          string    `json:"side"`
	CommitSHA     string    `json:"commitSha"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

const prCommentSelect = `
	SELECT id::text, pull_request_id::text, author_actor_uri, body, file_path, line, side, commit_sha, created_at, updated_at
	FROM pull_request_comments`

func scanPRComment(row pgx.Row) (PRComment, error) {
	var c PRComment
	err := row.Scan(&c.ID, &c.PullRequestID, &c.Author, &c.Body, &c.FilePath, &c.Line, &c.Side, &c.CommitSHA, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return PRComment{}, storage.ErrNotFound
	}
	if err != nil {
		return PRComment{}, err
	}
	return c, nil
}

func (s *Service) listPRComments(ctx context.Context, prID string) ([]PRComment, error) {
	rows, err := s.db.Pool.Query(ctx, prCommentSelect+` WHERE pull_request_id = $1 ORDER BY created_at`, prID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	comments := []PRComment{}
	for rows.Next() {
		c, err := scanPRComment(rows)
		if err != nil {
			return nil, err
		}
		comments = append(comments, c)
	}
	return comments, rows.Err()
}

func (s *Service) ListComments(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor) ([]PRComment, error) {
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return nil, err
	}
	pr, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return nil, err
	}
	return s.listPRComments(ctx, pr.ID)
}

func validatePRCommentBody(body string) (string, error) {
	if strings.TrimSpace(body) == "" || utf8.RuneCountInString(body) > maxPRBodyLength {
		return "", fmt.Errorf("%w: comment must be 1-%d characters", storage.ErrInvalidInput, maxPRBodyLength)
	}
	return body, nil
}

func (s *Service) CreateComment(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, body, filePath string, line *int, side, ip string) (PRComment, error) {
	return s.createComment(ctx, repo, number, actor, body, filePath, line, side, "", ip)
}

func (s *Service) createComment(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, body, filePath string, line *int, side, originEventID, ip string) (PRComment, error) {
	if actor == nil {
		return PRComment{}, permission.ErrForbidden
	}
	if repo.Archived {
		return PRComment{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return PRComment{}, err
	}
	pr, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return PRComment{}, err
	}
	body, err = validatePRCommentBody(body)
	if err != nil {
		return PRComment{}, err
	}
	filePath = strings.TrimSpace(filePath)
	if len(filePath) > 500 || strings.ContainsAny(filePath, "\x00\r\n") {
		return PRComment{}, fmt.Errorf("%w: path must be at most 500 characters", storage.ErrInvalidInput)
	}
	side = strings.ToLower(strings.TrimSpace(side))
	if side == "" {
		side = "new"
	}
	if side != "new" && side != "old" {
		return PRComment{}, fmt.Errorf("%w: side must be new or old", storage.ErrInvalidInput)
	}
	if line != nil {
		if filePath == "" {
			return PRComment{}, fmt.Errorf("%w: path is required for line comments", storage.ErrInvalidInput)
		}
		if *line <= 0 {
			return PRComment{}, fmt.Errorf("%w: line must be positive", storage.ErrInvalidInput)
		}
	}
	now := time.Now().UTC()
	comment := PRComment{
		ID:            identity.NewID(),
		PullRequestID: pr.ID,
		Author:        actor.URI,
		Body:          body,
		FilePath:      filePath,
		Line:          line,
		Side:          side,
		CommitSHA:     pr.HeadSHA,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	var originEvent any
	if originEventID != "" {
		originEvent = originEventID
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO pull_request_comments (id, pull_request_id, author_actor_uri, author_actor_id, body, file_path, line, side, commit_sha, created_at, updated_at, origin_event_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			comment.ID, comment.PullRequestID, comment.Author, actor.ID, comment.Body, comment.FilePath, comment.Line, comment.Side, comment.CommitSHA, comment.CreatedAt, comment.UpdatedAt, originEvent); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE pull_requests SET updated_at = now() WHERE id = $1`, pr.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.comment", TargetType: "pull_request", TargetID: pr.URI,
			Metadata: map[string]any{"path": comment.FilePath, "line": line, "commitSha": comment.CommitSHA}, IPAddress: ip,
		})
	})
	if err != nil {
		return PRComment{}, err
	}
	s.notifyPR(ctx, repo, pr, actor.URI, "pull_request.comment", body)
	return comment, nil
}

func (s *Service) UpdateComment(ctx context.Context, repo repository.Repository, number int, commentID string, actor *identity.Actor, body, ip string) (PRComment, error) {
	if actor == nil {
		return PRComment{}, permission.ErrForbidden
	}
	if repo.Archived {
		return PRComment{}, permission.ErrForbidden
	}
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return PRComment{}, err
	}
	pr, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return PRComment{}, err
	}
	comment, err := scanPRComment(s.db.Pool.QueryRow(ctx, prCommentSelect+` WHERE id::text = $1 AND pull_request_id = $2`, commentID, pr.ID))
	if err != nil {
		return PRComment{}, err
	}
	if comment.Author != actor.URI && !role.CanWrite() {
		return PRComment{}, permission.ErrForbidden
	}
	body, err = validatePRCommentBody(body)
	if err != nil {
		return PRComment{}, err
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE pull_request_comments SET body = $2, updated_at = now() WHERE id = $1`, comment.ID, body); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.comment.update", TargetType: "pull_request", TargetID: pr.URI,
			Metadata: map[string]any{"commentId": comment.ID}, IPAddress: ip,
		})
	})
	if err != nil {
		return PRComment{}, err
	}
	comment.Body = body
	comment.UpdatedAt = time.Now().UTC()
	return comment, nil
}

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
	pr, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return err
	}
	comment, err := scanPRComment(s.db.Pool.QueryRow(ctx, prCommentSelect+` WHERE id::text = $1 AND pull_request_id = $2`, commentID, pr.ID))
	if err != nil {
		return err
	}
	if comment.Author != actor.URI && !role.CanWrite() {
		return permission.ErrForbidden
	}
	return storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM pull_request_comments WHERE id = $1`, comment.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.comment.delete", TargetType: "pull_request", TargetID: pr.URI,
			Metadata: map[string]any{"commentId": comment.ID}, IPAddress: ip,
		})
	})
}
