package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

type searchIssueItem struct {
	ID              string    `json:"id"`
	URI             string    `json:"uri"`
	Kind            string    `json:"kind"`
	Number          int       `json:"number"`
	Title           string    `json:"title"`
	Excerpt         string    `json:"excerpt"`
	State           string    `json:"state"`
	Author          string    `json:"author"`
	RepositoryID    string    `json:"repositoryId"`
	RepositoryName  string    `json:"repositoryName"`
	RepositoryOwner string    `json:"repositoryOwner"`
	RepositoryURI   string    `json:"repositoryUri"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

type searchUserItem struct {
	ID          string `json:"id"`
	URI         string `json:"uri"`
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	Bio         string `json:"bio"`
	AvatarURL   string `json:"avatarUrl"`
	Domain      string `json:"domain"`
}

func searchLikePattern(q string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + strings.ToLower(replacer.Replace(strings.TrimSpace(q))) + "%"
}

func searchExcerpt(body string) string {
	cleaned := strings.Join(strings.Fields(body), " ")
	if len(cleaned) <= 240 {
		return cleaned
	}
	return cleaned[:240] + "…"
}

func (s *Server) handleGlobalSearch(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	searchType := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("type")))
	if searchType == "" {
		searchType = "all"
	}
	if searchType != "all" && searchType != "repositories" && searchType != "issues" && searchType != "users" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "type must be all, repositories, issues, or users")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 15
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	actorID := ""
	if state, ok := s.optionalActorForAPI(w, r); !ok {
		return
	} else if state.Actor != nil {
		actorID = state.Actor.ID
	}

	response := map[string]any{
		"query": query,
		"type":  searchType,
	}
	if query == "" {
		response["repositories"] = []any{}
		response["issues"] = []any{}
		response["users"] = []any{}
		writeJSON(w, http.StatusOK, response)
		return
	}

	if searchType == "all" || searchType == "repositories" {
		repos, err := s.repos.Search(r.Context(), actorID, query, limit, offset)
		if err != nil {
			s.writeInternalError(w, "search repositories", err)
			return
		}
		response["repositories"] = repos
	}
	if searchType == "all" || searchType == "issues" {
		pattern := searchLikePattern(query)
		rows, err := s.db.Pool.Query(r.Context(), `
			SELECT id::text, uri, kind, number, title, body, state, author, repository_id::text,
			       repository_name, repository_owner, repository_uri, created_at, updated_at
			FROM (
				SELECT i.id, i.uri, 'issue' AS kind, i.number, i.title, i.body, i.state,
				       i.author_actor_uri AS author, r.id AS repository_id,
				       r.name AS repository_name, a.username AS repository_owner, r.uri AS repository_uri,
				       i.created_at, i.updated_at
				FROM issues i
				JOIN repositories r ON r.id = i.repository_id
				JOIN actors a ON a.id = r.owner_actor_id
				WHERE i.deleted_at IS NULL AND r.deleted_at IS NULL
				  AND (r.visibility = 'public'
				       OR (NULLIF($2, '') IS NOT NULL AND (
				           r.owner_actor_id = NULLIF($2, '')::uuid
				           OR EXISTS (SELECT 1 FROM repository_members m WHERE m.repository_id = r.id AND m.actor_id = NULLIF($2, '')::uuid)
				           OR r.owner_actor_id IN (SELECT org_actor_id FROM organization_members WHERE actor_id = NULLIF($2, '')::uuid)
				       )))
				  AND (lower(i.title) LIKE $1 ESCAPE '\' OR lower(i.body) LIKE $1 ESCAPE '\')
				UNION ALL
				SELECT p.id, p.uri, 'pull_request' AS kind, p.number, p.title, p.body, p.state,
				       p.author_actor_uri AS author, r.id AS repository_id,
				       r.name AS repository_name, a.username AS repository_owner, r.uri AS repository_uri,
				       p.created_at, p.updated_at
				FROM pull_requests p
				JOIN repositories r ON r.id = p.repository_id
				JOIN actors a ON a.id = r.owner_actor_id
				WHERE r.deleted_at IS NULL
				  AND (r.visibility = 'public'
				       OR (NULLIF($2, '') IS NOT NULL AND (
				           r.owner_actor_id = NULLIF($2, '')::uuid
				           OR EXISTS (SELECT 1 FROM repository_members m WHERE m.repository_id = r.id AND m.actor_id = NULLIF($2, '')::uuid)
				           OR r.owner_actor_id IN (SELECT org_actor_id FROM organization_members WHERE actor_id = NULLIF($2, '')::uuid)
				       )))
				  AND (lower(p.title) LIKE $1 ESCAPE '\' OR lower(p.body) LIKE $1 ESCAPE '\')
			) matches
			ORDER BY updated_at DESC
			LIMIT $3 OFFSET $4`, pattern, actorID, limit, offset)
		if err != nil {
			s.writeInternalError(w, "search issues", err)
			return
		}
		items := []searchIssueItem{}
		for rows.Next() {
			var item searchIssueItem
			var body string
			if err := rows.Scan(&item.ID, &item.URI, &item.Kind, &item.Number, &item.Title, &body, &item.State,
				&item.Author, &item.RepositoryID, &item.RepositoryName, &item.RepositoryOwner, &item.RepositoryURI,
				&item.CreatedAt, &item.UpdatedAt); err != nil {
				rows.Close()
				s.writeInternalError(w, "scan issue search results", err)
				return
			}
			item.Excerpt = searchExcerpt(body)
			items = append(items, item)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			s.writeInternalError(w, "search issues", err)
			return
		}
		response["issues"] = items
	}
	if searchType == "all" || searchType == "users" {
		pattern := searchLikePattern(query)
		rows, err := s.db.Pool.Query(r.Context(), `
			SELECT id::text, uri, username, display_name, bio, avatar_url, instance_domain
			FROM actors
			WHERE kind = 'local' AND deleted_at IS NULL
			  AND (lower(username) LIKE $1 ESCAPE '\'
			       OR lower(display_name) LIKE $1 ESCAPE '\'
			       OR lower(bio) LIKE $1 ESCAPE '\')
			ORDER BY username
			LIMIT $2 OFFSET $3`, pattern, limit, offset)
		if err != nil {
			s.writeInternalError(w, "search users", err)
			return
		}
		users := []searchUserItem{}
		for rows.Next() {
			var user searchUserItem
			if err := rows.Scan(&user.ID, &user.URI, &user.Username, &user.DisplayName, &user.Bio, &user.AvatarURL, &user.Domain); err != nil {
				rows.Close()
				s.writeInternalError(w, "scan user search results", err)
				return
			}
			users = append(users, user)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			s.writeInternalError(w, "search users", err)
			return
		}
		response["users"] = users
	}
	writeJSON(w, http.StatusOK, response)
}
