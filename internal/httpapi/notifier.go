package httpapi

import (
	"context"

	"nexora.dev/nexora/internal/issue"
	"nexora.dev/nexora/internal/notification"
	"nexora.dev/nexora/internal/pullrequest"
	"nexora.dev/nexora/internal/release"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/webhook"
)

// combinedNotifier fans service events out to in-app notifications and
// repository webhooks.
type combinedNotifier struct {
	notifications *notification.Service
	webhooks      *webhook.Service
}

func (n *combinedNotifier) IssueEvent(ctx context.Context, repo repository.Repository, entity issue.Issue, actorURI, eventType, text string) error {
	if n.notifications != nil {
		_ = n.notifications.IssueEvent(ctx, repo, entity, actorURI, eventType, text)
	}
	if n.webhooks != nil {
		_ = n.webhooks.IssueEvent(ctx, repo, entity, actorURI, eventType, text)
	}
	return nil
}

func (n *combinedNotifier) PullRequestEvent(ctx context.Context, repo repository.Repository, pr pullrequest.PullRequest, actorURI, eventType, text string) error {
	if n.notifications != nil {
		_ = n.notifications.PullRequestEvent(ctx, repo, pr, actorURI, eventType, text)
	}
	if n.webhooks != nil {
		_ = n.webhooks.PullRequestEvent(ctx, repo, pr, actorURI, eventType, text)
	}
	return nil
}

func (n *combinedNotifier) ReviewEvent(ctx context.Context, repo repository.Repository, pr pullrequest.PullRequest, review pullrequest.Review, actorURI string) error {
	if n.notifications != nil {
		_ = n.notifications.ReviewEvent(ctx, repo, pr, review, actorURI)
	}
	if n.webhooks != nil {
		_ = n.webhooks.ReviewEvent(ctx, repo, pr, review, actorURI)
	}
	return nil
}

func (n *combinedNotifier) ReleaseEvent(ctx context.Context, repo repository.Repository, rel release.Release, actorURI, eventType string) error {
	if n.webhooks != nil {
		_ = n.webhooks.ReleaseEvent(ctx, repo, rel, actorURI, eventType)
	}
	return nil
}
