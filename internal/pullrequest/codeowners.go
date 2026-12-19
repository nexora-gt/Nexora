package pullrequest

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/git"
	"nexora.dev/nexora/internal/repository"
)

type codeOwnerRule struct {
	pattern string
	owners  []string
}

// parseCodeOwners parses a CODEOWNERS file. Later rules override earlier ones.
func parseCodeOwners(content string) []codeOwnerRule {
	rules := []codeOwnerRule{}
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		pattern := fields[0]
		owners := fields[1:]
		rules = append(rules, codeOwnerRule{pattern: pattern, owners: owners})
	}
	return rules
}

func codeOwnerPatternMatch(pattern, filePath string) bool {
	pattern = strings.TrimPrefix(strings.TrimSpace(pattern), "/")
	if pattern == "" {
		return false
	}
	if strings.HasSuffix(pattern, "/") {
		prefix := strings.TrimSuffix(pattern, "/")
		if strings.HasPrefix(pattern, "**/") {
			prefix = strings.TrimPrefix(prefix, "**/")
			return strings.HasPrefix(filePath, prefix+"/") || strings.Contains(filePath, "/"+prefix+"/")
		}
		return filePath == prefix || strings.HasPrefix(filePath, prefix+"/")
	}
	if strings.Contains(pattern, "/") {
		matched, err := path.Match(pattern, filePath)
		return err == nil && matched
	}
	if matched, err := path.Match(pattern, path.Base(filePath)); err == nil && matched {
		return true
	}
	matched, err := path.Match(pattern, filePath)
	return err == nil && matched
}

func ownersForPath(rules []codeOwnerRule, filePath string) []string {
	var owners []string
	for _, rule := range rules {
		if codeOwnerPatternMatch(rule.pattern, filePath) {
			owners = rule.owners
		}
	}
	return owners
}

func (s *Service) resolveCodeOwnerURI(ctx context.Context, tx pgx.Tx, raw string) string {
	owner := strings.TrimSpace(raw)
	if owner == "" {
		return ""
	}
	if owner[0] == '@' && !strings.Contains(owner, "://") {
		username := strings.ToLower(strings.TrimPrefix(owner, "@"))
		var uri string
		if err := tx.QueryRow(ctx, `
			SELECT uri FROM actors
			WHERE instance_domain = $1 AND username = $2 AND kind = 'local' AND deleted_at IS NULL`,
			s.cfg.Domain(), username).Scan(&uri); err == nil {
			return uri
		}
		return ""
	}
	if strings.Contains(owner, "://") {
		return owner
	}
	return ""
}

// checkCodeOwners requires at least one approving review from an owner of each
// changed file matched by CODEOWNERS in the target branch.
func (s *Service) checkCodeOwners(ctx context.Context, tx pgx.Tx, repo repository.Repository, pr PullRequest) error {
	targetSHA, err := s.repos.BareRepo(repo.ID).ResolveRef(ctx, "refs/heads/"+pr.TargetRef)
	if err != nil {
		return nil
	}
	bare := s.repos.BareRepo(repo.ID)
	var content []byte
	for _, name := range []string{"CODEOWNERS", ".github/CODEOWNERS", "docs/CODEOWNERS"} {
		content, err = bare.ReadFileAtRevision(ctx, targetSHA, name)
		if err == nil {
			break
		}
		if !errors.Is(err, git.ErrNotBlob) {
			return nil
		}
	}
	if len(content) == 0 {
		return nil
	}
	rules := parseCodeOwners(string(content))
	if len(rules) == 0 {
		return nil
	}
	files, err := bare.DiffNames(ctx, pr.BaseSHA, pr.HeadSHA)
	if err != nil {
		return nil
	}
	approved := map[string]bool{}
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT reviewer_actor_uri FROM pull_request_reviews
		WHERE pull_request_id = $1 AND state = 'approved' AND commit_sha = $2`, pr.ID, pr.HeadSHA)
	if err != nil {
		return err
	}
	for rows.Next() {
		var uri string
		if err := rows.Scan(&uri); err != nil {
			rows.Close()
			return err
		}
		approved[uri] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, file := range files {
		required := ownersForPath(rules, file)
		if len(required) == 0 {
			continue
		}
		satisfied := false
		for _, rawOwner := range required {
			ownerURI := s.resolveCodeOwnerURI(ctx, tx, rawOwner)
			if ownerURI != "" && approved[ownerURI] {
				satisfied = true
				break
			}
		}
		if !satisfied {
			return fmt.Errorf("%w: %s", ErrCodeOwnerReview, file)
		}
	}
	return nil
}
