package federation

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

const (
	maxDiscoveryBytes = 256 << 10
	maxDocumentBytes  = 512 << 10
)

// NewSafeClient returns an HTTP client that rejects SSRF targets when
// allowPrivate is false. Local development and tests may set allowPrivate.
func NewSafeClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if allowPrivate {
				return dialer.DialContext(ctx, network, addr)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("resolve %s: %w", host, err)
			}
			var lastErr error
			for _, ipAddr := range ips {
				if disallowedIP(ipAddr.IP) {
					lastErr = fmt.Errorf("address %s is not public", ipAddr.IP)
					continue
				}
				conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			if lastErr == nil {
				lastErr = fmt.Errorf("no allowed address for %s", host)
			}
			return nil, lastErr
		},
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   20 * time.Second,
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return validateRemoteURL(req.URL.String(), allowPrivate)
	}
	return client
}

func validateRemoteURL(raw string, allowPrivate bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid URL %q", raw)
	}
	if allowPrivate {
		if u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("unsupported URL scheme %q", u.Scheme)
		}
		return nil
	}
	if u.Scheme != "https" {
		return fmt.Errorf("federation requires HTTPS: %q", raw)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("missing host in %q", raw)
	}
	if strings.EqualFold(host, "localhost") {
		return errors.New("loopback host is not allowed")
	}
	if ip := net.ParseIP(host); ip != nil && disallowedIP(ip) {
		return fmt.Errorf("address %s is not public", ip)
	}
	return nil
}

func disallowedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		// Shared address space (CGNAT), "this network", benchmark, and reserved.
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
		if v4[0] == 0 || (v4[0] == 192 && v4[1] == 0 && v4[2] == 0) ||
			(v4[0] == 198 && (v4[1] == 18 || v4[1] == 19)) || v4[0] >= 240 {
			return true
		}
	}
	return false
}

type discoveryDocument struct {
	Protocol string `json:"protocol"`
	Software string `json:"software"`
	Version  string `json:"version"`
	Instance struct {
		Origin    string `json:"origin"`
		Name      string `json:"name"`
		KeyID     string `json:"keyId"`
		PublicKey struct {
			Algorithm string `json:"algorithm"`
			PublicKey string `json:"publicKey"`
		} `json:"publicKey"`
	} `json:"instance"`
	Endpoints struct {
		Inbox           string `json:"inbox"`
		Events          string `json:"events"`
		GitCapabilities string `json:"gitCapabilities"`
	} `json:"endpoints"`
	Limits struct {
		MaxBodyBytes           int64 `json:"maxBodyBytes"`
		PrivateCacheTTLSeconds int64 `json:"privateCacheTtlSeconds"`
	} `json:"limits"`
}

func (s *Service) signedGET(ctx context.Context, rawURL string, out any, maxBytes int64) error {
	if err := validateRemoteURL(rawURL, s.cfg.FederationAllowPrivateNetworks); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", MediaType)
	req.Header.Set("User-Agent", "nexora/0.1.0")
	if err := s.signRequest(req); err != nil {
		return err
	}
	resp, err := s.doRequest(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("GET %s returned %d", rawURL, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > maxBytes {
		return errors.New("federation document is too large")
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode %s: %w", rawURL, err)
		}
	}
	return nil
}

func (s *Service) fetchDiscovery(ctx context.Context, origin string) (*discoveryDocument, error) {
	origin = normalizeOrigin(origin)
	if err := validateOrigin(origin); err != nil {
		return nil, err
	}
	var doc discoveryDocument
	if err := s.signedGET(ctx, origin+"/.well-known/nexora", &doc, maxDiscoveryBytes); err != nil {
		return nil, err
	}
	if doc.Protocol != ProtocolVersion {
		return nil, fmt.Errorf("unsupported protocol %q", doc.Protocol)
	}
	if normalizeOrigin(doc.Instance.Origin) != origin {
		return nil, fmt.Errorf("discovery origin mismatch: %q != %q", doc.Instance.Origin, origin)
	}
	if doc.Instance.PublicKey.Algorithm != identity.KeyAlgorithmEd25519 {
		return nil, fmt.Errorf("unsupported instance key algorithm %q", doc.Instance.PublicKey.Algorithm)
	}
	if _, err := identity.DecodePublicKey(doc.Instance.PublicKey.PublicKey); err != nil {
		return nil, fmt.Errorf("invalid instance public key: %w", err)
	}
	if doc.Instance.KeyID == "" {
		return nil, errors.New("discovery is missing instance keyId")
	}
	keyOrigin, err := originOf(doc.Instance.KeyID)
	if err != nil || keyOrigin != origin {
		return nil, errors.New("instance keyId origin mismatch")
	}
	if doc.Endpoints.Inbox == "" {
		return nil, errors.New("discovery is missing inbox endpoint")
	}
	if err := validateRemoteURL(doc.Endpoints.Inbox, s.cfg.FederationAllowPrivateNetworks); err != nil {
		return nil, fmt.Errorf("invalid inbox endpoint: %w", err)
	}
	inboxOrigin, err := originOf(doc.Endpoints.Inbox)
	if err != nil || inboxOrigin != origin {
		return nil, errors.New("inbox endpoint origin mismatch")
	}
	return &doc, nil
}

func (s *Service) upsertInstance(ctx context.Context, doc *discoveryDocument) error {
	origin := normalizeOrigin(doc.Instance.Origin)
	u, err := url.Parse(origin)
	if err != nil {
		return err
	}
	publicKey, err := identity.DecodePublicKey(doc.Instance.PublicKey.PublicKey)
	if err != nil {
		return err
	}
	metadata, err := json.Marshal(map[string]any{
		"inbox":     doc.Endpoints.Inbox,
		"events":    doc.Endpoints.Events,
		"keyId":     doc.Instance.KeyID,
		"limits":    doc.Limits,
		"fetchedAt": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	_, err = s.db.Pool.Exec(ctx, `
		INSERT INTO instances (domain, origin, name, software, software_version, protocol_version, first_seen_at, last_seen_at, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, now(), now(), $7::jsonb)
		ON CONFLICT (domain) DO UPDATE SET
			origin = EXCLUDED.origin,
			name = EXCLUDED.name,
			software = EXCLUDED.software,
			software_version = EXCLUDED.software_version,
			protocol_version = EXCLUDED.protocol_version,
			last_seen_at = now(),
			metadata = EXCLUDED.metadata`,
		u.Host, origin, doc.Instance.Name, doc.Software, doc.Version, doc.Protocol, string(metadata),
	)
	if err != nil {
		return fmt.Errorf("upsert instance: %w", err)
	}
	_, err = s.db.Pool.Exec(ctx, `
		INSERT INTO remote_instance_keys (origin, key_id, algorithm, public_key, fetched_at, expires_at)
		VALUES ($1, $2, $3, $4, now(), now() + interval '1 hour')
		ON CONFLICT (origin, key_id) DO UPDATE SET
			algorithm = EXCLUDED.algorithm,
			public_key = EXCLUDED.public_key,
			fetched_at = now(),
			expires_at = EXCLUDED.expires_at,
			revoked_at = NULL`,
		origin, doc.Instance.KeyID, doc.Instance.PublicKey.Algorithm, publicKey,
	)
	if err != nil {
		return fmt.Errorf("upsert remote instance key: %w", err)
	}
	return nil
}

func (s *Service) instanceInbox(ctx context.Context, origin string) (string, error) {
	origin = normalizeOrigin(origin)
	var inbox string
	var fresh bool
	err := s.db.Pool.QueryRow(ctx, `
		SELECT COALESCE(metadata->>'inbox', ''), last_seen_at > now() - interval '1 hour'
		FROM instances WHERE origin = $1`, origin,
	).Scan(&inbox, &fresh)
	if err == nil && fresh && inbox != "" {
		return inbox, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	doc, err := s.fetchDiscovery(ctx, origin)
	if err != nil {
		return "", err
	}
	if err := s.upsertInstance(ctx, doc); err != nil {
		return "", err
	}
	return doc.Endpoints.Inbox, nil
}

// ResolveInstanceKey returns the public key and origin for an instance key ID.
func (s *Service) ResolveInstanceKey(ctx context.Context, keyID string) (ed25519.PublicKey, string, error) {
	origin, err := originOf(keyID)
	if err != nil {
		return nil, "", err
	}
	var publicKey []byte
	err = s.db.Pool.QueryRow(ctx, `
		SELECT public_key FROM remote_instance_keys
		WHERE key_id = $1 AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > now())`, keyID,
	).Scan(&publicKey)
	if err == nil && len(publicKey) == ed25519.PublicKeySize {
		return ed25519.PublicKey(publicKey), origin, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, "", err
	}
	doc, err := s.fetchDiscovery(ctx, origin)
	if err != nil {
		return nil, "", err
	}
	if doc.Instance.KeyID != keyID {
		return nil, "", fmt.Errorf("key %q does not match remote discovery", keyID)
	}
	if err := s.upsertInstance(ctx, doc); err != nil {
		return nil, "", err
	}
	decoded, err := identity.DecodePublicKey(doc.Instance.PublicKey.PublicKey)
	if err != nil {
		return nil, "", err
	}
	return decoded, origin, nil
}

type actorDocument struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Kind        string `json:"kind"`
	Username    string `json:"username"`
	Domain      string `json:"domain"`
	DisplayName string `json:"displayName"`
	Bio         string `json:"bio"`
	AvatarURL   string `json:"avatarUrl"`
	Instance    string `json:"instance"`
	CreatedAt   string `json:"createdAt"`
	PublicKeys  []struct {
		ID        string  `json:"id"`
		Algorithm string  `json:"algorithm"`
		PublicKey string  `json:"publicKey"`
		CreatedAt string  `json:"createdAt"`
		RevokedAt *string `json:"revokedAt"`
	} `json:"publicKeys"`
}

// ResolveActor fetches and caches a remote actor and returns the actor plus the
// requested public key.
func (s *Service) ResolveActor(ctx context.Context, actorURI, keyID string) (identity.Actor, ed25519.PublicKey, error) {
	var actor identity.Actor
	var publicKey []byte
	err := s.db.Pool.QueryRow(ctx, `
		SELECT a.id::text, a.uri, a.kind, a.username, a.instance_domain,
		       a.display_name, a.bio, a.avatar_url, a.is_admin,
		       a.created_at, a.updated_at, a.deleted_at, k.public_key
		FROM actors a
		JOIN actor_keys k ON k.actor_id = a.id
		WHERE a.uri = $1 AND k.key_id = $2 AND k.revoked_at IS NULL
		  AND k.created_at > now() - interval '1 hour'`, actorURI, keyID,
	).Scan(
		&actor.ID, &actor.URI, &actor.Kind, &actor.Username, &actor.InstanceDomain,
		&actor.DisplayName, &actor.Bio, &actor.AvatarURL, &actor.IsAdmin,
		&actor.CreatedAt, &actor.UpdatedAt, &actor.DeletedAt, &publicKey,
	)
	if err == nil && len(publicKey) == ed25519.PublicKeySize {
		return actor, ed25519.PublicKey(publicKey), nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return identity.Actor{}, nil, err
	}

	var doc actorDocument
	if err := s.signedGET(ctx, actorURI, &doc, maxDocumentBytes); err != nil {
		return identity.Actor{}, nil, err
	}
	if doc.ID != actorURI || doc.Type != "Actor" || doc.Kind != "user" {
		return identity.Actor{}, nil, errors.New("invalid actor document")
	}
	actorOrigin, err := originOf(actorURI)
	if err != nil {
		return identity.Actor{}, nil, err
	}
	if normalizeOrigin(doc.Instance) != actorOrigin {
		return identity.Actor{}, nil, errors.New("actor instance origin mismatch")
	}
	u, err := url.Parse(actorOrigin)
	if err != nil {
		return identity.Actor{}, nil, err
	}
	if doc.Domain != u.Host {
		return identity.Actor{}, nil, errors.New("actor domain mismatch")
	}
	if _, err := identity.NormalizeUsername(doc.Username); err != nil {
		return identity.Actor{}, nil, fmt.Errorf("invalid remote username: %w", err)
	}
	var keyFound bool
	var remoteKey ed25519.PublicKey
	for _, key := range doc.PublicKeys {
		if key.ID != keyID {
			continue
		}
		if key.Algorithm != identity.KeyAlgorithmEd25519 {
			return identity.Actor{}, nil, errors.New("unsupported actor key algorithm")
		}
		decoded, decodeErr := identity.DecodePublicKey(key.PublicKey)
		if decodeErr != nil {
			return identity.Actor{}, nil, decodeErr
		}
		remoteKey = decoded
		keyFound = true
		break
	}
	if !keyFound {
		return identity.Actor{}, nil, errors.New("actor key not found in actor document")
	}

	now := time.Now().UTC()
	createdAt := now
	if parsed, parseErr := time.Parse(time.RFC3339, doc.CreatedAt); parseErr == nil {
		createdAt = parsed
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO actors (id, uri, kind, username, instance_domain, display_name, bio, avatar_url, is_admin, created_at, updated_at)
			VALUES ($1, $2, 'remote', $3, $4, $5, $6, $7, false, $8, now())
			ON CONFLICT (uri) DO UPDATE SET
				username = EXCLUDED.username,
				instance_domain = EXCLUDED.instance_domain,
				display_name = EXCLUDED.display_name,
				bio = EXCLUDED.bio,
				avatar_url = EXCLUDED.avatar_url,
				updated_at = now()`,
			identity.NewID(), actorURI, doc.Username, u.Host, doc.DisplayName, doc.Bio, doc.AvatarURL, createdAt,
		)
		if err != nil {
			return fmt.Errorf("upsert remote actor: %w", err)
		}
		if err := tx.QueryRow(ctx, `SELECT id::text FROM actors WHERE uri = $1`, actorURI).Scan(&actor.ID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO actor_keys (id, actor_id, key_id, algorithm, public_key, created_at)
			VALUES ($1, $2, $3, $4, $5, now())
			ON CONFLICT (key_id) DO UPDATE SET
				public_key = EXCLUDED.public_key,
				revoked_at = NULL,
				created_at = now()`,
			identity.NewID(), actor.ID, keyID, identity.KeyAlgorithmEd25519, remoteKey,
		)
		if err != nil {
			return fmt.Errorf("upsert remote actor key: %w", err)
		}
		return nil
	})
	if err != nil {
		return identity.Actor{}, nil, err
	}
	actor.URI = actorURI
	actor.Kind = "remote"
	actor.Username = doc.Username
	actor.InstanceDomain = u.Host
	actor.DisplayName = doc.DisplayName
	actor.Bio = doc.Bio
	actor.AvatarURL = doc.AvatarURL
	actor.CreatedAt = createdAt
	actor.UpdatedAt = now
	return actor, remoteKey, nil
}

type repositoryDocument struct {
	ID            string `json:"id"`
	Type          string `json:"type"`
	Owner         string `json:"owner"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	Visibility    string `json:"visibility"`
	DefaultBranch string `json:"defaultBranch"`
	CloneURL      string `json:"cloneUrl"`
	ForkedFrom    string `json:"forkedFrom"`
	CreatedAt     string `json:"createdAt"`
	UpdatedAt     string `json:"updatedAt"`
}

func (s *Service) resolveRemoteRepository(ctx context.Context, repoURI string) (*repositoryDocument, error) {
	var doc repositoryDocument
	if err := s.signedGET(ctx, repoURI, &doc, maxDocumentBytes); err != nil {
		return nil, err
	}
	if doc.ID != repoURI || doc.Type != "Repository" {
		return nil, errors.New("invalid repository document")
	}
	if doc.Visibility != "public" {
		return nil, errors.New("remote repository is not public")
	}
	repoOrigin, err := originOf(repoURI)
	if err != nil {
		return nil, err
	}
	cloneOrigin, err := originOf(doc.CloneURL)
	if err != nil || cloneOrigin != repoOrigin {
		return nil, errors.New("clone URL origin mismatch")
	}
	if err := validateRemoteURL(doc.CloneURL, s.cfg.FederationAllowPrivateNetworks); err != nil {
		return nil, fmt.Errorf("invalid clone URL: %w", err)
	}
	if !s.cfg.FederationAllowPrivateNetworks {
		cloneURL, _ := url.Parse(doc.CloneURL)
		host := cloneURL.Hostname()
		if net.ParseIP(host) == nil {
			ips, lookupErr := net.DefaultResolver.LookupIPAddr(ctx, host)
			if lookupErr != nil || len(ips) == 0 {
				return nil, fmt.Errorf("resolve clone URL host: %w", lookupErr)
			}
			for _, ipAddr := range ips {
				if disallowedIP(ipAddr.IP) {
					return nil, errors.New("clone URL resolves to a non-public address")
				}
			}
		}
	}
	return &doc, nil
}

// ensure base64 helper usage for public keys in other federation files.
func decodeEd25519(encoded string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("invalid ed25519 public key")
	}
	return ed25519.PublicKey(raw), nil
}
