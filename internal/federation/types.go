package federation

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"nexora.dev/nexora/internal/identity"
)

const (
	ProtocolVersion = "np/1"
	MediaType       = "application/nexora+json"
)

var allowedTypes = map[string]struct{}{
	"actor.create":          {},
	"actor.update":          {},
	"actor.delete":          {},
	"repository.create":     {},
	"repository.update":     {},
	"repository.delete":     {},
	"repository.grant":      {},
	"repository.revoke":     {},
	"repository.revoke.ack": {},
	"repository.follow":     {},
	"repository.unfollow":   {},
	"issue.create":          {},
	"issue.update":          {},
	"issue.close":           {},
	"issue.reopen":          {},
	"issue.comment":         {},
	"issue.delete":          {},
	"pull_request.create":   {},
	"pull_request.update":   {},
	"pull_request.review":   {},
	"pull_request.merge":    {},
	"pull_request.close":    {},
	"pull_request.reopen":   {},
	"pull_request.comment":  {},
	"release.create":        {},
	"release.update":        {},
	"release.publish":       {},
	"release.delete":        {},
}

// Envelope is the NP/1 event/activity body.
type Envelope struct {
	ID          string          `json:"id"`
	Version     string          `json:"version"`
	Kind        string          `json:"kind"`
	Type        string          `json:"type"`
	Actor       string          `json:"actor"`
	Origin      string          `json:"origin"`
	Object      string          `json:"object"`
	Published   string          `json:"published"`
	Visibility  string          `json:"visibility"`
	To          []string        `json:"to"`
	CausationID *string         `json:"causationId,omitempty"`
	Payload     json.RawMessage `json:"payload"`
}

func newEventID(origin string) string {
	return normalizeOrigin(origin) + "/federation/v1/events/" + identity.NewID()
}

func normalizeOrigin(origin string) string {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return origin
	}
	return u.Scheme + "://" + u.Host
}

func validateOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("invalid origin %q", origin)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("origin must not contain a path: %q", origin)
	}
	return nil
}

func originOf(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("invalid URI %q", uri)
	}
	return u.Scheme + "://" + u.Host, nil
}

func splitPath(u *url.URL) ([]string, error) {
	trimmed := strings.Trim(u.Path, "/")
	if trimmed == "" {
		return nil, errors.New("empty URI path")
	}
	parts := strings.Split(trimmed, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, errors.New("invalid URI path")
		}
	}
	return parts, nil
}

func parseRepoURI(uri string) (origin, owner, name string, err error) {
	u, err := url.Parse(uri)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", "", errors.New("invalid repository URI")
	}
	parts, err := splitPath(u)
	if err != nil || len(parts) != 2 {
		return "", "", "", errors.New("invalid repository URI")
	}
	return u.Scheme + "://" + u.Host, parts[0], parts[1], nil
}

func parseIssueURI(uri string) (origin, owner, name string, number int, err error) {
	u, err := url.Parse(uri)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", "", 0, errors.New("invalid issue URI")
	}
	parts, err := splitPath(u)
	if err != nil || len(parts) != 4 || parts[2] != "issues" {
		return "", "", "", 0, errors.New("invalid issue URI")
	}
	number, err = strconv.Atoi(parts[3])
	if err != nil || number <= 0 {
		return "", "", "", 0, errors.New("invalid issue number")
	}
	return u.Scheme + "://" + u.Host, parts[0], parts[1], number, nil
}

func parsePullURI(uri string) (origin, owner, name string, number int, err error) {
	u, err := url.Parse(uri)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", "", 0, errors.New("invalid pull request URI")
	}
	parts, err := splitPath(u)
	if err != nil || len(parts) != 4 || parts[2] != "pulls" {
		return "", "", "", 0, errors.New("invalid pull request URI")
	}
	number, err = strconv.Atoi(parts[3])
	if err != nil || number <= 0 {
		return "", "", "", 0, errors.New("invalid pull request number")
	}
	return u.Scheme + "://" + u.Host, parts[0], parts[1], number, nil
}

func isLocalOrigin(origin, localOrigin string) bool {
	return normalizeOrigin(origin) == normalizeOrigin(localOrigin)
}

// InboxError is a protocol-level inbox failure with an HTTP status.
type InboxError struct {
	Status  int
	Code    string
	Message string
}

func (e *InboxError) Error() string {
	return e.Code + ": " + e.Message
}

func inboxError(status int, code, message string) *InboxError {
	return &InboxError{Status: status, Code: code, Message: message}
}

func asInboxError(err error) (*InboxError, bool) {
	var target *InboxError
	if errors.As(err, &target) {
		return target, true
	}
	return nil, false
}

// AsInboxError exposes protocol inbox errors to the HTTP layer.
func AsInboxError(err error) (*InboxError, bool) {
	return asInboxError(err)
}

func validateEnvelope(env *Envelope) error {
	if env.Version != ProtocolVersion {
		return fmt.Errorf("unsupported protocol version %q", env.Version)
	}
	if env.Kind != "activity" && env.Kind != "event" {
		return errors.New("kind must be activity or event")
	}
	if _, ok := allowedTypes[env.Type]; !ok {
		return fmt.Errorf("unsupported event type %q", env.Type)
	}
	if env.ID == "" || env.Actor == "" || env.Origin == "" || env.Object == "" {
		return errors.New("missing required envelope field")
	}
	if err := validateOrigin(env.Origin); err != nil {
		return err
	}
	if env.Visibility != "public" && env.Visibility != "private" {
		return errors.New("visibility must be public or private")
	}
	if _, err := originOf(env.Actor); err != nil {
		return err
	}
	if _, err := originOf(env.Object); err != nil {
		return err
	}
	if _, err := originOf(env.ID); err != nil {
		return err
	}
	if len(env.Payload) == 0 {
		env.Payload = json.RawMessage(`{}`)
	}
	return nil
}

// eventAuthorityOK verifies that origin is the authoritative instance for an
// event's object according to NP/1.
func eventAuthorityOK(env *Envelope) bool {
	objectOrigin, err := originOf(env.Object)
	if err != nil {
		return false
	}
	switch {
	case env.Type == "repository.revoke.ack":
		// The acknowledging instance emits the ack for a repository it was
		// granted access to; the repository owner consumes and records it.
		return true
	case strings.HasPrefix(env.Type, "issue."),
		strings.HasPrefix(env.Type, "pull_request."),
		strings.HasPrefix(env.Type, "repository."),
		strings.HasPrefix(env.Type, "release."):
		return normalizeOrigin(objectOrigin) == normalizeOrigin(env.Origin)
	case strings.HasPrefix(env.Type, "actor."):
		return normalizeOrigin(env.Actor) == normalizeOrigin(env.Origin) &&
			normalizeOrigin(env.Object) == normalizeOrigin(env.Origin)
	default:
		return false
	}
}
