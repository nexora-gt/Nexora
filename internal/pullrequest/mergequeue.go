package pullrequest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

type MergeQueueEntry struct {
	ID            string    `json:"id"`
	PullRequestID string    `json:"pullRequestId"`
	PRNumber      int       `json:"number"`
	Title         string    `json:"title"`
	Author        string    `json:"author"`
	TargetRef     string    `json:"targetRef"`
	Method        string    `json:"method"`
	Status        string    `json:"status"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

const mergeQueueSelect = `
	SELECT q.id::text, q.pull_request_id::text, p.number, p.title, p.author_actor_uri,
	       q.target_ref, q.method, q.status, q.created_at, q.updated_at
	FROM merge_queue_entries q
	JOIN pull_requests p ON p.id = q.pull_request_id`

func scanMergeQueueEntry(row pgx.Row) (MergeQueueEntry, error) {
	var e MergeQueueEntry
	err := row.Scan(&e.ID, &e.PullRequestID, &e.PRNumber, &e.Title, &e.Author, &e.TargetRef, &e.Method, &e.Status, &e.CreatedAt, &e.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return MergeQueueEntry{}, storage.ErrNotFound
	}
	return e, err
}

func (s *Service) ListMergeQueue(ctx context.Context, repo repository.Repository, actor *identity.Actor) ([]MergeQueueEntry, error) {
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.Pool.Query(ctx, mergeQueueSelect+`
		WHERE q.repository_id = $1 AND q.status = 'queued'
		ORDER BY q.created_at`, repo.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MergeQueueEntry{}
	for rows.Next() {
		entry, err := scanMergeQueueEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

func (s *Service) EnqueueMerge(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, method, ip string) (MergeQueueEntry, error) {
	if actor == nil {
		return MergeQueueEntry{}, permission.ErrForbidden
	}
	if repo.Archived {
		return MergeQueueEntry{}, permission.ErrForbidden
	}
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return MergeQueueEntry{}, err
	}
	pr, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return MergeQueueEntry{}, err
	}
	if pr.AuthorActorURI != actor.URI && !role.CanWrite() {
		return MergeQueueEntry{}, permission.ErrForbidden
	}
	if pr.State != "open" {
		return MergeQueueEntry{}, ErrNotMergeable
	}
	method = strings.ToLower(strings.TrimSpace(method))
	if method == "" {
		method = "merge"
	}
	if method != "merge" && method != "squash" && method != "rebase" {
		return MergeQueueEntry{}, fmt.Errorf("%w: merge method must be merge, squash, or rebase", storage.ErrInvalidInput)
	}
	var entryID string
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO merge_queue_entries (id, repository_id, pull_request_id, target_ref, method, status)
			VALUES ($1, $2, $3, $4, $5, 'queued')
			ON CONFLICT (pull_request_id) DO UPDATE SET
				method = EXCLUDED.method, target_ref = EXCLUDED.target_ref,
				status = 'queued', updated_at = now()
			RETURNING id::text`,
			identity.NewID(), repo.ID, pr.ID, pr.TargetRef, method).Scan(&entryID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.merge_queue.add", TargetType: "pull_request", TargetID: pr.URI,
			Metadata: map[string]any{"method": method}, IPAddress: ip,
		})
	})
	if err != nil {
		return MergeQueueEntry{}, err
	}
	_, _ = s.ProcessMergeQueue(ctx, repo, ip)
	return scanMergeQueueEntry(s.db.Pool.QueryRow(ctx, mergeQueueSelect+` WHERE q.id = $1`, entryID))
}

func (s *Service) RemoveFromMergeQueue(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, ip string) error {
	if actor == nil {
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
	if pr.AuthorActorURI != actor.URI && !role.CanWrite() {
		return permission.ErrForbidden
	}
	tag, err := s.db.Pool.Exec(ctx, `
		UPDATE merge_queue_entries SET status = 'removed', updated_at = now()
		WHERE pull_request_id = $1 AND status = 'queued'`, pr.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return storage.ErrNotFound
	}
	_ = storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
		ActorURI: actor.URI, Action: "pull_request.merge_queue.remove", TargetType: "pull_request", TargetID: pr.URI,
		IPAddress: ip,
	})
	return nil
}

// ProcessMergeQueue merges queued pull requests in FIFO order while they
// satisfy branch protection. The first blocked entry stops the queue so later
// PRs cannot jump ahead.
func (s *Service) ProcessMergeQueue(ctx context.Context, repo repository.Repository, ip string) (int, error) {
	if repo.Archived {
		return 0, nil
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT q.id::text, p.number, p.state, p.draft, p.target_ref, q.method
		FROM merge_queue_entries q
		JOIN pull_requests p ON p.id = q.pull_request_id
		WHERE q.repository_id = $1 AND q.status = 'queued'
		ORDER BY q.created_at
		LIMIT 20`, repo.ID)
	if err != nil {
		return 0, err
	}
	type queued struct {
		entryID   string
		number    int
		state     string
		draft     bool
		targetRef string
		method    string
	}
	var queue []queued
	for rows.Next() {
		var item queued
		if err := rows.Scan(&item.entryID, &item.number, &item.state, &item.draft, &item.targetRef, &item.method); err != nil {
			rows.Close()
			return 0, err
		}
		queue = append(queue, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	merged := 0
	actor := repo.Owner
	for _, item := range queue {
		if item.state != "open" {
			_, _ = s.db.Pool.Exec(ctx, `UPDATE merge_queue_entries SET status = 'removed', updated_at = now() WHERE id = $1`, item.entryID)
			continue
		}
		if item.draft {
			break
		}
		if _, err := s.Merge(ctx, repo, item.number, &actor, item.method, ip); err != nil {
			break
		}
		_, _ = s.db.Pool.Exec(ctx, `UPDATE merge_queue_entries SET status = 'merged', updated_at = now() WHERE id = $1`, item.entryID)
		merged++
	}
	return merged, nil
}
