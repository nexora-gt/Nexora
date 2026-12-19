package httpapi

import (
	"errors"
	"net/http"
	"path"
	"strings"

	"nexora.dev/nexora/internal/git"
	"nexora.dev/nexora/internal/storage"
)

func (s *Server) handleCreateBranch(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	var input struct {
		Name string `json:"name"`
		From string `json:"from"`
	}
	if err := decodeJSON(w, r, &input, 8<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	name := strings.TrimSpace(input.Name)
	if err := git.ValidateBranchName(r.Context(), name); err != nil {
		s.mapError(w, "validate branch name", err)
		return
	}
	from := strings.TrimSpace(input.From)
	if from == "" {
		from = repo.DefaultBranch
	}
	bare := s.repos.BareRepo(repo.ID)
	sha, err := bare.ResolveCommit(r.Context(), from)
	if err != nil {
		if errors.Is(err, git.ErrRevisionNotFound) {
			writeError(w, http.StatusUnprocessableEntity, "source_not_found", "source branch or revision not found")
			return
		}
		s.mapError(w, "resolve branch source", err)
		return
	}
	refName := "refs/heads/" + name
	if _, err := bare.ResolveRef(r.Context(), refName); err == nil {
		writeError(w, http.StatusConflict, "branch_exists", "branch already exists")
		return
	} else if !errors.Is(err, git.ErrRefNotFound) {
		s.mapError(w, "check branch existence", err)
		return
	}
	zeroSHA := strings.Repeat("0", 40)
	if err := bare.UpdateRef(r.Context(), refName, sha, zeroSHA); err != nil {
		if errors.Is(err, git.ErrRefUpdateConflict) {
			writeError(w, http.StatusConflict, "branch_exists", "branch already exists")
			return
		}
		s.mapError(w, "create branch", err)
		return
	}
	if err := storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "branch.create", TargetType: "repository", TargetID: repo.ID,
		Metadata: map[string]any{"branch": name, "from": from, "sha": sha}, IPAddress: clientIP(r),
	}); err != nil {
		s.logger.Error("audit branch create failed", "repository", repo.URI, "branch", name, "error", err)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"name": name, "sha": sha, "from": from})
}

func (s *Server) handleDeleteBranch(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if err := git.ValidateBranchName(r.Context(), name); err != nil {
		s.mapError(w, "validate branch name", err)
		return
	}
	if name == repo.DefaultBranch {
		writeError(w, http.StatusConflict, "default_branch", "the default branch cannot be deleted")
		return
	}
	bare := s.repos.BareRepo(repo.ID)
	if _, err := bare.ResolveRef(r.Context(), "refs/heads/"+name); err != nil {
		s.mapError(w, "load branch", err)
		return
	}
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT pattern FROM branch_protections WHERE repository_id = $1 ORDER BY pattern`, repo.ID)
	if err != nil {
		s.writeInternalError(w, "load branch protections", err)
		return
	}
	patterns := make([]string, 0)
	for rows.Next() {
		var pattern string
		if err := rows.Scan(&pattern); err != nil {
			rows.Close()
			s.writeInternalError(w, "scan branch protection", err)
			return
		}
		patterns = append(patterns, pattern)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		s.writeInternalError(w, "iterate branch protections", err)
		return
	}
	rows.Close()
	for _, pattern := range patterns {
		if matched, matchErr := path.Match(pattern, name); matchErr == nil && matched {
			writeError(w, http.StatusConflict, "branch_protected", "protected branches cannot be deleted")
			return
		}
	}
	if err := bare.DeleteRef(r.Context(), "refs/heads/"+name); err != nil {
		s.mapError(w, "delete branch", err)
		return
	}
	if err := storage.Audit(r.Context(), s.db.Pool, storage.AuditEntry{
		ActorURI: state.Actor.URI, Action: "branch.delete", TargetType: "repository", TargetID: repo.ID,
		Metadata: map[string]any{"branch": name}, IPAddress: clientIP(r),
	}); err != nil {
		s.logger.Error("audit branch delete failed", "repository", repo.URI, "branch", name, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}
