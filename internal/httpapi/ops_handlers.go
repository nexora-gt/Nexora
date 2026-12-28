package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

// ---- Instance allowlist ----

type instanceAllowlistEntry struct {
	Domain    string    `json:"domain"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"createdAt"`
}

func (s *Server) handleListInstanceAllowlist(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT domain, reason, created_at FROM instance_allowlist ORDER BY domain`)
	if err != nil {
		s.writeInternalError(w, "list instance allowlist", err)
		return
	}
	defer rows.Close()
	entries := []instanceAllowlistEntry{}
	for rows.Next() {
		var e instanceAllowlistEntry
		if err := rows.Scan(&e.Domain, &e.Reason, &e.CreatedAt); err != nil {
			s.writeInternalError(w, "scan instance allowlist", err)
			return
		}
		entries = append(entries, e)
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleCreateInstanceAllowlist(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	var input struct {
		Domain string `json:"domain"`
		Reason string `json:"reason"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	domain := strings.ToLower(strings.TrimSpace(input.Domain))
	domain = strings.TrimPrefix(strings.TrimPrefix(domain, "https://"), "http://")
	domain = strings.TrimSuffix(domain, "/")
	if domain == "" || strings.ContainsAny(domain, "/ \t\r\n") {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "domain must be a hostname")
		return
	}
	_, err := s.db.Pool.Exec(r.Context(), `
		INSERT INTO instance_allowlist (domain, reason, created_by_actor_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (domain) DO UPDATE SET reason = EXCLUDED.reason`,
		domain, strings.TrimSpace(input.Reason), state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "create instance allowlist entry", err)
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "instance.allowlist.create", TargetType: "instance", TargetID: domain,
		Metadata: map[string]any{"reason": strings.TrimSpace(input.Reason)}, IPAddress: clientIP(r),
	})
	writeJSON(w, http.StatusCreated, map[string]any{"domain": domain, "reason": strings.TrimSpace(input.Reason)})
}

func (s *Server) handleDeleteInstanceAllowlist(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	domain := strings.ToLower(strings.TrimSpace(r.PathValue("domain")))
	tag, err := s.db.Pool.Exec(r.Context(), `DELETE FROM instance_allowlist WHERE domain = $1`, domain)
	if err != nil {
		s.writeInternalError(w, "delete instance allowlist entry", err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "not_found", "allowlist entry not found")
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "instance.allowlist.delete", TargetType: "instance", TargetID: domain,
		IPAddress: clientIP(r),
	})
	w.WriteHeader(http.StatusNoContent)
}

// ---- Notification preferences ----

var notificationCategories = []string{"issues", "pull_requests", "reviews", "mentions", "email"}

func (s *Server) handleGetNotificationPreferences(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	prefs := map[string]bool{}
	for _, category := range notificationCategories {
		prefs[category] = true
	}
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT category, enabled FROM notification_preferences WHERE actor_id = $1`, state.Actor.ID)
	if err != nil {
		s.writeInternalError(w, "load notification preferences", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var category string
		var enabled bool
		if err := rows.Scan(&category, &enabled); err != nil {
			s.writeInternalError(w, "scan notification preference", err)
			return
		}
		prefs[category] = enabled
	}
	writeJSON(w, http.StatusOK, map[string]any{"preferences": prefs})
}

func (s *Server) handleSetNotificationPreferences(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		Preferences map[string]bool `json:"preferences"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	allowed := map[string]bool{}
	for _, category := range notificationCategories {
		allowed[category] = true
	}
	for category, enabled := range input.Preferences {
		if !allowed[category] {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", "unknown notification category: "+category)
			return
		}
		if _, err := s.db.Pool.Exec(r.Context(), `
			INSERT INTO notification_preferences (actor_id, category, enabled, updated_at)
			VALUES ($1, $2, $3, now())
			ON CONFLICT (actor_id, category) DO UPDATE SET enabled = EXCLUDED.enabled, updated_at = now()`,
			state.Actor.ID, category, enabled); err != nil {
			s.writeInternalError(w, "save notification preference", err)
			return
		}
	}
	metadata := map[string]any{}
	for category, enabled := range input.Preferences {
		metadata[category] = enabled
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "notification.preferences.update", TargetType: "actor", TargetID: state.Actor.ID,
		Metadata: metadata, IPAddress: clientIP(r),
	})
	s.handleGetNotificationPreferences(w, r)
}

// ---- LFS locks management API (session/PAT friendly) ----

func (s *Server) handleListLFSLocksAPI(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT id::text, repository_id::text, path, owner_actor_uri, owner_name, locked_at
		FROM lfs_locks WHERE repository_id = $1 ORDER BY locked_at, id`, repo.ID)
	if err != nil {
		s.writeInternalError(w, "list lfs locks", err)
		return
	}
	defer rows.Close()
	locks := []lfsLockDTO{}
	for rows.Next() {
		lock, err := scanLFSLock(rows)
		if err != nil {
			s.writeInternalError(w, "scan lfs lock", err)
			return
		}
		locks = append(locks, lock.dto())
	}
	writeJSON(w, http.StatusOK, map[string]any{"locks": locks})
}

func (s *Server) handleCreateLFSLockAPI(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	var input struct {
		Path string `json:"path"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	lockPath, err := normalizeLFSLockPath(input.Path)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
		return
	}
	now := time.Now().UTC()
	lock := lfsLock{
		ID:            identity.NewID(),
		RepositoryID:  repo.ID,
		Path:          lockPath,
		OwnerActorURI: state.Actor.URI,
		OwnerName:     state.Actor.Username,
		LockedAt:      now,
	}
	_, err = s.db.Pool.Exec(r.Context(), `
		INSERT INTO lfs_locks (id, repository_id, path, owner_actor_uri, owner_name, locked_at)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		lock.ID, lock.RepositoryID, lock.Path, lock.OwnerActorURI, lock.OwnerName, lock.LockedAt)
	if err != nil {
		writeError(w, http.StatusConflict, "conflict", "lock already exists for this path")
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "lfs.lock.create", TargetType: "repository", TargetID: repo.ID,
		Metadata: map[string]any{"path": lock.Path}, IPAddress: clientIP(r),
	})
	writeJSON(w, http.StatusCreated, lock.dto())
}

func (s *Server) handleUnlockLFSLockAPI(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	id := r.PathValue("id")
	var owner string
	err := s.db.Pool.QueryRow(r.Context(), `
		SELECT owner_actor_uri FROM lfs_locks WHERE id::text = $1 AND repository_id = $2`, id, repo.ID).Scan(&owner)
	if errors.Is(err, storage.ErrNotFound) || err != nil {
		writeError(w, http.StatusNotFound, "not_found", "lock not found")
		return
	}
	role, _ := s.repos.RoleFor(r.Context(), s.db.Pool, repo, state.Actor)
	if owner != state.Actor.URI && !role.CanAdmin(true) {
		writeError(w, http.StatusForbidden, "forbidden", "only the lock owner or a repository admin may unlock")
		return
	}
	if _, err := s.db.Pool.Exec(r.Context(), `DELETE FROM lfs_locks WHERE id::text = $1 AND repository_id = $2`, id, repo.ID); err != nil {
		s.writeInternalError(w, "unlock lfs lock", err)
		return
	}
	_ = storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "lfs.lock.unlock", TargetType: "repository", TargetID: repo.ID,
		Metadata: map[string]any{"lockId": id}, IPAddress: clientIP(r),
	})
	w.WriteHeader(http.StatusNoContent)
}

// ---- Metrics (Prometheus text format) ----

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	var users, repos, issues, openPRs, pendingDeliveries, deadDeliveries, processedInbox int
	err := s.db.Pool.QueryRow(r.Context(), `
		SELECT
			(SELECT count(*) FROM actors WHERE kind = 'local' AND deleted_at IS NULL),
			(SELECT count(*) FROM repositories WHERE deleted_at IS NULL),
			(SELECT count(*) FROM issues WHERE deleted_at IS NULL),
			(SELECT count(*) FROM pull_requests WHERE state = 'open'),
			(SELECT count(*) FROM deliveries WHERE status = 'pending'),
			(SELECT count(*) FROM deliveries WHERE status = 'dead'),
			(SELECT count(*) FROM inbox_events WHERE status = 'processed')`,
	).Scan(&users, &repos, &issues, &openPRs, &pendingDeliveries, &deadDeliveries, &processedInbox)
	if err != nil {
		s.writeInternalError(w, "metrics", err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	lines := []string{
		"# HELP nexora_users Local users",
		"# TYPE nexora_users gauge",
		"nexora_users " + itoa(users),
		"# HELP nexora_repositories Repositories",
		"# TYPE nexora_repositories gauge",
		"nexora_repositories " + itoa(repos),
		"# HELP nexora_issues Issues",
		"# TYPE nexora_issues gauge",
		"nexora_issues " + itoa(issues),
		"# HELP nexora_open_pull_requests Open pull requests",
		"# TYPE nexora_open_pull_requests gauge",
		"nexora_open_pull_requests " + itoa(openPRs),
		"# HELP nexora_federation_pending_deliveries Pending federation deliveries",
		"# TYPE nexora_federation_pending_deliveries gauge",
		"nexora_federation_pending_deliveries " + itoa(pendingDeliveries),
		"# HELP nexora_federation_dead_deliveries Dead federation deliveries",
		"# TYPE nexora_federation_dead_deliveries gauge",
		"nexora_federation_dead_deliveries " + itoa(deadDeliveries),
		"# HELP nexora_federation_processed_inbox Processed inbox events",
		"# TYPE nexora_federation_processed_inbox gauge",
		"nexora_federation_processed_inbox " + itoa(processedInbox),
	}
	var mergedPRs, closedPRs, comments, releases, webhooks, lfsLocks, wikiPages, snippets, activeSessions, activeTokens int
	_ = s.db.Pool.QueryRow(r.Context(), `
		SELECT
			(SELECT count(*) FROM pull_requests WHERE state = 'merged'),
			(SELECT count(*) FROM pull_requests WHERE state = 'closed'),
			(SELECT count(*) FROM issue_comments WHERE deleted_at IS NULL),
			(SELECT count(*) FROM releases),
			(SELECT count(*) FROM webhooks WHERE active),
			(SELECT count(*) FROM lfs_locks),
			(SELECT count(*) FROM wiki_pages),
			(SELECT count(*) FROM snippets),
			(SELECT count(*) FROM sessions WHERE expires_at > now()),
			(SELECT count(*) FROM api_tokens WHERE revoked_at IS NULL)`).Scan(
		&mergedPRs, &closedPRs, &comments, &releases, &webhooks, &lfsLocks, &wikiPages, &snippets, &activeSessions, &activeTokens)
	lines = append(lines,
		"# HELP nexora_merged_pull_requests Merged pull requests", "# TYPE nexora_merged_pull_requests gauge", "nexora_merged_pull_requests "+itoa(mergedPRs),
		"# HELP nexora_closed_pull_requests Closed pull requests", "# TYPE nexora_closed_pull_requests gauge", "nexora_closed_pull_requests "+itoa(closedPRs),
		"# HELP nexora_issue_comments Issue comments", "# TYPE nexora_issue_comments gauge", "nexora_issue_comments "+itoa(comments),
		"# HELP nexora_releases Releases", "# TYPE nexora_releases gauge", "nexora_releases "+itoa(releases),
		"# HELP nexora_webhooks Active webhooks", "# TYPE nexora_webhooks gauge", "nexora_webhooks "+itoa(webhooks),
		"# HELP nexora_lfs_locks LFS locks", "# TYPE nexora_lfs_locks gauge", "nexora_lfs_locks "+itoa(lfsLocks),
		"# HELP nexora_wiki_pages Wiki pages", "# TYPE nexora_wiki_pages gauge", "nexora_wiki_pages "+itoa(wikiPages),
		"# HELP nexora_snippets Snippets", "# TYPE nexora_snippets gauge", "nexora_snippets "+itoa(snippets),
		"# HELP nexora_active_sessions Active sessions", "# TYPE nexora_active_sessions gauge", "nexora_active_sessions "+itoa(activeSessions),
		"# HELP nexora_active_api_tokens Active API tokens", "# TYPE nexora_active_api_tokens gauge", "nexora_active_api_tokens "+itoa(activeTokens),
	)
	for _, line := range lines {
		_, _ = w.Write([]byte(line + "\n"))
	}
}

// ---- OpenAPI ----

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	doc := map[string]any{
		"openapi": "3.0.3",
		"info": map[string]any{
			"title":       "Nexora API",
			"version":     Version,
			"description": "Nexora REST API. Authentication: session cookie + X-CSRF-Token, or Bearer Personal Access Token with the api scope.",
		},
		"servers": []map[string]any{{"url": s.cfg.ExternalOrigin()}},
		"paths": map[string]any{
			"/api/v1/instance":     map[string]any{"get": map[string]any{"summary": "Instance metadata"}},
			"/api/v1/auth/me":      map[string]any{"get": map[string]any{"summary": "Current actor"}},
			"/api/v1/repositories": map[string]any{"post": map[string]any{"summary": "Create repository"}},
			"/api/v1/repos/{owner}/{repo}": map[string]any{
				"get":    map[string]any{"summary": "Get repository"},
				"patch":  map[string]any{"summary": "Update repository (including rename/transfer)"},
				"delete": map[string]any{"summary": "Delete repository"},
			},
			"/api/v1/repos/{owner}/{repo}/issues": map[string]any{
				"get":  map[string]any{"summary": "List issues (filters: state, label, assignee, author, milestone, q)"},
				"post": map[string]any{"summary": "Create issue"},
			},
			"/api/v1/repos/{owner}/{repo}/issues/{number}": map[string]any{
				"get":    map[string]any{"summary": "Get issue"},
				"patch":  map[string]any{"summary": "Update issue"},
				"delete": map[string]any{"summary": "Delete issue"},
			},
			"/api/v1/repos/{owner}/{repo}/issues/{number}/comments": map[string]any{
				"post": map[string]any{"summary": "Add issue comment"},
			},
			"/api/v1/repos/{owner}/{repo}/issues/{number}/comments/{id}": map[string]any{
				"patch":  map[string]any{"summary": "Edit issue comment"},
				"delete": map[string]any{"summary": "Delete issue comment"},
			},
			"/api/v1/repos/{owner}/{repo}/pulls": map[string]any{
				"get":  map[string]any{"summary": "List pull requests (filters: state, label, assignee, author, milestone, q)"},
				"post": map[string]any{"summary": "Create pull request"},
			},
			"/api/v1/repos/{owner}/{repo}/pulls/{number}": map[string]any{
				"get":   map[string]any{"summary": "Get pull request"},
				"patch": map[string]any{"summary": "Update pull request title/body/draft"},
			},
			"/api/v1/repos/{owner}/{repo}/pulls/{number}/reopen":   map[string]any{"post": map[string]any{"summary": "Reopen pull request"}},
			"/api/v1/repos/{owner}/{repo}/pulls/{number}/merge":    map[string]any{"post": map[string]any{"summary": "Merge pull request"}},
			"/api/v1/repos/{owner}/{repo}/pulls/{number}/metadata": map[string]any{"patch": map[string]any{"summary": "Set PR labels/assignees/milestone"}},
			"/api/v1/repos/{owner}/{repo}/commits/{sha}/statuses":  map[string]any{"post": map[string]any{"summary": "Set commit status"}},
			"/api/v1/repos/{owner}/{repo}/compare":                 map[string]any{"get": map[string]any{"summary": "Compare two revisions"}},
			"/api/v1/repos/{owner}/{repo}/archive":                 map[string]any{"get": map[string]any{"summary": "Download zip or tar.gz archive"}},
			"/api/v1/repos/{owner}/{repo}/lfs-locks": map[string]any{
				"get":  map[string]any{"summary": "List LFS locks"},
				"post": map[string]any{"summary": "Create LFS lock"},
			},
			"/api/v1/orgs/{slug}": map[string]any{
				"get":    map[string]any{"summary": "Get organization"},
				"patch":  map[string]any{"summary": "Update organization"},
				"delete": map[string]any{"summary": "Delete organization"},
			},
			"/api/v1/notifications/preferences": map[string]any{
				"get": map[string]any{"summary": "Get notification preferences"},
				"put": map[string]any{"summary": "Set notification preferences"},
			},
			"/api/v1/admin/instance-allowlist": map[string]any{
				"get":  map[string]any{"summary": "List instance allowlist"},
				"post": map[string]any{"summary": "Add instance allowlist entry"},
			},
			"/api/v1/repos/{owner}/{repo}/wiki": map[string]any{
				"get": map[string]any{"summary": "List wiki pages"},
			},
			"/api/v1/repos/{owner}/{repo}/wiki/{slug}": map[string]any{
				"get":    map[string]any{"summary": "Get wiki page"},
				"put":    map[string]any{"summary": "Create or update wiki page"},
				"delete": map[string]any{"summary": "Delete wiki page"},
			},
			"/api/v1/repos/{owner}/{repo}/wiki/{slug}/revisions": map[string]any{
				"get": map[string]any{"summary": "List wiki revisions"},
			},
			"/api/v1/repos/{owner}/{repo}/wiki-search": map[string]any{"get": map[string]any{"summary": "Search wiki pages"}},
			"/api/v1/snippets": map[string]any{
				"get":  map[string]any{"summary": "List snippets"},
				"post": map[string]any{"summary": "Create snippet"},
			},
			"/api/v1/snippets/{id}": map[string]any{
				"get":    map[string]any{"summary": "Get snippet"},
				"patch":  map[string]any{"summary": "Update snippet"},
				"delete": map[string]any{"summary": "Delete snippet"},
			},
			"/api/v1/snippets/{id}/comments": map[string]any{
				"get":  map[string]any{"summary": "List snippet comments"},
				"post": map[string]any{"summary": "Add snippet comment"},
			},
			"/api/v1/snippets/{id}/revisions": map[string]any{"get": map[string]any{"summary": "List snippet revisions"}},
			"/api/v1/snippets/{id}/fork":      map[string]any{"post": map[string]any{"summary": "Fork snippet"}},
			"/api/v1/admin/settings": map[string]any{
				"get":   map[string]any{"summary": "Get instance settings"},
				"patch": map[string]any{"summary": "Update instance settings"},
			},
			"/metrics": map[string]any{"get": map[string]any{"summary": "Prometheus metrics"}},
		},
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}
