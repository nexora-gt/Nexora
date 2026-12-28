package federation

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/federation/signing"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/issue"
	"nexora.dev/nexora/internal/pullrequest"
	"nexora.dev/nexora/internal/relay"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

const (
	maxDeliveryAttempts = 6
	deliveryBatchSize   = 20
	workerPollInterval  = 250 * time.Millisecond
)

// Service implements NP/1 public federation: signed requests, outbox delivery,
// inbox verification, and public issue/PR activity processing.
type Service struct {
	cfg                config.Config
	db                 *storage.DB
	keyring            *identity.Keyring
	instanceKey        identity.InstanceKey
	instancePrivateKey ed25519.PrivateKey
	actors             *identity.Store
	repos              *repository.Service
	issues             *issue.Service
	prs                *pullrequest.Service
	client             *http.Client
	relay              *relay.Client
	logger             *slog.Logger
	wake               chan struct{}

	keyMu   sync.RWMutex
	relayMu sync.RWMutex
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

func NewService(
	cfg config.Config,
	db *storage.DB,
	keyring *identity.Keyring,
	instanceKey identity.InstanceKey,
	instancePrivateKey ed25519.PrivateKey,
	actors *identity.Store,
	repos *repository.Service,
	issues *issue.Service,
	prs *pullrequest.Service,
	logger *slog.Logger,
) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		cfg:                cfg,
		db:                 db,
		keyring:            keyring,
		instanceKey:        instanceKey,
		instancePrivateKey: instancePrivateKey,
		actors:             actors,
		repos:              repos,
		issues:             issues,
		prs:                prs,
		client:             NewSafeClient(cfg.FederationAllowPrivateNetworks),
		relay:              relay.NewClient(cfg, logger),
		logger:             logger,
		wake:               make(chan struct{}, 1),
	}
}

func (s *Service) Start(parent context.Context) {
	if s.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runWorker(ctx)
	}()
	s.wakeWorker()
}

func (s *Service) Close() {
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()
}

func (s *Service) wakeWorker() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Wake asks the delivery worker to run a cycle as soon as possible.
func (s *Service) Wake() {
	s.wakeWorker()
}

func (s *Service) signRequest(req *http.Request) error {
	s.keyMu.RLock()
	keyID := s.instanceKey.KeyID
	privateKey := s.instancePrivateKey
	s.keyMu.RUnlock()
	return signing.SignRequest(req, keyID, privateKey, time.Now().UTC())
}

// InstanceKey returns the active instance signing key metadata.
func (s *Service) InstanceKey() identity.InstanceKey {
	s.keyMu.RLock()
	defer s.keyMu.RUnlock()
	return s.instanceKey
}

// RotateInstanceKey generates and activates a new instance signing key.
func (s *Service) RotateInstanceKey(ctx context.Context) (identity.InstanceKey, error) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	newKey, sealed, err := s.actors.RotateInstanceKey(ctx, s.localOrigin(), s.keyring)
	if err != nil {
		return identity.InstanceKey{}, err
	}
	privateKey, err := s.keyring.DecryptPrivateKey(sealed)
	if err != nil {
		return identity.InstanceKey{}, err
	}
	s.instanceKey = newKey
	s.instancePrivateKey = privateKey
	return newKey, nil
}

// RotateActorKey rotates a local actor's signing key.
func (s *Service) RotateActorKey(ctx context.Context, actor *identity.Actor) (identity.Key, error) {
	return s.actors.RotateActorKey(ctx, actor.ID, s.localOrigin(), actor.Username, s.keyring)
}

func (s *Service) localOrigin() string {
	return s.cfg.ExternalOrigin()
}

// doRequest routes a federation HTTP request through the configured relay
// first (if any) and falls back to a direct HTTPS request when the relay
// cannot route it. The request keeps its original NP/1 signature so the
// receiving instance verifies the same bytes on either path.
func (s *Service) doRequest(req *http.Request) (*http.Response, error) {
	s.relayMu.RLock()
	relayClient := s.relay
	s.relayMu.RUnlock()
	if relayClient != nil && req != nil && req.URL != nil {
		target := strings.ToLower(req.URL.Scheme) + "://" + strings.ToLower(req.URL.Host)
		if target != strings.ToLower(s.localOrigin()) {
			resp, err := relayClient.Tunnel(req)
			if err == nil {
				return resp, nil
			}
			s.logger.Debug("relay tunnel failed; falling back to direct request", "target", target, "error", err)
		}
	}
	return s.client.Do(req)
}

// SetRelayClient swaps the relay transport used for outbound federation
// requests. Passing nil disables relay routing and uses direct HTTPS only.
func (s *Service) SetRelayClient(client *relay.Client) {
	s.relayMu.Lock()
	s.relay = client
	s.relayMu.Unlock()
}

func (s *Service) IsBlocked(ctx context.Context, origin string) (bool, error) {
	u, err := url.Parse(normalizeOrigin(origin))
	if err != nil || u.Host == "" {
		return false, fmt.Errorf("invalid origin %q", origin)
	}
	var blocked bool
	err = s.db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM instance_blocks
			WHERE domain = $1 AND (expires_at IS NULL OR expires_at > now())
		)`, u.Host).Scan(&blocked)
	return blocked, err
}

func marshalPayload(value any) (json.RawMessage, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(data), nil
}

// CreateActivity creates a signed activity from a local actor to a remote
// authoritative instance and queues it for asynchronous delivery.
func (s *Service) CreateActivity(ctx context.Context, actor *identity.Actor, activityType, object string, payload map[string]any) (Envelope, error) {
	if actor == nil || actor.Kind != "local" {
		return Envelope{}, errors.New("activity actor must be a local actor")
	}
	if _, ok := allowedTypes[activityType]; !ok {
		return Envelope{}, fmt.Errorf("%w: unsupported activity type %q", storage.ErrInvalidInput, activityType)
	}
	targetOrigin, err := originOf(object)
	if err != nil {
		return Envelope{}, fmt.Errorf("%w: invalid object URI", storage.ErrInvalidInput)
	}
	if isLocalOrigin(targetOrigin, s.localOrigin()) {
		return Envelope{}, fmt.Errorf("%w: local objects use the normal API, not federation activities", storage.ErrInvalidInput)
	}
	blocked, err := s.IsBlocked(ctx, targetOrigin)
	if err != nil {
		return Envelope{}, err
	}
	if blocked {
		return Envelope{}, fmt.Errorf("%w: target instance is blocked", storage.ErrInvalidInput)
	}
	visibility := "public"
	if repoURI := repositoryURIForObject(object); repoURI != "" {
		hasGrant, grantErr := s.hasRemoteGrantForRepo(ctx, repoURI)
		if grantErr != nil {
			return Envelope{}, grantErr
		}
		if hasGrant {
			visibility = "private"
		}
	}
	if activityType == "pull_request.create" || activityType == "pull_request.update" {
		privateSource, capErr := s.attachPrivatePRCapability(ctx, actor, targetOrigin, payload)
		if capErr != nil {
			return Envelope{}, capErr
		}
		if privateSource {
			visibility = "private"
		}
	}
	payloadBytes, err := marshalPayload(payload)
	if err != nil {
		return Envelope{}, err
	}
	now := time.Now().UTC()
	env := Envelope{
		ID:         newEventID(s.localOrigin()),
		Version:    ProtocolVersion,
		Kind:       "activity",
		Type:       activityType,
		Actor:      actor.URI,
		Origin:     s.localOrigin(),
		Object:     object,
		Published:  now.Format(time.RFC3339),
		Visibility: visibility,
		To:         []string{targetOrigin},
		Payload:    payloadBytes,
	}
	body, err := json.Marshal(env)
	if err != nil {
		return Envelope{}, err
	}
	key, ciphertext, err := s.actors.GetActiveKey(ctx, s.db.Pool, actor.ID)
	if err != nil {
		return Envelope{}, err
	}
	privateKey, err := s.keyring.DecryptPrivateKey(ciphertext)
	if err != nil {
		return Envelope{}, err
	}
	digest := signing.ContentDigest(body)
	actorSignature, err := signing.SignActorHeader(key.KeyID, privateKey, digest)
	if err != nil {
		return Envelope{}, err
	}
	if err := s.enqueueOutbox(ctx, s.db.Pool, env, body, actorSignature, []string{targetOrigin}); err != nil {
		return Envelope{}, err
	}
	s.wakeWorker()
	return env, nil
}

func (s *Service) enqueueOutbox(ctx context.Context, q storage.DBTX, env Envelope, body []byte, actorSignature string, targets []string) error {
	outboxID := identity.NewID()
	var causation any
	if env.CausationID != nil && *env.CausationID != "" {
		causation = *env.CausationID
	}
	_, err := q.Exec(ctx, `
		INSERT INTO outbox_events (
			id, event_id, event_type, kind, actor_uri, origin, object_uri,
			visibility, payload, raw_body, actor_signature, causation_id, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10, $11, $12, now())`,
		outboxID, env.ID, env.Type, env.Kind, env.Actor, env.Origin, env.Object,
		env.Visibility, string(env.Payload), body, actorSignature, causation,
	)
	if err != nil {
		return fmt.Errorf("insert outbox event: %w", err)
	}

	seen := map[string]struct{}{}
	for _, target := range targets {
		target = normalizeOrigin(target)
		if target == "" || isLocalOrigin(target, s.localOrigin()) {
			continue
		}
		if _, exists := seen[target]; exists {
			continue
		}
		seen[target] = struct{}{}
		blocked, blockErr := s.IsBlocked(ctx, target)
		if blockErr != nil {
			return blockErr
		}
		if blocked {
			continue
		}
		if _, err := q.Exec(ctx, `
			INSERT INTO deliveries (id, event_id, target_origin)
			VALUES ($1, $2, $3)
			ON CONFLICT (event_id, target_origin) DO NOTHING`,
			identity.NewID(), outboxID, target,
		); err != nil {
			return fmt.Errorf("insert delivery: %w", err)
		}
	}
	return nil
}

func (s *Service) publishEvent(ctx context.Context, kind, eventType, actorURI, object, visibility string, payload map[string]any, rawTargets []string) error {
	payloadBytes, err := marshalPayload(payload)
	if err != nil {
		return err
	}
	targets := s.cleanOrigins(rawTargets)
	env := Envelope{
		ID:         newEventID(s.localOrigin()),
		Version:    ProtocolVersion,
		Kind:       kind,
		Type:       eventType,
		Actor:      actorURI,
		Origin:     s.localOrigin(),
		Object:     object,
		Published:  time.Now().UTC().Format(time.RFC3339),
		Visibility: visibility,
		To:         targets,
		Payload:    payloadBytes,
	}
	body, err := json.Marshal(env)
	if err != nil {
		return err
	}
	if err := s.enqueueOutbox(ctx, s.db.Pool, env, body, "", targets); err != nil {
		return err
	}
	s.wakeWorker()
	return nil
}

func (s *Service) grantOrigins(ctx context.Context, repoID string) ([]string, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT actor_uri FROM repository_grants
		WHERE repository_id = $1 AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > now())`, repoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var origins []string
	for rows.Next() {
		var actorURI string
		if err := rows.Scan(&actorURI); err != nil {
			return nil, err
		}
		if origin, err := originOf(actorURI); err == nil {
			origins = append(origins, origin)
		}
	}
	return origins, rows.Err()
}

func (s *Service) eventTargetsForRepo(ctx context.Context, repo repository.Repository, participantOrigins []string) ([]string, error) {
	if repo.Visibility == "private" {
		origins, err := s.grantOrigins(ctx, repo.ID)
		if err != nil {
			return nil, err
		}
		return s.cleanOrigins(origins), nil
	}
	subscriptions, err := s.subscriptionOrigins(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	return s.cleanOrigins(append(participantOrigins, subscriptions...)), nil
}

func (s *Service) subscriptionOrigins(ctx context.Context, repoID string) ([]string, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT actor_uri FROM repository_subscriptions WHERE repository_id = $1`, repoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var origins []string
	for rows.Next() {
		var actorURI string
		if err := rows.Scan(&actorURI); err != nil {
			return nil, err
		}
		if origin, err := originOf(actorURI); err == nil {
			origins = append(origins, origin)
		}
	}
	return origins, rows.Err()
}

// SetSubscription records or removes a follower for repository event delivery.
func (s *Service) SetSubscription(ctx context.Context, repo repository.Repository, actorURI string, subscribed bool) error {
	if subscribed {
		_, err := s.db.Pool.Exec(ctx, `
			INSERT INTO repository_subscriptions (repository_id, actor_uri)
			VALUES ($1, $2)
			ON CONFLICT (repository_id, actor_uri) DO NOTHING`, repo.ID, actorURI)
		return err
	}
	_, err := s.db.Pool.Exec(ctx, `
		DELETE FROM repository_subscriptions WHERE repository_id = $1 AND actor_uri = $2`, repo.ID, actorURI)
	return err
}

// SubscriptionStatus returns whether actorURI follows the repository and the
// total follower count.
func (s *Service) SubscriptionStatus(ctx context.Context, repo repository.Repository, actorURI string) (bool, int, error) {
	var watching bool
	var count int
	err := s.db.Pool.QueryRow(ctx, `
		SELECT
			EXISTS (SELECT 1 FROM repository_subscriptions WHERE repository_id = $1 AND actor_uri = $2),
			(SELECT count(*) FROM repository_subscriptions WHERE repository_id = $1)`,
		repo.ID, actorURI).Scan(&watching, &count)
	return watching, count, err
}

func (s *Service) cleanOrigins(origins []string) []string {
	seen := map[string]struct{}{}
	result := make([]string, 0, len(origins))
	for _, origin := range origins {
		normalized := normalizeOrigin(origin)
		if normalized == "" || isLocalOrigin(normalized, s.localOrigin()) {
			continue
		}
		if _, err := originOf(normalized); err != nil {
			continue
		}
		if _, exists := seen[normalized]; exists {
			continue
		}
		seen[normalized] = struct{}{}
		result = append(result, normalized)
	}
	return result
}

func (s *Service) issueOrigins(ctx context.Context, issueID string) ([]string, error) {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT author_actor_uri FROM issues WHERE id = $1
		UNION
		SELECT author_actor_uri FROM issue_comments WHERE issue_id = $1 AND deleted_at IS NULL
		UNION
		SELECT actor_uri FROM issue_assignees WHERE issue_id = $1`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var origins []string
	for rows.Next() {
		var actorURI string
		if err := rows.Scan(&actorURI); err != nil {
			return nil, err
		}
		if origin, err := originOf(actorURI); err == nil {
			origins = append(origins, origin)
		}
	}
	return origins, rows.Err()
}

func (s *Service) pullOrigins(ctx context.Context, pr pullrequest.PullRequest) ([]string, error) {
	origins := []string{}
	if origin, err := originOf(pr.AuthorActorURI); err == nil {
		origins = append(origins, origin)
	}
	if origin, err := originOf(pr.SourceRepositoryURI); err == nil {
		origins = append(origins, origin)
	}
	rows, err := s.db.Pool.Query(ctx, `
		SELECT reviewer_actor_uri FROM pull_request_reviews WHERE pull_request_id = $1`, pr.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var actorURI string
		if err := rows.Scan(&actorURI); err != nil {
			return nil, err
		}
		if origin, err := originOf(actorURI); err == nil {
			origins = append(origins, origin)
		}
	}
	return origins, rows.Err()
}

// PublishActorEvent emits actor.create / actor.update / actor.delete to
// instances that have interacted with the actor.
func (s *Service) PublishActorEvent(ctx context.Context, eventType string, actor identity.Actor, extra map[string]any) error {
	rows, err := s.db.Pool.Query(ctx, `
		SELECT DISTINCT origin FROM (
			SELECT origin FROM inbox_events WHERE actor_uri = $1
			UNION
			SELECT origin FROM remote_repository_grants WHERE actor_uri = $1
		) origins`, actor.URI)
	if err != nil {
		return err
	}
	var targets []string
	for rows.Next() {
		var origin string
		if err := rows.Scan(&origin); err != nil {
			rows.Close()
			return err
		}
		targets = append(targets, origin)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	payload := map[string]any{
		"actor": map[string]any{
			"id":          actor.ID,
			"uri":         actor.URI,
			"username":    actor.Username,
			"displayName": actor.DisplayName,
			"bio":         actor.Bio,
			"avatarUrl":   actor.AvatarURL,
		},
		"updatedAt": actor.UpdatedAt.UTC().Format(time.RFC3339),
	}
	for key, value := range extra {
		payload[key] = value
	}
	return s.publishEvent(ctx, "event", eventType, actor.URI, actor.URI, "public", payload, targets)
}

// PublishReleaseEvent emits release.* events to repository participants and
// subscribers.
func (s *Service) PublishReleaseEvent(ctx context.Context, eventType string, repo repository.Repository, releaseID, tagName, name, body string, draft, prerelease bool, actorURI string) error {
	targets, err := s.eventTargetsForRepo(ctx, repo, nil)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"repository": repo.URI,
		"release": map[string]any{
			"id":         releaseID,
			"tagName":    tagName,
			"name":       name,
			"body":       body,
			"draft":      draft,
			"prerelease": prerelease,
		},
	}
	if actorURI == "" {
		actorURI = repo.Owner.URI
	}
	return s.publishEvent(ctx, "event", eventType, actorURI, repo.URI, repo.Visibility, payload, targets)
}

// PublishRepositoryEvent emits repository.update / repository.delete to
// followers (public) or active grant origins (private).
func (s *Service) PublishRepositoryEvent(ctx context.Context, eventType string, repo repository.Repository, actorURI string, extra map[string]any) error {
	targets, err := s.eventTargetsForRepo(ctx, repo, nil)
	if err != nil {
		return err
	}
	snapshot := map[string]any{
		"id":                        repo.ID,
		"uri":                       repo.URI,
		"owner":                     repo.Owner.URI,
		"name":                      repo.Name,
		"description":               repo.Description,
		"visibility":                repo.Visibility,
		"defaultBranch":             repo.DefaultBranch,
		"topics":                    repo.Topics,
		"archived":                  repo.Archived,
		"acceptRemoteContributions": repo.AcceptRemoteContributions,
	}
	payload := map[string]any{
		"repository": snapshot,
		"updatedAt":  repo.UpdatedAt.UTC().Format(time.RFC3339),
	}
	for key, value := range extra {
		payload[key] = value
	}
	if actorURI == "" {
		actorURI = repo.Owner.URI
	}
	return s.publishEvent(ctx, "event", eventType, actorURI, repo.URI, repo.Visibility, payload, targets)
}

// PublishIssueEvent emits an authoritative issue event to remote participants.
func (s *Service) PublishIssueEvent(ctx context.Context, eventType string, repo repository.Repository, entity issue.Issue, actorURI string) error {
	origins, err := s.issueOrigins(ctx, entity.ID)
	if err != nil {
		return err
	}
	targets, err := s.eventTargetsForRepo(ctx, repo, origins)
	if err != nil {
		return err
	}
	labelNames := make([]string, 0, len(entity.Labels))
	for _, label := range entity.Labels {
		labelNames = append(labelNames, label.Name)
	}
	var milestone any
	if entity.Milestone != nil {
		milestone = entity.Milestone.Title
	}
	payload := map[string]any{
		"repository": repo.URI,
		"title":      entity.Title,
		"body":       entity.Body,
		"state":      entity.State,
		"author":     entity.AuthorActorURI,
		"labels":     labelNames,
		"assignees":  entity.Assignees,
		"milestone":  milestone,
		"issue":      entity,
	}
	if actorURI == "" {
		actorURI = entity.AuthorActorURI
	}
	return s.publishEvent(ctx, "event", eventType, actorURI, entity.URI, repo.Visibility, payload, targets)
}

// PublishIssueComment emits an authoritative issue.comment event.
func (s *Service) PublishIssueComment(ctx context.Context, repo repository.Repository, entity issue.Issue, comment issue.Comment) error {
	origins, err := s.issueOrigins(ctx, entity.ID)
	if err != nil {
		return err
	}
	targets, err := s.eventTargetsForRepo(ctx, repo, origins)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"body":    comment.Body,
		"issue":   entity.URI,
		"comment": comment,
	}
	return s.publishEvent(ctx, "event", "issue.comment", comment.AuthorActorURI, entity.URI, repo.Visibility, payload, targets)
}

// PublishPullEvent emits an authoritative pull request event.
func (s *Service) PublishPullEvent(ctx context.Context, eventType string, repo repository.Repository, pr pullrequest.PullRequest, actorURI string) error {
	origins, err := s.pullOrigins(ctx, pr)
	if err != nil {
		return err
	}
	targets, err := s.eventTargetsForRepo(ctx, repo, origins)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"repository":       repo.URI,
		"title":            pr.Title,
		"body":             pr.Body,
		"sourceRepository": pr.SourceRepositoryURI,
		"sourceRef":        pr.SourceRef,
		"targetRef":        pr.TargetRef,
		"headSha":          pr.HeadSHA,
		"baseSha":          pr.BaseSHA,
		"pullRequest":      pr,
	}
	if actorURI == "" {
		actorURI = pr.AuthorActorURI
	}
	return s.publishEvent(ctx, "event", eventType, actorURI, pr.URI, repo.Visibility, payload, targets)
}

// PublishPullComment emits an authoritative pull_request.comment event.
func (s *Service) PublishPullComment(ctx context.Context, repo repository.Repository, pr pullrequest.PullRequest, comment pullrequest.PRComment) error {
	origins, err := s.pullOrigins(ctx, pr)
	if err != nil {
		return err
	}
	targets, err := s.eventTargetsForRepo(ctx, repo, origins)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"body":        comment.Body,
		"path":        comment.FilePath,
		"line":        comment.Line,
		"side":        comment.Side,
		"commitSha":   comment.CommitSHA,
		"comment":     comment,
		"pullRequest": pr.URI,
	}
	return s.publishEvent(ctx, "event", "pull_request.comment", comment.Author, pr.URI, repo.Visibility, payload, targets)
}

// PublishPullReview emits an authoritative pull_request.review event.
func (s *Service) PublishPullReview(ctx context.Context, repo repository.Repository, pr pullrequest.PullRequest, review pullrequest.Review) error {
	origins, err := s.pullOrigins(ctx, pr)
	if err != nil {
		return err
	}
	targets, err := s.eventTargetsForRepo(ctx, repo, origins)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"state":       review.State,
		"body":        review.Body,
		"commitSha":   review.CommitSHA,
		"review":      review,
		"pullRequest": pr.URI,
	}
	return s.publishEvent(ctx, "event", "pull_request.review", review.ReviewerActor, pr.URI, repo.Visibility, payload, targets)
}

type deliveryJob struct {
	ID             string
	TargetOrigin   string
	Attempts       int
	RawBody        []byte
	ActorSignature string
}

func (s *Service) runWorker(ctx context.Context) {
	ticker := time.NewTicker(workerPollInterval)
	defer ticker.Stop()
	lastCleanup := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.wake:
		}
		if err := s.deliverDue(ctx); err != nil && !errors.Is(err, context.Canceled) {
			s.logger.Error("federation delivery cycle failed", "error", err)
		}
		if time.Since(lastCleanup) >= 30*time.Second {
			lastCleanup = time.Now()
			if _, err := s.PurgeExpiredPrivateCache(ctx); err != nil && !errors.Is(err, context.Canceled) {
				s.logger.Error("federation private cache cleanup failed", "error", err)
			}
			if _, err := s.db.Pool.Exec(ctx, `DELETE FROM replay_nonces WHERE expires_at < now()`); err != nil && !errors.Is(err, context.Canceled) {
				s.logger.Error("federation nonce cleanup failed", "error", err)
			}
		}
	}
}

func (s *Service) claimDeliveries(ctx context.Context, limit int) ([]deliveryJob, error) {
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
		WITH due AS (
			SELECT id FROM deliveries
			WHERE status IN ('pending', 'failed') AND next_attempt_at <= now()
			ORDER BY next_attempt_at
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE deliveries d
		SET status = 'delivering', updated_at = now()
		FROM due, outbox_events o
		WHERE d.id = due.id AND o.id = d.event_id
		RETURNING d.id::text, d.target_origin, d.attempts, o.raw_body, o.actor_signature`, limit)
	if err != nil {
		return nil, err
	}
	var jobs []deliveryJob
	for rows.Next() {
		var job deliveryJob
		if err := rows.Scan(&job.ID, &job.TargetOrigin, &job.Attempts, &job.RawBody, &job.ActorSignature); err != nil {
			rows.Close()
			return nil, err
		}
		jobs = append(jobs, job)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return jobs, nil
}

func (s *Service) deliverDue(ctx context.Context) error {
	jobs, err := s.claimDeliveries(ctx, deliveryBatchSize)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.deliverJob(ctx, job)
	}
	return nil
}

func (s *Service) deliverJob(ctx context.Context, job deliveryJob) {
	statusCode := 0
	var deliveryErr error
	inbox, err := s.instanceInbox(ctx, job.TargetOrigin)
	if err != nil {
		deliveryErr = err
	} else {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, inbox, bytes.NewReader(job.RawBody))
		if reqErr != nil {
			deliveryErr = reqErr
		} else {
			req.Header.Set("Content-Type", MediaType)
			req.Header.Set("User-Agent", "nexora/0.1.0")
			if job.ActorSignature != "" {
				req.Header.Set(signing.ActorSignatureHeader, job.ActorSignature)
			}
			if signErr := s.signRequest(req); signErr != nil {
				deliveryErr = signErr
			} else {
				resp, doErr := s.doRequest(req)
				if doErr != nil {
					deliveryErr = doErr
				} else {
					statusCode = resp.StatusCode
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
					resp.Body.Close()
					if statusCode < 200 || statusCode >= 300 {
						deliveryErr = fmt.Errorf("remote inbox returned %d", statusCode)
					}
				}
			}
		}
	}

	if deliveryErr == nil {
		_, _ = s.db.Pool.Exec(ctx, `
			UPDATE deliveries
			SET status = 'delivered', attempts = attempts + 1, last_status_code = $2,
			    last_error = '', delivered_at = now(), updated_at = now()
			WHERE id = $1`, job.ID, statusCode)
		return
	}

	attempts := job.Attempts + 1
	status := "failed"
	nextAttempt := time.Now().UTC().Add(backoffDuration(attempts))
	if (statusCode >= 400 && statusCode < 500 && statusCode != http.StatusTooManyRequests && statusCode != http.StatusRequestTimeout) ||
		attempts >= maxDeliveryAttempts {
		status = "dead"
	}
	errText := deliveryErr.Error()
	if len(errText) > 1000 {
		errText = errText[:1000]
	}
	var code any
	if statusCode > 0 {
		code = statusCode
	}
	_, _ = s.db.Pool.Exec(ctx, `
		UPDATE deliveries
		SET status = $2, attempts = $3, next_attempt_at = $4,
		    last_status_code = $5, last_error = $6, updated_at = now()
		WHERE id = $1`, job.ID, status, attempts, nextAttempt, code, errText)
}

func backoffDuration(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 6 {
		attempts = 6
	}
	return time.Duration(1<<attempts) * time.Second
}
