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
	"nexora.dev/nexora/internal/issue"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

// Reopen moves a closed pull request back to open. Merged pull requests cannot
// be reopened.
func (s *Service) Reopen(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, ip string) (PullRequest, error) {
	if actor == nil {
		return PullRequest{}, permission.ErrForbidden
	}
	if repo.Archived {
		return PullRequest{}, permission.ErrForbidden
	}
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return PullRequest{}, err
	}
	pr, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return PullRequest{}, err
	}
	if pr.AuthorActorURI != actor.URI && !role.CanWrite() {
		return PullRequest{}, permission.ErrForbidden
	}
	if pr.State == "merged" {
		return PullRequest{}, ErrNotMergeable
	}
	if pr.State == "open" {
		return s.Get(ctx, repo, number, actor)
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE pull_requests SET state = 'open', closed_at = NULL, updated_at = now()
			WHERE id = $1 AND state = 'closed'`, pr.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.reopen", TargetType: "pull_request", TargetID: pr.URI, IPAddress: ip,
		})
	})
	if err != nil {
		return PullRequest{}, err
	}
	reopened, err := s.Get(ctx, repo, number, actor)
	if err != nil {
		return PullRequest{}, err
	}
	s.notifyPR(ctx, repo, reopened, actor.URI, "pull_request.reopen", "")
	return reopened, nil
}

// UpdateLocal edits a pull request's title, body, and draft flag without
// changing its pinned head.
func (s *Service) UpdateLocal(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, input UpdateInput, ip string) (PullRequest, error) {
	if actor == nil {
		return PullRequest{}, permission.ErrForbidden
	}
	if repo.Archived {
		return PullRequest{}, permission.ErrForbidden
	}
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return PullRequest{}, err
	}
	pr, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return PullRequest{}, err
	}
	if pr.AuthorActorURI != actor.URI && !role.CanWrite() {
		return PullRequest{}, permission.ErrForbidden
	}
	if pr.State != "open" {
		return PullRequest{}, ErrNotMergeable
	}
	title := pr.Title
	body := pr.Body
	draft := pr.Draft
	if input.Title != nil {
		title = strings.TrimSpace(*input.Title)
		if title == "" || utf8.RuneCountInString(title) > maxPRTitleLength {
			return PullRequest{}, fmt.Errorf("%w: title must be 1-%d characters", storage.ErrInvalidInput, maxPRTitleLength)
		}
	}
	if input.Body != nil {
		body = *input.Body
		if len(body) > maxPRBodyLength {
			return PullRequest{}, fmt.Errorf("%w: body must be at most %d characters", storage.ErrInvalidInput, maxPRBodyLength)
		}
	}
	if input.Draft != nil {
		draft = *input.Draft
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE pull_requests SET title = $2, body = $3, draft = $4, updated_at = now()
			WHERE id = $1`, pr.ID, title, body, draft); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.update", TargetType: "pull_request", TargetID: pr.URI,
			Metadata: map[string]any{"draft": draft}, IPAddress: ip,
		})
	})
	if err != nil {
		return PullRequest{}, err
	}
	updated, err := s.Get(ctx, repo, number, actor)
	if err != nil {
		return PullRequest{}, err
	}
	s.notifyPR(ctx, repo, updated, actor.URI, "pull_request.update", updated.Body)
	return updated, nil
}

// DismissReview marks a review as dismissed. A repository writer or the
// reviewer may dismiss it. Dismissed reviews no longer count toward approvals.
func (s *Service) DismissReview(ctx context.Context, repo repository.Repository, number int, reviewID string, actor *identity.Actor, ip string) (Review, error) {
	if actor == nil {
		return Review{}, permission.ErrForbidden
	}
	if repo.Archived {
		return Review{}, permission.ErrForbidden
	}
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return Review{}, err
	}
	pr, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return Review{}, err
	}
	var review Review
	err = s.db.Pool.QueryRow(ctx, `
		SELECT id::text, uri, pull_request_id::text, reviewer_actor_uri,
		       COALESCE(reviewer_actor_id::text, ''), state, body, commit_sha, created_at, dismissed_at
		FROM pull_request_reviews
		WHERE id::text = $1 AND pull_request_id = $2`, reviewID, pr.ID,
	).Scan(&review.ID, &review.URI, &review.PullRequestID, &review.ReviewerActor, &review.ReviewerActorID,
		&review.State, &review.Body, &review.CommitSHA, &review.CreatedAt, &review.DismissedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Review{}, storage.ErrNotFound
	}
	if err != nil {
		return Review{}, err
	}
	if review.ReviewerActor != actor.URI && !role.CanWrite() {
		return Review{}, permission.ErrForbidden
	}
	if review.DismissedAt != nil {
		return review, nil
	}
	now := time.Now().UTC()
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE pull_request_reviews SET dismissed_at = $2, updated_at = $2 WHERE id = $1`, review.ID, now); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.review.dismiss", TargetType: "pull_request", TargetID: pr.URI,
			Metadata: map[string]any{"reviewId": review.ID}, IPAddress: ip,
		})
	})
	if err != nil {
		return Review{}, err
	}
	review.DismissedAt = &now
	return review, nil
}

// PRExtrasInput replaces a pull request's labels/assignees and optionally
// changes its milestone.
type PRExtrasInput struct {
	Labels       *[]string
	Assignees    *[]string
	Milestone    *string
	MilestoneSet bool
}

// SetExtras applies label, assignee, and milestone changes to a pull request.
// The PR author or a repository writer may change them.
func (s *Service) SetExtras(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, input PRExtrasInput, ip string) (PullRequest, error) {
	if actor == nil {
		return PullRequest{}, permission.ErrForbidden
	}
	if repo.Archived {
		return PullRequest{}, permission.ErrForbidden
	}
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return PullRequest{}, err
	}
	current, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return PullRequest{}, err
	}
	if current.AuthorActorURI != actor.URI && !role.CanWrite() {
		return PullRequest{}, permission.ErrForbidden
	}
	var labelIDs []string
	if input.Labels != nil {
		labelIDs, err = s.resolvePRLabelRefs(ctx, repo.ID, *input.Labels)
		if err != nil {
			return PullRequest{}, err
		}
	}
	var assigneeURIs []string
	if input.Assignees != nil {
		assigneeURIs, err = s.resolvePRAssigneeRefs(ctx, *input.Assignees)
		if err != nil {
			return PullRequest{}, err
		}
	}
	var milestoneID *string
	if input.MilestoneSet && input.Milestone != nil {
		ref := strings.TrimSpace(*input.Milestone)
		if ref == "" {
			milestoneID = nil
		} else {
			id, resolveErr := s.resolvePRMilestoneRef(ctx, repo.ID, ref)
			if resolveErr != nil {
				return PullRequest{}, resolveErr
			}
			milestoneID = &id
		}
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if input.Labels != nil {
			if _, err := tx.Exec(ctx, `DELETE FROM pull_request_labels WHERE pull_request_id = $1`, current.ID); err != nil {
				return err
			}
			for _, labelID := range labelIDs {
				if _, err := tx.Exec(ctx, `
					INSERT INTO pull_request_labels (pull_request_id, label_id) VALUES ($1, $2)
					ON CONFLICT DO NOTHING`, current.ID, labelID); err != nil {
					return err
				}
			}
		}
		if input.Assignees != nil {
			if _, err := tx.Exec(ctx, `DELETE FROM pull_request_assignees WHERE pull_request_id = $1`, current.ID); err != nil {
				return err
			}
			for _, uri := range assigneeURIs {
				if _, err := tx.Exec(ctx, `
					INSERT INTO pull_request_assignees (pull_request_id, actor_uri) VALUES ($1, $2)
					ON CONFLICT DO NOTHING`, current.ID, uri); err != nil {
					return err
				}
			}
		}
		if input.MilestoneSet {
			if _, err := tx.Exec(ctx, `
				UPDATE pull_requests SET milestone_id = $2::uuid, updated_at = now() WHERE id = $1`,
				current.ID, milestoneID); err != nil {
				return err
			}
		}
		if input.Labels != nil || input.Assignees != nil || input.MilestoneSet {
			if _, err := tx.Exec(ctx, `UPDATE pull_requests SET updated_at = now() WHERE id = $1`, current.ID); err != nil {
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
			ActorURI: actor.URI, Action: "pull_request.extras", TargetType: "pull_request", TargetID: current.URI,
			Metadata: metadata, IPAddress: ip,
		})
	})
	if err != nil {
		return PullRequest{}, err
	}
	updated, err := s.Get(ctx, repo, number, actor)
	if err != nil {
		return PullRequest{}, err
	}
	s.notifyPR(ctx, repo, updated, actor.URI, "pull_request.update", "")
	return updated, nil
}

func (s *Service) resolvePRLabelRefs(ctx context.Context, repoID string, refs []string) ([]string, error) {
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

func (s *Service) resolvePRAssigneeRefs(ctx context.Context, refs []string) ([]string, error) {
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

func (s *Service) resolvePRMilestoneRef(ctx context.Context, repoID, ref string) (string, error) {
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

// CreateCommentFederated adds a PR comment from a remote activity,
// idempotently by originEventID.
func (s *Service) CreateCommentFederated(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, body, filePath string, line *int, side, originEventID, ip string) (PRComment, error) {
	if originEventID != "" {
		existing, err := s.getPRCommentByOriginEventID(ctx, originEventID)
		if err == nil {
			return existing, nil
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return PRComment{}, err
		}
	}
	return s.createComment(ctx, repo, number, actor, body, filePath, line, side, originEventID, ip)
}

func (s *Service) getPRCommentByOriginEventID(ctx context.Context, originEventID string) (PRComment, error) {
	return scanPRComment(s.db.Pool.QueryRow(ctx, prCommentSelect+` WHERE origin_event_id = $1`, originEventID))
}

// Ensure issue package stays referenced for the Milestone/Label types used in
// PullRequest.
var _ = issue.Label{}
