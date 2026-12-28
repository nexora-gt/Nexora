package httpapi

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"strings"
	"time"

	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

type snippetDTO struct {
	ID           string    `json:"id"`
	Author       string    `json:"author"`
	Title        string    `json:"title"`
	Filename     string    `json:"filename"`
	Content      string    `json:"content"`
	Visibility   string    `json:"visibility"`
	ForkedFromID string    `json:"forkedFromId,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

const snippetSelect = `SELECT id::text, author_actor_uri, title, filename, content, visibility, COALESCE(forked_from_id::text, ''), created_at, updated_at FROM snippets`

func scanSnippet(row interface{ Scan(...any) error }) (snippetDTO, error) {
	var s snippetDTO
	err := row.Scan(&s.ID, &s.Author, &s.Title, &s.Filename, &s.Content, &s.Visibility, &s.ForkedFromID, &s.CreatedAt, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return snippetDTO{}, storage.ErrNotFound
	}
	return s, err
}

func (s *Server) handleListSnippets(w http.ResponseWriter, r *http.Request) {
	state, ok := s.optionalActorForAPI(w, r)
	if !ok {
		return
	}
	actorID := ""
	if state.Actor != nil {
		actorID = state.Actor.ID
	}
	mine := r.URL.Query().Get("mine") == "1"
	query := snippetSelect + ` WHERE visibility = 'public' OR author_actor_id = NULLIF($1, '')::uuid`
	if mine {
		query = snippetSelect + ` WHERE author_actor_id = NULLIF($1, '')::uuid`
	}
	rows, err := s.db.Pool.Query(r.Context(), query+` ORDER BY created_at DESC LIMIT 100`, actorID)
	if err != nil {
		s.writeInternalError(w, "list snippets", err)
		return
	}
	defer rows.Close()
	items := []snippetDTO{}
	for rows.Next() {
		item, err := scanSnippet(rows)
		if err != nil {
			s.writeInternalError(w, "scan snippet", err)
			return
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"snippets": items})
}

func (s *Server) handleGetSnippet(w http.ResponseWriter, r *http.Request) {
	state, ok := s.optionalActorForAPI(w, r)
	if !ok {
		return
	}
	item, err := s.loadSnippet(r, state, r.PathValue("id"))
	if err != nil {
		s.mapError(w, "get snippet", err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) loadSnippet(r *http.Request, state authState, id string) (snippetDTO, error) {
	item, err := scanSnippet(s.db.Pool.QueryRow(r.Context(), snippetSelect+` WHERE id::text = $1`, id))
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return snippetDTO{}, storage.ErrNotFound
		}
		return snippetDTO{}, err
	}
	if item.Visibility == "private" {
		var ownerID string
		_ = s.db.Pool.QueryRow(r.Context(), `SELECT COALESCE(author_actor_id::text, '') FROM snippets WHERE id = $1`, item.ID).Scan(&ownerID)
		if state.Actor == nil || (state.Actor.ID != ownerID && !state.Actor.IsAdmin) {
			return snippetDTO{}, storage.ErrNotFound
		}
	}
	return item, nil
}

func (s *Server) handleCreateSnippet(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		Title      string `json:"title"`
		Filename   string `json:"filename"`
		Content    string `json:"content"`
		Visibility string `json:"visibility"`
	}
	if err := decodeJSON(w, r, &input, 1<<20); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	input.Title = strings.TrimSpace(input.Title)
	if input.Title == "" || len(input.Title) > 150 {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "title must be 1-150 characters")
		return
	}
	if input.Content == "" || len(input.Content) > 512<<10 {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "content must be 1-512KB")
		return
	}
	if input.Visibility == "" {
		input.Visibility = "public"
	}
	if input.Visibility != "public" && input.Visibility != "private" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "visibility must be public or private")
		return
	}
	id := identity.NewID()
	now := time.Now().UTC()
	if _, err := s.db.Pool.Exec(r.Context(), `
		INSERT INTO snippets (id, author_actor_uri, author_actor_id, title, filename, content, visibility, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)`,
		id, state.Actor.URI, state.Actor.ID, input.Title, strings.TrimSpace(input.Filename), input.Content, input.Visibility, now); err != nil {
		s.writeInternalError(w, "create snippet", err)
		return
	}
	_, _ = s.db.Pool.Exec(r.Context(), `
		INSERT INTO snippet_revisions (id, snippet_id, title, filename, content, visibility, author_actor_uri)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		identity.NewID(), id, input.Title, strings.TrimSpace(input.Filename), input.Content, input.Visibility, state.Actor.URI)
	item, err := scanSnippet(s.db.Pool.QueryRow(r.Context(), snippetSelect+` WHERE id = $1`, id))
	if err != nil {
		s.writeInternalError(w, "load snippet", err)
		return
	}
	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) handleUpdateSnippet(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	item, err := scanSnippet(s.db.Pool.QueryRow(r.Context(), snippetSelect+` WHERE id::text = $1`, r.PathValue("id")))
	if err != nil {
		s.mapError(w, "load snippet", err)
		return
	}
	if item.Author != state.Actor.URI && !state.Actor.IsAdmin {
		writeError(w, http.StatusForbidden, "forbidden", "only the snippet author can edit it")
		return
	}
	var input struct {
		Title      *string `json:"title"`
		Filename   *string `json:"filename"`
		Content    *string `json:"content"`
		Visibility *string `json:"visibility"`
	}
	if err := decodeJSON(w, r, &input, 1<<20); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	title, filename, content, visibility := item.Title, item.Filename, item.Content, item.Visibility
	if input.Title != nil && strings.TrimSpace(*input.Title) != "" {
		title = strings.TrimSpace(*input.Title)
	}
	if input.Filename != nil {
		filename = strings.TrimSpace(*input.Filename)
	}
	if input.Content != nil && *input.Content != "" {
		content = *input.Content
	}
	if input.Visibility != nil && (*input.Visibility == "public" || *input.Visibility == "private") {
		visibility = *input.Visibility
	}
	if _, err := s.db.Pool.Exec(r.Context(), `
		UPDATE snippets SET title = $2, filename = $3, content = $4, visibility = $5, updated_at = now() WHERE id = $1`,
		item.ID, title, filename, content, visibility); err != nil {
		s.writeInternalError(w, "update snippet", err)
		return
	}
	_, _ = s.db.Pool.Exec(r.Context(), `
		INSERT INTO snippet_revisions (id, snippet_id, title, filename, content, visibility, author_actor_uri)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		identity.NewID(), item.ID, title, filename, content, visibility, state.Actor.URI)
	updated, _ := scanSnippet(s.db.Pool.QueryRow(r.Context(), snippetSelect+` WHERE id = $1`, item.ID))
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteSnippet(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var authorURI string
	if err := s.db.Pool.QueryRow(r.Context(), `SELECT author_actor_uri FROM snippets WHERE id::text = $1`, r.PathValue("id")).Scan(&authorURI); err != nil {
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "snippet not found")
			return
		}
		s.writeInternalError(w, "load snippet", err)
		return
	}
	if authorURI != state.Actor.URI && !state.Actor.IsAdmin {
		writeError(w, http.StatusForbidden, "forbidden", "only the snippet author can delete it")
		return
	}
	if _, err := s.db.Pool.Exec(r.Context(), `DELETE FROM snippets WHERE id::text = $1`, r.PathValue("id")); err != nil {
		s.writeInternalError(w, "delete snippet", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type snippetComment struct {
	ID        string    `json:"id"`
	SnippetID string    `json:"snippetId"`
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type snippetRevision struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	Filename   string    `json:"filename"`
	Content    string    `json:"content"`
	Visibility string    `json:"visibility"`
	Author     string    `json:"author"`
	CreatedAt  time.Time `json:"createdAt"`
}

func (s *Server) handleListSnippetComments(w http.ResponseWriter, r *http.Request) {
	state, ok := s.optionalActorForAPI(w, r)
	if !ok {
		return
	}
	item, err := s.loadSnippet(r, state, r.PathValue("id"))
	if err != nil {
		s.mapError(w, "load snippet", err)
		return
	}
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT id::text, snippet_id::text, author_actor_uri, body, created_at, updated_at
		FROM snippet_comments WHERE snippet_id = $1 ORDER BY created_at`, item.ID)
	if err != nil {
		s.writeInternalError(w, "list snippet comments", err)
		return
	}
	defer rows.Close()
	comments := []snippetComment{}
	for rows.Next() {
		var c snippetComment
		if err := rows.Scan(&c.ID, &c.SnippetID, &c.Author, &c.Body, &c.CreatedAt, &c.UpdatedAt); err != nil {
			s.writeInternalError(w, "scan snippet comment", err)
			return
		}
		comments = append(comments, c)
	}
	writeJSON(w, http.StatusOK, map[string]any{"comments": comments})
}

func (s *Server) handleCreateSnippetComment(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	item, err := s.loadSnippet(r, state, r.PathValue("id"))
	if err != nil {
		s.mapError(w, "load snippet", err)
		return
	}
	var input struct {
		Body string `json:"body"`
	}
	if err := decodeJSON(w, r, &input, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	body := strings.TrimSpace(input.Body)
	if body == "" || len(body) > 64<<10 {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "comment must be 1-64KB")
		return
	}
	id := identity.NewID()
	now := time.Now().UTC()
	if _, err := s.db.Pool.Exec(r.Context(), `
		INSERT INTO snippet_comments (id, snippet_id, author_actor_uri, author_actor_id, body, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $6)`,
		id, item.ID, state.Actor.URI, state.Actor.ID, body, now); err != nil {
		s.writeInternalError(w, "create snippet comment", err)
		return
	}
	writeJSON(w, http.StatusCreated, snippetComment{ID: id, SnippetID: item.ID, Author: state.Actor.URI, Body: body, CreatedAt: now, UpdatedAt: now})
}

func (s *Server) handleUpdateSnippetComment(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var input struct {
		Body string `json:"body"`
	}
	if err := decodeJSON(w, r, &input, 64<<10); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}
	body := strings.TrimSpace(input.Body)
	if body == "" || len(body) > 64<<10 {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "comment must be 1-64KB")
		return
	}
	var author string
	err := s.db.Pool.QueryRow(r.Context(), `
		SELECT author_actor_uri FROM snippet_comments WHERE id::text = $1 AND snippet_id::text = $2`,
		r.PathValue("commentId"), r.PathValue("id")).Scan(&author)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "not_found", "comment not found")
		return
	}
	if err != nil {
		s.writeInternalError(w, "load snippet comment", err)
		return
	}
	if author != state.Actor.URI && !state.Actor.IsAdmin {
		writeError(w, http.StatusForbidden, "forbidden", "only the comment author can edit it")
		return
	}
	var updated snippetComment
	err = s.db.Pool.QueryRow(r.Context(), `
		UPDATE snippet_comments SET body = $2, updated_at = now()
		WHERE id::text = $1
		RETURNING id::text, snippet_id::text, author_actor_uri, body, created_at, updated_at`,
		r.PathValue("commentId"), body,
	).Scan(&updated.ID, &updated.SnippetID, &updated.Author, &updated.Body, &updated.CreatedAt, &updated.UpdatedAt)
	if err != nil {
		s.writeInternalError(w, "update snippet comment", err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleDeleteSnippetComment(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var author string
	err := s.db.Pool.QueryRow(r.Context(), `
		SELECT author_actor_uri FROM snippet_comments WHERE id::text = $1 AND snippet_id::text = $2`,
		r.PathValue("commentId"), r.PathValue("id")).Scan(&author)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "not_found", "comment not found")
		return
	}
	if err != nil {
		s.writeInternalError(w, "load snippet comment", err)
		return
	}
	if author != state.Actor.URI && !state.Actor.IsAdmin {
		writeError(w, http.StatusForbidden, "forbidden", "only the comment author can delete it")
		return
	}
	if _, err := s.db.Pool.Exec(r.Context(), `DELETE FROM snippet_comments WHERE id::text = $1`, r.PathValue("commentId")); err != nil {
		s.writeInternalError(w, "delete snippet comment", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListSnippetRevisions(w http.ResponseWriter, r *http.Request) {
	state, ok := s.optionalActorForAPI(w, r)
	if !ok {
		return
	}
	item, err := s.loadSnippet(r, state, r.PathValue("id"))
	if err != nil {
		s.mapError(w, "load snippet", err)
		return
	}
	rows, err := s.db.Pool.Query(r.Context(), `
		SELECT id::text, title, filename, content, visibility, author_actor_uri, created_at
		FROM snippet_revisions WHERE snippet_id = $1 ORDER BY created_at DESC LIMIT 100`, item.ID)
	if err != nil {
		s.writeInternalError(w, "list snippet revisions", err)
		return
	}
	defer rows.Close()
	revisions := []snippetRevision{}
	for rows.Next() {
		var rev snippetRevision
		if err := rows.Scan(&rev.ID, &rev.Title, &rev.Filename, &rev.Content, &rev.Visibility, &rev.Author, &rev.CreatedAt); err != nil {
			s.writeInternalError(w, "scan snippet revision", err)
			return
		}
		revisions = append(revisions, rev)
	}
	writeJSON(w, http.StatusOK, map[string]any{"revisions": revisions})
}

func (s *Server) handleForkSnippet(w http.ResponseWriter, r *http.Request) {
	state, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	source, err := s.loadSnippet(r, state, r.PathValue("id"))
	if err != nil {
		s.mapError(w, "load snippet", err)
		return
	}
	id := identity.NewID()
	now := time.Now().UTC()
	if _, err := s.db.Pool.Exec(r.Context(), `
		INSERT INTO snippets (id, author_actor_uri, author_actor_id, title, filename, content, visibility, forked_from_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'public', $7, $8, $8)`,
		id, state.Actor.URI, state.Actor.ID, source.Title, source.Filename, source.Content, source.ID, now); err != nil {
		s.writeInternalError(w, "fork snippet", err)
		return
	}
	_, _ = s.db.Pool.Exec(r.Context(), `
		INSERT INTO snippet_revisions (id, snippet_id, title, filename, content, visibility, author_actor_uri)
		VALUES ($1, $2, $3, $4, $5, 'public', $6)`,
		identity.NewID(), id, source.Title, source.Filename, source.Content, state.Actor.URI)
	forked, err := scanSnippet(s.db.Pool.QueryRow(r.Context(), snippetSelect+` WHERE id = $1`, id))
	if err != nil {
		s.writeInternalError(w, "load forked snippet", err)
		return
	}
	writeJSON(w, http.StatusCreated, forked)
}
