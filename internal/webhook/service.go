// Package webhook delivers repository event webhooks with HMAC signatures.
package webhook

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/federation"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

const (
	maxAttempts            = 6
	deliveryBatchSize      = 20
	workerPollInterval     = 2 * time.Second
	maxWebhookURL          = 2000
	defaultDeliveryListLen = 50
)

var allowedCategories = map[string]bool{
	"*":             true,
	"issues":        true,
	"pull_requests": true,
	"releases":      true,
	"push":          true,
}

type Webhook struct {
	ID           string    `json:"id"`
	RepositoryID string    `json:"-"`
	URL          string    `json:"url"`
	Secret       string    `json:"secret,omitempty"`
	Events       []string  `json:"events"`
	Active       bool      `json:"active"`
	CreatedBy    string    `json:"createdBy"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

type Delivery struct {
	ID             string     `json:"id"`
	WebhookID      string     `json:"webhookId"`
	Event          string     `json:"event"`
	Status         string     `json:"status"`
	Attempts       int        `json:"attempts"`
	LastStatusCode *int       `json:"lastStatusCode,omitempty"`
	LastError      string     `json:"lastError"`
	NextAttemptAt  time.Time  `json:"nextAttemptAt"`
	CreatedAt      time.Time  `json:"createdAt"`
	DeliveredAt    *time.Time `json:"deliveredAt,omitempty"`
	PayloadJSON    string     `json:"payload,omitempty"`
}

type CreateInput struct {
	URL    string   `json:"url"`
	Events []string `json:"events"`
	Secret string   `json:"secret"`
	Active *bool    `json:"active"`
}

type UpdateInput struct {
	URL          *string   `json:"url"`
	Events       *[]string `json:"events"`
	Active       *bool     `json:"active"`
	RotateSecret bool      `json:"rotateSecret"`
}

type Service struct {
	db      *storage.DB
	cfg     config.Config
	logger  *slog.Logger
	client  *http.Client
	keyring *identity.Keyring

	wake   chan struct{}
	mu     sync.Mutex
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func NewService(db *storage.DB, cfg config.Config, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		db:     db,
		cfg:    cfg,
		logger: logger,
		client: federation.NewSafeClient(cfg.FederationAllowPrivateNetworks),
		wake:   make(chan struct{}, 1),
	}
}

// SetKeyring enables encryption of webhook signing secrets at rest.
func (s *Service) SetKeyring(keyring *identity.Keyring) {
	s.keyring = keyring
}

func (s *Service) sealSecret(secret string) (string, error) {
	if s.keyring == nil {
		return secret, nil
	}
	sealed, err := s.keyring.EncryptBytes([]byte(secret))
	if err != nil {
		return "", err
	}
	return "enc:v1:" + base64.StdEncoding.EncodeToString(sealed), nil
}

func (s *Service) openSecret(stored string) (string, error) {
	if !strings.HasPrefix(stored, "enc:v1:") {
		return stored, nil
	}
	if s.keyring == nil {
		return "", errors.New("webhook secret is encrypted but no keyring is configured")
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, "enc:v1:"))
	if err != nil {
		return "", fmt.Errorf("decode webhook secret: %w", err)
	}
	plain, err := s.keyring.DecryptBytes(data)
	if err != nil {
		return "", fmt.Errorf("decrypt webhook secret: %w", err)
	}
	return string(plain), nil
}

func normalizeWebhookURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxWebhookURL {
		return "", fmt.Errorf("%w: webhook url must be 1-%d characters", storage.ErrInvalidInput, maxWebhookURL)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("%w: webhook url must be a valid http(s) URL without credentials", storage.ErrInvalidInput)
	}
	return u.String(), nil
}

func normalizeEvents(events []string) ([]string, error) {
	if len(events) == 0 {
		return []string{"issues", "pull_requests", "releases", "push"}, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(events))
	for _, raw := range events {
		item := strings.ToLower(strings.TrimSpace(raw))
		if item == "" {
			continue
		}
		if !allowedCategories[item] {
			return nil, fmt.Errorf("%w: unsupported webhook event category %q", storage.ErrInvalidInput, raw)
		}
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: at least one webhook event category is required", storage.ErrInvalidInput)
	}
	return out, nil
}

func newSecret() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "whsec_" + base64.RawURLEncoding.EncodeToString(buf), nil
}

const webhookSelect = `
	SELECT id::text, repository_id::text, url, secret, events, active, created_by_actor_uri, created_at, updated_at
	FROM webhooks`

func scanWebhook(row pgx.Row) (Webhook, error) {
	var w Webhook
	err := row.Scan(&w.ID, &w.RepositoryID, &w.URL, &w.Secret, &w.Events, &w.Active, &w.CreatedBy, &w.CreatedAt, &w.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Webhook{}, storage.ErrNotFound
	}
	if err != nil {
		return Webhook{}, err
	}
	if w.Events == nil {
		w.Events = []string{}
	}
	return w, nil
}

// List returns webhooks for a repository without secrets.
func (s *Service) List(ctx context.Context, repoID string) ([]Webhook, error) {
	rows, err := s.db.Pool.Query(ctx, webhookSelect+` WHERE repository_id = $1 ORDER BY created_at`, repoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Webhook{}
	for rows.Next() {
		w, err := scanWebhook(rows)
		if err != nil {
			return nil, err
		}
		w.Secret = ""
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Service) get(ctx context.Context, repoID, id string) (Webhook, error) {
	return scanWebhook(s.db.Pool.QueryRow(ctx, webhookSelect+` WHERE repository_id = $1 AND id::text = $2`, repoID, id))
}

// Get returns a webhook without its signing secret.
func (s *Service) Get(ctx context.Context, repoID, id string) (Webhook, error) {
	w, err := s.get(ctx, repoID, id)
	if err != nil {
		return Webhook{}, err
	}
	w.Secret = ""
	return w, nil
}

func (s *Service) Create(ctx context.Context, repo repository.Repository, actor *identity.Actor, input CreateInput, ip string) (Webhook, error) {
	if actor == nil {
		return Webhook{}, errors.New("authentication required")
	}
	target, err := normalizeWebhookURL(input.URL)
	if err != nil {
		return Webhook{}, err
	}
	events, err := normalizeEvents(input.Events)
	if err != nil {
		return Webhook{}, err
	}
	secret := strings.TrimSpace(input.Secret)
	if secret == "" {
		secret, err = newSecret()
		if err != nil {
			return Webhook{}, err
		}
	} else if len(secret) < 8 || len(secret) > 256 {
		return Webhook{}, fmt.Errorf("%w: webhook secret must be 8-256 characters", storage.ErrInvalidInput)
	}
	active := true
	if input.Active != nil {
		active = *input.Active
	}
	storedSecret, err := s.sealSecret(secret)
	if err != nil {
		return Webhook{}, err
	}
	now := time.Now().UTC()
	w := Webhook{
		ID:           identity.NewID(),
		RepositoryID: repo.ID,
		URL:          target,
		Secret:       storedSecret,
		Events:       events,
		Active:       active,
		CreatedBy:    actor.URI,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO webhooks (id, repository_id, url, secret, events, active, created_by_actor_uri, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			w.ID, w.RepositoryID, w.URL, w.Secret, w.Events, w.Active, w.CreatedBy, w.CreatedAt, w.UpdatedAt); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "webhook.create", TargetType: "webhook", TargetID: w.ID,
			Metadata: map[string]any{"repository": repo.URI, "url": w.URL, "events": w.Events}, IPAddress: ip,
		})
	})
	if err != nil {
		return Webhook{}, err
	}
	w.Secret = secret
	return w, nil
}

func (s *Service) Update(ctx context.Context, repo repository.Repository, actor *identity.Actor, id string, input UpdateInput, ip string) (Webhook, error) {
	if actor == nil {
		return Webhook{}, errors.New("authentication required")
	}
	current, err := s.get(ctx, repo.ID, id)
	if err != nil {
		return Webhook{}, err
	}
	target := current.URL
	events := current.Events
	active := current.Active
	secret := current.Secret
	rotated := false
	if input.URL != nil {
		target, err = normalizeWebhookURL(*input.URL)
		if err != nil {
			return Webhook{}, err
		}
	}
	if input.Events != nil {
		events, err = normalizeEvents(*input.Events)
		if err != nil {
			return Webhook{}, err
		}
	}
	if input.Active != nil {
		active = *input.Active
	}
	if input.RotateSecret {
		secret, err = newSecret()
		if err != nil {
			return Webhook{}, err
		}
		rotated = true
	}
	storedSecret, err := s.sealSecret(secret)
	if err != nil {
		return Webhook{}, err
	}
	now := time.Now().UTC()
	err = storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE webhooks SET url = $2, events = $3, active = $4, secret = $5, updated_at = $6
			WHERE id = $1`,
			current.ID, target, events, active, storedSecret, now); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "webhook.update", TargetType: "webhook", TargetID: current.ID,
			Metadata: map[string]any{"repository": repo.URI, "url": target, "events": events, "active": active, "rotated": rotated}, IPAddress: ip,
		})
	})
	if err != nil {
		return Webhook{}, err
	}
	updated, err := s.get(ctx, repo.ID, current.ID)
	if err != nil {
		return Webhook{}, err
	}
	updated.Secret = ""
	if rotated {
		updated.Secret = secret
	}
	return updated, nil
}

func (s *Service) Delete(ctx context.Context, repo repository.Repository, actor *identity.Actor, id, ip string) error {
	if actor == nil {
		return errors.New("authentication required")
	}
	var targetURL string
	err := storage.WithTx(ctx, s.db.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT url FROM webhooks WHERE id::text = $1 AND repository_id = $2`, id, repo.ID).Scan(&targetURL)
		if errors.Is(err, pgx.ErrNoRows) {
			return storage.ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM webhooks WHERE id::text = $1 AND repository_id = $2`, id, repo.ID); err != nil {
			return err
		}
		return storage.Audit(ctx, tx, storage.AuditEntry{
			ActorURI: actor.URI, Action: "webhook.delete", TargetType: "webhook", TargetID: id,
			Metadata: map[string]any{"repository": repo.URI, "url": targetURL}, IPAddress: ip,
		})
	})
	return err
}

func (s *Service) ListDeliveries(ctx context.Context, webhookID string, limit int) ([]Delivery, error) {
	if limit <= 0 || limit > 100 {
		limit = defaultDeliveryListLen
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT id::text, webhook_id::text, event, status, attempts, last_status_code, last_error,
		       next_attempt_at, created_at, delivered_at, payload::text
		FROM webhook_deliveries
		WHERE webhook_id = $1
		ORDER BY created_at DESC
		LIMIT $2`, webhookID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Delivery{}
	for rows.Next() {
		var d Delivery
		if err := rows.Scan(&d.ID, &d.WebhookID, &d.Event, &d.Status, &d.Attempts, &d.LastStatusCode,
			&d.LastError, &d.NextAttemptAt, &d.CreatedAt, &d.DeliveredAt, &d.PayloadJSON); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Service) RetryDelivery(ctx context.Context, repo repository.Repository, webhookID, deliveryID string, ip string) error {
	tag, err := s.db.Pool.Exec(ctx, `
		UPDATE webhook_deliveries d
		SET status = 'pending', attempts = 0, next_attempt_at = now(), last_error = '', updated_at = now()
		FROM webhooks w
		WHERE d.id::text = $1 AND d.webhook_id::text = $2 AND w.id = d.webhook_id AND w.repository_id = $3
		  AND d.status IN ('failed', 'dead', 'delivered')`,
		deliveryID, webhookID, repo.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return storage.ErrNotFound
	}
	s.Wake()
	return nil
}

// EnqueuePing queues a test ping delivery for a webhook.
func (s *Service) EnqueuePing(ctx context.Context, repo repository.Repository, webhookID string) (Delivery, error) {
	w, err := s.get(ctx, repo.ID, webhookID)
	if err != nil {
		return Delivery{}, err
	}
	now := time.Now().UTC()
	id := identity.NewID()
	payload := map[string]any{
		"event":      "ping",
		"deliveryId": id,
		"createdAt":  now.Format(time.RFC3339),
		"repository": repositoryPayload(repo),
		"message":    "Nexora webhook test ping",
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return Delivery{}, err
	}
	if _, err := s.db.Pool.Exec(ctx, `
		INSERT INTO webhook_deliveries (id, webhook_id, event, payload, created_at)
		VALUES ($1, $2, 'ping', $3::jsonb, $4)`, id, w.ID, data, now); err != nil {
		return Delivery{}, err
	}
	s.Wake()
	return Delivery{
		ID: id, WebhookID: w.ID, Event: "ping", Status: "pending",
		NextAttemptAt: now, CreatedAt: now, PayloadJSON: string(data),
	}, nil
}
