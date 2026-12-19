package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"nexora.dev/nexora/internal/federation"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

func (s *Server) handleFederationInbox(w http.ResponseWriter, r *http.Request) {
	status, err := s.fed.HandleInbox(r.Context(), r)
	if err != nil {
		if ie, ok := federation.AsInboxError(err); ok {
			writeError(w, ie.Status, ie.Code, ie.Message)
			return
		}
		s.writeInternalError(w, "process federation inbox", err)
		return
	}
	w.Header().Set("Content-Type", federation.MediaType)
	w.WriteHeader(status)
}

func (s *Server) handleCreateActivity(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		Type    string         `json:"type"`
		Object  string         `json:"object"`
		Payload map[string]any `json:"payload"`
	}
	if err := decodeJSON(w, r, &input, 256<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	if input.Payload == nil {
		input.Payload = map[string]any{}
	}
	env, err := s.fed.CreateActivity(r.Context(), state.Actor, input.Type, input.Object, input.Payload)
	if err != nil {
		s.mapError(w, "create federation activity", err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"id":      env.ID,
		"eventId": env.ID,
		"type":    env.Type,
		"kind":    env.Kind,
		"actor":   env.Actor,
		"object":  env.Object,
		"to":      env.To,
	})
}

type inboxEventResponse struct {
	ID          string          `json:"id"`
	EventID     string          `json:"eventId"`
	Kind        string          `json:"kind"`
	Type        string          `json:"type"`
	Actor       string          `json:"actor"`
	Origin      string          `json:"origin"`
	Object      string          `json:"object"`
	Visibility  string          `json:"visibility"`
	Event       json.RawMessage `json:"event"`
	ReceivedAt  time.Time       `json:"receivedAt"`
	ProcessedAt *time.Time      `json:"processedAt,omitempty"`
}

func (s *Server) handleListFederationEvents(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	grantedRepos := map[string]struct{}{}
	grantRows, err := s.db.Pool.Query(r.Context(), `
		SELECT repository_uri FROM remote_repository_grants
		WHERE actor_uri = $1 AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > now())`, state.Actor.URI)
	if err != nil {
		s.writeInternalError(w, "load grants for federation events", err)
		return
	}
	for grantRows.Next() {
		var uri string
		if err := grantRows.Scan(&uri); err != nil {
			grantRows.Close()
			s.writeInternalError(w, "scan grants for federation events", err)
			return
		}
		grantedRepos[uri] = struct{}{}
	}
	if err := grantRows.Err(); err != nil {
		grantRows.Close()
		s.writeInternalError(w, "load grants for federation events", err)
		return
	}
	grantRows.Close()

	limit := parsePositiveInt(r.URL.Query().Get("limit"), 50, 200)
	query := `
		SELECT id::text, event_id, kind, event_type, actor_uri, origin, object_uri,
		       visibility, raw_body, received_at, processed_at, COALESCE(repository_uri, '')
		FROM inbox_events
		WHERE status = 'processed'
		  AND (expires_at IS NULL OR expires_at > now())`
	args := []any{}
	if v := strings.TrimSpace(r.URL.Query().Get("object_uri")); v != "" {
		args = append(args, v)
		query += ` AND object_uri = $` + itoa(len(args))
	}
	if v := strings.TrimSpace(r.URL.Query().Get("type")); v != "" {
		args = append(args, v)
		query += ` AND event_type = $` + itoa(len(args))
	}
	if v := strings.TrimSpace(r.URL.Query().Get("origin")); v != "" {
		args = append(args, v)
		query += ` AND origin = $` + itoa(len(args))
	}
	args = append(args, limit)
	query += ` ORDER BY received_at DESC LIMIT $` + itoa(len(args))
	rows, err := s.db.Pool.Query(r.Context(), query, args...)
	if err != nil {
		s.writeInternalError(w, "list federation events", err)
		return
	}
	defer rows.Close()
	events := []inboxEventResponse{}
	for rows.Next() {
		var e inboxEventResponse
		var raw []byte
		var repoURI string
		if err := rows.Scan(&e.ID, &e.EventID, &e.Kind, &e.Type, &e.Actor, &e.Origin, &e.Object,
			&e.Visibility, &raw, &e.ReceivedAt, &e.ProcessedAt, &repoURI); err != nil {
			s.writeInternalError(w, "scan federation event", err)
			return
		}
		if e.Visibility == "private" {
			if _, allowed := grantedRepos[repoURI]; !allowed {
				continue
			}
		}
		if json.Valid(raw) {
			e.Event = json.RawMessage(raw)
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		s.writeInternalError(w, "list federation events", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

type instanceBlock struct {
	ID        string     `json:"id"`
	Domain    string     `json:"domain"`
	Reason    string     `json:"reason"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

func (s *Server) handleListInstanceBlocks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT id::text, domain, reason, created_at, expires_at
		FROM instance_blocks ORDER BY created_at DESC`)
	if err != nil {
		s.writeInternalError(w, "list instance blocks", err)
		return
	}
	defer rows.Close()
	blocks := []instanceBlock{}
	for rows.Next() {
		var b instanceBlock
		if err := rows.Scan(&b.ID, &b.Domain, &b.Reason, &b.CreatedAt, &b.ExpiresAt); err != nil {
			s.writeInternalError(w, "scan instance block", err)
			return
		}
		blocks = append(blocks, b)
	}
	writeJSON(w, http.StatusOK, map[string]any{"blocks": blocks})
}

func (s *Server) handleCreateInstanceBlock(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var input struct {
		Origin string `json:"origin"`
		Reason string `json:"reason"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	input.Origin = strings.TrimRight(strings.TrimSpace(input.Origin), "/")
	u, err := url.Parse(input.Origin)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "origin must be an http(s) origin")
		return
	}
	if u.Host == s.cfg.Domain() {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "cannot block the local instance")
		return
	}
	if len(input.Reason) > 500 {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "reason must be at most 500 characters")
		return
	}
	origin := u.Scheme + "://" + u.Host
	block := instanceBlock{
		ID:        identity.NewID(),
		Domain:    u.Host,
		Reason:    strings.TrimSpace(input.Reason),
		CreatedAt: time.Now().UTC(),
	}
	_, err = s.db.Pool.Exec(r.Context(), `
		INSERT INTO instance_blocks (id, domain, reason, blocked_by_actor_id, created_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (domain) DO UPDATE SET
			reason = EXCLUDED.reason,
			blocked_by_actor_id = EXCLUDED.blocked_by_actor_id,
			created_at = now(),
			expires_at = NULL`,
		block.ID, block.Domain, block.Reason, state.Actor.ID,
	)
	if err != nil {
		s.writeInternalError(w, "create instance block", err)
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "instance.block", TargetType: "instance", TargetID: origin,
		Metadata: map[string]any{"reason": block.Reason}, IPAddress: clientIP(r),
	})
	writeJSON(w, http.StatusCreated, block)
}

func (s *Server) handleResolveRemote(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r); !ok {
		return
	}
	uri := strings.TrimSpace(r.URL.Query().Get("uri"))
	if uri == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "uri query parameter is required")
		return
	}
	doc, err := s.fed.ResolvePublicDocument(r.Context(), uri)
	if err != nil {
		if errors.Is(err, storage.ErrInvalidInput) {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
			return
		}
		s.logger.Warn("resolve remote document failed", "uri", uri, "error", err)
		writeError(w, http.StatusBadGateway, "upstream_error", "could not fetch the remote document")
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

func (s *Server) handleBundleDownload(w http.ResponseWriter, r *http.Request) {
	file, size, cleanup, err := s.fed.OpenBundle(r.Context(), r)
	if err != nil {
		if ie, ok := federation.AsInboxError(err); ok {
			writeError(w, ie.Status, ie.Code, ie.Message)
			return
		}
		s.writeInternalError(w, "download capability bundle", err)
		return
	}
	defer cleanup()
	defer file.Close()
	w.Header().Set("Content-Type", "application/x-git-bundle")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, file); err != nil {
		s.logger.Error("stream capability bundle failed", "error", err)
	}
}

func (s *Server) handleListGrants(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoAdmin(w, r, repo); !ok {
		return
	}
	grants, err := s.fed.ListRepositoryGrants(r.Context(), repo)
	if err != nil {
		s.writeInternalError(w, "list repository grants", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": grants})
}

func (s *Server) handleCreateGrant(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	var input struct {
		Actor     string  `json:"actor"`
		Role      string  `json:"role"`
		ExpiresAt *string `json:"expiresAt"`
	}
	if err := decodeJSON(w, r, &input, 16<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	var expiresAt *time.Time
	if input.ExpiresAt != nil && strings.TrimSpace(*input.ExpiresAt) != "" {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(*input.ExpiresAt))
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", "expiresAt must be RFC3339")
			return
		}
		expiresAt = &parsed
	}
	if err := s.fed.GrantRepositoryAccess(r.Context(), state.Actor, repo, input.Actor, input.Role, expiresAt, clientIP(r)); err != nil {
		s.mapError(w, "create repository grant", err)
		return
	}
	resp := map[string]any{"actor": input.Actor, "role": input.Role}
	if expiresAt != nil {
		resp["expiresAt"] = expiresAt.UTC()
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleRevokeGrant(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	actorURI := strings.TrimSpace(r.URL.Query().Get("actor"))
	reason := strings.TrimSpace(r.URL.Query().Get("reason"))
	if actorURI == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "actor query parameter is required")
		return
	}
	if err := s.fed.RevokeRepositoryAccess(r.Context(), state.Actor, repo, actorURI, reason, clientIP(r)); err != nil {
		s.mapError(w, "revoke repository grant", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleFederationCleanup(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	purged, err := s.fed.PurgeExpiredPrivateCache(r.Context())
	if err != nil {
		s.writeInternalError(w, "purge private federation cache", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"purgedEvents": purged})
}

func (s *Server) handleRotateInstanceKey(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	key, err := s.fed.RotateInstanceKey(r.Context())
	if err != nil {
		s.writeInternalError(w, "rotate instance key", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"keyId":     key.KeyID,
		"algorithm": key.Algorithm,
		"publicKey": identity.EncodePublicKey(key.PublicKey),
		"createdAt": key.CreatedAt,
	})
}

func (s *Server) handleRotateActorKey(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	key, err := s.fed.RotateActorKey(r.Context(), state.Actor)
	if err != nil {
		s.writeInternalError(w, "rotate actor key", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"keyId":     key.KeyID,
		"algorithm": key.Algorithm,
		"publicKey": identity.EncodePublicKey(key.PublicKey),
		"createdAt": key.CreatedAt,
	})
}

func (s *Server) handleDeleteInstanceBlock(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	domain := strings.TrimSpace(r.PathValue("domain"))
	if domain == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "domain is required")
		return
	}
	if _, err := s.db.Pool.Exec(r.Context(), `DELETE FROM instance_blocks WHERE domain = $1`, domain); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "instance block not found")
			return
		}
		s.writeInternalError(w, "delete instance block", err)
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "instance.unblock", TargetType: "instance", TargetID: domain, IPAddress: clientIP(r),
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleGetSubscription(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	if state.Actor == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	watching, count, err := s.fed.SubscriptionStatus(r.Context(), repo, state.Actor.URI)
	if err != nil {
		s.writeInternalError(w, "get subscription", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"watching": watching, "watchers": count})
}

func (s *Server) handleWatchRepository(w http.ResponseWriter, r *http.Request) {
	s.setSubscription(w, r, true)
}

func (s *Server) handleUnwatchRepository(w http.ResponseWriter, r *http.Request) {
	s.setSubscription(w, r, false)
}

func (s *Server) setSubscription(w http.ResponseWriter, r *http.Request, subscribed bool) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	if state.Actor == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	if !s.requireCSRFIfSession(w, r, state) {
		return
	}
	if err := s.fed.SetSubscription(r.Context(), repo, state.Actor.URI, subscribed); err != nil {
		s.writeInternalError(w, "update subscription", err)
		return
	}
	action := "repository.unsubscribe"
	if subscribed {
		action = "repository.subscribe"
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: action, TargetType: "repository", TargetID: repo.URI, IPAddress: clientIP(r),
	})
	watching, count, err := s.fed.SubscriptionStatus(r.Context(), repo, state.Actor.URI)
	if err != nil {
		s.writeInternalError(w, "get subscription", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"watching": watching, "watchers": count})
}
