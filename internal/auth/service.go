package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

// Service implements account registration, sessions, and personal access tokens.
type Service struct {
	db      *storage.DB
	cfg     config.Config
	keyring *identity.Keyring
	actors  *identity.Store
	mu      sync.RWMutex
}

func NewService(db *storage.DB, cfg config.Config, keyring *identity.Keyring, actors *identity.Store) *Service {
	return &Service{db: db, cfg: cfg, keyring: keyring, actors: actors}
}

// Session is an authenticated browser session.
type Session struct {
	ID        string
	ActorID   string
	CSRFToken string
	ExpiresAt time.Time
}

// APIToken is token metadata without the secret value.
type APIToken struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Scopes     []string   `json:"scopes"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
}

func randomURLSafe(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func hashToken(raw string) []byte {
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}

// Register creates a local actor. The first registered actor becomes admin.
func (s *Service) Register(ctx context.Context, rawUsername, password, rawEmail string) (identity.Actor, error) {
	username, err := identity.NormalizeUsername(rawUsername)
	if err != nil {
		return identity.Actor{}, fmt.Errorf("%w: %v", storage.ErrInvalidInput, err)
	}
	if err := validatePassword(password); err != nil {
		return identity.Actor{}, err
	}
	email, err := NormalizeEmail(rawEmail)
	if err != nil {
		return identity.Actor{}, err
	}

	passwordHash, err := HashPassword(password)
	if err != nil {
		return identity.Actor{}, err
	}
	publicKey, privateKey, err := identity.GenerateEd25519Key()
	if err != nil {
		return identity.Actor{}, err
	}
	sealedPrivateKey, err := s.keyring.EncryptPrivateKey(privateKey)
	if err != nil {
		return identity.Actor{}, err
	}

	now := time.Now().UTC()
	actor := identity.Actor{
		ID:             identity.NewID(),
		URI:            identity.ActorURI(s.cfg.ExternalOrigin(), username),
		Kind:           "local",
		Username:       username,
		InstanceDomain: s.cfg.Domain(),
		DisplayName:    username,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	key := identity.Key{
		ID:        identity.NewID(),
		ActorID:   actor.ID,
		KeyID:     identity.ActorKeyID(s.cfg.ExternalOrigin(), username, 1),
		Algorithm: identity.KeyAlgorithmEd25519,
		PublicKey: publicKey,
		CreatedAt: now,
	}

	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('nexora:first-user'))`); err != nil {
			return fmt.Errorf("lock first user: %w", err)
		}
		var localCount int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM actors WHERE kind = 'local'`).Scan(&localCount); err != nil {
			return fmt.Errorf("count local actors: %w", err)
		}
		if localCount > 0 && !s.registrationEnabled(ctx, tx) {
			return ErrRegistrationDisabled
		}
		actor.IsAdmin = localCount == 0

		if err := s.actors.InsertActor(ctx, tx, actor); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return ErrUsernameTaken
			}
			return err
		}
		if err := s.actors.InsertUser(ctx, tx, actor.ID, passwordHash, email); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return ErrEmailTaken
			}
			return err
		}
		if err := s.actors.InsertKey(ctx, tx, key, sealedPrivateKey); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI:   actor.URI,
			Action:     "actor.register",
			TargetType: "actor",
			TargetID:   actor.ID,
			Metadata:   map[string]any{"admin": actor.IsAdmin},
		})
	})
	if err != nil {
		return identity.Actor{}, err
	}
	return actor, nil
}

func validatePassword(password string) error {
	if len(password) < 10 || len(password) > 256 {
		return ErrInvalidPassword
	}
	return nil
}

// Login verifies credentials and creates a browser session.
func (s *Service) Login(ctx context.Context, rawUsername, password, userAgent, ip string) (token string, session Session, actor identity.Actor, err error) {
	return s.LoginWithCode(ctx, rawUsername, password, "", userAgent, ip)
}

// LoginWithCode verifies credentials, an optional TOTP/recovery code, and creates a session.
func (s *Service) LoginWithCode(ctx context.Context, rawUsername, password, code, userAgent, ip string) (token string, session Session, actor identity.Actor, err error) {
	username, normErr := identity.NormalizeUsername(rawUsername)
	if normErr != nil {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}

	var passwordHash string
	var a identity.Actor
	err = s.db.Pool.QueryRow(ctx, `
		SELECT a.id::text, a.uri, a.kind, a.username, a.instance_domain,
		       a.display_name, a.bio, a.avatar_url, a.is_admin,
		       a.created_at, a.updated_at, a.deleted_at, u.password_hash
		FROM actors a
		JOIN users u ON u.actor_id = a.id
		WHERE a.instance_domain = $1 AND a.username = $2
		  AND a.kind = 'local' AND a.deleted_at IS NULL`,
		s.cfg.Domain(), username,
	).Scan(
		&a.ID, &a.URI, &a.Kind, &a.Username, &a.InstanceDomain,
		&a.DisplayName, &a.Bio, &a.AvatarURL, &a.IsAdmin,
		&a.CreatedAt, &a.UpdatedAt, &a.DeletedAt, &passwordHash,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	if err != nil {
		return "", Session{}, identity.Actor{}, fmt.Errorf("load login actor: %w", err)
	}
	ok, err := VerifyPassword(password, passwordHash)
	if err != nil || !ok {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	if err := s.verifySecondFactor(ctx, a.ID, code); err != nil {
		return "", Session{}, identity.Actor{}, err
	}

	rawSession, err := randomURLSafe(32)
	if err != nil {
		return "", Session{}, identity.Actor{}, fmt.Errorf("generate session token: %w", err)
	}
	csrf, err := randomURLSafe(32)
	if err != nil {
		return "", Session{}, identity.Actor{}, fmt.Errorf("generate csrf token: %w", err)
	}
	expires := time.Now().UTC().Add(s.cfg.SessionTTL())
	session = Session{
		ID:        identity.NewID(),
		ActorID:   a.ID,
		CSRFToken: csrf,
		ExpiresAt: expires,
	}
	_, err = s.db.Pool.Exec(ctx, `
		INSERT INTO sessions (id, actor_id, token_hash, csrf_token, expires_at, user_agent, ip_address)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		session.ID, session.ActorID, hashToken(rawSession), session.CSRFToken, expires, truncate(userAgent, 300), truncate(ip, 64),
	)
	if err != nil {
		return "", Session{}, identity.Actor{}, fmt.Errorf("insert session: %w", err)
	}
	return rawSession, session, a, nil
}

func truncate(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max]
}

// AuthenticateSession resolves a raw session token to an actor.
func (s *Service) AuthenticateSession(ctx context.Context, rawToken string) (identity.Actor, Session, error) {
	if strings.TrimSpace(rawToken) == "" {
		return identity.Actor{}, Session{}, ErrSessionNotFound
	}
	var session Session
	var a identity.Actor
	err := s.db.Pool.QueryRow(ctx, `
		SELECT s.id::text, s.actor_id::text, s.csrf_token, s.expires_at,
		       a.id::text, a.uri, a.kind, a.username, a.instance_domain,
		       a.display_name, a.bio, a.avatar_url, a.is_admin,
		       a.created_at, a.updated_at, a.deleted_at
		FROM sessions s
		JOIN actors a ON a.id = s.actor_id
		WHERE s.token_hash = $1 AND s.expires_at > now() AND a.deleted_at IS NULL`,
		hashToken(rawToken),
	).Scan(
		&session.ID, &session.ActorID, &session.CSRFToken, &session.ExpiresAt,
		&a.ID, &a.URI, &a.Kind, &a.Username, &a.InstanceDomain,
		&a.DisplayName, &a.Bio, &a.AvatarURL, &a.IsAdmin,
		&a.CreatedAt, &a.UpdatedAt, &a.DeletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Actor{}, Session{}, ErrSessionNotFound
	}
	if err != nil {
		return identity.Actor{}, Session{}, fmt.Errorf("authenticate session: %w", err)
	}
	_, _ = s.db.Pool.Exec(ctx, `
		UPDATE sessions SET last_seen_at = now()
		WHERE id = $1 AND last_seen_at < now() - interval '1 minute'`, session.ID)
	return a, session, nil
}

// Logout deletes a session by raw token.
func (s *Service) Logout(ctx context.Context, rawToken string) error {
	if strings.TrimSpace(rawToken) == "" {
		return nil
	}
	_, err := s.db.Pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, hashToken(rawToken))
	return err
}

func normalizeTokenScopes(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return []string{"api", "git"}, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, 2)
	for _, item := range raw {
		scope := strings.ToLower(strings.TrimSpace(item))
		if scope != "api" && scope != "git" {
			return nil, errors.New("token scopes must be api and/or git")
		}
		if !seen[scope] {
			seen[scope] = true
			out = append(out, scope)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("at least one token scope is required")
	}
	return out, nil
}

// CreateAPIToken creates a personal access token and returns its secret once.
// expiresInDays <= 0 means no expiry.
func (s *Service) CreateAPIToken(ctx context.Context, actorID, name string, scopes []string, expiresInDays int) (string, APIToken, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return "", APIToken{}, errors.New("token name must be 1-100 characters")
	}
	normalizedScopes, err := normalizeTokenScopes(scopes)
	if err != nil {
		return "", APIToken{}, err
	}
	if expiresInDays < 0 || expiresInDays > 3650 {
		return "", APIToken{}, errors.New("expiry must be between 0 and 3650 days")
	}
	secret, err := randomURLSafe(32)
	if err != nil {
		return "", APIToken{}, err
	}
	raw := "nxr_" + secret
	now := time.Now().UTC()
	token := APIToken{
		ID:        identity.NewID(),
		Name:      name,
		Prefix:    raw[:12],
		Scopes:    normalizedScopes,
		CreatedAt: now,
	}
	if expiresInDays > 0 {
		expires := now.Add(time.Duration(expiresInDays) * 24 * time.Hour)
		token.ExpiresAt = &expires
	}
	_, err = s.db.Pool.Exec(ctx, `
		INSERT INTO api_tokens (id, actor_id, name, token_prefix, token_hash, scopes, expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		token.ID, actorID, token.Name, token.Prefix, hashToken(raw), token.Scopes, token.ExpiresAt, token.CreatedAt,
	)
	if err != nil {
		return "", APIToken{}, fmt.Errorf("insert api token: %w", err)
	}
	return raw, token, nil
}

// ListAPITokens returns token metadata for an actor.
func (s *Service) ListAPITokens(ctx context.Context, actorID string) ([]APIToken, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT id::text, name, token_prefix, scopes, created_at, last_used_at, expires_at, revoked_at
		FROM api_tokens
		WHERE actor_id = $1
		ORDER BY created_at DESC`, actorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tokens []APIToken
	for rows.Next() {
		var t APIToken
		if err := rows.Scan(&t.ID, &t.Name, &t.Prefix, &t.Scopes, &t.CreatedAt, &t.LastUsedAt, &t.ExpiresAt, &t.RevokedAt); err != nil {
			return nil, err
		}
		if t.Scopes == nil {
			t.Scopes = []string{}
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

// RevokeAPIToken revokes a token owned by the actor.
func (s *Service) RevokeAPIToken(ctx context.Context, actorID, tokenID string) error {
	tag, err := s.db.Pool.Exec(ctx, `
		UPDATE api_tokens SET revoked_at = now()
		WHERE id = $1 AND actor_id = $2 AND revoked_at IS NULL`, tokenID, actorID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrTokenNotFound
	}
	return nil
}

func (s *Service) authenticateToken(ctx context.Context, raw string) (identity.Actor, []string, error) {
	if !strings.HasPrefix(raw, "nxr_") {
		return identity.Actor{}, nil, ErrInvalidToken
	}
	var a identity.Actor
	var tokenID string
	var scopes []string
	err := s.db.Pool.QueryRow(ctx, `
		SELECT t.id::text, t.scopes, a.id::text, a.uri, a.kind, a.username, a.instance_domain,
		       a.display_name, a.bio, a.avatar_url, a.is_admin,
		       a.created_at, a.updated_at, a.deleted_at
		FROM api_tokens t
		JOIN actors a ON a.id = t.actor_id
		WHERE t.token_hash = $1 AND t.revoked_at IS NULL
		  AND (t.expires_at IS NULL OR t.expires_at > now())
		  AND a.deleted_at IS NULL AND a.kind = 'local'`,
		hashToken(raw),
	).Scan(
		&tokenID, &scopes, &a.ID, &a.URI, &a.Kind, &a.Username, &a.InstanceDomain,
		&a.DisplayName, &a.Bio, &a.AvatarURL, &a.IsAdmin,
		&a.CreatedAt, &a.UpdatedAt, &a.DeletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Actor{}, nil, ErrInvalidToken
	}
	if err != nil {
		return identity.Actor{}, nil, fmt.Errorf("authenticate token: %w", err)
	}
	_, _ = s.db.Pool.Exec(ctx, `UPDATE api_tokens SET last_used_at = now() WHERE id = $1`, tokenID)
	return a, scopes, nil
}

func hasScope(scopes []string, required string) bool {
	for _, scope := range scopes {
		if scope == required {
			return true
		}
	}
	return false
}

// AuthenticateToken resolves a Bearer or Git token to a local actor.
func (s *Service) AuthenticateToken(ctx context.Context, raw string) (identity.Actor, error) {
	actor, _, err := s.authenticateToken(ctx, raw)
	return actor, err
}

// AuthenticateAPIToken requires a token with the "api" scope.
func (s *Service) AuthenticateAPIToken(ctx context.Context, raw string) (identity.Actor, error) {
	actor, scopes, err := s.authenticateToken(ctx, raw)
	if err != nil {
		return identity.Actor{}, err
	}
	if !hasScope(scopes, "api") {
		return identity.Actor{}, ErrInvalidToken
	}
	return actor, nil
}

// AuthenticateGit verifies HTTP Basic credentials where the password is a PAT
// with the "git" scope.
func (s *Service) AuthenticateGit(ctx context.Context, username, secret string) (identity.Actor, error) {
	actor, scopes, err := s.authenticateToken(ctx, secret)
	if err != nil {
		return identity.Actor{}, err
	}
	if !hasScope(scopes, "git") {
		return identity.Actor{}, ErrInvalidToken
	}
	if !strings.EqualFold(strings.TrimSpace(username), actor.Username) {
		return identity.Actor{}, ErrInvalidToken
	}
	return actor, nil
}

// SetRegistrationEnabled overrides the configured registration policy at
// runtime (used by the instance settings admin API).
func (s *Service) SetRegistrationEnabled(enabled bool) {
	s.mu.Lock()
	s.cfg.RegistrationEnabled = enabled
	s.mu.Unlock()
}

// RegistrationEnabled reports the effective registration policy.
func (s *Service) RegistrationEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.RegistrationEnabled
}

func (s *Service) registrationEnabled(ctx context.Context, q storage.DBTX) bool {
	var override *bool
	if err := q.QueryRow(ctx, `SELECT registration_enabled FROM instance_settings WHERE id = 1`).Scan(&override); err == nil && override != nil {
		return *override
	}
	return s.RegistrationEnabled()
}
