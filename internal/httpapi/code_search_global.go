package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"nexora.dev/nexora/internal/repository"
)

type globalCodeSearchResult struct {
	RepositoryID    string `json:"repositoryId"`
	RepositoryOwner string `json:"repositoryOwner"`
	RepositoryName  string `json:"repositoryName"`
	RepositoryURI   string `json:"repositoryUri"`
	DefaultBranch   string `json:"defaultBranch"`
	Path            string `json:"path"`
	Line            int    `json:"line"`
	Text            string `json:"text"`
	Kind            string `json:"kind"`
}

func (s *Server) handleGlobalCodeSearch(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "q query parameter is required")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	state, ok := s.optionalActorForAPI(w, r)
	if !ok {
		return
	}
	actorID := ""
	if state.Actor != nil {
		actorID = state.Actor.ID
	}
	reposById := map[string]repository.Repository{}
	addRepos := func(items []repository.Repository) {
		for _, repo := range items {
			reposById[repo.ID] = repo
		}
	}
	publicRepos, err := s.repos.ListPublic(r.Context(), 50, 0)
	if err != nil {
		s.writeInternalError(w, "list repositories for code search", err)
		return
	}
	addRepos(publicRepos)
	if actorID != "" {
		accessible, err := s.repos.ListAccessible(r.Context(), actorID)
		if err != nil {
			s.writeInternalError(w, "list accessible repositories for code search", err)
			return
		}
		addRepos(accessible)
	}
	repos := make([]repository.Repository, 0, len(reposById))
	for _, repo := range reposById {
		repos = append(repos, repo)
		if len(repos) >= 25 {
			break
		}
	}
	results := []globalCodeSearchResult{}
	for _, repo := range repos {
		if len(results) >= limit {
			break
		}
		codeResults, err := s.repos.BareRepo(repo.ID).SearchCode(r.Context(), repo.DefaultBranch, query, limit-len(results))
		if err != nil {
			continue
		}
		for _, item := range codeResults {
			results = append(results, globalCodeSearchResult{
				RepositoryID:    repo.ID,
				RepositoryOwner: repo.Owner.Username,
				RepositoryName:  repo.Name,
				RepositoryURI:   repo.URI,
				DefaultBranch:   repo.DefaultBranch,
				Path:            item.Path,
				Line:            item.Line,
				Text:            item.Text,
				Kind:            item.Kind,
			})
			if len(results) >= limit {
				break
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"query": query, "results": results})
}
