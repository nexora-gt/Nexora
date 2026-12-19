package pullrequest

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

// BranchProtection requires approving reviews before a PR can be merged into a
// matching branch pattern.
type BranchProtection struct {
	Pattern           string    `json:"pattern"`
	RequiredApprovals int       `json:"requiredApprovals"`
	RequiredChecks    []string  `json:"requiredChecks"`
	RequiredReviewers []string  `json:"requiredReviewers"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

func (s *Service) ListBranchProtections(ctx context.Context, repo repository.Repository, actor *identity.Actor) ([]BranchProtection, error) {
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT pattern, required_approvals, required_checks, required_reviewers, created_at, updated_at
		FROM branch_protections WHERE repository_id = $1 ORDER BY pattern`, repo.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	protections := []BranchProtection{}
	for rows.Next() {
		var p BranchProtection
		if err := rows.Scan(&p.Pattern, &p.RequiredApprovals, &p.RequiredChecks, &p.RequiredReviewers, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		if p.RequiredChecks == nil {
			p.RequiredChecks = []string{}
		}
		if p.RequiredReviewers == nil {
			p.RequiredReviewers = []string{}
		}
		protections = append(protections, p)
	}
	return protections, rows.Err()
}

func (s *Service) SetBranchProtection(ctx context.Context, repo repository.Repository, actor *identity.Actor, pattern string, requiredApprovals int, requiredChecks, requiredReviewers []string, ip string) (BranchProtection, error) {
	if _, err := s.repos.AuthorizeAdmin(ctx, repo, actor); err != nil {
		return BranchProtection{}, err
	}
	pattern = strings.TrimSpace(pattern)
	if !validBranchPattern(pattern) {
		return BranchProtection{}, fmt.Errorf("%w: invalid branch pattern", storage.ErrInvalidInput)
	}
	if _, err := path.Match(pattern, "main"); err != nil {
		return BranchProtection{}, fmt.Errorf("%w: invalid branch pattern", storage.ErrInvalidInput)
	}
	if requiredApprovals < 0 || requiredApprovals > 20 {
		return BranchProtection{}, fmt.Errorf("%w: requiredApprovals must be between 0 and 20", storage.ErrInvalidInput)
	}
	checks, err := normalizeRequiredChecks(requiredChecks)
	if err != nil {
		return BranchProtection{}, err
	}
	reviewers, err := normalizeRequiredReviewers(requiredReviewers)
	if err != nil {
		return BranchProtection{}, err
	}
	var protection BranchProtection
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			INSERT INTO branch_protections (repository_id, pattern, required_approvals, required_checks, required_reviewers, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, now(), now())
			ON CONFLICT (repository_id, pattern) DO UPDATE SET
				required_approvals = EXCLUDED.required_approvals,
				required_checks = EXCLUDED.required_checks,
				required_reviewers = EXCLUDED.required_reviewers,
				updated_at = now()
			RETURNING pattern, required_approvals, required_checks, required_reviewers, created_at, updated_at`,
			repo.ID, pattern, requiredApprovals, checks, reviewers,
		).Scan(&protection.Pattern, &protection.RequiredApprovals, &protection.RequiredChecks, &protection.RequiredReviewers, &protection.CreatedAt, &protection.UpdatedAt)
		if err != nil {
			return err
		}
		if protection.RequiredChecks == nil {
			protection.RequiredChecks = []string{}
		}
		if protection.RequiredReviewers == nil {
			protection.RequiredReviewers = []string{}
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "branch_protection.set", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"pattern": pattern, "requiredApprovals": requiredApprovals, "requiredChecks": checks}, IPAddress: ip,
		})
	})
	if err != nil {
		return BranchProtection{}, err
	}
	if err := s.syncProtectedRefs(ctx, repo); err != nil {
		return BranchProtection{}, err
	}
	return protection, nil
}

func validBranchPattern(pattern string) bool {
	if pattern == "" || len(pattern) > 200 || strings.Contains(pattern, "..") {
		return false
	}
	for _, r := range pattern {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == '/' || r == '*' || r == '?' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func normalizeRequiredChecks(raw []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		check := strings.TrimSpace(item)
		if check == "" {
			continue
		}
		if len(check) > 100 || strings.ContainsAny(check, "\r\n\t") {
			return nil, fmt.Errorf("%w: required check names must be 1-100 characters", storage.ErrInvalidInput)
		}
		if !seen[check] {
			seen[check] = true
			out = append(out, check)
		}
	}
	if len(out) > 10 {
		return nil, fmt.Errorf("%w: at most 10 required checks are allowed", storage.ErrInvalidInput)
	}
	return out, nil
}

func normalizeRequiredReviewers(raw []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		reviewer := strings.TrimSpace(item)
		if reviewer == "" {
			continue
		}
		if len(reviewer) > 300 || strings.ContainsAny(reviewer, "\r\n\t") {
			return nil, fmt.Errorf("%w: required reviewers must be 1-300 characters", storage.ErrInvalidInput)
		}
		if !seen[reviewer] {
			seen[reviewer] = true
			out = append(out, reviewer)
		}
	}
	if len(out) > 10 {
		return nil, fmt.Errorf("%w: at most 10 required reviewers are allowed", storage.ErrInvalidInput)
	}
	return out, nil
}

func (s *Service) syncProtectedRefs(ctx context.Context, repo repository.Repository) error {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT pattern FROM branch_protections WHERE repository_id = $1 ORDER BY pattern`, repo.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	patterns := make([]string, 0)
	for rows.Next() {
		var pattern string
		if err := rows.Scan(&pattern); err != nil {
			return err
		}
		patterns = append(patterns, pattern)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	bare := s.repos.BareRepo(repo.ID)
	if err := bare.InstallHooks(); err != nil {
		return err
	}
	return bare.WriteProtectedPatterns(patterns)
}

func (s *Service) DeleteBranchProtection(ctx context.Context, repo repository.Repository, actor *identity.Actor, pattern, ip string) error {
	if _, err := s.repos.AuthorizeAdmin(ctx, repo, actor); err != nil {
		return err
	}
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return fmt.Errorf("%w: pattern is required", storage.ErrInvalidInput)
	}
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM branch_protections WHERE repository_id = $1 AND pattern = $2`, repo.ID, pattern)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return storage.ErrNotFound
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "branch_protection.delete", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"pattern": pattern}, IPAddress: ip,
		})
	})
	if err != nil {
		return err
	}
	return s.syncProtectedRefs(ctx, repo)
}

// checkMergeProtection enforces approval and required status check policies
// for the target branch.
func (s *Service) checkMergeProtection(ctx context.Context, tx pgx.Tx, repoID string, pr PullRequest) error {
	rows, err := tx.Query(ctx, `
		SELECT pattern, required_approvals, required_checks, required_reviewers FROM branch_protections WHERE repository_id = $1`, repoID)
	if err != nil {
		return err
	}
	required := 0
	checkSeen := map[string]bool{}
	var requiredChecks []string
	reviewerSeen := map[string]bool{}
	var requiredReviewers []string
	for rows.Next() {
		var pattern string
		var approvals int
		var checks []string
		var reviewers []string
		if err := rows.Scan(&pattern, &approvals, &checks, &reviewers); err != nil {
			rows.Close()
			return err
		}
		matched, matchErr := path.Match(pattern, pr.TargetRef)
		if matchErr == nil && matched {
			if approvals > required {
				required = approvals
			}
			for _, check := range checks {
				if !checkSeen[check] {
					checkSeen[check] = true
					requiredChecks = append(requiredChecks, check)
				}
			}
			for _, reviewer := range reviewers {
				if !reviewerSeen[reviewer] {
					reviewerSeen[reviewer] = true
					requiredReviewers = append(requiredReviewers, reviewer)
				}
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if required > 0 {
		var approvals int
		if err := tx.QueryRow(ctx, `
			SELECT count(DISTINCT reviewer_actor_uri)
			FROM pull_request_reviews
			WHERE pull_request_id = $1 AND state = 'approved'
			  AND commit_sha = $2 AND reviewer_actor_uri <> $3`,
			pr.ID, pr.HeadSHA, pr.AuthorActorURI,
		).Scan(&approvals); err != nil {
			return err
		}
		if approvals < required {
			return ErrApprovalRequired
		}
	}
	for _, reviewer := range requiredReviewers {
		reviewerURI := reviewer
		if !strings.Contains(reviewerURI, "://") {
			_ = tx.QueryRow(ctx, `
				SELECT uri FROM actors
				WHERE instance_domain = $1 AND username = $2 AND kind = 'local' AND deleted_at IS NULL`,
				s.cfg.Domain(), strings.ToLower(reviewerURI)).Scan(&reviewerURI)
		}
		var approved bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM pull_request_reviews
				WHERE pull_request_id = $1 AND state = 'approved'
				  AND commit_sha = $2 AND reviewer_actor_uri = $3
			)`, pr.ID, pr.HeadSHA, reviewerURI).Scan(&approved); err != nil {
			return err
		}
		if !approved {
			return fmt.Errorf("%w: %s", ErrRequiredReviewer, reviewer)
		}
	}
	for _, check := range requiredChecks {
		var state string
		err := tx.QueryRow(ctx, `
			SELECT state FROM commit_statuses
			WHERE repository_id = $1 AND sha = $2 AND context = $3`,
			repoID, pr.HeadSHA, check).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: %s is missing", ErrRequiredChecks, check)
		}
		if err != nil {
			return err
		}
		if state != "success" {
			return fmt.Errorf("%w: %s is %s", ErrRequiredChecks, check, state)
		}
	}
	return nil
}

type TagProtection struct {
	Pattern   string    `json:"pattern"`
	CreatedAt time.Time `json:"createdAt"`
}

func (s *Service) ListTagProtections(ctx context.Context, repo repository.Repository, actor *identity.Actor) ([]TagProtection, error) {
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT pattern, created_at FROM protected_tags WHERE repository_id = $1 ORDER BY pattern`, repo.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TagProtection{}
	for rows.Next() {
		var p TagProtection
		if err := rows.Scan(&p.Pattern, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Service) SetTagProtection(ctx context.Context, repo repository.Repository, actor *identity.Actor, pattern, ip string) (TagProtection, error) {
	if _, err := s.repos.AuthorizeAdmin(ctx, repo, actor); err != nil {
		return TagProtection{}, err
	}
	pattern = strings.TrimSpace(pattern)
	if !validBranchPattern(pattern) {
		return TagProtection{}, fmt.Errorf("%w: invalid tag pattern", storage.ErrInvalidInput)
	}
	if _, err := path.Match(pattern, "v1.0.0"); err != nil {
		return TagProtection{}, fmt.Errorf("%w: invalid tag pattern", storage.ErrInvalidInput)
	}
	var protection TagProtection
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO protected_tags (repository_id, pattern, created_at)
			VALUES ($1, $2, now())
			ON CONFLICT (repository_id, pattern) DO UPDATE SET pattern = EXCLUDED.pattern
			RETURNING pattern, created_at`, repo.ID, pattern,
		).Scan(&protection.Pattern, &protection.CreatedAt); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "tag_protection.set", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"pattern": pattern}, IPAddress: ip,
		})
	})
	if err != nil {
		return TagProtection{}, err
	}
	if err := s.syncProtectedTagRefs(ctx, repo); err != nil {
		return TagProtection{}, err
	}
	return protection, nil
}

func (s *Service) DeleteTagProtection(ctx context.Context, repo repository.Repository, actor *identity.Actor, pattern, ip string) error {
	if _, err := s.repos.AuthorizeAdmin(ctx, repo, actor); err != nil {
		return err
	}
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return fmt.Errorf("%w: pattern is required", storage.ErrInvalidInput)
	}
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM protected_tags WHERE repository_id = $1 AND pattern = $2`, repo.ID, pattern)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return storage.ErrNotFound
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "tag_protection.delete", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"pattern": pattern}, IPAddress: ip,
		})
	})
	if err != nil {
		return err
	}
	return s.syncProtectedTagRefs(ctx, repo)
}

func (s *Service) syncProtectedTagRefs(ctx context.Context, repo repository.Repository) error {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT pattern FROM protected_tags WHERE repository_id = $1 ORDER BY pattern`, repo.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	patterns := make([]string, 0)
	for rows.Next() {
		var pattern string
		if err := rows.Scan(&pattern); err != nil {
			return err
		}
		patterns = append(patterns, pattern)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	bare := s.repos.BareRepo(repo.ID)
	if err := bare.InstallHooks(); err != nil {
		return err
	}
	return bare.WriteProtectedTagPatterns(patterns)
}
