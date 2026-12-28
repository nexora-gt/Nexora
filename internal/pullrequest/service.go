package pullrequest

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/git"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/issue"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

var (
	ErrConfirmationRequired = errors.New("explicit confirmation is required before publishing commits")
	ErrNotMergeable         = errors.New("pull request cannot be merged in its current state")
	ErrDraftPR              = errors.New("draft pull request cannot be merged")
	ErrApprovalRequired     = errors.New("branch protection requires more approving reviews")
	ErrRequiredChecks       = errors.New("required status checks must pass before merging")
	ErrRequiredReviewer     = errors.New("required reviewer approval is missing")
	ErrCodeOwnerReview      = errors.New("CODEOWNERS approval is required")
)

const (
	maxPRTitleLength = 200
	maxPRBodyLength  = 65536
)

type PullRequest struct {
	ID                  string              `json:"id"`
	URI                 string              `json:"uri"`
	RepositoryID        string              `json:"repositoryId"`
	Number              int                 `json:"number"`
	AuthorActorURI      string              `json:"author"`
	AuthorActorID       string              `json:"-"`
	Title               string              `json:"title"`
	Body                string              `json:"body"`
	State               string              `json:"state"`
	SourceRepositoryURI string              `json:"sourceRepository"`
	SourceRepositoryID  string              `json:"sourceRepositoryId,omitempty"`
	SourceRef           string              `json:"sourceRef"`
	TargetRef           string              `json:"targetRef"`
	BaseSHA             string              `json:"baseSha"`
	HeadSHA             string              `json:"headSha"`
	MergedSHA           string              `json:"mergedSha,omitempty"`
	MergedByActorURI    string              `json:"mergedBy,omitempty"`
	MergedAt            *time.Time          `json:"mergedAt,omitempty"`
	MergeMethod         string              `json:"mergeMethod,omitempty"`
	Draft               bool                `json:"draft"`
	AutoMerge           bool                `json:"autoMerge"`
	AutoMergeMethod     string              `json:"autoMergeMethod,omitempty"`
	ClosedAt            *time.Time          `json:"closedAt,omitempty"`
	CreatedAt           time.Time           `json:"createdAt"`
	UpdatedAt           time.Time           `json:"updatedAt"`
	Commits             []PullRequestCommit `json:"commits"`
	Reviews             []Review            `json:"reviews"`
	Checks              []CheckStatus       `json:"checks"`
	ChecksState         string              `json:"checksState,omitempty"`
	Comments            []PRComment         `json:"comments"`
	MilestoneID         string              `json:"-"`
	Milestone           *issue.Milestone    `json:"milestone,omitempty"`
	Labels              []issue.Label       `json:"labels"`
	Assignees           []string            `json:"assignees"`
}

type CheckStatus struct {
	Context     string    `json:"context"`
	State       string    `json:"state"`
	Description string    `json:"description"`
	TargetURL   string    `json:"targetUrl"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type PullRequestCommit struct {
	SHA         string `json:"sha"`
	Position    int    `json:"position"`
	Message     string `json:"message"`
	AuthorName  string `json:"authorName"`
	AuthorEmail string `json:"authorEmail"`
	AuthoredAt  string `json:"authoredAt"`
}

type Review struct {
	ID              string     `json:"id"`
	URI             string     `json:"uri"`
	PullRequestID   string     `json:"pullRequestId"`
	ReviewerActor   string     `json:"reviewer"`
	ReviewerActorID string     `json:"-"`
	State           string     `json:"state"`
	Body            string     `json:"body"`
	CommitSHA       string     `json:"commitSha"`
	CreatedAt       time.Time  `json:"createdAt"`
	DismissedAt     *time.Time `json:"dismissedAt,omitempty"`
}

// Notifier receives best-effort notifications for pull request events.
type Notifier interface {
	PullRequestEvent(ctx context.Context, repo repository.Repository, pr PullRequest, actorURI, eventType, text string) error
	ReviewEvent(ctx context.Context, repo repository.Repository, pr PullRequest, review Review, actorURI string) error
}

type Service struct {
	db       *storage.DB
	cfg      config.Config
	repos    *repository.Service
	actors   *identity.Store
	notifier Notifier
}

func NewService(db *storage.DB, cfg config.Config, repos *repository.Service, actors *identity.Store) *Service {
	return &Service{db: db, cfg: cfg, repos: repos, actors: actors}
}

// SetNotifier installs the notification fan-out implementation.
func (s *Service) SetNotifier(notifier Notifier) {
	s.notifier = notifier
}

func (s *Service) notifyPR(ctx context.Context, repo repository.Repository, pr PullRequest, actorURI, eventType, text string) {
	if s.notifier == nil {
		return
	}
	_ = s.notifier.PullRequestEvent(ctx, repo, pr, actorURI, eventType, text)
}

func (s *Service) notifyReview(ctx context.Context, repo repository.Repository, pr PullRequest, review Review, actorURI string) {
	if s.notifier == nil {
		return
	}
	_ = s.notifier.ReviewEvent(ctx, repo, pr, review, actorURI)
}

const prSelect = `
	SELECT id::text, uri, repository_id::text, number, author_actor_uri,
	       COALESCE(author_actor_id::text, ''), title, body, state,
	       source_repository_uri, COALESCE(source_repository_id::text, ''),
	       source_ref, target_ref, base_sha, head_sha,
	       COALESCE(merged_sha, ''), COALESCE(merged_by_actor_uri, ''),
	       merged_at, closed_at, created_at, updated_at, merge_method, draft, auto_merge, auto_merge_method,
	       COALESCE(milestone_id::text, '')
	FROM pull_requests`

func scanPR(row pgx.Row) (PullRequest, error) {
	var pr PullRequest
	err := row.Scan(
		&pr.ID, &pr.URI, &pr.RepositoryID, &pr.Number, &pr.AuthorActorURI,
		&pr.AuthorActorID, &pr.Title, &pr.Body, &pr.State,
		&pr.SourceRepositoryURI, &pr.SourceRepositoryID,
		&pr.SourceRef, &pr.TargetRef, &pr.BaseSHA, &pr.HeadSHA,
		&pr.MergedSHA, &pr.MergedByActorURI,
		&pr.MergedAt, &pr.ClosedAt, &pr.CreatedAt, &pr.UpdatedAt, &pr.MergeMethod, &pr.Draft, &pr.AutoMerge, &pr.AutoMergeMethod,
		&pr.MilestoneID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return PullRequest{}, storage.ErrNotFound
	}
	if err != nil {
		return PullRequest{}, err
	}
	pr.Commits = []PullRequestCommit{}
	pr.Reviews = []Review{}
	pr.Labels = []issue.Label{}
	pr.Assignees = []string{}
	return pr, nil
}

func (s *Service) getRaw(ctx context.Context, q storage.DBTX, repoID string, number int) (PullRequest, error) {
	pr, err := scanPR(q.QueryRow(ctx, prSelect+` WHERE repository_id = $1 AND number = $2`, repoID, number))
	if err != nil {
		return PullRequest{}, fmt.Errorf("get pull request: %w", err)
	}
	return pr, nil
}

func (s *Service) loadDetails(ctx context.Context, pr *PullRequest) error {
	commits, err := s.listCommits(ctx, pr.ID)
	if err != nil {
		return err
	}
	pr.Commits = commits
	reviews, err := s.listReviews(ctx, pr.ID)
	if err != nil {
		return err
	}
	pr.Reviews = reviews
	checks, err := s.listChecks(ctx, pr.RepositoryID, pr.HeadSHA)
	if err != nil {
		return err
	}
	pr.Checks = checks
	pr.ChecksState = combinedCheckState(checks)
	comments, err := s.listPRComments(ctx, pr.ID)
	if err != nil {
		return err
	}
	pr.Comments = comments
	labels, err := s.listPRLabels(ctx, pr.ID)
	if err != nil {
		return err
	}
	pr.Labels = labels
	assignees, err := s.listPRAssignees(ctx, pr.ID)
	if err != nil {
		return err
	}
	pr.Assignees = assignees
	if pr.MilestoneID != "" {
		var m issue.Milestone
		err := s.db.Pool.QueryRow(ctx, `
			SELECT id::text, number, title, description, state, due_on, created_at, updated_at, closed_at
			FROM milestones WHERE id = $1`, pr.MilestoneID,
		).Scan(&m.ID, &m.Number, &m.Title, &m.Description, &m.State, &m.DueOn, &m.CreatedAt, &m.UpdatedAt, &m.ClosedAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			pr.Milestone = &m
		}
	}
	return nil
}

func (s *Service) listPRLabels(ctx context.Context, prID string) ([]issue.Label, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT l.id::text, l.name, l.color, l.description
		FROM labels l
		JOIN pull_request_labels pl ON pl.label_id = l.id
		WHERE pl.pull_request_id = $1
		ORDER BY l.name`, prID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	labels := []issue.Label{}
	for rows.Next() {
		var l issue.Label
		if err := rows.Scan(&l.ID, &l.Name, &l.Color, &l.Description); err != nil {
			return nil, err
		}
		labels = append(labels, l)
	}
	return labels, rows.Err()
}

func (s *Service) listPRAssignees(ctx context.Context, prID string) ([]string, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT actor_uri FROM pull_request_assignees WHERE pull_request_id = $1 ORDER BY actor_uri`, prID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	assignees := []string{}
	for rows.Next() {
		var uri string
		if err := rows.Scan(&uri); err != nil {
			return nil, err
		}
		assignees = append(assignees, uri)
	}
	return assignees, rows.Err()
}

func (s *Service) listChecks(ctx context.Context, repoID, sha string) ([]CheckStatus, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT context, state, description, target_url, updated_at
		FROM commit_statuses
		WHERE repository_id = $1 AND sha = $2
		ORDER BY context`, repoID, sha)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	checks := []CheckStatus{}
	for rows.Next() {
		var check CheckStatus
		if err := rows.Scan(&check.Context, &check.State, &check.Description, &check.TargetURL, &check.UpdatedAt); err != nil {
			return nil, err
		}
		checks = append(checks, check)
	}
	return checks, rows.Err()
}

func combinedCheckState(checks []CheckStatus) string {
	if len(checks) == 0 {
		return ""
	}
	pending := false
	for _, check := range checks {
		switch check.State {
		case "failure", "error":
			return "failure"
		case "pending":
			pending = true
		}
	}
	if pending {
		return "pending"
	}
	return "success"
}

func (s *Service) listCommits(ctx context.Context, prID string) ([]PullRequestCommit, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT sha, position, message, author_name, author_email,
		       COALESCE(to_char(authored_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), '')
		FROM pull_request_commits
		WHERE pull_request_id = $1
		ORDER BY position`, prID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	commits := []PullRequestCommit{}
	for rows.Next() {
		var c PullRequestCommit
		if err := rows.Scan(&c.SHA, &c.Position, &c.Message, &c.AuthorName, &c.AuthorEmail, &c.AuthoredAt); err != nil {
			return nil, err
		}
		commits = append(commits, c)
	}
	return commits, rows.Err()
}

func (s *Service) listReviews(ctx context.Context, prID string) ([]Review, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT id::text, uri, pull_request_id::text, reviewer_actor_uri,
		       COALESCE(reviewer_actor_id::text, ''), state, body, commit_sha, created_at, dismissed_at
		FROM pull_request_reviews
		WHERE pull_request_id = $1
		ORDER BY created_at`, prID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reviews := []Review{}
	for rows.Next() {
		var r Review
		if err := rows.Scan(&r.ID, &r.URI, &r.PullRequestID, &r.ReviewerActor, &r.ReviewerActorID, &r.State, &r.Body, &r.CommitSHA, &r.CreatedAt, &r.DismissedAt); err != nil {
			return nil, err
		}
		reviews = append(reviews, r)
	}
	return reviews, rows.Err()
}

// CreateInput describes a new pull request.
type CreateInput struct {
	Title            string `json:"title"`
	Body             string `json:"body"`
	SourceRepository string `json:"sourceRepository"`
	SourceRef        string `json:"sourceRef"`
	TargetRef        string `json:"targetRef"`
	HeadSHA          string `json:"headSha"`
	ConfirmPublish   bool   `json:"confirmPublish"`
	Draft            bool   `json:"draft"`
}

func (s *Service) resolveSourceRepo(ctx context.Context, actor *identity.Actor, target repository.Repository, raw string) (repository.Repository, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == target.URI || raw == target.Owner.Username+"/"+target.Name {
		return target, nil
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return repository.Repository{}, fmt.Errorf("%w: invalid source repository URI", storage.ErrInvalidInput)
		}
		origin := u.Scheme + "://" + u.Host
		if origin != s.cfg.ExternalOrigin() {
			return repository.Repository{}, fmt.Errorf("%w: remote source repositories are not supported in this phase", storage.ErrInvalidInput)
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) != 2 {
			return repository.Repository{}, fmt.Errorf("%w: invalid source repository URI", storage.ErrInvalidInput)
		}
		source, err := s.repos.GetByOwnerName(ctx, s.db.Pool, parts[0], parts[1])
		if err != nil {
			return repository.Repository{}, err
		}
		if _, err := s.repos.AuthorizeRead(ctx, source, actor); err != nil {
			return repository.Repository{}, err
		}
		return source, nil
	}
	parts := strings.Split(raw, "/")
	if len(parts) != 2 {
		return repository.Repository{}, fmt.Errorf("%w: source repository must be owner/repo or URI", storage.ErrInvalidInput)
	}
	source, err := s.repos.GetByOwnerName(ctx, s.db.Pool, parts[0], parts[1])
	if err != nil {
		return repository.Repository{}, err
	}
	if _, err := s.repos.AuthorizeRead(ctx, source, actor); err != nil {
		return repository.Repository{}, err
	}
	return source, nil
}

func (s *Service) Create(ctx context.Context, target repository.Repository, actor *identity.Actor, input CreateInput, ip string) (PullRequest, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if actor == nil {
		return PullRequest{}, permission.ErrForbidden
	}
	if target.Archived {
		return PullRequest{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeRead(ctx, target, actor); err != nil {
		return PullRequest{}, err
	}
	title := strings.TrimSpace(input.Title)
	if title == "" || utf8.RuneCountInString(title) > maxPRTitleLength {
		return PullRequest{}, fmt.Errorf("%w: title must be 1-%d characters", storage.ErrInvalidInput, maxPRTitleLength)
	}
	if len(input.Body) > maxPRBodyLength {
		return PullRequest{}, fmt.Errorf("%w: body must be at most %d characters", storage.ErrInvalidInput, maxPRBodyLength)
	}
	sourceRef := strings.TrimSpace(input.SourceRef)
	targetRef := strings.TrimSpace(input.TargetRef)
	if targetRef == "" {
		targetRef = target.DefaultBranch
	}
	if err := git.ValidateBranchName(ctx, sourceRef); err != nil {
		return PullRequest{}, fmt.Errorf("invalid source branch: %w", err)
	}
	if err := git.ValidateBranchName(ctx, targetRef); err != nil {
		return PullRequest{}, fmt.Errorf("invalid target branch: %w", err)
	}

	source, err := s.resolveSourceRepo(ctx, actor, target, input.SourceRepository)
	if err != nil {
		return PullRequest{}, err
	}
	if source.Visibility == "private" && target.Visibility == "public" && !input.ConfirmPublish {
		return PullRequest{}, ErrConfirmationRequired
	}

	sourceBare := s.repos.BareRepo(source.ID)
	targetBare := s.repos.BareRepo(target.ID)

	sourceHead, err := sourceBare.ResolveRef(ctx, "refs/heads/"+sourceRef)
	if err != nil {
		return PullRequest{}, fmt.Errorf("source branch not found: %w", err)
	}
	if input.HeadSHA != "" && input.HeadSHA != sourceHead {
		return PullRequest{}, fmt.Errorf("%w: head SHA does not match source branch", storage.ErrConflict)
	}
	baseSHA, err := targetBare.ResolveRef(ctx, "refs/heads/"+targetRef)
	if err != nil {
		return PullRequest{}, fmt.Errorf("target branch not found: %w", err)
	}
	if source.ID == target.ID && sourceHead == baseSHA {
		return PullRequest{}, fmt.Errorf("%w: source and target branches point to the same commit", storage.ErrInvalidInput)
	}

	prID := identity.NewID()
	pinRefPrefix := "refs/nexora/pr/" + prID + "/"
	cleanupRefs := true
	defer func() {
		if cleanupRefs {
			_ = targetBare.DeleteRef(ctx, pinRefPrefix+"head")
			_ = targetBare.DeleteRef(ctx, pinRefPrefix+"base")
		}
	}()

	if source.ID != target.ID {
		fetched, err := targetBare.FetchLocalRef(ctx, sourceBare.Dir, "refs/heads/"+sourceRef, pinRefPrefix+"head")
		if err != nil {
			return PullRequest{}, fmt.Errorf("fetch source branch: %w", err)
		}
		if fetched != sourceHead {
			return PullRequest{}, fmt.Errorf("%w: fetched commit differs from source branch", storage.ErrConflict)
		}
		if err := targetBare.UpdateRef(ctx, pinRefPrefix+"base", baseSHA, ""); err != nil {
			return PullRequest{}, err
		}
	} else {
		if err := targetBare.PinPRRefs(ctx, prID, baseSHA, sourceHead); err != nil {
			return PullRequest{}, err
		}
	}

	commitList, err := targetBare.LogRange(ctx, baseSHA, sourceHead, 250)
	if err != nil {
		return PullRequest{}, fmt.Errorf("list pull request commits: %w", err)
	}

	now := time.Now().UTC()
	pr := PullRequest{
		ID:                  prID,
		RepositoryID:        target.ID,
		AuthorActorURI:      actor.URI,
		AuthorActorID:       actor.ID,
		Title:               title,
		Body:                input.Body,
		State:               "open",
		MergeMethod:         "merge",
		Draft:               input.Draft,
		SourceRepositoryURI: source.URI,
		SourceRepositoryID:  source.ID,
		SourceRef:           sourceRef,
		TargetRef:           targetRef,
		BaseSHA:             baseSHA,
		HeadSHA:             sourceHead,
		CreatedAt:           now,
		UpdatedAt:           now,
	}

	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var number int
		if err := tx.QueryRow(ctx, `
			UPDATE repositories SET pull_request_counter = pull_request_counter + 1, updated_at = now()
			WHERE id = $1 AND deleted_at IS NULL
			RETURNING pull_request_counter`, target.ID).Scan(&number); err != nil {
			return fmt.Errorf("allocate pull request number: %w", err)
		}
		pr.Number = number
		pr.URI = identity.PullRequestURI(s.cfg.ExternalOrigin(), target.Owner.Username, target.Name, number)
		if _, err := tx.Exec(ctx, `
			INSERT INTO pull_requests (
				id, uri, repository_id, number, author_actor_uri, author_actor_id,
				title, body, state, source_repository_uri, source_repository_id,
				source_ref, target_ref, base_sha, head_sha, created_at, updated_at, draft
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'open',$9,$10,$11,$12,$13,$14,$15,$16,$17)`,
			pr.ID, pr.URI, pr.RepositoryID, pr.Number, pr.AuthorActorURI, actor.ID,
			pr.Title, pr.Body, pr.SourceRepositoryURI, source.ID,
			pr.SourceRef, pr.TargetRef, pr.BaseSHA, pr.HeadSHA, pr.CreatedAt, pr.UpdatedAt, pr.Draft,
		); err != nil {
			return fmt.Errorf("insert pull request: %w", err)
		}
		for i, c := range commitList {
			var authoredAt *time.Time
			if t, parseErr := git.CommitTime(c.AuthorDate); parseErr == nil {
				authoredAt = &t
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO pull_request_commits (pull_request_id, sha, position, message, author_name, author_email, authored_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				pr.ID, c.SHA, i+1, c.Subject, c.AuthorName, c.AuthorEmail, authoredAt,
			); err != nil {
				return fmt.Errorf("insert pull request commit: %w", err)
			}
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI:   actor.URI,
			Action:     "pull_request.create",
			TargetType: "pull_request",
			TargetID:   pr.URI,
			Metadata: map[string]any{
				"repository": target.URI,
				"number":     pr.Number,
				"source":     pr.SourceRepositoryURI,
				"headSha":    pr.HeadSHA,
			},
			IPAddress: ip,
		})
	})
	if err != nil {
		return PullRequest{}, err
	}
	cleanupRefs = false
	_ = s.loadDetails(ctx, &pr)
	s.notifyPR(ctx, target, pr, actor.URI, "pull_request.create", pr.Title+"\n"+pr.Body)
	return pr, nil
}

func (s *Service) getByOriginEventID(ctx context.Context, repoID, originEventID string, actor *identity.Actor) (PullRequest, error) {
	pr, err := scanPR(s.db.Pool.QueryRow(ctx,
		prSelect+` WHERE repository_id = $1 AND origin_event_id = $2`, repoID, originEventID))
	if err != nil {
		return PullRequest{}, err
	}
	if err := s.loadDetails(ctx, &pr); err != nil {
		return PullRequest{}, err
	}
	return pr, nil
}

// SourceFetcher fetches the source branch into destRef of targetBare and
// returns the fetched commit SHA. It allows public Git fetches and private
// bundle capabilities to share the rest of the PR creation logic.
type SourceFetcher func(ctx context.Context, targetBare *git.Repo, sourceRef, destRef string) (string, error)

// CreateFederated creates a pull request proposed by a remote actor. The
// source commits are supplied through fetch.
func (s *Service) CreateFederated(ctx context.Context, target repository.Repository, actor *identity.Actor, input CreateInput, sourceRepoURI, originEventID, ip string, fetch SourceFetcher) (PullRequest, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if actor == nil {
		return PullRequest{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeRead(ctx, target, actor); err != nil {
		return PullRequest{}, err
	}
	if originEventID != "" {
		existing, err := s.getByOriginEventID(ctx, target.ID, originEventID, actor)
		if err == nil {
			return existing, nil
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return PullRequest{}, err
		}
	}
	title := strings.TrimSpace(input.Title)
	if title == "" || utf8.RuneCountInString(title) > maxPRTitleLength {
		return PullRequest{}, fmt.Errorf("%w: title must be 1-%d characters", storage.ErrInvalidInput, maxPRTitleLength)
	}
	if len(input.Body) > maxPRBodyLength {
		return PullRequest{}, fmt.Errorf("%w: body must be at most %d characters", storage.ErrInvalidInput, maxPRBodyLength)
	}
	sourceRepoURI = strings.TrimSpace(sourceRepoURI)
	if sourceRepoURI == "" {
		return PullRequest{}, fmt.Errorf("%w: source repository is required", storage.ErrInvalidInput)
	}
	if fetch == nil {
		return PullRequest{}, fmt.Errorf("%w: source fetch method is required", storage.ErrInvalidInput)
	}
	sourceRef := strings.TrimSpace(input.SourceRef)
	targetRef := strings.TrimSpace(input.TargetRef)
	if targetRef == "" {
		targetRef = target.DefaultBranch
	}
	if err := git.ValidateBranchName(ctx, sourceRef); err != nil {
		return PullRequest{}, fmt.Errorf("invalid source branch: %w", err)
	}
	if err := git.ValidateBranchName(ctx, targetRef); err != nil {
		return PullRequest{}, fmt.Errorf("invalid target branch: %w", err)
	}

	targetBare := s.repos.BareRepo(target.ID)
	baseSHA, err := targetBare.ResolveRef(ctx, "refs/heads/"+targetRef)
	if err != nil {
		return PullRequest{}, fmt.Errorf("target branch not found: %w", err)
	}

	prID := identity.NewID()
	pinRefPrefix := "refs/nexora/pr/" + prID + "/"
	cleanupRefs := true
	defer func() {
		if cleanupRefs {
			_ = targetBare.DeleteRef(ctx, pinRefPrefix+"head")
			_ = targetBare.DeleteRef(ctx, pinRefPrefix+"base")
		}
	}()

	headSHA, err := fetch(ctx, targetBare, sourceRef, pinRefPrefix+"head")
	if err != nil {
		return PullRequest{}, fmt.Errorf("fetch remote source branch: %w", err)
	}
	if input.HeadSHA != "" && input.HeadSHA != headSHA {
		return PullRequest{}, fmt.Errorf("%w: head SHA does not match source branch", storage.ErrConflict)
	}
	if headSHA == baseSHA {
		return PullRequest{}, fmt.Errorf("%w: source and target branches point to the same commit", storage.ErrInvalidInput)
	}
	if err := targetBare.UpdateRef(ctx, pinRefPrefix+"base", baseSHA, ""); err != nil {
		return PullRequest{}, err
	}

	commitList, err := targetBare.LogRange(ctx, baseSHA, headSHA, 250)
	if err != nil {
		return PullRequest{}, fmt.Errorf("list pull request commits: %w", err)
	}

	now := time.Now().UTC()
	pr := PullRequest{
		ID:                  prID,
		RepositoryID:        target.ID,
		AuthorActorURI:      actor.URI,
		AuthorActorID:       actor.ID,
		Title:               title,
		Body:                input.Body,
		State:               "open",
		MergeMethod:         "merge",
		Draft:               input.Draft,
		SourceRepositoryURI: sourceRepoURI,
		SourceRef:           sourceRef,
		TargetRef:           targetRef,
		BaseSHA:             baseSHA,
		HeadSHA:             headSHA,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	var originEvent any
	if originEventID != "" {
		originEvent = originEventID
	}

	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var number int
		if err := tx.QueryRow(ctx, `
			UPDATE repositories SET pull_request_counter = pull_request_counter + 1, updated_at = now()
			WHERE id = $1 AND deleted_at IS NULL
			RETURNING pull_request_counter`, target.ID).Scan(&number); err != nil {
			return fmt.Errorf("allocate pull request number: %w", err)
		}
		pr.Number = number
		pr.URI = identity.PullRequestURI(s.cfg.ExternalOrigin(), target.Owner.Username, target.Name, number)
		if _, err := tx.Exec(ctx, `
			INSERT INTO pull_requests (
				id, uri, repository_id, number, author_actor_uri, author_actor_id,
				title, body, state, source_repository_uri, source_repository_id,
				source_ref, target_ref, base_sha, head_sha, created_at, updated_at,
				draft, origin_event_id
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'open',$9,NULL,$10,$11,$12,$13,$14,$15,$16,$17)`,
			pr.ID, pr.URI, pr.RepositoryID, pr.Number, pr.AuthorActorURI, actor.ID,
			pr.Title, pr.Body, pr.SourceRepositoryURI,
			pr.SourceRef, pr.TargetRef, pr.BaseSHA, pr.HeadSHA, pr.CreatedAt, pr.UpdatedAt,
			pr.Draft, originEvent,
		); err != nil {
			return fmt.Errorf("insert pull request: %w", err)
		}
		for i, c := range commitList {
			var authoredAt *time.Time
			if t, parseErr := git.CommitTime(c.AuthorDate); parseErr == nil {
				authoredAt = &t
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO pull_request_commits (pull_request_id, sha, position, message, author_name, author_email, authored_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				pr.ID, c.SHA, i+1, c.Subject, c.AuthorName, c.AuthorEmail, authoredAt,
			); err != nil {
				return fmt.Errorf("insert pull request commit: %w", err)
			}
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI:   actor.URI,
			Action:     "pull_request.create",
			TargetType: "pull_request",
			TargetID:   pr.URI,
			Metadata: map[string]any{
				"repository": target.URI,
				"number":     pr.Number,
				"source":     pr.SourceRepositoryURI,
				"headSha":    pr.HeadSHA,
				"federated":  true,
			},
			IPAddress: ip,
		})
	})
	if err != nil {
		return PullRequest{}, err
	}
	cleanupRefs = false
	_ = s.loadDetails(ctx, &pr)
	s.notifyPR(ctx, target, pr, actor.URI, "pull_request.create", pr.Title+"\n"+pr.Body)
	return pr, nil
}

// UpdateInput modifies a pull request from a federated activity.
type UpdateInput struct {
	Title   *string `json:"title"`
	Body    *string `json:"body"`
	HeadSHA *string `json:"headSha"`
	Draft   *bool   `json:"draft"`
}

// UpdateFederated updates a PR's title/body and optionally moves its pinned
// head to a newly fetched commit. The new head must descend from the current
// pinned head so existing history cannot be rewritten mid-review.
func (s *Service) UpdateFederated(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, input UpdateInput, originEventID, ip string, fetch SourceFetcher) (PullRequest, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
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
	if pr.State != "open" {
		return PullRequest{}, ErrNotMergeable
	}
	if pr.AuthorActorURI != actor.URI && !role.CanWrite() {
		return PullRequest{}, permission.ErrForbidden
	}
	title := pr.Title
	body := pr.Body
	headSHA := pr.HeadSHA
	draft := pr.Draft
	if input.Draft != nil {
		draft = *input.Draft
	}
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
	targetBare := s.repos.BareRepo(repo.ID)
	var commitList []git.CommitSummary
	pinChanged := false
	tempRef := ""
	if input.HeadSHA != nil {
		requested := strings.TrimSpace(*input.HeadSHA)
		if requested != "" && requested != pr.HeadSHA {
			if fetch == nil {
				return PullRequest{}, fmt.Errorf("%w: source fetch method is required for head updates", storage.ErrInvalidInput)
			}
			pinned, err := targetBare.ResolveRef(ctx, "refs/nexora/pr/"+pr.ID+"/head")
			if err != nil {
				return PullRequest{}, fmt.Errorf("pinned head is missing: %w", err)
			}
			if pinned != pr.HeadSHA {
				return PullRequest{}, fmt.Errorf("%w: pinned head does not match pull request", storage.ErrConflict)
			}
			tempRef = "refs/nexora/pr/" + pr.ID + "/next-" + identity.NewID()
			defer func() {
				cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = targetBare.DeleteRef(cleanupCtx, tempRef)
				cleanupCancel()
			}()
			fetched, err := fetch(ctx, targetBare, pr.SourceRef, tempRef)
			if err != nil {
				return PullRequest{}, fmt.Errorf("fetch updated source branch: %w", err)
			}
			if fetched != requested {
				return PullRequest{}, fmt.Errorf("%w: fetched head does not match requested headSha", storage.ErrConflict)
			}
			ancestor, err := targetBare.IsAncestor(ctx, pr.HeadSHA, requested)
			if err != nil {
				return PullRequest{}, err
			}
			if !ancestor {
				return PullRequest{}, fmt.Errorf("%w: updated head must descend from the current head", storage.ErrInvalidInput)
			}
			commitList, err = targetBare.LogRange(ctx, pr.BaseSHA, requested, 250)
			if err != nil {
				return PullRequest{}, fmt.Errorf("list updated pull request commits: %w", err)
			}
			headSHA = requested
		}
	}

	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var lockedState, lockedHead string
		if err := tx.QueryRow(ctx, `
			SELECT state, head_sha FROM pull_requests WHERE id = $1 FOR UPDATE`, pr.ID,
		).Scan(&lockedState, &lockedHead); err != nil {
			return err
		}
		if lockedState != "open" {
			return ErrNotMergeable
		}
		if lockedHead != pr.HeadSHA {
			return storage.ErrConflict
		}
		if headSHA != pr.HeadSHA {
			if err := targetBare.UpdateRef(ctx, "refs/nexora/pr/"+pr.ID+"/head", headSHA, pr.HeadSHA); err != nil {
				return err
			}
			pinChanged = true
		}
		if _, err := tx.Exec(ctx, `
			UPDATE pull_requests
			SET title = $2, body = $3, head_sha = $4, draft = $5, updated_at = now()
			WHERE id = $1`, pr.ID, title, body, headSHA, draft); err != nil {
			return err
		}
		if headSHA != pr.HeadSHA {
			if _, err := tx.Exec(ctx, `DELETE FROM pull_request_commits WHERE pull_request_id = $1`, pr.ID); err != nil {
				return err
			}
			for i, c := range commitList {
				var authoredAt *time.Time
				if t, parseErr := git.CommitTime(c.AuthorDate); parseErr == nil {
					authoredAt = &t
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO pull_request_commits (pull_request_id, sha, position, message, author_name, author_email, authored_at)
					VALUES ($1, $2, $3, $4, $5, $6, $7)`,
					pr.ID, c.SHA, i+1, c.Subject, c.AuthorName, c.AuthorEmail, authoredAt,
				); err != nil {
					return err
				}
			}
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.update", TargetType: "pull_request", TargetID: pr.URI,
			Metadata:  map[string]any{"headChanged": headSHA != pr.HeadSHA, "headSha": headSHA, "causationId": originEventID},
			IPAddress: ip,
		})
	})
	if err != nil {
		if pinChanged {
			rollbackCtx, rollbackCancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = targetBare.UpdateRef(rollbackCtx, "refs/nexora/pr/"+pr.ID+"/head", pr.HeadSHA, headSHA)
			rollbackCancel()
		}
		return PullRequest{}, err
	}
	updated, err := s.Get(ctx, repo, number, actor)
	if err != nil {
		return PullRequest{}, err
	}
	s.notifyPR(ctx, repo, updated, actor.URI, "pull_request.update", updated.Body)
	return updated, nil
}

func (s *Service) Get(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor) (PullRequest, error) {
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return PullRequest{}, err
	}
	pr, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return PullRequest{}, err
	}
	if err := s.loadDetails(ctx, &pr); err != nil {
		return PullRequest{}, err
	}
	return pr, nil
}

// ListFilter narrows pull request listings.
type ListFilter struct {
	State     string
	Label     string
	Assignee  string
	Author    string
	Milestone string
	Query     string
}

func (s *Service) List(ctx context.Context, repo repository.Repository, actor *identity.Actor, state string, limit, offset int) ([]PullRequest, error) {
	return s.ListFiltered(ctx, repo, actor, ListFilter{State: state}, limit, offset)
}

func (s *Service) ListFiltered(ctx context.Context, repo repository.Repository, actor *identity.Actor, filter ListFilter, limit, offset int) ([]PullRequest, error) {
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}
	query := prSelect + ` WHERE repository_id = $1`
	args := []any{repo.ID}
	if filter.State == "open" || filter.State == "closed" || filter.State == "merged" {
		query += fmt.Sprintf(" AND state = $%d", len(args)+1)
		args = append(args, filter.State)
	}
	if label := strings.TrimSpace(filter.Label); label != "" {
		args = append(args, label)
		query += fmt.Sprintf(` AND EXISTS (
			SELECT 1 FROM pull_request_labels pl JOIN labels l ON l.id = pl.label_id
			WHERE pl.pull_request_id = pull_requests.id AND (l.id::text = $%d OR lower(l.name) = lower($%d)))`, len(args), len(args))
	}
	if assignee := strings.TrimSpace(filter.Assignee); assignee != "" {
		args = append(args, assignee)
		query += fmt.Sprintf(` AND EXISTS (
			SELECT 1 FROM pull_request_assignees pa WHERE pa.pull_request_id = pull_requests.id
			AND (pa.actor_uri = $%d OR lower(pa.actor_uri) LIKE lower('%%/users/' || $%d)))`, len(args), len(args))
	}
	if author := strings.TrimSpace(filter.Author); author != "" {
		args = append(args, author)
		query += fmt.Sprintf(` AND (author_actor_uri = $%d OR lower(author_actor_uri) LIKE lower('%%/users/' || $%d))`, len(args), len(args))
	}
	if milestone := strings.TrimSpace(filter.Milestone); milestone != "" {
		args = append(args, milestone)
		query += fmt.Sprintf(` AND milestone_id IN (
			SELECT id FROM milestones WHERE repository_id = $1
			AND (id::text = $%d OR lower(title) = lower($%d) OR number::text = $%d))`, len(args), len(args), len(args))
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		args = append(args, "%"+q+"%")
		query += fmt.Sprintf(` AND (title ILIKE $%d OR body ILIKE $%d)`, len(args), len(args))
	}
	query += fmt.Sprintf(" ORDER BY updated_at DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, limit, offset)
	rows, err := s.db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []PullRequest{}
	for rows.Next() {
		pr, err := scanPR(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, pr)
	}
	return result, rows.Err()
}

func (s *Service) CreateReview(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, state, body, ip string) (Review, error) {
	return s.createReview(ctx, repo, number, actor, state, body, "", ip)
}

// CreateReviewFederated creates a review from a remote activity, idempotently
// by originEventID.
func (s *Service) CreateReviewFederated(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, state, body, originEventID, ip string) (Review, error) {
	if originEventID != "" {
		existing, err := s.getReviewByOriginEventID(ctx, originEventID)
		if err == nil {
			return existing, nil
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return Review{}, err
		}
	}
	return s.createReview(ctx, repo, number, actor, state, body, originEventID, ip)
}

func (s *Service) getReviewByOriginEventID(ctx context.Context, originEventID string) (Review, error) {
	var r Review
	err := s.db.Pool.QueryRow(ctx, `
		SELECT id::text, uri, pull_request_id::text, reviewer_actor_uri,
		       COALESCE(reviewer_actor_id::text, ''), state, body, commit_sha, created_at
		FROM pull_request_reviews
		WHERE origin_event_id = $1`, originEventID,
	).Scan(&r.ID, &r.URI, &r.PullRequestID, &r.ReviewerActor, &r.ReviewerActorID, &r.State, &r.Body, &r.CommitSHA, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Review{}, storage.ErrNotFound
	}
	if err != nil {
		return Review{}, err
	}
	return r, nil
}

func (s *Service) createReview(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, state, body, originEventID, ip string) (Review, error) {
	if actor == nil {
		return Review{}, permission.ErrForbidden
	}
	if repo.Archived {
		return Review{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return Review{}, err
	}
	pr, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return Review{}, err
	}
	state = strings.ToLower(strings.TrimSpace(state))
	if state != "approved" && state != "changes_requested" && state != "commented" {
		return Review{}, fmt.Errorf("%w: review state must be approved, changes_requested, or commented", storage.ErrInvalidInput)
	}
	if len(body) > maxPRBodyLength {
		return Review{}, fmt.Errorf("%w: review body must be at most %d characters", storage.ErrInvalidInput, maxPRBodyLength)
	}
	now := time.Now().UTC()
	review := Review{
		ID:              identity.NewID(),
		PullRequestID:   pr.ID,
		ReviewerActor:   actor.URI,
		ReviewerActorID: actor.ID,
		State:           state,
		Body:            body,
		CommitSHA:       pr.HeadSHA,
		CreatedAt:       now,
	}
	review.URI = pr.URI + "#review-" + review.ID
	var originEvent any
	if originEventID != "" {
		originEvent = originEventID
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO pull_request_reviews (id, uri, pull_request_id, reviewer_actor_uri, reviewer_actor_id, state, body, commit_sha, created_at, updated_at, origin_event_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			review.ID, review.URI, review.PullRequestID, review.ReviewerActor, actor.ID, review.State, review.Body, review.CommitSHA, review.CreatedAt, review.CreatedAt, originEvent,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE pull_requests SET updated_at = now() WHERE id = $1`, pr.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.review", TargetType: "pull_request", TargetID: pr.URI,
			Metadata: map[string]any{"state": review.State, "commitSha": review.CommitSHA}, IPAddress: ip,
		})
	})
	if err != nil {
		return Review{}, err
	}
	s.notifyReview(ctx, repo, pr, review, actor.URI)
	return review, nil
}

func (s *Service) Close(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, ip string) (PullRequest, error) {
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
	if pr.State == "closed" {
		return s.Get(ctx, repo, number, actor)
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE pull_requests SET state = 'closed', closed_at = now(), updated_at = now() WHERE id = $1 AND state = 'open'`, pr.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.close", TargetType: "pull_request", TargetID: pr.URI, IPAddress: ip,
		})
	})
	if err != nil {
		return PullRequest{}, err
	}
	closed, err := s.Get(ctx, repo, number, actor)
	if err != nil {
		return PullRequest{}, err
	}
	s.notifyPR(ctx, repo, closed, actor.URI, "pull_request.close", "")
	return closed, nil
}

// Merge merges an open PR into its target branch with a merge commit.
func (s *Service) Merge(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, method, ip string) (PullRequest, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if actor == nil {
		return PullRequest{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return PullRequest{}, err
	}
	method = strings.ToLower(strings.TrimSpace(method))
	if method == "" {
		method = "merge"
	}
	if method != "merge" && method != "squash" && method != "rebase" {
		return PullRequest{}, fmt.Errorf("%w: merge method must be merge, squash, or rebase", storage.ErrInvalidInput)
	}
	bare := s.repos.BareRepo(repo.ID)
	actorEmail := actor.Username + "@" + s.cfg.Domain()

	var pr PullRequest
	var oldTip, mergeSHA string
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var scanErr error
		pr, scanErr = scanPR(tx.QueryRow(ctx, prSelect+` WHERE repository_id = $1 AND number = $2 FOR UPDATE`, repo.ID, number))
		if scanErr != nil {
			return scanErr
		}
		if pr.State != "open" {
			return ErrNotMergeable
		}
		if pr.Draft {
			return ErrDraftPR
		}
		if err := s.checkMergeProtection(ctx, tx, repo.ID, pr); err != nil {
			return err
		}
		if err := s.checkCodeOwners(ctx, tx, repo, pr); err != nil {
			return err
		}
		pinnedHead, pinErr := bare.ResolveRef(ctx, "refs/nexora/pr/"+pr.ID+"/head")
		if pinErr != nil {
			return fmt.Errorf("pinned head is missing: %w", pinErr)
		}
		if pinnedHead != pr.HeadSHA {
			return fmt.Errorf("%w: pinned head does not match pull request", storage.ErrConflict)
		}
		targetRef := "refs/heads/" + pr.TargetRef
		oldTip, scanErr = bare.ResolveRef(ctx, targetRef)
		if scanErr != nil {
			return scanErr
		}
		switch method {
		case "merge":
			message := fmt.Sprintf("Merge pull request #%d: %s", pr.Number, pr.Title)
			mergeSHA, scanErr = bare.Merge(ctx, targetRef, pr.HeadSHA, message, actor.DisplayName, actorEmail)
		case "squash":
			message := fmt.Sprintf("%s (#%d)", pr.Title, pr.Number)
			if strings.TrimSpace(pr.Body) != "" {
				message += "\n\n" + strings.TrimSpace(pr.Body)
			}
			mergeSHA, scanErr = bare.SquashMerge(ctx, targetRef, pr.HeadSHA, message, actor.DisplayName, actorEmail)
		case "rebase":
			mergeSHA, scanErr = bare.RebaseMerge(ctx, targetRef, pr.HeadSHA, actor.DisplayName, actorEmail)
		}
		if scanErr != nil {
			return scanErr
		}
		now := time.Now().UTC()
		if _, err := tx.Exec(ctx, `
			UPDATE pull_requests
			SET state = 'merged', merged_sha = $2, merged_by_actor_uri = $3,
			    merged_at = $4, updated_at = $4, merge_method = $5, auto_merge = false
			WHERE id = $1`,
			pr.ID, mergeSHA, actor.URI, now, method,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE repositories SET updated_at = now() WHERE id = $1`, repo.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.merge", TargetType: "pull_request", TargetID: pr.URI,
			Metadata: map[string]any{"mergeCommit": mergeSHA, "targetRef": pr.TargetRef, "method": method}, IPAddress: ip,
		})
	})
	if err != nil {
		if mergeSHA != "" && oldTip != "" {
			rollbackCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = bare.UpdateRef(rollbackCtx, "refs/heads/"+pr.TargetRef, oldTip, mergeSHA)
			cancel()
		}
		return PullRequest{}, err
	}
	merged, err := s.Get(ctx, repo, number, actor)
	if err != nil {
		return PullRequest{}, err
	}
	_ = s.closeLinkedIssues(ctx, repo, merged, actor)
	s.notifyPR(ctx, repo, merged, actor.URI, "pull_request.merge", "merged via "+method)
	return merged, nil
}

// MarkReady clears the draft flag on an open pull request.
func (s *Service) MarkReady(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, ip string) (PullRequest, error) {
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
	if pr.State != "open" {
		return PullRequest{}, ErrNotMergeable
	}
	if pr.AuthorActorURI != actor.URI && !role.CanWrite() {
		return PullRequest{}, permission.ErrForbidden
	}
	if !pr.Draft {
		return s.Get(ctx, repo, number, actor)
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE pull_requests SET draft = false, updated_at = now()
			WHERE id = $1 AND state = 'open'`, pr.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.ready", TargetType: "pull_request", TargetID: pr.URI, IPAddress: ip,
		})
	})
	if err != nil {
		return PullRequest{}, err
	}
	ready, err := s.Get(ctx, repo, number, actor)
	if err != nil {
		return PullRequest{}, err
	}
	s.notifyPR(ctx, repo, ready, actor.URI, "pull_request.ready", "")
	return ready, nil
}

func (s *Service) SetAutoMerge(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, enabled bool, method, ip string) (PullRequest, error) {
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
	method = strings.ToLower(strings.TrimSpace(method))
	if method == "" {
		method = "merge"
	}
	if method != "merge" && method != "squash" && method != "rebase" {
		return PullRequest{}, fmt.Errorf("%w: merge method must be merge, squash, or rebase", storage.ErrInvalidInput)
	}
	if pr.State != "open" {
		return PullRequest{}, ErrNotMergeable
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE pull_requests SET auto_merge = $2, auto_merge_method = $3, updated_at = now() WHERE id = $1`, pr.ID, enabled, method); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "pull_request.auto_merge", TargetType: "pull_request", TargetID: pr.URI,
			Metadata: map[string]any{"enabled": enabled, "method": method}, IPAddress: ip,
		})
	})
	if err != nil {
		return PullRequest{}, err
	}
	if enabled {
		_, _ = s.TryAutoMerge(ctx, repo, pr.HeadSHA, ip)
	}
	return s.Get(ctx, repo, number, actor)
}

// TryAutoMerge merges open pull requests on the given head SHA that have
// auto-merge enabled and now satisfy branch protection. Errors are left for a
// later trigger (new status, review, or head update).
func (s *Service) TryAutoMerge(ctx context.Context, repo repository.Repository, headSHA, ip string) (int, error) {
	if repo.Archived {
		return 0, nil
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT number, auto_merge_method FROM pull_requests
		WHERE repository_id = $1 AND head_sha = $2 AND state = 'open' AND auto_merge = true AND draft = false
		ORDER BY number`, repo.ID, headSHA)
	if err != nil {
		return 0, err
	}
	type candidate struct {
		number int
		method string
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.number, &c.method); err != nil {
			rows.Close()
			return 0, err
		}
		candidates = append(candidates, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	merged := 0
	actor := repo.Owner
	for _, c := range candidates {
		if _, err := s.Merge(ctx, repo, c.number, &actor, c.method, ip); err == nil {
			merged++
		}
	}
	return merged, nil
}
