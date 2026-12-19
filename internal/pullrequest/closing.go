package pullrequest

import (
	"context"
	"regexp"
	"strconv"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

var closingKeywordPattern = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s+#([0-9]+)\b`)

// closingIssueNumbers extracts issue numbers referenced by closing keywords in
// a pull request title/body (for example "Closes #12, fixes #34").
func closingIssueNumbers(text string) []int {
	matches := closingKeywordPattern.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := map[int]bool{}
	numbers := make([]int, 0, len(matches))
	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		number, err := strconv.Atoi(match[1])
		if err != nil || number <= 0 || seen[number] {
			continue
		}
		seen[number] = true
		numbers = append(numbers, number)
	}
	if len(numbers) == 0 {
		return nil
	}
	return numbers
}

// closeLinkedIssues closes open issues referenced by closing keywords when a
// pull request is merged.
func (s *Service) closeLinkedIssues(ctx context.Context, repo repository.Repository, pr PullRequest, actor *identity.Actor) error {
	numbers := closingIssueNumbers(pr.Title + "\n" + pr.Body)
	if len(numbers) == 0 {
		return nil
	}
	rows, err := s.db.Pool.Query(ctx, `
		UPDATE issues
		SET state = 'closed', closed_at = COALESCE(closed_at, now()), updated_at = now()
		WHERE repository_id = $1 AND number = ANY($2) AND state = 'open' AND deleted_at IS NULL
		RETURNING id::text, uri, number, title`, repo.ID, numbers)
	if err != nil {
		return err
	}
	type closedIssue struct {
		id, uri string
		number  int
		title   string
	}
	var closed []closedIssue
	for rows.Next() {
		var item closedIssue
		if err := rows.Scan(&item.id, &item.uri, &item.number, &item.title); err != nil {
			rows.Close()
			return err
		}
		closed = append(closed, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(closed) == 0 {
		return nil
	}
	actorURI := ""
	if actor != nil {
		actorURI = actor.URI
	}
	for _, item := range closed {
		_ = storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
			ActorURI: actorURI, Action: "issue.close", TargetType: "issue", TargetID: item.uri,
			Metadata: map[string]any{"reason": "pull_request_merged", "pullRequest": pr.URI},
		})
	}
	return nil
}
