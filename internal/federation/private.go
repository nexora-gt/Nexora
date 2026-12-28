package federation

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/federation/signing"
	"nexora.dev/nexora/internal/git"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

const (
	capabilityPrefix      = "nxc_"
	capabilityTTL         = 15 * time.Minute
	maxBundleDownloadSize = 256 << 20
)

// RepositoryGrant is a local grant issued to a remote actor.
type RepositoryGrant struct {
	ID           string     `json:"id"`
	ActorURI     string     `json:"actor"`
	Role         string     `json:"role"`
	GrantedBy    string     `json:"grantedBy,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	ExpiresAt    *time.Time `json:"expiresAt,omitempty"`
	RevokedAt    *time.Time `json:"revokedAt,omitempty"`
	RevokeReason string     `json:"revokeReason,omitempty"`
}

func parseActorURI(uri string) (origin, username string, err error) {
	u, err := url.Parse(uri)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", errors.New("invalid actor URI")
	}
	parts, err := splitPath(u)
	if err != nil || len(parts) != 2 || parts[0] != "users" {
		return "", "", errors.New("invalid actor URI")
	}
	return u.Scheme + "://" + u.Host, parts[1], nil
}

func (s *Service) ListRepositoryGrants(ctx context.Context, repo repository.Repository) ([]RepositoryGrant, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT g.id::text, g.actor_uri, g.role, COALESCE(a.uri, ''),
		       g.created_at, g.expires_at, g.revoked_at, g.revoke_reason
		FROM repository_grants g
		LEFT JOIN actors a ON a.id = g.granted_by_actor_id
		WHERE g.repository_id = $1
		ORDER BY g.created_at DESC`, repo.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grants := []RepositoryGrant{}
	for rows.Next() {
		var g RepositoryGrant
		if err := rows.Scan(&g.ID, &g.ActorURI, &g.Role, &g.GrantedBy, &g.CreatedAt, &g.ExpiresAt, &g.RevokedAt, &g.RevokeReason); err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

// GrantRepositoryAccess records a local grant on a private repository and
// sends a private repository.grant event to the remote actor's home instance.
func (s *Service) GrantRepositoryAccess(ctx context.Context, admin *identity.Actor, repo repository.Repository, actorURI, role string, expiresAt *time.Time, ip string) error {
	if repo.Visibility != "private" {
		return fmt.Errorf("%w: grants are only used for private repositories", storage.ErrInvalidInput)
	}
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "read" && role != "write" {
		return fmt.Errorf("%w: role must be read or write", storage.ErrInvalidInput)
	}
	actorOrigin, _, err := parseActorURI(actorURI)
	if err != nil {
		return fmt.Errorf("%w: %v", storage.ErrInvalidInput, err)
	}
	if isLocalOrigin(actorOrigin, s.localOrigin()) {
		return fmt.Errorf("%w: grants are for remote actors; use collaborators for local users", storage.ErrInvalidInput)
	}
	if expiresAt != nil && !expiresAt.After(time.Now().UTC()) {
		return fmt.Errorf("%w: expiresAt must be in the future", storage.ErrInvalidInput)
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		var existingID string
		err := tx.QueryRow(ctx, `
			SELECT id::text FROM repository_grants
			WHERE repository_id = $1 AND actor_uri = $2 AND revoked_at IS NULL
			FOR UPDATE`, repo.ID, actorURI,
		).Scan(&existingID)
		switch {
		case err == nil:
			_, err = tx.Exec(ctx, `
				UPDATE repository_grants
				SET role = $2, granted_by_actor_id = $3, expires_at = $4
				WHERE id = $1`, existingID, role, admin.ID, expiresAt)
		case errors.Is(err, pgx.ErrNoRows):
			_, err = tx.Exec(ctx, `
				INSERT INTO repository_grants (id, repository_id, actor_uri, role, granted_by_actor_id, expires_at)
				VALUES ($1, $2, $3, $4, $5, $6)`,
				identity.NewID(), repo.ID, actorURI, role, admin.ID, expiresAt)
		default:
			return err
		}
		if err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: admin.URI, Action: "repository.grant", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"actor": actorURI, "role": role}, IPAddress: ip,
		})
	})
	if err != nil {
		return err
	}
	payload := map[string]any{"actor": actorURI, "role": role}
	if expiresAt != nil {
		payload["expiresAt"] = expiresAt.UTC().Format(time.RFC3339)
	}
	return s.publishEvent(ctx, "event", "repository.grant", admin.URI, repo.URI, "private", payload, []string{actorOrigin})
}

// RevokeRepositoryAccess revokes a grant and all capabilities for that actor,
// then sends a private repository.revoke event to the actor's home instance.
func (s *Service) RevokeRepositoryAccess(ctx context.Context, admin *identity.Actor, repo repository.Repository, actorURI, reason, ip string) error {
	actorOrigin, _, err := parseActorURI(actorURI)
	if err != nil {
		return fmt.Errorf("%w: %v", storage.ErrInvalidInput, err)
	}
	var revoked bool
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE repository_grants
			SET revoked_at = now(), revoked_by_actor_id = $3, revoke_reason = $4
			WHERE repository_id = $1 AND actor_uri = $2 AND revoked_at IS NULL`,
			repo.ID, actorURI, admin.ID, strings.TrimSpace(reason))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return storage.ErrNotFound
		}
		revoked = true
		if _, err := tx.Exec(ctx, `
			UPDATE federation_capabilities SET revoked_at = now()
			WHERE repository_id = $1 AND actor_uri = $2 AND revoked_at IS NULL`, repo.ID, actorURI); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: admin.URI, Action: "repository.revoke", TargetType: "repository", TargetID: repo.ID,
			Metadata: map[string]any{"actor": actorURI, "reason": strings.TrimSpace(reason)}, IPAddress: ip,
		})
	})
	if err != nil {
		return err
	}
	if !revoked {
		return storage.ErrNotFound
	}
	payload := map[string]any{"actor": actorURI, "reason": strings.TrimSpace(reason)}
	return s.publishEvent(ctx, "event", "repository.revoke", admin.URI, repo.URI, "private", payload, []string{actorOrigin})
}

func repositoryURIForObject(objectURI string) string {
	u, err := url.Parse(objectURI)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	parts, err := splitPath(u)
	if err != nil {
		return ""
	}
	if len(parts) == 2 {
		return u.Scheme + "://" + u.Host + "/" + parts[0] + "/" + parts[1]
	}
	if len(parts) == 4 && (parts[2] == "issues" || parts[2] == "pulls") {
		return u.Scheme + "://" + u.Host + "/" + parts[0] + "/" + parts[1]
	}
	return ""
}

func toIncludesOrigin(to []string, origin string) bool {
	for _, entry := range to {
		if isLocalOrigin(entry, origin) {
			return true
		}
	}
	return false
}

// AllowlistEnforced reports whether an instance allowlist is configured.
func (s *Service) AllowlistEnforced(ctx context.Context) (bool, error) {
	var count int
	if err := s.db.Pool.QueryRow(ctx, `SELECT count(*) FROM instance_allowlist`).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

// IsAllowlisted reports whether the origin's host is in the instance allowlist.
func (s *Service) IsAllowlisted(ctx context.Context, origin string) (bool, error) {
	u, err := url.Parse(normalizeOrigin(origin))
	if err != nil || u.Host == "" {
		return false, fmt.Errorf("invalid origin %q", origin)
	}
	var exists bool
	err = s.db.Pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM instance_allowlist WHERE domain = $1)`, u.Host).Scan(&exists)
	return exists, err
}

func (s *Service) hasRemoteGrantForRepo(ctx context.Context, repoURI string) (bool, error) {
	var exists bool
	err := s.db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM remote_repository_grants
			WHERE repository_uri = $1 AND revoked_at IS NULL
			  AND (expires_at IS NULL OR expires_at > now())
		)`, repoURI).Scan(&exists)
	return exists, err
}

func (s *Service) hasRemoteGrantForActor(ctx context.Context, repoURI, actorURI string) (bool, error) {
	var exists bool
	err := s.db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM remote_repository_grants
			WHERE repository_uri = $1 AND actor_uri = $2 AND revoked_at IS NULL
			  AND (expires_at IS NULL OR expires_at > now())
		)`, repoURI, actorURI).Scan(&exists)
	return exists, err
}

// processEvent applies private state events and returns immediately for other
// authoritative events.
func (s *Service) processEvent(ctx context.Context, env *Envelope) error {
	switch env.Type {
	case "repository.grant":
		if env.Visibility != "private" {
			return inboxError(http.StatusUnprocessableEntity, "invalid_visibility", "repository.grant must be private")
		}
		payload := struct {
			Actor     string  `json:"actor"`
			Role      string  `json:"role"`
			ExpiresAt *string `json:"expiresAt"`
		}{}
		if err := decodePayload(env, &payload); err != nil {
			return err
		}
		actorOrigin, _, err := parseActorURI(payload.Actor)
		if err != nil || !isLocalOrigin(actorOrigin, s.localOrigin()) {
			return inboxError(http.StatusForbidden, "invalid_grant_actor", "grant actor does not belong to this instance")
		}
		if payload.Role != "read" && payload.Role != "write" {
			return inboxError(http.StatusUnprocessableEntity, "invalid_role", "grant role must be read or write")
		}
		var localActor bool
		if err := s.db.Pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM actors WHERE uri = $1 AND kind = 'local' AND deleted_at IS NULL)`,
			payload.Actor).Scan(&localActor); err != nil {
			return err
		}
		if !localActor {
			return inboxError(http.StatusNotFound, "actor_not_found", "granted actor is not a local actor")
		}
		var expiresAt *time.Time
		if payload.ExpiresAt != nil && *payload.ExpiresAt != "" {
			parsed, err := time.Parse(time.RFC3339, *payload.ExpiresAt)
			if err != nil {
				return inboxError(http.StatusUnprocessableEntity, "invalid_expiry", "expiresAt must be RFC3339")
			}
			expiresAt = &parsed
		}
		_, err = s.db.Pool.Exec(ctx, `
			INSERT INTO remote_repository_grants (origin, repository_uri, actor_uri, role, expires_at, received_at, revoked_at)
			VALUES ($1, $2, $3, $4, $5, now(), NULL)
			ON CONFLICT (repository_uri, actor_uri) DO UPDATE SET
				origin = EXCLUDED.origin,
				role = EXCLUDED.role,
				expires_at = EXCLUDED.expires_at,
				received_at = now(),
				revoked_at = NULL`,
			env.Origin, env.Object, payload.Actor, payload.Role, expiresAt,
		)
		if err != nil {
			return fmt.Errorf("apply remote grant: %w", err)
		}
		_ = storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
			ActorURI: env.Actor, Action: "remote.repository.grant", TargetType: "repository", TargetID: env.Object,
			Metadata: map[string]any{"actor": payload.Actor, "role": payload.Role, "origin": env.Origin},
		})
		return nil

	case "repository.revoke":
		if env.Visibility != "private" {
			return inboxError(http.StatusUnprocessableEntity, "invalid_visibility", "repository.revoke must be private")
		}
		payload := struct {
			Actor  string `json:"actor"`
			Reason string `json:"reason"`
		}{}
		if err := decodePayload(env, &payload); err != nil {
			return err
		}
		tag, err := s.db.Pool.Exec(ctx, `
			UPDATE remote_repository_grants
			SET revoked_at = now()
			WHERE repository_uri = $1 AND actor_uri = $2 AND revoked_at IS NULL`,
			env.Object, payload.Actor)
		if err != nil {
			return err
		}
		_ = tag
		var remaining int
		if err := s.db.Pool.QueryRow(ctx, `
			SELECT count(*) FROM remote_repository_grants
			WHERE repository_uri = $1 AND revoked_at IS NULL
			  AND (expires_at IS NULL OR expires_at > now())`, env.Object).Scan(&remaining); err != nil {
			return err
		}
		var purged int64
		if remaining == 0 {
			purgeTag, err := s.db.Pool.Exec(ctx, `
				DELETE FROM inbox_events
				WHERE visibility = 'private' AND repository_uri = $1`, env.Object)
			if err != nil {
				return err
			}
			purged = purgeTag.RowsAffected()
		}
		ackPayload := map[string]any{
			"actor":          payload.Actor,
			"repository":     env.Object,
			"purgedAt":       time.Now().UTC().Format(time.RFC3339),
			"purgedEvents":   purged,
			"remainingGrant": remaining > 0,
		}
		if actorOrigin, _, err := parseActorURI(payload.Actor); err == nil && isLocalOrigin(actorOrigin, s.localOrigin()) {
			if err := s.publishEvent(ctx, "event", "repository.revoke.ack", payload.Actor, env.Object, "private", ackPayload, []string{env.Origin}); err != nil {
				return err
			}
		}
		_ = storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
			ActorURI: env.Actor, Action: "remote.repository.revoke", TargetType: "repository", TargetID: env.Object,
			Metadata: map[string]any{"actor": payload.Actor, "purgedEvents": purged},
		})
		return nil

	case "repository.revoke.ack":
		payload := map[string]any{}
		_ = json.Unmarshal(env.Payload, &payload)
		_ = storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
			ActorURI: env.Actor, Action: "repository.revoke.ack", TargetType: "repository", TargetID: env.Object,
			Metadata: map[string]any{"from": env.Origin, "payload": payload},
		})
		return nil
	default:
		return nil
	}
}

// PurgeExpiredPrivateCache deletes expired private inbox cache rows.
func (s *Service) PurgeExpiredPrivateCache(ctx context.Context) (int64, error) {
	tag, err := s.db.Pool.Exec(ctx, `
		DELETE FROM inbox_events
		WHERE visibility = 'private' AND expires_at IS NOT NULL AND expires_at <= now()`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ResolvePublicDocument fetches a remote public Actor or Repository NP document
// through the SSRF-safe client for display in the federation console.
func (s *Service) ResolvePublicDocument(ctx context.Context, rawURI string) (json.RawMessage, error) {
	rawURI = strings.TrimSpace(rawURI)
	u, err := url.Parse(rawURI)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("%w: invalid remote URI", storage.ErrInvalidInput)
	}
	parts, err := splitPath(u)
	if err != nil || len(parts) != 2 {
		return nil, fmt.Errorf("%w: URI must identify a remote actor (/users/name) or repository (/owner/name)", storage.ErrInvalidInput)
	}
	switch parts[0] {
	case "admin", "api", "assets", "explore", "federation", "login", "logout", "nodeinfo", "register", "settings", "static":
		return nil, fmt.Errorf("%w: URI is not a public NP resource", storage.ErrInvalidInput)
	}
	if err := validateRemoteURL(rawURI, s.cfg.FederationAllowPrivateNetworks); err != nil {
		return nil, fmt.Errorf("%w: %v", storage.ErrInvalidInput, err)
	}
	var raw json.RawMessage
	if err := s.signedGET(ctx, rawURI, &raw, maxDocumentBytes); err != nil {
		return nil, err
	}
	if len(raw) == 0 || strings.TrimSpace(string(raw))[0] != '{' {
		return nil, errors.New("remote document is not a JSON object")
	}
	return raw, nil
}

func (s *Service) requireInteractiveAccess(ctx context.Context, repo repository.Repository, actor *identity.Actor, required permission.Role) error {
	if !repo.AcceptRemoteContributions {
		return inboxError(http.StatusForbidden, "remote_contributions_disabled", "repository does not accept remote contributions")
	}
	if repo.Visibility == "public" {
		return nil
	}
	if actor == nil {
		return inboxError(http.StatusForbidden, "forbidden", "authentication required")
	}
	role, err := s.repos.RoleFor(ctx, s.db.Pool, repo, actor)
	if err != nil {
		return err
	}
	if !role.AtLeast(required) {
		return inboxError(http.StatusForbidden, "forbidden", "remote actor does not have the required repository grant")
	}
	return nil
}

// --- Private Git bundle capabilities ---

func randomCapabilityToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return capabilityPrefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

func hashCapabilityToken(raw string) []byte {
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}

// attachPrivatePRCapability injects a short-lived, scoped bundle capability
// into a pull_request.create activity when the source repository is a local
// private repository.
func (s *Service) attachPrivatePRCapability(ctx context.Context, actor *identity.Actor, targetOrigin string, payload map[string]any) (bool, error) {
	rawSource, _ := payload["sourceRepository"].(string)
	if strings.TrimSpace(rawSource) == "" {
		return false, nil
	}
	origin, owner, name, err := parseRepoURI(rawSource)
	if err != nil || !isLocalOrigin(origin, s.localOrigin()) {
		return false, nil
	}
	repo, err := s.repos.GetByOwnerName(ctx, s.db.Pool, owner, name)
	if err != nil {
		return false, err
	}
	if repo.Visibility != "private" {
		return false, nil
	}
	if _, err := s.repos.AuthorizeRead(ctx, repo, actor); err != nil {
		return false, err
	}
	sourceRef, _ := payload["sourceRef"].(string)
	if err := validateBranchRef(ctx, sourceRef); err != nil {
		return false, err
	}
	sourceBare := s.repos.BareRepo(repo.ID)
	headSHA, err := sourceBare.ResolveRef(ctx, "refs/heads/"+sourceRef)
	if err != nil {
		return false, fmt.Errorf("%w: source branch not found", storage.ErrInvalidInput)
	}
	if supplied, _ := payload["headSha"].(string); supplied != "" && supplied != headSHA {
		return false, fmt.Errorf("%w: headSha does not match source branch", storage.ErrConflict)
	}
	payload["headSha"] = headSHA

	token, err := randomCapabilityToken()
	if err != nil {
		return false, err
	}
	capID := identity.NewID()
	bundleRef := "refs/nexora/out/" + capID
	expires := time.Now().UTC().Add(capabilityTTL)
	if err := sourceBare.UpdateRef(ctx, bundleRef, headSHA, ""); err != nil {
		return false, err
	}
	if _, err := s.db.Pool.Exec(ctx, `
		INSERT INTO federation_capabilities (
			id, token_hash, repository_id, actor_uri, target_origin, purpose,
			ref, commit_sha, created_by_actor_id, created_at, expires_at
		) VALUES ($1, $2, $3, $4, $5, 'pr.fetch', $6, $7, $8, now(), $9)`,
		capID, hashCapabilityToken(token), repo.ID, actor.URI, normalizeOrigin(targetOrigin),
		bundleRef, headSHA, actor.ID, expires,
	); err != nil {
		return false, fmt.Errorf("insert federation capability: %w", err)
	}
	payload["sourceCapability"] = token
	payload["sourceCapabilityRef"] = bundleRef
	payload["sourceCapabilityExpiresAt"] = expires.Format(time.RFC3339)
	return true, nil
}

func validateBranchRef(ctx context.Context, branch string) error {
	if err := git.ValidateBranchName(ctx, strings.TrimSpace(branch)); err != nil {
		return fmt.Errorf("%w: invalid source ref", storage.ErrInvalidInput)
	}
	return nil
}

// OpenBundle verifies a capability-scoped signed GET and opens a Git bundle
// containing only the capability's pinned commit history. The caller must close
// the file and call cleanup when finished.
func (s *Service) OpenBundle(ctx context.Context, r *http.Request) (*os.File, int64, func(), error) {
	fail := func(err error) (*os.File, int64, func(), error) { return nil, 0, nil, err }
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
		return fail(inboxError(http.StatusUnauthorized, "missing_capability", "capability token is required"))
	}
	rawToken := strings.TrimSpace(authHeader[len("Bearer "):])
	if !strings.HasPrefix(rawToken, capabilityPrefix) {
		return fail(inboxError(http.StatusUnauthorized, "invalid_capability", "invalid capability token"))
	}

	type capabilityRow struct {
		ID           string
		RepositoryID string
		TargetOrigin string
		Purpose      string
		Ref          string
		CommitSHA    string
		ExpiresAt    time.Time
		RevokedAt    *time.Time
	}
	var cap capabilityRow
	err := s.db.Pool.QueryRow(ctx, `
		SELECT id::text, repository_id::text, target_origin, purpose, ref, commit_sha, expires_at, revoked_at
		FROM federation_capabilities WHERE token_hash = $1`, hashCapabilityToken(rawToken),
	).Scan(&cap.ID, &cap.RepositoryID, &cap.TargetOrigin, &cap.Purpose, &cap.Ref, &cap.CommitSHA, &cap.ExpiresAt, &cap.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(inboxError(http.StatusUnauthorized, "invalid_capability", "unknown capability"))
	}
	if err != nil {
		return fail(err)
	}
	if cap.RevokedAt != nil {
		return fail(inboxError(http.StatusForbidden, "capability_revoked", "capability has been revoked"))
	}
	if time.Now().UTC().After(cap.ExpiresAt) {
		return fail(inboxError(http.StatusForbidden, "capability_expired", "capability has expired"))
	}
	if cap.Purpose != "pr.fetch" {
		return fail(inboxError(http.StatusForbidden, "capability_scope", "capability purpose is not permitted"))
	}

	keyID, err := signing.ParseKeyID(r)
	if err != nil {
		return fail(inboxError(http.StatusUnauthorized, "missing_signature", "missing or invalid Signature-Input"))
	}
	publicKey, signerOrigin, err := s.ResolveInstanceKey(ctx, keyID)
	if err != nil {
		return fail(inboxError(http.StatusUnauthorized, "invalid_signing_key", "could not resolve signing key"))
	}
	if _, err := signing.VerifyRequest(r, s.cfg.ExternalOrigin(), publicKey, time.Now().UTC(), 5*time.Minute); err != nil {
		return fail(inboxError(http.StatusUnauthorized, "invalid_signature", "request signature verification failed"))
	}
	if !isLocalOrigin(signerOrigin, cap.TargetOrigin) {
		return fail(inboxError(http.StatusForbidden, "capability_origin_mismatch", "capability is bound to a different instance"))
	}
	nonce := strings.TrimSpace(r.Header.Get(signing.NonceHeader))
	tag, err := s.db.Pool.Exec(ctx, `
		INSERT INTO replay_nonces (origin, nonce, expires_at)
		VALUES ($1, $2, now() + interval '15 minutes')
		ON CONFLICT (origin, nonce) DO NOTHING`, cap.TargetOrigin, nonce)
	if err != nil {
		return fail(err)
	}
	if tag.RowsAffected() == 0 {
		return fail(inboxError(http.StatusUnauthorized, "replay_detected", "nonce has already been used"))
	}

	repo, err := s.repos.GetByID(ctx, s.db.Pool, cap.RepositoryID)
	if err != nil {
		return fail(mapInboxError(err))
	}
	bare := s.repos.BareRepo(repo.ID)
	if err := bare.UpdateRef(ctx, cap.Ref, cap.CommitSHA, ""); err != nil {
		return fail(err)
	}
	dir, err := os.MkdirTemp(s.cfg.DataDir, "bundle-*")
	if err != nil {
		return fail(err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, "source.bundle")
	if err := bare.CreateBundle(ctx, cap.Ref, path); err != nil {
		cleanup()
		return fail(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		cleanup()
		return fail(err)
	}
	if info.Size() > maxBundleDownloadSize {
		cleanup()
		return fail(inboxError(http.StatusRequestEntityTooLarge, "bundle_too_large", "bundle exceeds the allowed size"))
	}
	file, err := os.Open(path)
	if err != nil {
		cleanup()
		return fail(err)
	}
	return file, info.Size(), cleanup, nil
}

func (s *Service) downloadCapabilityBundleToFile(ctx context.Context, sourceOrigin, token, destPath string) error {
	bundleURL := normalizeOrigin(sourceOrigin) + "/federation/v1/git/bundles"
	if err := validateRemoteURL(bundleURL, s.cfg.FederationAllowPrivateNetworks); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, bundleURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/x-git-bundle")
	req.Header.Set("User-Agent", "nexora/0.1.0")
	req.Header.Set("Authorization", "Bearer "+token)
	if err := s.signRequest(req); err != nil {
		return err
	}
	resp, err := s.doRequest(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("capability bundle download returned %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	file, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(file, io.LimitReader(resp.Body, maxBundleDownloadSize+1))
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.Remove(destPath)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(destPath)
		return closeErr
	}
	if written > maxBundleDownloadSize {
		_ = os.Remove(destPath)
		return errors.New("capability bundle is too large")
	}
	return nil
}
