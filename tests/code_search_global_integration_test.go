//go:build integration

package tests

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestGlobalCodeSearchIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "GlobalCodeSearch", urlA)
	alice := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	aliceToken := createToken(t, alice, inst.url, "alice-git")

	var publicRepo, privateRepo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "public", "visibility": "public", "defaultBranch": "main",
	}, &publicRepo); status != http.StatusCreated {
		t.Fatalf("create public repo status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "private", "visibility": "private", "defaultBranch": "main",
	}, &privateRepo); status != http.StatusCreated {
		t.Fatalf("create private repo status = %d", status)
	}
	seed := func(cloneURL, fileName, content string) {
		work := filepath.Join(t.TempDir(), "work")
		runGit(t, "", "init", "-b", "main", work)
		runGit(t, work, "config", "user.name", "Alice")
		runGit(t, work, "config", "user.email", "alice@example.com")
		writeFile(t, filepath.Join(work, fileName), content)
		runGit(t, work, "add", fileName)
		runGit(t, work, "commit", "-m", "seed")
		runGit(t, work, "remote", "add", "origin", withCredentials(cloneURL, "alice", aliceToken))
		runGit(t, work, "push", "-u", "origin", "main")
	}
	seed(publicRepo.CloneURL, "public.txt", "public NEEDLE_TOKEN line\n")
	seed(privateRepo.CloneURL, "private.txt", "private NEEDLE_TOKEN line\n")

	var results struct {
		Results []struct {
			RepositoryOwner string `json:"repositoryOwner"`
			RepositoryName  string `json:"repositoryName"`
			Path            string `json:"path"`
			Line            int    `json:"line"`
			Text            string `json:"text"`
		} `json:"results"`
	}
	anon := newSession(t)
	if status := doJSON(t, anon, http.MethodGet, inst.url+"/api/v1/search/code?q=NEEDLE_TOKEN", nil, &results); status != http.StatusOK {
		t.Fatalf("anonymous code search status = %d", status)
	}
	if len(results.Results) != 1 || results.Results[0].RepositoryName != "public" || results.Results[0].Path != "public.txt" || results.Results[0].Line != 1 {
		t.Fatalf("anonymous code search results = %+v", results.Results)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/search/code?q=NEEDLE_TOKEN", nil, &results); status != http.StatusOK {
		t.Fatalf("owner code search status = %d", status)
	}
	if len(results.Results) != 2 {
		t.Fatalf("owner code search results count = %d, want 2: %+v", len(results.Results), results.Results)
	}
	if status := doJSON(t, anon, http.MethodGet, inst.url+"/api/v1/search/code", nil, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("empty code search query status = %d, want 422", status)
	}
}
