package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
	"nexora.dev/nexora/internal/webauthn"
)

const (
	passkeyChallengeTTL = 5 * time.Minute
	passkeyTimeoutMS    = 60000
)

type PasskeyInfo struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	SignCount  int64      `json:"signCount"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
}

type PasskeyCredentialInput struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON    string `json:"clientDataJSON"`
		AttestationObject string `json:"attestationObject,omitempty"`
		AuthenticatorData string `json:"authenticatorData,omitempty"`
		Signature         string `json:"signature,omitempty"`
		UserHandle        string `json:"userHandle,omitempty"`
		Transports        string `json:"transports,omitempty"`
	} `json:"response"`
	Transports string `json:"transports,omitempty"`
}

func encodeB64URL(data []byte) string {
	return base64.RawURLEncoding.EncodeToString(data)
}

func decodeB64URL(value string) ([]byte, error) {
	value = strings.TrimRight(strings.TrimSpace(value), "=")
	if value == "" {
		return nil, errors.New("empty base64url value")
	}
	return base64.RawURLEncoding.DecodeString(value)
}

func (s *Service) ListPasskeys(ctx context.Context, actorID string) ([]PasskeyInfo, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT id::text, name, sign_count, created_at, last_used_at
		FROM webauthn_credentials WHERE actor_id = $1 ORDER BY created_at`, actorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PasskeyInfo{}
	for rows.Next() {
		var info PasskeyInfo
		if err := rows.Scan(&info.ID, &info.Name, &info.SignCount, &info.CreatedAt, &info.LastUsedAt); err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, rows.Err()
}

func (s *Service) issuePasskeyChallenge(ctx context.Context, actorID, purpose string) ([]byte, error) {
	challenge := make([]byte, 32)
	if _, err := rand.Read(challenge); err != nil {
		return nil, fmt.Errorf("generate passkey challenge: %w", err)
	}
	_, _ = s.db.Pool.Exec(ctx, `DELETE FROM webauthn_challenges WHERE expires_at <= now()`)
	_, err := s.db.Pool.Exec(ctx, `
		INSERT INTO webauthn_challenges (id, actor_id, purpose, challenge, expires_at)
		VALUES ($1, $2, $3, $4, $5)`,
		identity.NewID(), actorID, purpose, challenge, time.Now().UTC().Add(passkeyChallengeTTL))
	if err != nil {
		return nil, fmt.Errorf("store passkey challenge: %w", err)
	}
	return challenge, nil
}

func (s *Service) consumePasskeyChallenge(ctx context.Context, actorID, purpose string) ([]byte, error) {
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id string
	var challenge []byte
	err = tx.QueryRow(ctx, `
		SELECT id::text, challenge FROM webauthn_challenges
		WHERE actor_id = $1 AND purpose = $2 AND expires_at > now()
		ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, actorID, purpose).Scan(&id, &challenge)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrPasskeyChallenge
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM webauthn_challenges WHERE id = $1`, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return challenge, nil
}

// PasskeyRegistrationOptions returns PublicKeyCredentialCreationOptions.
func (s *Service) PasskeyRegistrationOptions(ctx context.Context, actor *identity.Actor) (map[string]any, error) {
	challenge, err := s.issuePasskeyChallenge(ctx, actor.ID, "register")
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Pool.Query(ctx, `SELECT credential_id FROM webauthn_credentials WHERE actor_id = $1`, actor.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	exclude := []map[string]any{}
	for rows.Next() {
		var credID []byte
		if err := rows.Scan(&credID); err != nil {
			return nil, err
		}
		exclude = append(exclude, map[string]any{
			"type":       "public-key",
			"id":         encodeB64URL(credID),
			"transports": []string{"internal", "hybrid"},
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{
		"challenge": encodeB64URL(challenge),
		"rp": map[string]any{
			"name": s.cfg.InstanceName,
			"id":   webauthn.RPID(s.cfg.Domain()),
		},
		"user": map[string]any{
			"id":          encodeB64URL([]byte(actor.ID)),
			"name":        actor.Username,
			"displayName": actor.Display(),
		},
		"pubKeyCredParams": []map[string]any{
			{"type": "public-key", "alg": -7},
		},
		"timeout":            passkeyTimeoutMS,
		"attestation":        "none",
		"excludeCredentials": exclude,
		"authenticatorSelection": map[string]any{
			"residentKey":      "preferred",
			"userVerification": "preferred",
		},
	}, nil
}

func verifyClientData(raw []byte, expectedType string, challenge []byte, expectedOrigin string) error {
	clientData, err := webauthn.ParseClientData(raw)
	if err != nil {
		return ErrPasskeyVerification
	}
	if clientData.Type != expectedType || clientData.CrossOrigin {
		return ErrPasskeyVerification
	}
	if clientData.Origin != expectedOrigin {
		return ErrPasskeyVerification
	}
	gotChallenge, err := decodeB64URL(clientData.Challenge)
	if err != nil || subtle.ConstantTimeCompare(gotChallenge, challenge) != 1 {
		return ErrPasskeyVerification
	}
	return nil
}

func verifyRPIDHash(authData *webauthn.AuthenticatorData, domain string) error {
	expected := sha256.Sum256([]byte(webauthn.RPID(domain)))
	if subtle.ConstantTimeCompare(authData.RPIDHash, expected[:]) != 1 {
		return ErrPasskeyVerification
	}
	return nil
}

// FinishPasskeyRegistration verifies an attestation and stores the passkey.
func (s *Service) FinishPasskeyRegistration(ctx context.Context, actor *identity.Actor, name string, input PasskeyCredentialInput, ip string) (PasskeyInfo, error) {
	rawID, err := decodeB64URL(input.RawID)
	if err != nil || len(rawID) == 0 || len(rawID) > 1023 {
		return PasskeyInfo{}, ErrPasskeyVerification
	}
	if input.Type != "" && input.Type != "public-key" {
		return PasskeyInfo{}, ErrPasskeyVerification
	}
	clientDataJSON, err := decodeB64URL(input.Response.ClientDataJSON)
	if err != nil {
		return PasskeyInfo{}, ErrPasskeyVerification
	}
	attestation, err := decodeB64URL(input.Response.AttestationObject)
	if err != nil {
		return PasskeyInfo{}, ErrPasskeyVerification
	}
	challenge, err := s.consumePasskeyChallenge(ctx, actor.ID, "register")
	if err != nil {
		return PasskeyInfo{}, err
	}
	if err := verifyClientData(clientDataJSON, "webauthn.create", challenge, s.cfg.ExternalOrigin()); err != nil {
		return PasskeyInfo{}, err
	}
	format, authDataRaw, err := webauthn.DecodeAttestationObject(attestation)
	if err != nil || format != "none" {
		return PasskeyInfo{}, ErrPasskeyVerification
	}
	authData, err := webauthn.ParseAuthenticatorData(authDataRaw)
	if err != nil {
		return PasskeyInfo{}, ErrPasskeyVerification
	}
	if authData.Flags&webauthn.FlagUserPresent == 0 || authData.Flags&webauthn.FlagAttestedData == 0 {
		return PasskeyInfo{}, ErrPasskeyVerification
	}
	if err := verifyRPIDHash(authData, s.cfg.Domain()); err != nil {
		return PasskeyInfo{}, err
	}
	if subtle.ConstantTimeCompare(authData.CredentialID, rawID) != 1 {
		return PasskeyInfo{}, ErrPasskeyVerification
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Passkey"
	}
	if len(name) > 100 {
		name = name[:100]
	}
	id := identity.NewID()
	now := time.Now().UTC()
	transports := strings.TrimSpace(input.Transports)
	_, err = s.db.Pool.Exec(ctx, `
		INSERT INTO webauthn_credentials (id, actor_id, credential_id, public_key, sign_count, name, aaguid, transports, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		id, actor.ID, authData.CredentialID, authData.PublicKeyBytes, int64(authData.SignCount),
		name, authData.AAGUID, transports, now)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return PasskeyInfo{}, ErrPasskeyExists
		}
		return PasskeyInfo{}, err
	}
	_ = storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
		ActorURI: actor.URI, Action: "actor.passkey.register", TargetType: "passkey", TargetID: id,
		Metadata: map[string]any{"name": name}, IPAddress: ip,
	})
	return PasskeyInfo{ID: id, Name: name, SignCount: int64(authData.SignCount), CreatedAt: now}, nil
}

func (s *Service) DeletePasskey(ctx context.Context, actor *identity.Actor, passkeyID, ip string) error {
	tag, err := s.db.Pool.Exec(ctx, `DELETE FROM webauthn_credentials WHERE id::text = $1 AND actor_id = $2`, passkeyID, actor.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrPasskeyNotFound
	}
	_ = storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
		ActorURI: actor.URI, Action: "actor.passkey.delete", TargetType: "passkey", TargetID: passkeyID, IPAddress: ip,
	})
	return nil
}

func (s *Service) loadLocalActorByUsername(ctx context.Context, rawUsername string) (identity.Actor, error) {
	username, err := identity.NormalizeUsername(rawUsername)
	if err != nil {
		return identity.Actor{}, ErrInvalidCredentials
	}
	var a identity.Actor
	err = s.db.Pool.QueryRow(ctx, `
		SELECT id::text, uri, kind, username, instance_domain, display_name, bio, avatar_url, is_admin,
		       created_at, updated_at, deleted_at
		FROM actors
		WHERE instance_domain = $1 AND username = $2 AND kind = 'local' AND deleted_at IS NULL`,
		s.cfg.Domain(), username).Scan(
		&a.ID, &a.URI, &a.Kind, &a.Username, &a.InstanceDomain, &a.DisplayName, &a.Bio, &a.AvatarURL, &a.IsAdmin,
		&a.CreatedAt, &a.UpdatedAt, &a.DeletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Actor{}, ErrInvalidCredentials
	}
	if err != nil {
		return identity.Actor{}, fmt.Errorf("load passkey actor: %w", err)
	}
	return a, nil
}

// PasskeyLoginOptions returns PublicKeyCredentialRequestOptions for username.
func (s *Service) PasskeyLoginOptions(ctx context.Context, username string) (map[string]any, error) {
	actor, err := s.loadLocalActorByUsername(ctx, username)
	if err != nil {
		return nil, ErrPasskeyUnavailable
	}
	rows, err := s.db.Pool.Query(ctx, `SELECT credential_id, transports FROM webauthn_credentials WHERE actor_id = $1 ORDER BY created_at`, actor.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	allow := []map[string]any{}
	for rows.Next() {
		var credID []byte
		var transports string
		if err := rows.Scan(&credID, &transports); err != nil {
			return nil, err
		}
		entry := map[string]any{"type": "public-key", "id": encodeB64URL(credID)}
		if transports != "" {
			entry["transports"] = strings.Split(transports, ",")
		}
		allow = append(allow, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(allow) == 0 {
		return nil, ErrPasskeyUnavailable
	}
	challenge, err := s.issuePasskeyChallenge(ctx, actor.ID, "login")
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"challenge":        encodeB64URL(challenge),
		"rpId":             webauthn.RPID(s.cfg.Domain()),
		"timeout":          passkeyTimeoutMS,
		"userVerification": "preferred",
		"allowCredentials": allow,
	}, nil
}

// LoginWithPasskey verifies an assertion and creates a browser session.
func (s *Service) LoginWithPasskey(ctx context.Context, username string, input PasskeyCredentialInput, userAgent, ip string) (string, Session, identity.Actor, error) {
	actor, err := s.loadLocalActorByUsername(ctx, username)
	if err != nil {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	rawID, err := decodeB64URL(input.RawID)
	if err != nil || len(rawID) == 0 {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	clientDataJSON, err := decodeB64URL(input.Response.ClientDataJSON)
	if err != nil {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	authDataRaw, err := decodeB64URL(input.Response.AuthenticatorData)
	if err != nil {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	signature, err := decodeB64URL(input.Response.Signature)
	if err != nil {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	challenge, err := s.consumePasskeyChallenge(ctx, actor.ID, "login")
	if err != nil {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	if err := verifyClientData(clientDataJSON, "webauthn.get", challenge, s.cfg.ExternalOrigin()); err != nil {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	authData, err := webauthn.ParseAuthenticatorData(authDataRaw)
	if err != nil || authData.Flags&webauthn.FlagUserPresent == 0 {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	if err := verifyRPIDHash(authData, s.cfg.Domain()); err != nil {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}

	var credentialRowID string
	var publicKey []byte
	var storedCount int64
	err = s.db.Pool.QueryRow(ctx, `
		SELECT id::text, public_key, sign_count FROM webauthn_credentials
		WHERE credential_id = $1 AND actor_id = $2`, rawID, actor.ID).Scan(&credentialRowID, &publicKey, &storedCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	if err != nil {
		return "", Session{}, identity.Actor{}, fmt.Errorf("load passkey credential: %w", err)
	}
	pub, err := webauthn.PublicKeyFromUncompressed(publicKey)
	if err != nil {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	if err := webauthn.VerifyAssertion(pub, authDataRaw, clientDataJSON, signature); err != nil {
		return "", Session{}, identity.Actor{}, ErrInvalidCredentials
	}
	if authData.SignCount != 0 || storedCount != 0 {
		if int64(authData.SignCount) <= storedCount {
			return "", Session{}, identity.Actor{}, ErrInvalidCredentials
		}
	}
	now := time.Now().UTC()
	if _, err := s.db.Pool.Exec(ctx, `
		UPDATE webauthn_credentials SET sign_count = $2, last_used_at = $3 WHERE id = $1`,
		credentialRowID, int64(authData.SignCount), now); err != nil {
		return "", Session{}, identity.Actor{}, err
	}
	_ = storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
		ActorURI: actor.URI, Action: "actor.passkey.login", TargetType: "passkey", TargetID: credentialRowID, IPAddress: ip,
	})
	rawSession, session, err := s.createSession(ctx, actor.ID, userAgent, ip)
	if err != nil {
		return "", Session{}, identity.Actor{}, err
	}
	return rawSession, session, actor, nil
}

func (s *Service) createSession(ctx context.Context, actorID, userAgent, ip string) (string, Session, error) {
	rawSession, err := randomURLSafe(32)
	if err != nil {
		return "", Session{}, fmt.Errorf("generate session token: %w", err)
	}
	csrf, err := randomURLSafe(32)
	if err != nil {
		return "", Session{}, fmt.Errorf("generate csrf token: %w", err)
	}
	expires := time.Now().UTC().Add(s.cfg.SessionTTL())
	session := Session{
		ID:        identity.NewID(),
		ActorID:   actorID,
		CSRFToken: csrf,
		ExpiresAt: expires,
	}
	_, err = s.db.Pool.Exec(ctx, `
		INSERT INTO sessions (id, actor_id, token_hash, csrf_token, expires_at, user_agent, ip_address)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		session.ID, session.ActorID, hashToken(rawSession), session.CSRFToken, expires, truncate(userAgent, 300), truncate(ip, 64),
	)
	if err != nil {
		return "", Session{}, fmt.Errorf("insert session: %w", err)
	}
	return rawSession, session, nil
}
