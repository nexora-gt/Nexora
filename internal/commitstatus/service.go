// Package commitstatus stores CI-style status checks for repository commits.
package commitstatus

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

type Status struct {
	ID          string    `json:"id"`
	SHA         string    `json:"sha"`
	Context     string    `json:"context"`
	State       string    `json:"state"`
	Description string    `json:"description"`
	TargetURL   string    `json:"targetUrl"`
	Creator     string    `json:"creator"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type Combined struct {
	SHA        string   `json:"sha"`
	State      string   `json:"state"`
	Statuses   []Status `json:"statuses"`
	TotalCount int      `json:"totalCount"`
}

type Service struct {
	db     *storage.DB
	cfg    config.Config
	repos  *repository.Service
	actors *identity.Store
}

func NewService(db *storage.DB, cfg config.Config, repos *repository.Service, actors *identity.Store) *Service {
	return &Service{db: db, cfg: cfg, repos: repos, actors: actors}
}

func validState(state string) bool {
	return state == "pending" || state == "success" || state == "failure" || state == "error"
}

// Set creates or updates the status for one context on a commit SHA.
func (s *Service) Set(ctx context.Context, repo repository.Repository, actor *identity.Actor, rawSHA, contextName, state, description, targetURL, ip string) (Status, error) {
	if actor == nil {
		return Status{}, permission.ErrForbidden
	}
	if _, err := s.repos.AuthorizeWrite(ctx, repo, actor); err != nil {
		return Status{}, err
	}
	rawSHA = strings.ToLower(strings.TrimSpace(rawSHA))
	if rawSHA == "" || len(rawSHA) < 7 || len(rawSHA) > 64 || !isHex(rawSHA) {
		return Status{}, fmt.Errorf("%w: invalid commit sha", storage.ErrInvalidInput)
	}
	bare := s.repos.BareRepo(repo.ID)
	fullSHA, err := bare.ResolveCommit(ctx, rawSHA)
	if err != nil {
		return Status{}, fmt.Errorf("%w: commit %q not found", storage.ErrInvalidInput, rawSHA)
	}
	contextName = strings.TrimSpace(contextName)
	if contextName == "" || len(contextName) > 100 || strings.ContainsAny(contextName, "\r\n\t") {
		return Status{}, fmt.Errorf("%w: context must be 1-100 characters", storage.ErrInvalidInput)
	}
	state = strings.ToLower(strings.TrimSpace(state))
	if !validState(state) {
		return Status{}, fmt.Errorf("%w: state must be pending, success, failure, or error", storage.ErrInvalidInput)
	}
	description = strings.TrimSpace(description)
	if len(description) > 500 {
		return Status{}, fmt.Errorf("%w: description must be at most 500 characters", storage.ErrInvalidInput)
	}
	targetURL = strings.TrimSpace(targetURL)
	if targetURL != "" {
		if len(targetURL) > 1000 {
			return Status{}, fmt.Errorf("%w: targetUrl is too long", storage.ErrInvalidInput)
		}
		u, parseErr := url.Parse(targetURL)
		if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Status{}, fmt.Errorf("%w: targetUrl must be an http(s) URL", storage.ErrInvalidInput)
		}
	}
	now := time.Now().UTC()
	var result Status
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO commit_statuses (id, repository_id, sha, context, state, description, target_url, creator_actor_uri, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9)
			ON CONFLICT (repository_id, sha, context) DO UPDATE SET
				state = EXCLUDED.state,
				description = EXCLUDED.description,
				target_url = EXCLUDED.target_url,
				creator_actor_uri = EXCLUDED.creator_actor_uri,
				updated_at = EXCLUDED.updated_at
			RETURNING id::text, sha, context, state, description, target_url, creator_actor_uri, created_at, updated_at`,
			identity.NewID(), repo.ID, fullSHA, contextName, state, description, targetURL, actor.URI, now,
		).Scan(&result.ID, &result.SHA, &result.Context, &result.State, &result.Description, &result.TargetURL, &result.Creator, &result.CreatedAt, &result.UpdatedAt); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "commit_status.set", TargetType: "commit", TargetID: fullSHA,
			Metadata: map[string]any{"repository": repo.URI, "context": contextName, "state": state}, IPAddress: ip,
		})
	})
	if err != nil {
		return Status{}, err
	}
	return result, nil
}

// Combined returns all latest statuses for a commit and a combined state.
func (s *Service) Combined(ctx context.Context, repo repository.Repository, actor *identity.Actor, rawSHA string) (Combined, error) {
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return Combined{}, err
	}
	rawSHA = strings.ToLower(strings.TrimSpace(rawSHA))
	if rawSHA == "" || len(rawSHA) < 7 || len(rawSHA) > 64 || !isHex(rawSHA) {
		return Combined{}, fmt.Errorf("%w: invalid commit sha", storage.ErrInvalidInput)
	}
	bare := s.repos.BareRepo(repo.ID)
	fullSHA, err := bare.ResolveCommit(ctx, rawSHA)
	if err != nil {
		return Combined{}, fmt.Errorf("%w: commit %q not found", storage.ErrInvalidInput, rawSHA)
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT id::text, sha, context, state, description, target_url, creator_actor_uri, created_at, updated_at
		FROM commit_statuses
		WHERE repository_id = $1 AND sha = $2
		ORDER BY context`, repo.ID, fullSHA)
	if err != nil {
		return Combined{}, err
	}
	defer rows.Close()
	statuses := []Status{}
	combined := "pending"
	anyPending := false
	anyFailed := false
	for rows.Next() {
		var st Status
		if err := rows.Scan(&st.ID, &st.SHA, &st.Context, &st.State, &st.Description, &st.TargetURL, &st.Creator, &st.CreatedAt, &st.UpdatedAt); err != nil {
			return Combined{}, err
		}
		statuses = append(statuses, st)
		switch st.State {
		case "failure", "error":
			anyFailed = true
		case "pending":
			anyPending = true
		}
	}
	if err := rows.Err(); err != nil {
		return Combined{}, err
	}
	if anyFailed {
		combined = "failure"
	} else if anyPending || len(statuses) == 0 {
		combined = "pending"
	} else {
		combined = "success"
	}
	return Combined{SHA: fullSHA, State: combined, Statuses: statuses, TotalCount: len(statuses)}, nil
}

func isHex(value string) bool {
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return value != ""
}
