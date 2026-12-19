// Package notification stores in-app notifications for local actors.
package notification

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

// Notification is an in-app notification for one local actor.
type Notification struct {
	ID           string     `json:"id"`
	ActorID      string     `json:"-"`
	Type         string     `json:"type"`
	ActorURI     string     `json:"actor"`
	RepositoryID string     `json:"repositoryId,omitempty"`
	SubjectType  string     `json:"subjectType"`
	SubjectID    string     `json:"subjectId,omitempty"`
	SubjectURI   string     `json:"subjectUri"`
	Title        string     `json:"title"`
	Body         string     `json:"body"`
	Read         bool       `json:"read"`
	ReadAt       *time.Time `json:"readAt,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
}

// Service manages notification storage and fan-out.
type Service struct {
	db     *storage.DB
	cfg    config.Config
	actors *identity.Store
	logger *slog.Logger
}

func NewService(db *storage.DB, cfg config.Config, actors *identity.Store, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{db: db, cfg: cfg, actors: actors, logger: logger}
}

// List returns notifications for an actor, newest first, plus the unread count.
func (s *Service) List(ctx context.Context, actorID string, unreadOnly bool, limit, offset int) ([]Notification, int, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}
	where := `actor_id = $1`
	if unreadOnly {
		where += ` AND read_at IS NULL`
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT id::text, type, actor_uri, COALESCE(repository_id::text, ''), subject_type,
		       COALESCE(subject_id::text, ''), subject_uri, title, body, read_at, created_at
		FROM notifications
		WHERE `+where+`
		ORDER BY created_at DESC
		LIMIT $2 OFFSET $3`, actorID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	items := []Notification{}
	for rows.Next() {
		var n Notification
		var readAt *time.Time
		if err := rows.Scan(&n.ID, &n.Type, &n.ActorURI, &n.RepositoryID, &n.SubjectType,
			&n.SubjectID, &n.SubjectURI, &n.Title, &n.Body, &readAt, &n.CreatedAt); err != nil {
			return nil, 0, err
		}
		if readAt != nil {
			n.Read = true
			n.ReadAt = readAt
		}
		items = append(items, n)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	var unread int
	if err := s.db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM notifications WHERE actor_id = $1 AND read_at IS NULL`, actorID).Scan(&unread); err != nil {
		return nil, 0, err
	}
	return items, unread, nil
}

// UnreadCount returns the number of unread notifications for an actor.
func (s *Service) UnreadCount(ctx context.Context, actorID string) (int, error) {
	var count int
	err := s.db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM notifications WHERE actor_id = $1 AND read_at IS NULL`, actorID).Scan(&count)
	return count, err
}

// MarkRead marks one notification read.
func (s *Service) MarkRead(ctx context.Context, actorID, notificationID string) error {
	tag, err := s.db.Pool.Exec(ctx, `
		UPDATE notifications SET read_at = COALESCE(read_at, now())
		WHERE id::text = $1 AND actor_id = $2`, notificationID, actorID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return storage.ErrNotFound
	}
	return nil
}

// MarkAllRead marks every unread notification read and returns the count.
func (s *Service) MarkAllRead(ctx context.Context, actorID string) (int64, error) {
	tag, err := s.db.Pool.Exec(ctx, `
		UPDATE notifications SET read_at = now()
		WHERE actor_id = $1 AND read_at IS NULL`, actorID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// Delete removes one notification belonging to the actor.
func (s *Service) Delete(ctx context.Context, actorID, notificationID string) error {
	tag, err := s.db.Pool.Exec(ctx, `
		DELETE FROM notifications WHERE id::text = $1 AND actor_id = $2`, notificationID, actorID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return storage.ErrNotFound
	}
	return nil
}

func (s *Service) insert(ctx context.Context, items []Notification) error {
	if len(items) == 0 {
		return nil
	}
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		for _, n := range items {
			var repoID, subjectID any
			if n.RepositoryID != "" {
				repoID = n.RepositoryID
			}
			if n.SubjectID != "" {
				subjectID = n.SubjectID
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO notifications (id, actor_id, type, actor_uri, repository_id, subject_type, subject_id, subject_uri, title, body, created_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
				n.ID, n.ActorID, n.Type, n.ActorURI, repoID, n.SubjectType, subjectID, n.SubjectURI, n.Title, n.Body, n.CreatedAt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		s.logger.Error("insert notifications", "count", len(items), "error", err)
	}
	return err
}
