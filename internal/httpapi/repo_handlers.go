package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"nexora.dev/nexora/internal/git"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
	"nexora.dev/nexora/internal/webhook"
)

const (
	maxBlobDisplayBytes = 2 << 20
	maxRawBytes         = 10 << 20
)

func (s *Server) handleCreateRepo(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input repository.CreateInput
	if err := decodeJSON(w, r, &input, 32<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	owner := *state.Actor
	if strings.TrimSpace(input.Owner) != "" {
		org, err := s.actors.GetOrganizationBySlug(r.Context(), s.db.Pool, s.cfg.Domain(), input.Owner)
		if err != nil {
			s.mapError(w, "resolve repository organization", err)
			return
		}
		role, err := s.actors.GetOrganizationRole(r.Context(), s.db.Pool, org.ID, state.Actor.ID)
		if err != nil {
			s.writeInternalError(w, "resolve organization role", err)
			return
		}
		if role != "owner" && role != "admin" {
			writeError(w, http.StatusForbidden, "forbidden", "organization owner or admin permission required")
			return
		}
		owner = org
	}
	repo, err := s.repos.Create(r.Context(), owner, input, clientIP(r))
	if err != nil {
		s.mapError(w, "create repository", err)
		return
	}
	repo.ViewerRole = "owner"
	if owner.ID != state.Actor.ID {
		repo.ViewerRole = "admin"
	}
	if err := s.fed.PublishRepositoryEvent(r.Context(), "repository.create", repo, state.Actor.URI, nil); err != nil {
		s.logger.Error("publish repository.create event failed", "repository", repo.URI, "error", err)
	}
	writeJSON(w, http.StatusCreated, repo)
}

func (s *Server) handleGetRepo(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, role, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	repo.ViewerRole = string(role)
	starred, count, err := s.repos.StarStatus(r.Context(), repo, state.Actor)
	if err != nil {
		s.writeInternalError(w, "get repository star status", err)
		return
	}
	repo.ViewerStarred = starred
	repo.Stars = count
	writeJSON(w, http.StatusOK, repo)
}

func (s *Server) handleUpdateRepo(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, role, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	var input repository.UpdateInput
	if err := decodeJSON(w, r, &input, 32<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	updated, err := s.repos.Update(r.Context(), *state.Actor, repo, input, clientIP(r))
	if err != nil {
		s.mapError(w, "update repository", err)
		return
	}
	if err := s.fed.PublishRepositoryEvent(r.Context(), "repository.update", updated, state.Actor.URI, nil); err != nil {
		s.logger.Error("publish repository.update event failed", "repository", updated.URI, "error", err)
	}
	updated.ViewerRole = string(role)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	if err := s.repos.Delete(r.Context(), *state.Actor, repo, clientIP(r)); err != nil {
		s.mapError(w, "delete repository", err)
		return
	}
	if err := s.fed.PublishRepositoryEvent(r.Context(), "repository.delete", repo, state.Actor.URI, map[string]any{
		"deletedAt": time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		s.logger.Error("publish repository.delete event failed", "repository", repo.URI, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListMembers(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoAdmin(w, r, repo); !ok {
		return
	}
	members, err := s.repos.ListMembers(r.Context(), repo)
	if err != nil {
		s.writeInternalError(w, "list members", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": members})
}

func (s *Server) handleAddMember(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	var input struct {
		Username string `json:"username"`
		Role     string `json:"role"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	if err := s.repos.AddMember(r.Context(), *state.Actor, repo, input.Username, input.Role, clientIP(r)); err != nil {
		s.mapError(w, "add member", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRemoveMember(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoAdmin(w, r, repo)
	if !ok {
		return
	}
	if err := s.repos.RemoveMember(r.Context(), *state.Actor, repo, r.PathValue("username"), clientIP(r)); err != nil {
		s.mapError(w, "remove member", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- Git Smart HTTP ----

type trackingWriter struct {
	http.ResponseWriter
	wrote bool
}

func (t *trackingWriter) WriteHeader(status int) {
	t.wrote = true
	t.ResponseWriter.WriteHeader(status)
}

func (t *trackingWriter) Write(data []byte) (int, error) {
	t.wrote = true
	return t.ResponseWriter.Write(data)
}

func (s *Server) handleGit(w http.ResponseWriter, r *http.Request, owner, repoName, suffix string) {
	// Git Smart HTTP and LFS responses must never be cached by an edge proxy
	// such as Cloudflare, especially for private repositories.
	w.Header().Set("Cache-Control", "no-store")
	repo, err := s.repos.GetByOwnerName(r.Context(), s.db.Pool, owner, repoName)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			http.Error(w, "repository not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	if strings.HasPrefix(suffix, "/info/lfs/") {
		s.handleLFS(w, r, repo, suffix)
		return
	}

	service := r.URL.Query().Get("service")
	needWrite := false
	switch {
	case r.Method == http.MethodGet && suffix == "/info/refs":
		switch service {
		case "git-upload-pack":
			needWrite = false
		case "git-receive-pack":
			needWrite = true
		default:
			http.Error(w, "smart HTTP service required", http.StatusBadRequest)
			return
		}
	case r.Method == http.MethodPost && suffix == "/git-upload-pack":
		needWrite = false
	case r.Method == http.MethodPost && suffix == "/git-receive-pack":
		needWrite = true
	default:
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	var actor *identity.Actor
	if username, secret, ok := r.BasicAuth(); ok {
		a, authErr := s.auth.AuthenticateGit(r.Context(), username, secret)
		if authErr != nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="Nexora"`)
			http.Error(w, "invalid credentials", http.StatusUnauthorized)
			return
		}
		actor = &a
	} else {
		state, authErr := s.authenticate(r)
		if authErr != nil {
			if repo.Visibility == "private" {
				w.Header().Set("WWW-Authenticate", `Basic realm="Nexora"`)
				http.Error(w, "authentication required", http.StatusUnauthorized)
				return
			}
			http.Error(w, "invalid credentials", http.StatusUnauthorized)
			return
		}
		actor = state.Actor
	}

	if needWrite {
		if actor == nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="Nexora"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		if _, err := s.repos.AuthorizeWrite(r.Context(), repo, actor); err != nil {
			if errors.Is(err, storage.ErrNotFound) || errors.Is(err, permission.ErrForbidden) {
				http.Error(w, "forbidden", http.StatusForbidden)
			} else {
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
			return
		}
	} else {
		// Git clients only send credentials from the URL after an HTTP 401
		// challenge, so private repositories answer unauthenticated requests
		// with a Basic challenge on the Smart HTTP endpoints.
		if actor == nil {
			if repo.Visibility == "private" {
				w.Header().Set("WWW-Authenticate", `Basic realm="Nexora"`)
				http.Error(w, "authentication required", http.StatusUnauthorized)
				return
			}
		} else if _, err := s.repos.AuthorizeRead(r.Context(), repo, actor); err != nil {
			if errors.Is(err, storage.ErrNotFound) || errors.Is(err, permission.ErrForbidden) {
				http.Error(w, "forbidden", http.StatusForbidden)
			} else {
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
			return
		}
	}

	remoteUser := ""
	if actor != nil {
		remoteUser = actor.Username
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxGitBodyBytes)
	}
	tracker := &trackingWriter{ResponseWriter: w}
	isPush := needWrite && r.Method == http.MethodPost && suffix == "/git-receive-pack"
	var beforeRefs map[string]string
	if isPush {
		beforeRefs = webhook.SnapshotRefs(r.Context(), s.repos.BareRepo(repo.ID))
	}
	serveErr := s.smart.Serve(tracker, r, repo.ID, suffix, remoteUser)
	if serveErr != nil {
		s.logger.Error("git smart http failed", "repo", repo.URI, "error", serveErr)
		if !tracker.wrote {
			http.Error(w, "git backend error", http.StatusInternalServerError)
		}
	}
	if isPush && actor != nil {
		afterRefs := webhook.SnapshotRefs(context.Background(), s.repos.BareRepo(repo.ID))
		if updates := webhook.DiffRefs(beforeRefs, afterRefs); len(updates) > 0 {
			if err := s.webhooks.PushEvent(context.Background(), repo, actor.URI, updates); err != nil {
				s.logger.Error("enqueue push webhook event", "repo", repo.URI, "error", err)
			}
		}
	}
}

// ---- Read APIs ----

func (s *Server) handleBranches(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	branches, err := s.repos.BareRepo(repo.ID).ListBranches(r.Context())
	if err != nil {
		s.mapError(w, "list branches", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"branches": branches, "defaultBranch": repo.DefaultBranch})
}

func (s *Server) handleTags(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	tags, err := s.repos.BareRepo(repo.ID).ListTags(r.Context())
	if err != nil {
		s.mapError(w, "list tags", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tags": tags})
}

func refParam(r *http.Request, repo repository.Repository) string {
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))
	if ref == "" {
		ref = repo.DefaultBranch
	}
	return ref
}

func (s *Server) handleTree(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	ref := refParam(r, repo)
	path := strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("path")), "/")
	entries, err := s.repos.BareRepo(repo.ID).ListTree(r.Context(), ref, path)
	if err != nil {
		if errors.Is(err, git.ErrRevisionNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{"ref": ref, "path": path, "entries": []git.TreeEntry{}, "empty": true})
			return
		}
		s.mapError(w, "list tree", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ref": ref, "path": path, "entries": entries})
}

func (s *Server) handleBlob(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	ref := refParam(r, repo)
	path := strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("path")), "/")
	data, err := s.repos.BareRepo(repo.ID).ReadBlob(r.Context(), ref, path, maxBlobDisplayBytes)
	if err != nil {
		s.mapError(w, "read blob", err)
		return
	}
	binary := isBinary(data)
	resp := map[string]any{
		"ref":    ref,
		"path":   path,
		"size":   len(data),
		"binary": binary,
	}
	if binary {
		resp["contentBase64"] = base64.StdEncoding.EncodeToString(data)
	} else {
		resp["content"] = string(data)
	}
	writeJSON(w, http.StatusOK, resp)
}

func isBinary(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return true
	}
	return !utf8.Valid(data)
}

func (s *Server) handleRaw(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	ref := refParam(r, repo)
	path := strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("path")), "/")
	data, err := s.repos.BareRepo(repo.ID).ReadBlob(r.Context(), ref, path, maxRawBytes)
	if err != nil {
		s.mapError(w, "read raw", err)
		return
	}
	contentType := "application/octet-stream"
	if !isBinary(data) {
		contentType = "text/plain; charset=utf-8"
	}
	if guessed := mime.TypeByExtension(fileExtension(path)); guessed != "" && !isBinary(data) {
		contentType = guessed
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", "inline")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func fileExtension(path string) string {
	idx := strings.LastIndex(path, ".")
	if idx < 0 {
		return ""
	}
	return path[idx:]
}

func (s *Server) handleCommits(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	ref := refParam(r, repo)
	limit := parsePositiveInt(r.URL.Query().Get("limit"), 30, 100)
	offset := parseNonNegativeInt(r.URL.Query().Get("offset"), 0)
	commits, err := s.repos.BareRepo(repo.ID).Log(r.Context(), ref, limit, offset)
	if err != nil {
		if errors.Is(err, git.ErrRevisionNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{"commits": []git.CommitSummary{}, "ref": ref})
			return
		}
		s.mapError(w, "list commits", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"commits": commits, "ref": ref})
}

func (s *Server) handleCommitDetail(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	bare := s.repos.BareRepo(repo.ID)
	sha := r.PathValue("sha")
	commit, err := bare.ShowCommit(r.Context(), sha)
	if err != nil {
		s.mapError(w, "show commit", err)
		return
	}
	patch, err := bare.CommitPatch(r.Context(), commit.SHA, 1<<20)
	if err != nil {
		s.mapError(w, "commit patch", err)
		return
	}
	files := []git.FileDiff{}
	if len(commit.Parents) > 0 {
		if diff, diffErr := bare.DiffNumStat(r.Context(), commit.Parents[0], commit.SHA); diffErr == nil {
			files = diff
		}
	}
	signature, sigErr := bare.VerifyCommitSignature(r.Context(), commit.SHA)
	if sigErr != nil {
		signature = git.CommitSignature{Signed: false, Verified: false, Status: "unsigned"}
	}
	writeJSON(w, http.StatusOK, map[string]any{"commit": commit, "patch": patch, "files": files, "signature": signature})
}

func (s *Server) handleCodeSearch(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "q query parameter is required")
		return
	}
	ref := refParam(r, repo)
	limit := parsePositiveInt(r.URL.Query().Get("limit"), 50, 200)
	results, err := s.repos.BareRepo(repo.ID).SearchCode(r.Context(), ref, query, limit)
	if err != nil {
		s.mapError(w, "search code", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results, "query": query, "ref": ref})
}

func (s *Server) handleBlame(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	ref := refParam(r, repo)
	filePath := strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("path")), "/")
	if filePath == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "path query parameter is required")
		return
	}
	lines, err := s.repos.BareRepo(repo.ID).Blame(r.Context(), ref, filePath)
	if err != nil {
		s.mapError(w, "blame file", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ref": ref, "path": filePath, "lines": lines})
}

func (s *Server) handleFileHistory(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	ref := refParam(r, repo)
	filePath := strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("path")), "/")
	if filePath == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "path query parameter is required")
		return
	}
	limit := parsePositiveInt(r.URL.Query().Get("limit"), 30, 100)
	commits, err := s.repos.BareRepo(repo.ID).FileHistory(r.Context(), ref, filePath, limit)
	if err != nil {
		s.mapError(w, "file history", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ref": ref, "path": filePath, "commits": commits})
}

func (s *Server) handleForkRepo(w http.ResponseWriter, r *http.Request) {
	source, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, source)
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
	var input repository.ForkInput
	if r.ContentLength != 0 {
		if err := decodeJSON(w, r, &input, 8<<10); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
			return
		}
	}
	fork, err := s.repos.Fork(r.Context(), *state.Actor, source, input, clientIP(r))
	if err != nil {
		s.mapError(w, "fork repository", err)
		return
	}
	fork.ViewerRole = "owner"
	writeJSON(w, http.StatusCreated, fork)
}
