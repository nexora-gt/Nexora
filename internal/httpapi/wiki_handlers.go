package httpapi

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

var wikiSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)

type wikiPage struct {
	ID        string    `json:"id"`
	Slug      string    `json:"slug"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Author    string    `json:"author"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

const wikiSelect = `SELECT id::text, slug, title, body, author_actor_uri, created_at, updated_at FROM wiki_pages`

func scanWiki(row interface{ Scan(...any) error }) (wikiPage, error) {
	var p wikiPage
	err := row.Scan(&p.ID, &p.Slug, &p.Title, &p.Body, &p.Author, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, storage.ErrNotFound) {
		return wikiPage{}, err
	}
	return p, err
}

func (s *Server) handleListWiki(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	rows, err := s.db.Pool.Query(r.Context(), wikiSelect+` WHERE repository_id = $1 ORDER BY slug`, repo.ID)
	if err != nil {
		s.writeInternalError(w, "list wiki pages", err)
		return
	}
	defer rows.Close()
	pages := []wikiPage{}
	for rows.Next() {
		page, err := scanWiki(rows)
		if err != nil {
			s.writeInternalError(w, "scan wiki page", err)
			return
		}
		pages = append(pages, page)
	}
	writeJSON(w, http.StatusOK, map[string]any{"pages": pages})
}

func (s *Server) handleGetWiki(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	var page wikiPage
	err := s.db.Pool.QueryRow(r.Context(), wikiSelect+` WHERE repository_id = $1 AND slug = $2`, repo.ID, strings.ToLower(r.PathValue("slug"))).Scan(
		&page.ID, &page.Slug, &page.Title, &page.Body, &page.Author, &page.CreatedAt, &page.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "not_found", "wiki page not found")
			return
		}
		s.mapError(w, "get wiki page", err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handlePutWiki(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	state, _, ok := s.requireRepoWrite(w, r, repo)
	if !ok {
		return
	}
	slug := strings.ToLower(strings.TrimSpace(r.PathValue("slug")))
	if !wikiSlugPattern.MatchString(slug) {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "slug must match [a-z0-9][a-z0-9-]{0,99}")
		return
	}
	var input struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if err := decodeJSON(w, r, &input, 256<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	title := strings.TrimSpace(input.Title)
	if title == "" {
		title = slug
	}
	if len(title) > 150 || len(input.Body) > 256<<10 {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "title or body is too long")
		return
	}
	var page wikiPage
	err := s.db.Pool.QueryRow(r.Context(), `
		INSERT INTO wiki_pages (id, repository_id, slug, title, body, author_actor_uri, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, now(), now())
		ON CONFLICT (repository_id, slug) DO UPDATE SET
			title = EXCLUDED.title, body = EXCLUDED.body, author_actor_uri = EXCLUDED.author_actor_uri, updated_at = now()
		RETURNING id::text, slug, title, body, author_actor_uri, created_at, updated_at`,
		identity.NewID(), repo.ID, slug, title, input.Body, state.Actor.URI,
	).Scan(&page.ID, &page.Slug, &page.Title, &page.Body, &page.Author, &page.CreatedAt, &page.UpdatedAt)
	if err != nil {
		s.writeInternalError(w, "save wiki page", err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleDeleteWiki(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoWrite(w, r, repo); !ok {
		return
	}
	tag, err := s.db.Pool.Exec(r.Context(), `DELETE FROM wiki_pages WHERE repository_id = $1 AND slug = $2`, repo.ID, strings.ToLower(strings.TrimSpace(r.PathValue("slug"))))
	if err != nil {
		s.writeInternalError(w, "delete wiki page", err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "not_found", "wiki page not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
