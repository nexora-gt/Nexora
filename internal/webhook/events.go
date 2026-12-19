package webhook

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"nexora.dev/nexora/internal/git"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/issue"
	"nexora.dev/nexora/internal/pullrequest"
	"nexora.dev/nexora/internal/release"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

func repositoryPayload(repo repository.Repository) map[string]any {
	return map[string]any{
		"id":         repo.ID,
		"uri":        repo.URI,
		"name":       repo.Name,
		"owner":      repo.Owner.Username,
		"visibility": repo.Visibility,
	}
}

func categoryForEvent(event string) string {
	switch {
	case strings.HasPrefix(event, "issue."):
		return "issues"
	case strings.HasPrefix(event, "pull_request."):
		return "pull_requests"
	case strings.HasPrefix(event, "release."):
		return "releases"
	case event == "push":
		return "push"
	default:
		return ""
	}
}

type RefUpdate struct {
	Ref    string `json:"ref"`
	OldSHA string `json:"oldSha"`
	NewSHA string `json:"newSha"`
}

// SnapshotRefs captures branch and tag refs for push webhook diffing.
func SnapshotRefs(ctx context.Context, bare *git.Repo) map[string]string {
	refs := map[string]string{}
	if branches, err := bare.ListBranches(ctx); err == nil {
		for _, branch := range branches {
			refs["refs/heads/"+branch.Name] = branch.SHA
		}
	}
	if tags, err := bare.ListTags(ctx); err == nil {
		for _, tag := range tags {
			refs["refs/tags/"+tag.Name] = tag.SHA
		}
	}
	return refs
}

// DiffRefs compares two snapshots and returns changed refs in stable order.
func DiffRefs(before, after map[string]string) []RefUpdate {
	names := map[string]bool{}
	for name := range before {
		names[name] = true
	}
	for name := range after {
		names[name] = true
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	updates := []RefUpdate{}
	for _, name := range sorted {
		oldSHA := before[name]
		newSHA := after[name]
		if oldSHA != newSHA {
			updates = append(updates, RefUpdate{Ref: name, OldSHA: oldSHA, NewSHA: newSHA})
		}
	}
	return updates
}

// PushEvent enqueues push webhook deliveries for changed refs.
func (s *Service) PushEvent(ctx context.Context, repo repository.Repository, actorURI string, updates []RefUpdate) error {
	if s == nil || len(updates) == 0 {
		return nil
	}
	return s.enqueue(ctx, repo, "push", map[string]any{
		"actor":      actorURI,
		"refUpdates": updates,
	})
}

func (s *Service) enqueue(ctx context.Context, repo repository.Repository, event string, extra map[string]any) error {
	category := categoryForEvent(event)
	if category == "" {
		return nil
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT id::text FROM webhooks
		WHERE repository_id = $1 AND active
		  AND ('*' = ANY(events) OR $2 = ANY(events))`, repo.ID, category)
	if err != nil {
		return err
	}
	var webhookIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		webhookIDs = append(webhookIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(webhookIDs) == 0 {
		return nil
	}
	now := time.Now().UTC()
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		for _, webhookID := range webhookIDs {
			deliveryID := identity.NewID()
			payload := map[string]any{
				"event":      event,
				"deliveryId": deliveryID,
				"createdAt":  now.Format(time.RFC3339),
				"repository": repositoryPayload(repo),
			}
			for key, value := range extra {
				payload[key] = value
			}
			data, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO webhook_deliveries (id, webhook_id, event, payload, created_at)
				VALUES ($1, $2, $3, $4::jsonb, $5)`, deliveryID, webhookID, event, string(data), now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.Wake()
	return nil
}

// IssueEvent enqueues webhook deliveries for issue events.
func (s *Service) IssueEvent(ctx context.Context, repo repository.Repository, entity issue.Issue, actorURI, eventType, text string) error {
	if s == nil {
		return nil
	}
	return s.enqueue(ctx, repo, eventType, map[string]any{
		"actor": actorURI,
		"text":  text,
		"issue": entity,
	})
}

// PullRequestEvent enqueues webhook deliveries for pull request lifecycle events.
func (s *Service) PullRequestEvent(ctx context.Context, repo repository.Repository, pr pullrequest.PullRequest, actorURI, eventType, text string) error {
	if s == nil {
		return nil
	}
	return s.enqueue(ctx, repo, eventType, map[string]any{
		"actor":       actorURI,
		"text":        text,
		"pullRequest": pr,
	})
}

// ReviewEvent enqueues webhook deliveries for pull request reviews.
func (s *Service) ReviewEvent(ctx context.Context, repo repository.Repository, pr pullrequest.PullRequest, review pullrequest.Review, actorURI string) error {
	if s == nil {
		return nil
	}
	return s.enqueue(ctx, repo, "pull_request.review", map[string]any{
		"actor":       actorURI,
		"pullRequest": pr,
		"review":      review,
	})
}

// ReleaseEvent enqueues webhook deliveries for release events.
func (s *Service) ReleaseEvent(ctx context.Context, repo repository.Repository, rel release.Release, actorURI, eventType string) error {
	if s == nil {
		return nil
	}
	return s.enqueue(ctx, repo, eventType, map[string]any{
		"actor":   actorURI,
		"release": rel,
	})
}
