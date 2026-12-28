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
	err := storage.WithTx(r.Context(), s.db.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(r.Context(), `
			INSERT INTO wiki_pages (id, repository_id, slug, title, body, author_actor_uri, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, now(), now())
			ON CONFLICT (repository_id, slug) DO UPDATE SET
				title = EXCLUDED.title, body = EXCLUDED.body, author_actor_uri = EXCLUDED.author_actor_uri, updated_at = now()
			RETURNING id::text, slug, title, body, author_actor_uri, created_at, updated_at`,
			identity.NewID(), repo.ID, slug, title, input.Body, state.Actor.URI,
		).Scan(&page.ID, &page.Slug, &page.Title, &page.Body, &page.Author, &page.CreatedAt, &page.UpdatedAt); err != nil {
			return err
		}
		_, err := tx.Exec(r.Context(), `
			INSERT INTO wiki_revisions (id, page_id, repository_id, slug, title, body, author_actor_uri)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			identity.NewID(), page.ID, repo.ID, page.Slug, page.Title, page.Body, state.Actor.URI)
		return err
	})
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

type wikiRevision struct {
	ID        string    `json:"id"`
	Slug      string    `json:"slug"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Author    string    `json:"author"`
	CreatedAt time.Time `json:"createdAt"`
}

func (s *Server) handleListWikiRevisions(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	slug := strings.ToLower(strings.TrimSpace(r.PathValue("slug")))
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT id::text, slug, title, body, author_actor_uri, created_at
		FROM wiki_revisions
		WHERE repository_id = $1 AND slug = $2
		ORDER BY created_at DESC LIMIT 100`, repo.ID, slug)
	if err != nil {
		s.writeInternalError(w, "list wiki revisions", err)
		return
	}
	defer rows.Close()
	revisions := []wikiRevision{}
	for rows.Next() {
		var rev wikiRevision
		if err := rows.Scan(&rev.ID, &rev.Slug, &rev.Title, &rev.Body, &rev.Author, &rev.CreatedAt); err != nil {
			s.writeInternalError(w, "scan wiki revision", err)
			return
		}
		revisions = append(revisions, rev)
	}
	writeJSON(w, http.StatusOK, map[string]any{"revisions": revisions})
}

func (s *Server) handleGetWikiRevision(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	var rev wikiRevision
	err := s.db.Pool.QueryRow(r.Context(), `
		SELECT id::text, slug, title, body, author_actor_uri, created_at
		FROM wiki_revisions
		WHERE repository_id = $1 AND id::text = $2`, repo.ID, r.PathValue("revisionId"),
	).Scan(&rev.ID, &rev.Slug, &rev.Title, &rev.Body, &rev.Author, &rev.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "not_found", "wiki revision not found")
		return
	}
	if err != nil {
		s.writeInternalError(w, "get wiki revision", err)
		return
	}
	writeJSON(w, http.StatusOK, rev)
}

func (s *Server) handleWikiRevisionDiff(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	slug := strings.ToLower(strings.TrimSpace(r.PathValue("slug")))
	revisionID := r.PathValue("revisionId")
	var currentBody string
	err := s.db.Pool.QueryRow(r.Context(), `
		SELECT body FROM wiki_revisions WHERE repository_id = $1 AND id::text = $2`, repo.ID, revisionID).Scan(&currentBody)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "not_found", "wiki revision not found")
		return
	}
	if err != nil {
		s.writeInternalError(w, "load wiki revision", err)
		return
	}
	var previousBody string
	err = s.db.Pool.QueryRow(r.Context(), `
		SELECT body FROM wiki_revisions
		WHERE repository_id = $1 AND slug = $2 AND created_at < (
			SELECT created_at FROM wiki_revisions WHERE id::text = $3
		)
		ORDER BY created_at DESC LIMIT 1`, repo.ID, slug, revisionID).Scan(&previousBody)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.writeInternalError(w, "load previous wiki revision", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"revisionId": revisionID,
		"previous":   previousBody,
		"current":    currentBody,
		"diff":       unifiedLineDiff(previousBody, currentBody),
	})
}

// unifiedLineDiff renders a compact line-based diff between two texts.
func unifiedLineDiff(before, after string) string {
	beforeLines := strings.Split(before, "\n")
	afterLines := strings.Split(after, "\n")
	n, m := len(beforeLines), len(afterLines)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if beforeLines[i] == afterLines[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else if lcs[i+1][j] >= lcs[i][j+1] {
				lcs[i][j] = lcs[i+1][j]
			} else {
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	var out []string
	i, j := 0, 0
	for i < n && j < m {
		if beforeLines[i] == afterLines[j] {
			out = append(out, " "+beforeLines[i])
			i++
			j++
		} else if lcs[i+1][j] >= lcs[i][j+1] {
			out = append(out, "-"+beforeLines[i])
			i++
		} else {
			out = append(out, "+"+afterLines[j])
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, "-"+beforeLines[i])
	}
	for ; j < m; j++ {
		out = append(out, "+"+afterLines[j])
	}
	return strings.Join(out, "\n")
}

func (s *Server) handleSearchWiki(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.loadRepo(w, r)
	if !ok {
		return
	}
	if _, _, ok := s.requireRepoRead(w, r, repo); !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "q query parameter is required")
		return
	}
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT id::text, slug, title, body, author_actor_uri, created_at, updated_at
		FROM wiki_pages
		WHERE repository_id = $1 AND (title ILIKE $2 OR body ILIKE $2 OR slug ILIKE $2)
		ORDER BY updated_at DESC LIMIT 50`, repo.ID, "%"+q+"%")
	if err != nil {
		s.writeInternalError(w, "search wiki", err)
		return
	}
	defer rows.Close()
	pages := []wikiPage{}
	for rows.Next() {
		var page wikiPage
		if err := rows.Scan(&page.ID, &page.Slug, &page.Title, &page.Body, &page.Author, &page.CreatedAt, &page.UpdatedAt); err != nil {
			s.writeInternalError(w, "scan wiki page", err)
			return
		}
		pages = append(pages, page)
	}
	writeJSON(w, http.StatusOK, map[string]any{"pages": pages, "query": q})
}
