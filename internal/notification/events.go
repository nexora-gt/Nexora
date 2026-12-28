package notification

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/issue"
	"nexora.dev/nexora/internal/pullrequest"
	"nexora.dev/nexora/internal/repository"
)

func newNotificationID() string {
	return identity.NewID()
}

var mentionPattern = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.-])@([a-zA-Z0-9][a-zA-Z0-9-]{1,38})`)

// IssueEvent fans out notifications for issue create/comment/update/close/reopen.
func (s *Service) IssueEvent(ctx context.Context, repo repository.Repository, entity issue.Issue, actorURI, eventType, text string) error {
	direct := []string{entity.AuthorActorURI}
	if rows, err := s.db.Pool.Query(ctx, `
		SELECT author_actor_uri FROM issue_comments WHERE issue_id = $1 AND deleted_at IS NULL
		UNION
		SELECT actor_uri FROM issue_assignees WHERE issue_id = $1`, entity.ID); err == nil {
		for rows.Next() {
			var uri string
			if scanErr := rows.Scan(&uri); scanErr == nil {
				direct = append(direct, uri)
			}
		}
		rows.Close()
	}
	return s.notify(ctx, eventTarget{
		repo:        repo,
		actorURI:    actorURI,
		eventType:   eventType,
		subjectType: "issue",
		subjectID:   entity.ID,
		subjectURI:  entity.URI,
		title:       fmt.Sprintf("#%d %s", entity.Number, entity.Title),
		bodyText:    text,
		mentionText: text,
		directURIs:  direct,
	})
}

// PullRequestEvent fans out notifications for pull request lifecycle events.
func (s *Service) PullRequestEvent(ctx context.Context, repo repository.Repository, pr pullrequest.PullRequest, actorURI, eventType, text string) error {
	direct := []string{pr.AuthorActorURI}
	if rows, err := s.db.Pool.Query(ctx, `
		SELECT reviewer_actor_uri FROM pull_request_reviews WHERE pull_request_id = $1`, pr.ID); err == nil {
		for rows.Next() {
			var uri string
			if scanErr := rows.Scan(&uri); scanErr == nil {
				direct = append(direct, uri)
			}
		}
		rows.Close()
	}
	return s.notify(ctx, eventTarget{
		repo:        repo,
		actorURI:    actorURI,
		eventType:   eventType,
		subjectType: "pull_request",
		subjectID:   pr.ID,
		subjectURI:  pr.URI,
		title:       fmt.Sprintf("#%d %s", pr.Number, pr.Title),
		bodyText:    text,
		mentionText: text,
		directURIs:  direct,
	})
}

// ReviewEvent fans out notifications for a submitted review.
func (s *Service) ReviewEvent(ctx context.Context, repo repository.Repository, pr pullrequest.PullRequest, review pullrequest.Review, actorURI string) error {
	direct := []string{pr.AuthorActorURI}
	if rows, err := s.db.Pool.Query(ctx, `
		SELECT reviewer_actor_uri FROM pull_request_reviews WHERE pull_request_id = $1`, pr.ID); err == nil {
		for rows.Next() {
			var uri string
			if scanErr := rows.Scan(&uri); scanErr == nil {
				direct = append(direct, uri)
			}
		}
		rows.Close()
	}
	bodyText := review.State
	if strings.TrimSpace(review.Body) != "" {
		bodyText += ": " + review.Body
	}
	return s.notify(ctx, eventTarget{
		repo:        repo,
		actorURI:    actorURI,
		eventType:   "pull_request.review",
		subjectType: "pull_request",
		subjectID:   pr.ID,
		subjectURI:  pr.URI,
		title:       fmt.Sprintf("#%d %s", pr.Number, pr.Title),
		bodyText:    bodyText,
		mentionText: review.Body,
		directURIs:  direct,
	})
}

type eventTarget struct {
	repo        repository.Repository
	actorURI    string
	eventType   string
	subjectType string
	subjectID   string
	subjectURI  string
	title       string
	bodyText    string
	mentionText string
	directURIs  []string
}

func (s *Service) notify(ctx context.Context, target eventTarget) error {
	if s == nil {
		return nil
	}
	excludeID := ""
	if id, err := s.localActorIDByURI(ctx, target.actorURI); err == nil {
		excludeID = id
	}
	regular := map[string]struct{}{}
	mentions := map[string]struct{}{}
	add := func(set map[string]struct{}, id string) {
		if id == "" || id == excludeID {
			return
		}
		set[id] = struct{}{}
	}
	addByURI := func(uri string) {
		if strings.TrimSpace(uri) == "" {
			return
		}
		if id, err := s.localActorIDByURI(ctx, uri); err == nil {
			add(regular, id)
		}
	}
	// Repository owner (local user or local members of an organization).
	if target.repo.Owner.Kind == "organization" {
		rows, err := s.db.Pool.Query(ctx, `
			SELECT a.id::text
			FROM organization_members m
			JOIN actors a ON a.id = m.actor_id
			WHERE m.org_actor_id = $1 AND a.kind = 'local' AND a.deleted_at IS NULL`, target.repo.Owner.ID)
		if err == nil {
			for rows.Next() {
				var id string
				if scanErr := rows.Scan(&id); scanErr == nil {
					add(regular, id)
				}
			}
			rows.Close()
		}
	} else {
		addByURI(target.repo.Owner.URI)
	}

	for _, uri := range target.directURIs {
		addByURI(uri)
	}
	for _, match := range mentionPattern.FindAllStringSubmatch(target.mentionText, -1) {
		if len(match) >= 2 {
			username := match[1]
			id, err := s.localActorIDByUsername(ctx, username)
			if err != nil || id == "" || id == excludeID {
				continue
			}
			if _, already := regular[id]; already {
				continue
			}
			mentions[id] = struct{}{}
		}
	}

	// Respect per-user notification preferences.
	prefs := map[string]bool{}
	if prefRows, prefErr := s.db.Pool.Query(ctx, `
		SELECT actor_id::text, category, enabled FROM notification_preferences`); prefErr == nil {
		for prefRows.Next() {
			var actorID, category string
			var enabled bool
			if scanErr := prefRows.Scan(&actorID, &category, &enabled); scanErr == nil {
				prefs[actorID+":"+category] = enabled
			}
		}
		prefRows.Close()
	}
	categoryFor := func(eventType string) string {
		switch {
		case eventType == "mention":
			return "mentions"
		case strings.HasPrefix(eventType, "issue."):
			return "issues"
		case eventType == "pull_request.review":
			return "reviews"
		case strings.HasPrefix(eventType, "pull_request."):
			return "pull_requests"
		default:
			return ""
		}
	}
	allowed := func(actorID, eventType string) bool {
		category := categoryFor(eventType)
		if category == "" {
			return true
		}
		if enabled, ok := prefs[actorID+":"+category]; ok {
			return enabled
		}
		return true
	}

	now := time.Now().UTC()
	var items []Notification
	newItem := func(actorID, typ string) Notification {
		return Notification{
			ID:           newNotificationID(),
			ActorID:      actorID,
			Type:         typ,
			ActorURI:     target.actorURI,
			RepositoryID: target.repo.ID,
			SubjectType:  target.subjectType,
			SubjectID:    target.subjectID,
			SubjectURI:   target.subjectURI,
			Title:        target.title,
			Body:         excerpt(target.bodyText),
			CreatedAt:    now,
		}
	}
	for id := range regular {
		if !allowed(id, target.eventType) {
			continue
		}
		items = append(items, newItem(id, target.eventType))
	}
	for id := range mentions {
		if _, already := regular[id]; already {
			continue
		}
		if !allowed(id, "mention") {
			continue
		}
		items = append(items, newItem(id, "mention"))
	}
	if len(items) == 0 {
		return nil
	}
	if err := s.insert(ctx, items); err != nil {
		return err
	}
	s.sendNotificationEmails(ctx, items)
	return nil
}

func (s *Service) localActorIDByURI(ctx context.Context, uri string) (string, error) {
	if strings.TrimSpace(uri) == "" {
		return "", errors.New("empty actor uri")
	}
	var id string
	err := s.db.Pool.QueryRow(ctx, `
		SELECT id::text FROM actors
		WHERE uri = $1 AND kind = 'local' AND deleted_at IS NULL`, uri).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errors.New("local actor not found")
	}
	return id, err
}

func (s *Service) localActorIDByUsername(ctx context.Context, username string) (string, error) {
	var id string
	err := s.db.Pool.QueryRow(ctx, `
		SELECT id::text FROM actors
		WHERE instance_domain = $1 AND username = $2 AND kind = 'local' AND deleted_at IS NULL`,
		s.cfg.Domain(), username).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errors.New("local actor not found")
	}
	return id, err
}

func excerpt(text string) string {
	cleaned := strings.Join(strings.Fields(text), " ")
	if cleaned == "" {
		return ""
	}
	if utf8.RuneCountInString(cleaned) <= 300 {
		return cleaned
	}
	runes := []rune(cleaned)
	return string(runes[:300]) + "…"
}
