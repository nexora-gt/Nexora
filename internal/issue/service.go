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

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

const (
	maxTitleLength = 200
	maxBodyLength  = 65536
)

type Issue struct {
	ID             string     `json:"id"`
	URI            string     `json:"uri"`
	RepositoryID   string     `json:"repositoryId"`
	Number         int        `json:"number"`
	AuthorActorURI string     `json:"author"`
	AuthorActorID  string     `json:"-"`
	Title          string     `json:"title"`
	Body           string     `json:"body"`
	State          string     `json:"state"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	ClosedAt       *time.Time `json:"closedAt,omitempty"`
	MilestoneID    string     `json:"-"`
	Milestone      *Milestone `json:"milestone,omitempty"`
	Labels         []Label    `json:"labels"`
	Assignees      []string   `json:"assignees"`
	Comments       []Comment  `json:"comments,omitempty"`
}

type Comment struct {
	ID             string    `json:"id"`
	URI            string    `json:"uri"`
	IssueID        string    `json:"issueId"`
	AuthorActorURI string    `json:"author"`
	AuthorActorID  string    `json:"-"`
	Body           string    `json:"body"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

type Label struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

type IssueTemplate struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type Milestone struct {
	ID          string     `json:"id"`
	Number      int        `json:"number"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	State       string     `json:"state"`
	DueOn       *time.Time `json:"dueOn,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	ClosedAt    *time.Time `json:"closedAt,omitempty"`
}

// Notifier receives best-effort notifications for issue events.
type Notifier interface {
	IssueEvent(ctx context.Context, repo repository.Repository, entity Issue, actorURI, eventType, text string) error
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

func (s *Service) notifyEvent(ctx context.Context, repo repository.Repository, entity Issue, actorURI, eventType, text string) {
	if s.notifier == nil {
		return
	}
	_ = s.notifier.IssueEvent(ctx, repo, entity, actorURI, eventType, text)
}

func (s *Service) Create(ctx context.Context, repo repository.Repository, actor *identity.Actor, title, body string, ip string) (Issue, error) {
	return s.create(ctx, repo, actor, title, body, ip, "")
}

// CreateFederated creates an issue from a remote activity, idempotently by
// originEventID.
func (s *Service) CreateFederated(ctx context.Context, repo repository.Repository, actor *identity.Actor, title, body, originEventID, ip string) (Issue, error) {
	if originEventID != "" {
		var number int
		err := s.db.Pool.QueryRow(ctx,
			`SELECT number FROM issues WHERE origin_event_id = $1`, originEventID,
		).Scan(&number)
		if err == nil {
			return s.Get(ctx, repo, number, actor)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Issue{}, err
		}
	}
	return s.create(ctx, repo, actor, title, body, ip, originEventID)
}

func (s *Service) create(ctx context.Context, repo repository.Repository, actor *identity.Actor, title, body, ip, originEventID string) (Issue, error) {
	if actor == nil {
		return Issue{}, permission.ErrForbidden
	}
	if repo.Archived {
		return Issue{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return Issue{}, err
	}
	title = strings.TrimSpace(title)
	if title == "" || utf8.RuneCountInString(title) > maxTitleLength {
		return Issue{}, fmt.Errorf("%w: title must be 1-%d characters", storage.ErrInvalidInput, maxTitleLength)
	}
	if len(body) > maxBodyLength {
		return Issue{}, fmt.Errorf("%w: body must be at most %d characters", storage.ErrInvalidInput, maxBodyLength)
	}

	now := time.Now().UTC()
	issue := Issue{
		ID:             identity.NewID(),
		RepositoryID:   repo.ID,
		AuthorActorURI: actor.URI,
		AuthorActorID:  actor.ID,
		Title:          title,
		Body:           body,
		State:          "open",
		CreatedAt:      now,
		UpdatedAt:      now,
		Labels:         []Label{},
		Assignees:      []string{},
	}
	var originEvent any
	if originEventID != "" {
		originEvent = originEventID
	}

	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var number int
		if err := tx.QueryRow(ctx, `
			UPDATE repositories SET issue_counter = issue_counter + 1, updated_at = now()
			WHERE id = $1 AND deleted_at IS NULL
			RETURNING issue_counter`, repo.ID).Scan(&number); err != nil {
			return fmt.Errorf("allocate issue number: %w", err)
		}
		issue.Number = number
		issue.URI = identity.IssueURI(s.cfg.ExternalOrigin(), repo.Owner.Username, repo.Name, number)
		if _, err := tx.Exec(ctx, `
			INSERT INTO issues (id, uri, repository_id, number, author_actor_uri, author_actor_id, title, body, state, created_at, updated_at, origin_event_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'open', $9, $10, $11)`,
			issue.ID, issue.URI, issue.RepositoryID, issue.Number, issue.AuthorActorURI, actor.ID,
			issue.Title, issue.Body, issue.CreatedAt, issue.UpdatedAt, originEvent,
		); err != nil {
			return fmt.Errorf("insert issue: %w", err)
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI:   actor.URI,
			Action:     "issue.create",
			TargetType: "issue",
			TargetID:   issue.URI,
			Metadata:   map[string]any{"repository": repo.URI, "number": number},
			IPAddress:  ip,
		})
	})
	if err != nil {
		return Issue{}, err
	}
	s.notifyEvent(ctx, repo, issue, actor.URI, "issue.create", issue.Title+"\n"+issue.Body)
	return issue, nil
}

const issueSelect = `
	SELECT id::text, uri, repository_id::text, number, author_actor_uri,
	       COALESCE(author_actor_id::text, ''), title, body, state,
	       created_at, updated_at, closed_at, COALESCE(milestone_id::text, '')
	FROM issues`

func scanIssue(row pgx.Row) (Issue, error) {
	var i Issue
	err := row.Scan(
		&i.ID, &i.URI, &i.RepositoryID, &i.Number, &i.AuthorActorURI,
		&i.AuthorActorID, &i.Title, &i.Body, &i.State,
		&i.CreatedAt, &i.UpdatedAt, &i.ClosedAt, &i.MilestoneID,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Issue{}, storage.ErrNotFound
	}
	if err != nil {
		return Issue{}, err
	}
	i.Labels = []Label{}
	i.Assignees = []string{}
	return i, nil
}

func (s *Service) getRaw(ctx context.Context, q storage.DBTX, repoID string, number int) (Issue, error) {
	i, err := scanIssue(q.QueryRow(ctx, issueSelect+`
		WHERE repository_id = $1 AND number = $2 AND deleted_at IS NULL`, repoID, number))
	if err != nil {
		return Issue{}, fmt.Errorf("get issue: %w", err)
	}
	return i, nil
}

func (s *Service) getRawIncludingDeleted(ctx context.Context, q storage.DBTX, repoID string, number int) (Issue, bool, error) {
	var deleted bool
	i, err := scanIssue(q.QueryRow(ctx, `
		SELECT id::text, uri, repository_id::text, number, author_actor_uri,
		       COALESCE(author_actor_id::text, ''), title, body, state,
		       created_at, updated_at, closed_at, COALESCE(milestone_id::text, '')
		FROM issues
		WHERE repository_id = $1 AND number = $2`, repoID, number))
	if err != nil {
		return Issue{}, false, fmt.Errorf("get issue: %w", err)
	}
	if err := q.QueryRow(ctx, `SELECT deleted_at IS NOT NULL FROM issues WHERE id = $1`, i.ID).Scan(&deleted); err != nil {
		return Issue{}, false, err
	}
	return i, deleted, nil
}

// Get returns an issue with comments, labels, and assignees.
func (s *Service) Get(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor) (Issue, error) {
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return Issue{}, err
	}
	i, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return Issue{}, err
	}
	if err := s.loadDetails(ctx, &i); err != nil {
		return Issue{}, err
	}
	return i, nil
}

func (s *Service) loadDetails(ctx context.Context, i *Issue) error {
	labels, err := s.labelsForIssue(ctx, i.ID)
	if err != nil {
		return err
	}
	i.Labels = labels

	rows, err := s.db.Pool.Query(ctx, `SELECT actor_uri FROM issue_assignees WHERE issue_id = $1 ORDER BY actor_uri`, i.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var uri string
		if err := rows.Scan(&uri); err != nil {
			return err
		}
		i.Assignees = append(i.Assignees, uri)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	comments, err := s.listComments(ctx, i.ID)
	if err != nil {
		return err
	}
	i.Comments = comments
	if i.MilestoneID != "" {
		milestone, err := s.getMilestoneByID(ctx, i.MilestoneID)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			return err
		}
		if err == nil {
			i.Milestone = &milestone
		}
	}
	return nil
}

func (s *Service) labelsForIssue(ctx context.Context, issueID string) ([]Label, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT l.id::text, l.name, l.color, l.description
		FROM labels l
		JOIN issue_labels il ON il.label_id = l.id
		WHERE il.issue_id = $1
		ORDER BY l.name`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	labels := []Label{}
	for rows.Next() {
		var l Label
		if err := rows.Scan(&l.ID, &l.Name, &l.Color, &l.Description); err != nil {
			return nil, err
		}
		labels = append(labels, l)
	}
	return labels, rows.Err()
}

func (s *Service) listComments(ctx context.Context, issueID string) ([]Comment, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT id::text, uri, issue_id::text, author_actor_uri,
		       COALESCE(author_actor_id::text, ''), body, created_at, updated_at
		FROM issue_comments
		WHERE issue_id = $1 AND deleted_at IS NULL
		ORDER BY created_at`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	comments := []Comment{}
	for rows.Next() {
		var c Comment
		if err := rows.Scan(&c.ID, &c.URI, &c.IssueID, &c.AuthorActorURI, &c.AuthorActorID, &c.Body, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		comments = append(comments, c)
	}
	return comments, rows.Err()
}

// ListFilter narrows issue listings.
type ListFilter struct {
	State     string
	Label     string
	Assignee  string
	Author    string
	Milestone string
	Query     string
}

// List returns issues for a repository.
func (s *Service) List(ctx context.Context, repo repository.Repository, actor *identity.Actor, state string, limit, offset int) ([]Issue, error) {
	return s.ListFiltered(ctx, repo, actor, ListFilter{State: state}, limit, offset)
}

// ListFiltered returns issues matching the supplied filters.
func (s *Service) ListFiltered(ctx context.Context, repo repository.Repository, actor *identity.Actor, filter ListFilter, limit, offset int) ([]Issue, error) {
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}
	query := issueSelect + ` WHERE repository_id = $1 AND deleted_at IS NULL`
	args := []any{repo.ID}
	if filter.State == "open" || filter.State == "closed" {
		query += fmt.Sprintf(" AND state = $%d", len(args)+1)
		args = append(args, filter.State)
	}
	if label := strings.TrimSpace(filter.Label); label != "" {
		args = append(args, label)
		query += fmt.Sprintf(` AND EXISTS (
			SELECT 1 FROM issue_labels il JOIN labels l ON l.id = il.label_id
			WHERE il.issue_id = issues.id AND (l.id::text = $%d OR lower(l.name) = lower($%d)))`, len(args), len(args))
	}
	if assignee := strings.TrimSpace(filter.Assignee); assignee != "" {
		args = append(args, assignee)
		query += fmt.Sprintf(` AND EXISTS (
			SELECT 1 FROM issue_assignees ia WHERE ia.issue_id = issues.id
			AND (ia.actor_uri = $%d OR lower(ia.actor_uri) LIKE lower('%%/users/' || $%d)))`, len(args), len(args))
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
		return nil, fmt.Errorf("list issues: %w", err)
	}
	defer rows.Close()
	issues := []Issue{}
	for rows.Next() {
		i, err := scanIssue(rows)
		if err != nil {
			return nil, err
		}
		issues = append(issues, i)
	}
	return issues, rows.Err()
}

// UpdateInput modifies an issue.
type UpdateInput struct {
	Title *string `json:"title"`
	Body  *string `json:"body"`
	State *string `json:"state"`
}

func (s *Service) Update(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, input UpdateInput, ip string) (Issue, error) {
	if actor == nil {
		return Issue{}, permission.ErrForbidden
	}
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return Issue{}, err
	}
	current, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return Issue{}, err
	}
	if current.AuthorActorURI != actor.URI && !role.CanWrite() {
		return Issue{}, permission.ErrForbidden
	}
	title := current.Title
	body := current.Body
	state := current.State
	if input.Title != nil {
		title = strings.TrimSpace(*input.Title)
		if title == "" || utf8.RuneCountInString(title) > maxTitleLength {
			return Issue{}, fmt.Errorf("%w: title must be 1-%d characters", storage.ErrInvalidInput, maxTitleLength)
		}
	}
	if input.Body != nil {
		body = *input.Body
		if len(body) > maxBodyLength {
			return Issue{}, fmt.Errorf("%w: body must be at most %d characters", storage.ErrInvalidInput, maxBodyLength)
		}
	}
	if input.State != nil {
		state = strings.ToLower(strings.TrimSpace(*input.State))
		if state != "open" && state != "closed" {
			return Issue{}, fmt.Errorf("%w: state must be open or closed", storage.ErrInvalidInput)
		}
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE issues
			SET title = $3, body = $4, state = $5,
			    closed_at = CASE WHEN $5 = 'closed' THEN COALESCE(closed_at, now()) ELSE NULL END,
			    updated_at = now()
			WHERE id = $1 AND repository_id = $2`,
			current.ID, repo.ID, title, body, state)
		if err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI:   actor.URI,
			Action:     "issue.update",
			TargetType: "issue",
			TargetID:   current.URI,
			Metadata:   map[string]any{"state": state},
			IPAddress:  ip,
		})
	})
	if err != nil {
		return Issue{}, err
	}
	updated, err := s.Get(ctx, repo, number, actor)
	if err != nil {
		return Issue{}, err
	}
	eventType := "issue.update"
	notifyText := ""
	if input.State != nil {
		if updated.State == "closed" {
			eventType = "issue.close"
		} else {
			eventType = "issue.reopen"
		}
	}
	if input.Body != nil {
		notifyText = updated.Body
	}
	s.notifyEvent(ctx, repo, updated, actor.URI, eventType, notifyText)
	return updated, nil
}

// Delete soft-deletes an issue. It is allowed for the issue author or a
// repository writer/admin.
func (s *Service) Delete(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, ip string) (Issue, error) {
	if actor == nil {
		return Issue{}, permission.ErrForbidden
	}
	role, err := s.repos.AuthorizeRead(ctx, repo, actor)
	if err != nil {
		return Issue{}, err
	}
	current, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return Issue{}, err
	}
	if current.AuthorActorURI != actor.URI && !role.CanWrite() {
		return Issue{}, permission.ErrForbidden
	}
	return s.softDelete(ctx, repo, actor, current, ip)
}

// DeleteFederated soft-deletes an issue from a remote activity idempotently.
func (s *Service) DeleteFederated(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, originEventID, ip string) (Issue, error) {
	if actor == nil {
		return Issue{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return Issue{}, err
	}
	current, deleted, err := s.getRawIncludingDeleted(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return Issue{}, err
	}
	if current.AuthorActorURI != actor.URI {
		return Issue{}, permission.ErrForbidden
	}
	if deleted {
		return current, nil
	}
	_ = originEventID
	return s.softDelete(ctx, repo, actor, current, ip)
}

func (s *Service) softDelete(ctx context.Context, repo repository.Repository, actor *identity.Actor, current Issue, ip string) (Issue, error) {
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE issues SET deleted_at = now(), updated_at = now()
			WHERE id = $1 AND deleted_at IS NULL`, current.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "issue.delete", TargetType: "issue", TargetID: current.URI,
			IPAddress: ip,
		})
	})
	if err != nil {
		return Issue{}, err
	}
	return current, nil
}

func (s *Service) AddComment(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, body, ip string) (Comment, error) {
	return s.addComment(ctx, repo, number, actor, body, ip, "")
}

// AddCommentFederated adds a comment from a remote activity, idempotently by
// originEventID.
func (s *Service) AddCommentFederated(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, body, originEventID, ip string) (Comment, error) {
	if originEventID != "" {
		existing, err := s.getCommentByOriginEventID(ctx, originEventID)
		if err == nil {
			return existing, nil
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return Comment{}, err
		}
	}
	return s.addComment(ctx, repo, number, actor, body, ip, originEventID)
}

func (s *Service) getCommentByOriginEventID(ctx context.Context, originEventID string) (Comment, error) {
	var c Comment
	err := s.db.Pool.QueryRow(ctx, `
		SELECT id::text, uri, issue_id::text, author_actor_uri,
		       COALESCE(author_actor_id::text, ''), body, created_at, updated_at
		FROM issue_comments
		WHERE origin_event_id = $1`, originEventID,
	).Scan(&c.ID, &c.URI, &c.IssueID, &c.AuthorActorURI, &c.AuthorActorID, &c.Body, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Comment{}, storage.ErrNotFound
	}
	if err != nil {
		return Comment{}, err
	}
	return c, nil
}

func (s *Service) addComment(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, body, ip, originEventID string) (Comment, error) {
	if actor == nil {
		return Comment{}, permission.ErrForbidden
	}
	if repo.Archived {
		return Comment{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return Comment{}, err
	}
	issue, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return Comment{}, err
	}
	if strings.TrimSpace(body) == "" || len(body) > maxBodyLength {
		return Comment{}, fmt.Errorf("%w: comment must be 1-%d characters", storage.ErrInvalidInput, maxBodyLength)
	}
	now := time.Now().UTC()
	comment := Comment{
		ID:             identity.NewID(),
		IssueID:        issue.ID,
		AuthorActorURI: actor.URI,
		AuthorActorID:  actor.ID,
		Body:           body,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	comment.URI = issue.URI + "#comment-" + comment.ID
	var originEvent any
	if originEventID != "" {
		originEvent = originEventID
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO issue_comments (id, uri, issue_id, author_actor_uri, author_actor_id, body, created_at, updated_at, origin_event_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			comment.ID, comment.URI, comment.IssueID, comment.AuthorActorURI, actor.ID, comment.Body, comment.CreatedAt, comment.UpdatedAt, originEvent,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE issues SET updated_at = now() WHERE id = $1`, issue.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI:   actor.URI,
			Action:     "issue.comment",
			TargetType: "issue",
			TargetID:   issue.URI,
			IPAddress:  ip,
		})
	})
	if err != nil {
		return Comment{}, err
	}
	s.notifyEvent(ctx, repo, issue, actor.URI, "issue.comment", comment.Body)
	return comment, nil
}

func (s *Service) CreateLabel(ctx context.Context, repo repository.Repository, actor *identity.Actor, name, color, description, ip string) (Label, error) {
	if actor == nil {
		return Label{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return Label{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 50 {
		return Label{}, fmt.Errorf("%w: label name must be 1-50 characters", storage.ErrInvalidInput)
	}
	color = strings.TrimPrefix(strings.TrimSpace(color), "#")
	if color == "" {
		color = "6366f1"
	}
	if len(color) != 6 || !isHex(color) {
		return Label{}, fmt.Errorf("%w: label color must be a 6-character hex value", storage.ErrInvalidInput)
	}
	if len(description) > 200 {
		return Label{}, fmt.Errorf("%w: label description must be at most 200 characters", storage.ErrInvalidInput)
	}
	label := Label{ID: identity.NewID(), Name: name, Color: color, Description: strings.TrimSpace(description)}
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO labels (id, repository_id, name, color, description) VALUES ($1, $2, $3, $4, $5)`,
			label.ID, repo.ID, label.Name, label.Color, label.Description,
		); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return storage.ErrConflict
			}
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "label.create", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"label": label.Name}, IPAddress: ip,
		})
	})
	if err != nil {
		return Label{}, err
	}
	return label, nil
}

func isHex(value string) bool {
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}

func (s *Service) ListLabels(ctx context.Context, repo repository.Repository, actor *identity.Actor) ([]Label, error) {
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return nil, err
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT id::text, name, color, description FROM labels WHERE repository_id = $1 ORDER BY name`, repo.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	labels := []Label{}
	for rows.Next() {
		var l Label
		if err := rows.Scan(&l.ID, &l.Name, &l.Color, &l.Description); err != nil {
			return nil, err
		}
		labels = append(labels, l)
	}
	return labels, rows.Err()
}

func (s *Service) AddLabel(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, labelID, ip string) error {
	if actor == nil {
		return permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return err
	}
	issue, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return err
	}
	tag, err := s.db.Pool.Exec(ctx, `
		INSERT INTO issue_labels (issue_id, label_id)
		SELECT $1, id FROM labels WHERE id = $2 AND repository_id = $3
		ON CONFLICT DO NOTHING`, issue.ID, labelID, repo.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		_ = s.db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM issue_labels il JOIN labels l ON l.id=il.label_id WHERE il.issue_id=$1 AND il.label_id=$2)`, issue.ID, labelID).Scan(&exists)
		if !exists {
			return storage.ErrNotFound
		}
	}
	return storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
		ActorURI: actor.URI, Action: "issue.label.add", TargetType: "issue", TargetID: issue.URI,
		Metadata: map[string]any{"labelId": labelID}, IPAddress: ip,
	})
}

func (s *Service) RemoveLabel(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, labelID, ip string) error {
	if actor == nil {
		return permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return err
	}
	issue, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return err
	}
	if _, err := s.db.Pool.Exec(ctx, `DELETE FROM issue_labels WHERE issue_id = $1 AND label_id = $2`, issue.ID, labelID); err != nil {
		return err
	}
	return storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
		ActorURI: actor.URI, Action: "issue.label.remove", TargetType: "issue", TargetID: issue.URI,
		Metadata: map[string]any{"labelId": labelID}, IPAddress: ip,
	})
}

func (s *Service) AddAssignee(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, username, ip string) error {
	if actor == nil {
		return permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return err
	}
	issue, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return err
	}
	target, err := s.actors.GetActorByUsername(ctx, s.db.Pool, s.cfg.Domain(), strings.ToLower(strings.TrimSpace(username)))
	if err != nil {
		return err
	}
	if !target.IsLocal() {
		return fmt.Errorf("%w: assignee must be a local actor", storage.ErrInvalidInput)
	}
	if _, err := s.db.Pool.Exec(ctx, `
		INSERT INTO issue_assignees (issue_id, actor_uri) VALUES ($1, $2)
		ON CONFLICT DO NOTHING`, issue.ID, target.URI); err != nil {
		return err
	}
	return storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
		ActorURI: actor.URI, Action: "issue.assignee.add", TargetType: "issue", TargetID: issue.URI,
		Metadata: map[string]any{"assignee": target.Username}, IPAddress: ip,
	})
}

func (s *Service) RemoveAssignee(ctx context.Context, repo repository.Repository, number int, actor *identity.Actor, username, ip string) error {
	if actor == nil {
		return permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return err
	}
	issue, err := s.getRaw(ctx, s.db.Pool, repo.ID, number)
	if err != nil {
		return err
	}
	target, err := s.actors.GetActorByUsername(ctx, s.db.Pool, s.cfg.Domain(), strings.ToLower(strings.TrimSpace(username)))
	if err != nil {
		return err
	}
	if _, err := s.db.Pool.Exec(ctx, `DELETE FROM issue_assignees WHERE issue_id = $1 AND actor_uri = $2`, issue.ID, target.URI); err != nil {
		return err
	}
	return storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
		ActorURI: actor.URI, Action: "issue.assignee.remove", TargetType: "issue", TargetID: issue.URI,
		Metadata: map[string]any{"assignee": target.Username}, IPAddress: ip,
	})
}
