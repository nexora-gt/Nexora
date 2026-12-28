package httpapi

import (
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"

	"nexora.dev/nexora/internal/release"
)

func (s *Server) handleListReleases(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, role, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	includeDrafts := r.URL.Query().Get("includeDrafts") == "1" || r.URL.Query().Get("includeDrafts") == "true"
	if includeDrafts && !role.CanWrite() {
		writeError(w, http.StatusForbidden, "forbidden", "repository write permission required to view draft releases")
		return
	}
	releases, err := s.releases.List(r.Context(), repo, state.Actor, includeDrafts)
	if err != nil {
		s.mapError(w, "list releases", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"releases": releases})
}

func (s *Server) handleCreateRelease(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	var input release.CreateInput
	if err := decodeJSON(w, r, &input, 128<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	created, err := s.releases.Create(r.Context(), repo, state.Actor, input, clientIP(r))
	if err != nil {
		s.mapError(w, "create release", err)
		return
	}
	if err := s.fed.PublishReleaseEvent(r.Context(), "release.create", repo, created.ID, created.TagName, created.Name, created.Body, created.Draft, created.Prerelease, state.Actor.URI); err != nil {
		s.logger.Error("publish release.create event failed", "release", created.ID, "error", err)
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleGetRelease(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	rel, err := s.releases.Get(r.Context(), repo, r.PathValue("id"), state.Actor)
	if err != nil {
		s.mapError(w, "get release", err)
		return
	}
	writeJSON(w, http.StatusOK, rel)
}

func (s *Server) handleUpdateRelease(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	var input release.UpdateInput
	if err := decodeJSON(w, r, &input, 128<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	updated, err := s.releases.Update(r.Context(), repo, r.PathValue("id"), state.Actor, input, clientIP(r))
	if err != nil {
		s.mapError(w, "update release", err)
		return
	}
	eventType := "release.update"
	if updated.Draft == false && input.Draft != nil && *input.Draft == false {
		eventType = "release.publish"
	}
	if err := s.fed.PublishReleaseEvent(r.Context(), eventType, repo, updated.ID, updated.TagName, updated.Name, updated.Body, updated.Draft, updated.Prerelease, state.Actor.URI); err != nil {
		s.logger.Error("publish release event failed", "release", updated.ID, "error", err)
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteRelease(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	existing, getErr := s.releases.Get(r.Context(), repo, r.PathValue("id"), state.Actor)
	if err := s.releases.Delete(r.Context(), repo, r.PathValue("id"), state.Actor, clientIP(r)); err != nil {
		s.mapError(w, "delete release", err)
		return
	}
	if getErr == nil {
		if err := s.fed.PublishReleaseEvent(r.Context(), "release.delete", repo, existing.ID, existing.TagName, existing.Name, existing.Body, existing.Draft, existing.Prerelease, state.Actor.URI); err != nil {
			s.logger.Error("publish release.delete event failed", "release", existing.ID, "error", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListReleaseAssets(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	rel, err := s.releases.Get(r.Context(), repo, r.PathValue("id"), state.Actor)
	if err != nil {
		s.mapError(w, "get release", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"assets": rel.Assets})
}

func (s *Server) handleUploadReleaseAsset(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, (100<<20)+(4<<20))
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_multipart", "multipart/form-data with a file field is required")
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing_file", "file field is required")
		return
	}
	defer file.Close()
	filename := header.Filename
	if override := r.FormValue("name"); override != "" {
		filename = override
	}
	contentType := header.Header.Get("Content-Type")
	if contentType == "" {
		contentType = mime.TypeByExtension(filepath.Ext(filename))
	}
	asset, err := s.releases.UploadAsset(r.Context(), repo, r.PathValue("id"), state.Actor, filename, contentType, file, clientIP(r))
	if err != nil {
		s.mapError(w, "upload release asset", err)
		return
	}
	writeJSON(w, http.StatusCreated, asset)
}

func (s *Server) handleDownloadReleaseAsset(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoRead(w, r, repo)
	if !ok {
		return
	}
	asset, file, err := s.releases.OpenAsset(r.Context(), repo, r.PathValue("id"), r.PathValue("assetId"), state.Actor)
	if err != nil {
		s.mapError(w, "download release asset", err)
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", asset.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(asset.Size, 10))
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": asset.Name})
	if disposition == "" {
		disposition = "attachment"
	}
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
}

func (s *Server) handleDeleteReleaseAsset(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	if err := s.releases.DeleteAsset(r.Context(), repo, r.PathValue("id"), r.PathValue("assetId"), state.Actor, clientIP(r)); err != nil {
		s.mapError(w, "delete release asset", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
