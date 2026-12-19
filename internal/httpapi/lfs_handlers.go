package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/permission"
	"nexora.dev/nexora/internal/repository"
	"nexora.dev/nexora/internal/storage"
)

var lfsOIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

const maxLFSObjectBytes = 2 << 30

func (s *Server) handleLFS(w http.ResponseWriter, r *http.Request, repo repository.Repository, suffix string) {
	owner := repo.Owner.Username
	repoName := repo.Name
	var actor *identity.Actor
	authHeader := r.Header.Get("Authorization")
	if username, secret, ok := r.BasicAuth(); ok {
		a, err := s.auth.AuthenticateGit(r.Context(), username, secret)
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="Nexora"`)
			writeLFSError(w, http.StatusUnauthorized, "invalid credentials")
			return
		}
		actor = &a
	} else {
		state, err := s.authenticate(r)
		if err != nil {
			writeLFSError(w, http.StatusUnauthorized, "invalid credentials")
			return
		}
		actor = state.Actor
	}

	requireRead := func() bool {
		if actor == nil {
			if repo.Visibility == "private" {
				w.Header().Set("WWW-Authenticate", `Basic realm="Nexora"`)
				writeLFSError(w, http.StatusUnauthorized, "authentication required")
				return false
			}
			return true
		}
		if _, err := s.repos.AuthorizeRead(r.Context(), repo, actor); err != nil {
			if errors.Is(err, storage.ErrNotFound) || errors.Is(err, permission.ErrForbidden) {
				writeLFSError(w, http.StatusForbidden, "access denied")
			} else {
				writeLFSError(w, http.StatusInternalServerError, "internal error")
			}
			return false
		}
		return true
	}
	requireWrite := func() bool {
		if actor == nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="Nexora"`)
			writeLFSError(w, http.StatusUnauthorized, "authentication required")
			return false
		}
		if _, err := s.repos.AuthorizeWrite(r.Context(), repo, actor); err != nil {
			if errors.Is(err, storage.ErrNotFound) || errors.Is(err, permission.ErrForbidden) {
				writeLFSError(w, http.StatusForbidden, "write access denied")
			} else {
				writeLFSError(w, http.StatusInternalServerError, "internal error")
			}
			return false
		}
		return true
	}

	if suffix == "/info/lfs/locks" || strings.HasPrefix(suffix, "/info/lfs/locks/") {
		s.handleLFSLocks(w, r, repo, actor, suffix, requireRead, requireWrite)
		return
	}

	if suffix == "/info/lfs/objects/batch" {
		if r.Method != http.MethodPost {
			writeLFSError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var input struct {
			Operation string   `json:"operation"`
			Transfers []string `json:"transfers"`
			Objects   []struct {
				OID  string `json:"oid"`
				Size int64  `json:"size"`
			} `json:"objects"`
		}
		if err := decodeJSON(w, r, &input, 1<<20); err != nil {
			writeLFSError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		if len(input.Objects) > 100 {
			writeLFSError(w, http.StatusUnprocessableEntity, "too many objects (max 100)")
			return
		}
		switch input.Operation {
		case "upload":
			if !requireWrite() {
				return
			}
		case "download":
			if !requireRead() {
				return
			}
		default:
			writeLFSError(w, http.StatusUnprocessableEntity, "operation must be upload or download")
			return
		}
		baseURL := s.cfg.ExternalOrigin() + "/" + owner + "/" + repoName + ".git/info/lfs/objects/"
		objects := make([]map[string]any, 0, len(input.Objects))
		for _, obj := range input.Objects {
			oid := strings.ToLower(strings.TrimSpace(obj.OID))
			if !lfsOIDPattern.MatchString(oid) || obj.Size < 0 {
				writeLFSError(w, http.StatusUnprocessableEntity, "invalid object oid or size")
				return
			}
			action := map[string]any{"href": baseURL + oid}
			if authHeader != "" {
				action["header"] = map[string]string{"Authorization": authHeader}
			}
			path := s.lfsObjectPath(oid)
			_, statErr := os.Stat(path)
			exists := statErr == nil
			entry := map[string]any{"oid": oid, "size": obj.Size}
			if input.Operation == "upload" && !exists {
				entry["actions"] = map[string]any{"upload": action}
			}
			if input.Operation == "download" {
				if !exists {
					entry["error"] = map[string]any{"code": 404, "message": "object not found"}
				} else {
					entry["actions"] = map[string]any{"download": action}
				}
			}
			objects = append(objects, entry)
		}
		writeLFSJSON(w, http.StatusOK, map[string]any{"transfer": "basic", "objects": objects})
		return
	}

	if strings.HasPrefix(suffix, "/info/lfs/objects/") {
		rest := strings.TrimPrefix(suffix, "/info/lfs/objects/")
		if strings.HasSuffix(rest, "/verify") {
			rest = strings.TrimSuffix(rest, "/verify")
			if r.Method == http.MethodPost {
				if !requireWrite() {
					return
				}
				oid := strings.ToLower(rest)
				if !lfsOIDPattern.MatchString(oid) {
					writeLFSError(w, http.StatusUnprocessableEntity, "invalid oid")
					return
				}
				if _, err := os.Stat(s.lfsObjectPath(oid)); err != nil {
					writeLFSError(w, http.StatusNotFound, "object not found")
					return
				}
				writeLFSJSON(w, http.StatusOK, map[string]any{})
				return
			}
			writeLFSError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		oid := strings.ToLower(rest)
		if !lfsOIDPattern.MatchString(oid) {
			writeLFSError(w, http.StatusUnprocessableEntity, "invalid oid")
			return
		}
		path := s.lfsObjectPath(oid)
		switch r.Method {
		case http.MethodPut:
			if !requireWrite() {
				return
			}
			if _, statErr := os.Stat(path); statErr == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, maxLFSObjectBytes))
				writeLFSJSON(w, http.StatusOK, map[string]any{})
				return
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				writeLFSError(w, http.StatusInternalServerError, "storage error")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxLFSObjectBytes)
			tmp, err := os.CreateTemp(filepath.Dir(path), ".lfs-*")
			if err != nil {
				writeLFSError(w, http.StatusInternalServerError, "storage error")
				return
			}
			tmpPath := tmp.Name()
			hasher := sha256.New()
			written, copyErr := io.Copy(io.MultiWriter(tmp, hasher), r.Body)
			closeErr := tmp.Close()
			if copyErr != nil || closeErr != nil {
				_ = os.Remove(tmpPath)
				writeLFSError(w, http.StatusBadRequest, "could not store object")
				return
			}
			if written > maxLFSObjectBytes {
				_ = os.Remove(tmpPath)
				writeLFSError(w, http.StatusRequestEntityTooLarge, "object is too large")
				return
			}
			actual := hex.EncodeToString(hasher.Sum(nil))
			if actual != oid {
				_ = os.Remove(tmpPath)
				writeLFSError(w, http.StatusUnprocessableEntity, "sha256 mismatch")
				return
			}
			if err := os.Rename(tmpPath, path); err != nil {
				_ = os.Remove(tmpPath)
				writeLFSError(w, http.StatusInternalServerError, "storage error")
				return
			}
			writeLFSJSON(w, http.StatusOK, map[string]any{})
		case http.MethodGet:
			if !requireRead() {
				return
			}
			file, err := os.Open(path)
			if err != nil {
				writeLFSError(w, http.StatusNotFound, "object not found")
				return
			}
			defer file.Close()
			info, err := file.Stat()
			if err != nil {
				writeLFSError(w, http.StatusInternalServerError, "storage error")
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", info.Size()))
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, file)
		default:
			writeLFSError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
		return
	}
	writeLFSError(w, http.StatusNotFound, "not found")
}

func (s *Server) lfsObjectPath(oid string) string {
	return filepath.Join(s.cfg.DataDir, "lfs", "objects", oid[:2], oid[2:4], oid)
}

func writeLFSError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/vnd.git-lfs+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"message": message})
}

func writeLFSJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/vnd.git-lfs+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
