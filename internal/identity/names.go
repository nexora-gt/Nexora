package identity

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,38}$`)
	repoNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)
)

var reservedUsernames = map[string]struct{}{
	"admin":      {},
	"api":        {},
	"assets":     {},
	"explore":    {},
	"federation": {},
	"login":      {},
	"logout":     {},
	"nodeinfo":   {},
	"orgs":       {},
	"register":   {},
	"settings":   {},
	"static":     {},
	"users":      {},
	"well-known": {},
}

// NormalizeUsername trims and lowercases a username, then validates it.
func NormalizeUsername(raw string) (string, error) {
	username := strings.ToLower(strings.TrimSpace(raw))
	if !usernamePattern.MatchString(username) {
		return "", errors.New("username must be 2-39 characters of lowercase letters, digits, and hyphens, starting with a letter or digit")
	}
	if _, reserved := reservedUsernames[username]; reserved {
		return "", fmt.Errorf("username %q is reserved", username)
	}
	return username, nil
}

// NormalizeRepositoryName trims and lowercases a repository name, then validates it.
func NormalizeRepositoryName(raw string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if !repoNamePattern.MatchString(name) {
		return "", errors.New("repository name must be 1-100 characters of lowercase letters, digits, dots, underscores, and hyphens")
	}
	if name == "." || name == ".." || strings.HasSuffix(name, ".git") {
		return "", errors.New("repository name is not allowed")
	}
	if strings.HasPrefix(name, ".") && strings.Contains(name, "..") {
		return "", errors.New("repository name is not allowed")
	}
	return name, nil
}

// NormalizeOrganizationSlug trims and lowercases an organization slug, then
// validates it with the same URL-safe rules as usernames.
func NormalizeOrganizationSlug(raw string) (string, error) {
	slug := strings.ToLower(strings.TrimSpace(raw))
	if !usernamePattern.MatchString(slug) {
		return "", errors.New("organization slug must be 2-39 characters of lowercase letters, digits, and hyphens, starting with a letter or digit")
	}
	if _, reserved := reservedUsernames[slug]; reserved {
		return "", fmt.Errorf("organization slug %q is reserved", slug)
	}
	return slug, nil
}

// ValidateUsername validates an already normalized username.
func ValidateUsername(username string) error {
	if !usernamePattern.MatchString(username) {
		return errors.New("invalid username format")
	}
	if _, reserved := reservedUsernames[username]; reserved {
		return fmt.Errorf("username %q is reserved", username)
	}
	return nil
}
