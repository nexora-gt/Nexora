package federation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nexora.dev/nexora/internal/federation/signing"
	"nexora.dev/nexora/internal/git"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/issue"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/pullrequest"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

// HandleInbox verifies and processes one NP/1 inbox request. A nil error means
// the request was accepted; an InboxError carries the protocol HTTP status.
func (s *Service) HandleInbox(ctx context.Context, r *http.Request) (int, error) {
	body, err := readLimitedBody(r, s.cfg.MaxBodyBytes)
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			return 0, inboxError(http.StatusRequestEntityTooLarge, "too_large", "request body is too large")
		}
		return 0, inboxError(http.StatusBadRequest, "invalid_body", "could not read request body")
	}
	r.Body = io.NopCloser(bytes.NewReader(body))

	keyID, err := signing.ParseKeyID(r)
	if err != nil {
		return 0, inboxError(http.StatusUnauthorized, "missing_signature", "missing or invalid Signature-Input")
	}
	publicKey, signerOrigin, err := s.ResolveInstanceKey(ctx, keyID)
	if err != nil {
		s.logger.Warn("could not resolve remote instance key", "keyId", keyID, "error", err)
		return 0, inboxError(http.StatusUnauthorized, "invalid_signing_key", "could not resolve signing key")
	}
	info, err := signing.VerifyRequest(r, s.cfg.ExternalOrigin(), publicKey, time.Now().UTC(), 5*time.Minute)
	if err != nil {
		code := "invalid_signature"
		if errors.Is(err, signing.ErrExpiredSignature) {
			code = "stale_signature"
		} else if errors.Is(err, signing.ErrDigestMismatch) {
			code = "digest_mismatch"
		}
		return 0, inboxError(http.StatusUnauthorized, code, "request signature verification failed")
	}
	if info.KeyID != keyID {
		return 0, inboxError(http.StatusUnauthorized, "invalid_signature", "signature key ID mismatch")
	}

	blocked, err := s.IsBlocked(ctx, signerOrigin)
	if err != nil {
		return 0, err
	}
	if blocked {
		return 0, inboxError(http.StatusForbidden, "instance_blocked", "sending instance is blocked")
	}
	enforced, err := s.AllowlistEnforced(ctx)
	if err != nil {
		return 0, err
	}
	if enforced {
		allowed, allowErr := s.IsAllowlisted(ctx, signerOrigin)
		if allowErr != nil {
			return 0, allowErr
		}
		if !allowed {
			return 0, inboxError(http.StatusForbidden, "instance_not_allowlisted", "sending instance is not on the allowlist")
		}
	}

	nonce := strings.TrimSpace(r.Header.Get(signing.NonceHeader))
	tag, err := s.db.Pool.Exec(ctx, `
		INSERT INTO replay_nonces (origin, nonce, expires_at)
		VALUES ($1, $2, now() + interval '15 minutes')
		ON CONFLICT (origin, nonce) DO NOTHING`, signerOrigin, nonce)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		return 0, inboxError(http.StatusUnauthorized, "replay_detected", "nonce has already been used")
	}

	var env Envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return 0, inboxError(http.StatusBadRequest, "invalid_json", "envelope is not valid JSON")
	}
	if err := validateEnvelope(&env); err != nil {
		return 0, inboxError(http.StatusUnprocessableEntity, "invalid_envelope", err.Error())
	}
	if !isLocalOrigin(env.Origin, signerOrigin) {
		return 0, inboxError(http.StatusUnauthorized, "origin_mismatch", "envelope origin does not match signing instance")
	}

	eventRepoURI := repositoryURIForObject(env.Object)
	var expiresAt any
	if env.Visibility == "private" {
		if !toIncludesOrigin(env.To, s.localOrigin()) {
			return 0, inboxError(http.StatusForbidden, "not_addressed", "private envelope is not addressed to this instance")
		}
		if env.Kind == "event" && env.Type != "repository.grant" && env.Type != "repository.revoke" && env.Type != "repository.revoke.ack" {
			if eventRepoURI == "" {
				return 0, inboxError(http.StatusUnprocessableEntity, "invalid_object", "private event has no repository target")
			}
			hasGrant, grantErr := s.hasRemoteGrantForRepo(ctx, eventRepoURI)
			if grantErr != nil {
				return 0, grantErr
			}
			if !hasGrant {
				return 0, inboxError(http.StatusForbidden, "no_grant", "no active grant exists for this private repository")
			}
		}
		expiresAt = time.Now().UTC().Add(s.cfg.PrivateCacheTTL())
	}
	var eventRepoValue any
	if eventRepoURI != "" {
		eventRepoValue = eventRepoURI
	}

	var actor *identity.Actor
	actorSignature := ""
	if env.Kind == "activity" {
		actorOrigin, err := originOf(env.Actor)
		if err != nil || !isLocalOrigin(actorOrigin, signerOrigin) {
			return 0, inboxError(http.StatusForbidden, "actor_origin_mismatch", "activity actor must belong to the sending instance")
		}
		actorSignature = strings.TrimSpace(r.Header.Get(signing.ActorSignatureHeader))
		if actorSignature == "" {
			return 0, inboxError(http.StatusUnauthorized, "missing_actor_signature", "activities require Nexora-Actor-Signature")
		}
		parsedActorSig, err := signing.ParseActorHeader(actorSignature)
		if err != nil {
			return 0, inboxError(http.StatusUnauthorized, "invalid_actor_signature", "malformed actor signature")
		}
		actorKeyOrigin, err := originOf(parsedActorSig.KeyID)
		if err != nil || !isLocalOrigin(actorKeyOrigin, signerOrigin) {
			return 0, inboxError(http.StatusUnauthorized, "invalid_actor_key", "actor key does not belong to the sending instance")
		}
		resolved, actorPublicKey, err := s.ResolveActor(ctx, env.Actor, parsedActorSig.KeyID)
		if err != nil {
			s.logger.Warn("could not resolve actor key", "actor", env.Actor, "error", err)
			return 0, inboxError(http.StatusUnauthorized, "invalid_actor_key", "could not resolve actor key")
		}
		digest := strings.TrimSpace(r.Header.Get(signing.ContentDigestHeader))
		if _, err := signing.VerifyActorHeader(actorSignature, digest, actorPublicKey); err != nil {
			return 0, inboxError(http.StatusUnauthorized, "invalid_actor_signature", "actor signature verification failed")
		}
		actor = &resolved
	} else {
		if !eventAuthorityOK(&env) {
			return 0, inboxError(http.StatusForbidden, "unauthorized_event_origin", "origin is not authoritative for the event object")
		}
	}

	// Deduplicate by event ID. A processed event is acknowledged again without
	// repeating side effects; a previously interrupted event may be reprocessed.
	inboxID := identity.NewID()
	tag, err = s.db.Pool.Exec(ctx, `
		INSERT INTO inbox_events (
			id, event_id, kind, event_type, actor_uri, origin, object_uri,
			visibility, raw_body, actor_signature, status, received_at, repository_uri, expires_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'received', now(), $11, $12)
		ON CONFLICT (event_id) DO NOTHING`,
		inboxID, env.ID, env.Kind, env.Type, env.Actor, env.Origin, env.Object,
		env.Visibility, body, actorSignature, eventRepoValue, expiresAt,
	)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		var existingID, existingStatus string
		err := s.db.Pool.QueryRow(ctx,
			`SELECT id::text, status FROM inbox_events WHERE event_id = $1`, env.ID,
		).Scan(&existingID, &existingStatus)
		if err != nil {
			return 0, err
		}
		if existingStatus == "processed" || existingStatus == "rejected" {
			return http.StatusOK, nil
		}
		inboxID = existingID
	}

	var processErr error
	if env.Kind == "activity" {
		processErr = s.processActivity(ctx, &env, actor)
	} else {
		processErr = s.processEvent(ctx, &env)
		if processErr == nil && (env.Type == "actor.create" || env.Type == "actor.update" || env.Type == "actor.delete") {
			processErr = s.processActorEvent(ctx, &env)
		}
	}
	if processErr != nil {
		if ie, ok := asInboxError(processErr); ok {
			_, _ = s.db.Pool.Exec(ctx, `
				UPDATE inbox_events SET status = 'rejected', error = $2, processed_at = now()
				WHERE id = $1`, inboxID, ie.Message)
			return 0, ie
		}
		// Leave the row as received so a retry can reprocess it (idempotency
		// columns prevent duplicate side effects where they matter).
		_, _ = s.db.Pool.Exec(ctx, `UPDATE inbox_events SET error = $2 WHERE id = $1`, inboxID, processErr.Error())
		return 0, processErr
	}

	_, err = s.db.Pool.Exec(ctx, `
		UPDATE inbox_events SET status = 'processed', error = '', processed_at = now()
		WHERE id = $1`, inboxID)
	if err != nil {
		return 0, err
	}
	return http.StatusAccepted, nil
}

var errBodyTooLarge = errors.New("body too large")

func readLimitedBody(r *http.Request, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	if r.Body == nil {
		return nil, nil
	}
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errBodyTooLarge
	}
	return data, nil
}

func mapInboxError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := asInboxError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return inboxError(http.StatusNotFound, "not_found", "target object not found")
	case errors.Is(err, storage.ErrInvalidInput):
		return inboxError(http.StatusUnprocessableEntity, "validation_error", err.Error())
	case errors.Is(err, permission.ErrForbidden):
		return inboxError(http.StatusForbidden, "forbidden", "actor is not authorized for this activity")
	case errors.Is(err, storage.ErrConflict):
		return inboxError(http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, git.ErrMergeConflict):
		return inboxError(http.StatusConflict, "merge_conflict", err.Error())
	case errors.Is(err, git.ErrInvalidRef), errors.Is(err, git.ErrInvalidRevision), errors.Is(err, git.ErrInvalidPath):
		return inboxError(http.StatusUnprocessableEntity, "validation_error", err.Error())
	default:
		return err
	}
}

func (s *Service) localRepoByObject(ctx context.Context, objectURI string) (repo repoResult, err error) {
	origin, owner, name, err := parseRepoURI(objectURI)
	if err != nil || !isLocalOrigin(origin, s.localOrigin()) {
		return repoResult{}, inboxError(http.StatusUnprocessableEntity, "invalid_object", "object is not a local repository")
	}
	found, err := s.repos.GetByOwnerName(ctx, s.db.Pool, owner, name)
	if err != nil {
		return repoResult{}, mapInboxError(err)
	}
	return repoResult{repo: found}, nil
}

type repoResult struct {
	repo repository.Repository
}

func (s *Service) localIssueTarget(ctx context.Context, objectURI string) (repository.Repository, int, error) {
	origin, owner, name, number, err := parseIssueURI(objectURI)
	if err != nil || !isLocalOrigin(origin, s.localOrigin()) {
		return repository.Repository{}, 0, inboxError(http.StatusUnprocessableEntity, "invalid_object", "object is not a local issue")
	}
	found, err := s.repos.GetByOwnerName(ctx, s.db.Pool, owner, name)
	if err != nil {
		return repository.Repository{}, 0, mapInboxError(err)
	}
	return found, number, nil
}

func (s *Service) localPullTarget(ctx context.Context, objectURI string) (repository.Repository, int, error) {
	origin, owner, name, number, err := parsePullURI(objectURI)
	if err != nil || !isLocalOrigin(origin, s.localOrigin()) {
		return repository.Repository{}, 0, inboxError(http.StatusUnprocessableEntity, "invalid_object", "object is not a local pull request")
	}
	found, err := s.repos.GetByOwnerName(ctx, s.db.Pool, owner, name)
	if err != nil {
		return repository.Repository{}, 0, mapInboxError(err)
	}
	return found, number, nil
}

func decodePayload(env *Envelope, out any) error {
	if err := json.Unmarshal(env.Payload, out); err != nil {
		return inboxError(http.StatusUnprocessableEntity, "invalid_payload", "event payload does not match the activity")
	}
	return nil
}

// prSourceFetcher builds a fetcher for a remote PR source. Private sources use
// a short-lived bundle capability; public sources are fetched over Git Smart
// HTTP after resolving the source repository document.
func (s *Service) prSourceFetcher(ctx context.Context, target repository.Repository, sourceRepoURI, capability, capabilityRef string, confirmPublish bool) (pullrequest.SourceFetcher, error) {
	if strings.TrimSpace(sourceRepoURI) == "" {
		return nil, inboxError(http.StatusUnprocessableEntity, "invalid_source_repository", "source repository URI is required")
	}
	if capability != "" {
		if !strings.HasPrefix(capability, capabilityPrefix) || !strings.HasPrefix(capabilityRef, "refs/nexora/out/") {
			return nil, inboxError(http.StatusUnprocessableEntity, "invalid_capability", "source capability is malformed")
		}
		if target.Visibility == "public" && !confirmPublish {
			return nil, inboxError(http.StatusUnprocessableEntity, "confirmation_required", "publishing commits from a private source requires explicit confirmation")
		}
		sourceOrigin, err := originOf(sourceRepoURI)
		if err != nil {
			return nil, inboxError(http.StatusUnprocessableEntity, "invalid_source_repository", "source repository URI is invalid")
		}
		return func(fetchCtx context.Context, targetBare *git.Repo, sourceRef, destRef string) (string, error) {
			dir, err := os.MkdirTemp(s.cfg.DataDir, "pr-bundle-*")
			if err != nil {
				return "", err
			}
			defer os.RemoveAll(dir)
			bundlePath := filepath.Join(dir, "source.bundle")
			if err := s.downloadCapabilityBundleToFile(fetchCtx, sourceOrigin, capability, bundlePath); err != nil {
				return "", err
			}
			return targetBare.FetchBundleRef(fetchCtx, bundlePath, capabilityRef, destRef)
		}, nil
	}
	sourceDoc, err := s.resolveRemoteRepository(ctx, sourceRepoURI)
	if err != nil {
		s.logger.Warn("could not resolve remote source repository", "repository", sourceRepoURI, "error", err)
		return nil, inboxError(http.StatusUnprocessableEntity, "invalid_source_repository", "source repository could not be resolved as a public repository")
	}
	cloneURL := sourceDoc.CloneURL
	return func(fetchCtx context.Context, targetBare *git.Repo, sourceRef, destRef string) (string, error) {
		return targetBare.FetchRemoteRef(fetchCtx, cloneURL, "refs/heads/"+sourceRef, destRef)
	}, nil
}

func (s *Service) processActivity(ctx context.Context, env *Envelope, actor *identity.Actor) error {
	if actor == nil || actor.Kind != "remote" {
		return inboxError(http.StatusForbidden, "invalid_actor", "activity requires a remote actor")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	switch env.Type {
	case "repository.follow", "repository.unfollow":
		found, err := s.localRepoByObject(ctx, env.Object)
		if err != nil {
			return err
		}
		repo := found.repo
		if err := s.requireInteractiveAccess(ctx, repo, actor, permission.RoleRead); err != nil {
			return err
		}
		subscribed := env.Type == "repository.follow"
		if err := s.SetSubscription(ctx, repo, actor.URI, subscribed); err != nil {
			return err
		}
		_ = storage.Audit(ctx, s.db.Pool, storage.AuditEntry{
			ActorURI: actor.URI, Action: env.Type, TargetType: "repository", TargetID: repo.URI,
			Metadata: map[string]any{"origin": env.Origin},
		})
		return nil

	case "issue.create":
		found, err := s.localRepoByObject(ctx, env.Object)
		if err != nil {
			return err
		}
		repo := found.repo
		if err := s.requireInteractiveAccess(ctx, repo, actor, permission.RoleWrite); err != nil {
			return err
		}
		var payload struct {
			Title     string          `json:"title"`
			Body      string          `json:"body"`
			Labels    *[]string       `json:"labels"`
			Assignees *[]string       `json:"assignees"`
			Milestone json.RawMessage `json:"milestone"`
		}
		if err := decodePayload(env, &payload); err != nil {
			return err
		}
		created, err := s.issues.CreateFederated(ctx, repo, actor, payload.Title, payload.Body, env.ID, env.Origin)
		if err != nil {
			return mapInboxError(err)
		}
		extras := issue.ExtrasInput{}
		hasExtras := false
		if payload.Labels != nil {
			extras.Labels = payload.Labels
			hasExtras = true
		}
		if payload.Assignees != nil {
			extras.Assignees = payload.Assignees
			hasExtras = true
		}
		if len(payload.Milestone) > 0 && string(bytes.TrimSpace(payload.Milestone)) != "null" {
			var title string
			if err := json.Unmarshal(payload.Milestone, &title); err != nil {
				return inboxError(http.StatusUnprocessableEntity, "invalid_payload", "milestone must be a title string or null")
			}
			extras.MilestoneSet = true
			extras.Milestone = &title
			hasExtras = true
		}
		if hasExtras {
			updated, err := s.issues.SetExtras(ctx, repo, created.Number, actor, extras, env.Origin)
			if err != nil {
				return mapInboxError(err)
			}
			created = updated
		}
		if err := s.PublishIssueEvent(ctx, "issue.create", repo, created, actor.URI); err != nil {
			return err
		}
		return nil

	case "issue.comment":
		repo, number, err := s.localIssueTarget(ctx, env.Object)
		if err != nil {
			return err
		}
		if err := s.requireInteractiveAccess(ctx, repo, actor, permission.RoleRead); err != nil {
			return err
		}
		var payload struct {
			Body string `json:"body"`
		}
		if err := decodePayload(env, &payload); err != nil {
			return err
		}
		comment, err := s.issues.AddCommentFederated(ctx, repo, number, actor, payload.Body, env.ID, env.Origin)
		if err != nil {
			return mapInboxError(err)
		}
		entity, err := s.issues.Get(ctx, repo, number, actor)
		if err != nil {
			return mapInboxError(err)
		}
		if err := s.PublishIssueComment(ctx, repo, entity, comment); err != nil {
			return err
		}
		return nil

	case "issue.update", "issue.close", "issue.reopen":
		repo, number, err := s.localIssueTarget(ctx, env.Object)
		if err != nil {
			return err
		}
		if err := s.requireInteractiveAccess(ctx, repo, actor, permission.RoleWrite); err != nil {
			return err
		}
		current, err := s.issues.Get(ctx, repo, number, actor)
		if err != nil {
			return mapInboxError(err)
		}
		role, err := s.repos.RoleFor(ctx, s.db.Pool, repo, actor)
		if err != nil {
			return err
		}
		if current.AuthorActorURI != actor.URI && !role.CanWrite() {
			return inboxError(http.StatusForbidden, "forbidden", "only the issue author or a repository writer may change this issue remotely")
		}
		input := issue.UpdateInput{}
		var payload struct {
			Title     *string         `json:"title"`
			Body      *string         `json:"body"`
			Labels    *[]string       `json:"labels"`
			Assignees *[]string       `json:"assignees"`
			Milestone json.RawMessage `json:"milestone"`
		}
		if env.Type == "issue.update" {
			if err := decodePayload(env, &payload); err != nil {
				return err
			}
			input.Title = payload.Title
			input.Body = payload.Body
		} else {
			state := "closed"
			if env.Type == "issue.reopen" {
				state = "open"
			}
			input.State = &state
		}
		updated := current
		if input.Title != nil || input.Body != nil || input.State != nil {
			updated, err = s.issues.Update(ctx, repo, number, actor, input, env.Origin)
			if err != nil {
				return mapInboxError(err)
			}
		}
		extras := issue.ExtrasInput{}
		hasExtras := false
		if payload.Labels != nil {
			extras.Labels = payload.Labels
			hasExtras = true
		}
		if payload.Assignees != nil {
			extras.Assignees = payload.Assignees
			hasExtras = true
		}
		if len(payload.Milestone) > 0 {
			hasExtras = true
			extras.MilestoneSet = true
			if string(bytes.TrimSpace(payload.Milestone)) == "null" {
				clear := ""
				extras.Milestone = &clear
			} else {
				var title string
				if err := json.Unmarshal(payload.Milestone, &title); err != nil {
					return inboxError(http.StatusUnprocessableEntity, "invalid_payload", "milestone must be a title string or null")
				}
				extras.Milestone = &title
			}
		}
		if hasExtras {
			updated, err = s.issues.SetExtras(ctx, repo, number, actor, extras, env.Origin)
			if err != nil {
				return mapInboxError(err)
			}
		}
		if err := s.PublishIssueEvent(ctx, env.Type, repo, updated, actor.URI); err != nil {
			return err
		}
		return nil

	case "pull_request.create":
		found, err := s.localRepoByObject(ctx, env.Object)
		if err != nil {
			return err
		}
		repo := found.repo
		if err := s.requireInteractiveAccess(ctx, repo, actor, permission.RoleWrite); err != nil {
			return err
		}
		var payload struct {
			Title               string `json:"title"`
			Body                string `json:"body"`
			SourceRepository    string `json:"sourceRepository"`
			SourceRef           string `json:"sourceRef"`
			TargetRef           string `json:"targetRef"`
			HeadSHA             string `json:"headSha"`
			BaseSHA             string `json:"baseSha"`
			SourceCapability    string `json:"sourceCapability"`
			SourceCapabilityRef string `json:"sourceCapabilityRef"`
			ConfirmPublish      bool   `json:"confirmPublish"`
			Draft               bool   `json:"draft"`
		}
		if err := decodePayload(env, &payload); err != nil {
			return err
		}
		if strings.TrimSpace(payload.SourceRepository) == "" {
			return inboxError(http.StatusUnprocessableEntity, "invalid_payload", "sourceRepository is required")
		}
		fetch, err := s.prSourceFetcher(ctx, repo, payload.SourceRepository, payload.SourceCapability, payload.SourceCapabilityRef, payload.ConfirmPublish)
		if err != nil {
			return err
		}
		input := pullrequest.CreateInput{
			Title:            payload.Title,
			Body:             payload.Body,
			SourceRepository: payload.SourceRepository,
			SourceRef:        payload.SourceRef,
			TargetRef:        payload.TargetRef,
			HeadSHA:          payload.HeadSHA,
			Draft:            payload.Draft,
		}
		created, err := s.prs.CreateFederated(ctx, repo, actor, input, payload.SourceRepository, env.ID, env.Origin, fetch)
		if err != nil {
			return mapInboxError(err)
		}
		if err := s.PublishPullEvent(ctx, "pull_request.create", repo, created, actor.URI); err != nil {
			return err
		}
		return nil

	case "pull_request.review":
		repo, number, err := s.localPullTarget(ctx, env.Object)
		if err != nil {
			return err
		}
		if err := s.requireInteractiveAccess(ctx, repo, actor, permission.RoleRead); err != nil {
			return err
		}
		pr, err := s.prs.Get(ctx, repo, number, actor)
		if err != nil {
			return mapInboxError(err)
		}
		var payload struct {
			State string `json:"state"`
			Body  string `json:"body"`
		}
		if err := decodePayload(env, &payload); err != nil {
			return err
		}
		review, err := s.prs.CreateReviewFederated(ctx, repo, number, actor, payload.State, payload.Body, env.ID, env.Origin)
		if err != nil {
			return mapInboxError(err)
		}
		if err := s.PublishPullReview(ctx, repo, pr, review); err != nil {
			return err
		}
		return nil

	case "pull_request.close":
		repo, number, err := s.localPullTarget(ctx, env.Object)
		if err != nil {
			return err
		}
		if err := s.requireInteractiveAccess(ctx, repo, actor, permission.RoleRead); err != nil {
			return err
		}
		pr, err := s.prs.Get(ctx, repo, number, actor)
		if err != nil {
			return mapInboxError(err)
		}
		if pr.AuthorActorURI != actor.URI {
			return inboxError(http.StatusForbidden, "forbidden", "only the pull request author may close it remotely")
		}
		closed, err := s.prs.Close(ctx, repo, number, actor, env.Origin)
		if err != nil {
			return mapInboxError(err)
		}
		if err := s.PublishPullEvent(ctx, "pull_request.close", repo, closed, actor.URI); err != nil {
			return err
		}
		return nil

	case "issue.delete":
		repo, number, err := s.localIssueTarget(ctx, env.Object)
		if err != nil {
			return err
		}
		if err := s.requireInteractiveAccess(ctx, repo, actor, permission.RoleRead); err != nil {
			return err
		}
		current, err := s.issues.Get(ctx, repo, number, actor)
		if err != nil {
			return mapInboxError(err)
		}
		if current.AuthorActorURI != actor.URI {
			return inboxError(http.StatusForbidden, "forbidden", "only the issue author may delete it remotely")
		}
		deleted, err := s.issues.DeleteFederated(ctx, repo, number, actor, env.ID, env.Origin)
		if err != nil {
			return mapInboxError(err)
		}
		if err := s.PublishIssueEvent(ctx, "issue.delete", repo, deleted, actor.URI); err != nil {
			return err
		}
		return nil

	case "pull_request.update":
		repo, number, err := s.localPullTarget(ctx, env.Object)
		if err != nil {
			return err
		}
		if err := s.requireInteractiveAccess(ctx, repo, actor, permission.RoleRead); err != nil {
			return err
		}
		pr, err := s.prs.Get(ctx, repo, number, actor)
		if err != nil {
			return mapInboxError(err)
		}
		var payload struct {
			Title               *string `json:"title"`
			Body                *string `json:"body"`
			HeadSHA             string  `json:"headSha"`
			SourceRepository    string  `json:"sourceRepository"`
			SourceRef           string  `json:"sourceRef"`
			SourceCapability    string  `json:"sourceCapability"`
			SourceCapabilityRef string  `json:"sourceCapabilityRef"`
			ConfirmPublish      bool    `json:"confirmPublish"`
			Draft               *bool   `json:"draft"`
		}
		if err := decodePayload(env, &payload); err != nil {
			return err
		}
		var fetch pullrequest.SourceFetcher
		requestedHead := strings.TrimSpace(payload.HeadSHA)
		if requestedHead != "" && requestedHead != pr.HeadSHA {
			sourceRepoURI := strings.TrimSpace(payload.SourceRepository)
			if sourceRepoURI == "" {
				sourceRepoURI = pr.SourceRepositoryURI
			}
			fetch, err = s.prSourceFetcher(ctx, repo, sourceRepoURI, payload.SourceCapability, payload.SourceCapabilityRef, payload.ConfirmPublish)
			if err != nil {
				return err
			}
		}
		input := pullrequest.UpdateInput{Title: payload.Title, Body: payload.Body, Draft: payload.Draft}
		if requestedHead != "" {
			input.HeadSHA = &requestedHead
		}
		updated, err := s.prs.UpdateFederated(ctx, repo, number, actor, input, env.ID, env.Origin, fetch)
		if err != nil {
			return mapInboxError(err)
		}
		if err := s.PublishPullEvent(ctx, "pull_request.update", repo, updated, actor.URI); err != nil {
			return err
		}
		return nil

	case "pull_request.reopen":
		repo, number, err := s.localPullTarget(ctx, env.Object)
		if err != nil {
			return err
		}
		if err := s.requireInteractiveAccess(ctx, repo, actor, permission.RoleRead); err != nil {
			return err
		}
		pr, err := s.prs.Get(ctx, repo, number, actor)
		if err != nil {
			return mapInboxError(err)
		}
		if pr.AuthorActorURI != actor.URI {
			return inboxError(http.StatusForbidden, "forbidden", "only the pull request author may reopen it remotely")
		}
		reopened, err := s.prs.Reopen(ctx, repo, number, actor, env.Origin)
		if err != nil {
			return mapInboxError(err)
		}
		if err := s.PublishPullEvent(ctx, "pull_request.reopen", repo, reopened, actor.URI); err != nil {
			return err
		}
		return nil

	case "pull_request.comment":
		repo, number, err := s.localPullTarget(ctx, env.Object)
		if err != nil {
			return err
		}
		if err := s.requireInteractiveAccess(ctx, repo, actor, permission.RoleRead); err != nil {
			return err
		}
		var payload struct {
			Body string `json:"body"`
			Path string `json:"path"`
			Line *int   `json:"line"`
			Side string `json:"side"`
		}
		if err := decodePayload(env, &payload); err != nil {
			return err
		}
		comment, err := s.prs.CreateCommentFederated(ctx, repo, number, actor, payload.Body, payload.Path, payload.Line, payload.Side, env.ID, env.Origin)
		if err != nil {
			return mapInboxError(err)
		}
		pr, err := s.prs.Get(ctx, repo, number, actor)
		if err != nil {
			return mapInboxError(err)
		}
		if err := s.PublishPullComment(ctx, repo, pr, comment); err != nil {
			return err
		}
		return nil

	case "pull_request.merge":
		repo, number, err := s.localPullTarget(ctx, env.Object)
		if err != nil {
			return err
		}
		if err := s.requireInteractiveAccess(ctx, repo, actor, permission.RoleWrite); err != nil {
			return err
		}
		var payload struct {
			Method string `json:"method"`
		}
		if err := decodePayload(env, &payload); err != nil {
			return err
		}
		merged, err := s.prs.Merge(ctx, repo, number, actor, payload.Method, env.Origin)
		if err != nil {
			return mapInboxError(err)
		}
		if err := s.PublishPullEvent(ctx, "pull_request.merge", repo, merged, actor.URI); err != nil {
			return err
		}
		return nil
	default:
		return inboxError(http.StatusUnprocessableEntity, "unsupported_activity", fmt.Sprintf("activity %s is not supported", env.Type))
	}
}

// processActorEvent caches remote actor profile updates and deletions.
func (s *Service) processActorEvent(ctx context.Context, env *Envelope) error {
	if env.Type == "actor.delete" {
		_, err := s.db.Pool.Exec(ctx, `
			UPDATE actors SET deleted_at = now(), updated_at = now()
			WHERE uri = $1 AND kind = 'remote' AND deleted_at IS NULL`, env.Object)
		return err
	}
	var payload struct {
		Actor struct {
			DisplayName string `json:"displayName"`
			Bio         string `json:"bio"`
			AvatarURL   string `json:"avatarUrl"`
		} `json:"actor"`
	}
	if err := decodePayload(env, &payload); err != nil {
		return err
	}
	_, err := s.db.Pool.Exec(ctx, `
		UPDATE actors
		SET display_name = $2, bio = $3, avatar_url = $4, updated_at = now()
		WHERE uri = $1 AND kind = 'remote'`,
		env.Object, payload.Actor.DisplayName, payload.Actor.Bio, payload.Actor.AvatarURL)
	return err
}
