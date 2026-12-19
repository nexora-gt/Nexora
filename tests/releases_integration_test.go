//go:build integration

package tests

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

type releaseResponse struct {
	ID          string `json:"id"`
	TagName     string `json:"tagName"`
	Name        string `json:"name"`
	Body        string `json:"body"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	Author      string `json:"author"`
	PublishedAt string `json:"publishedAt"`
}

func TestReleasesIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "Releases", urlA)

	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	register(t, bob, inst.url, "bob", "password12345")
	aliceToken := createToken(t, alice, inst.url, "alice-git")

	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "project", "visibility": "public", "defaultBranch": "main",
	}, &repo); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}
	work := filepath.Join(t.TempDir(), "work")
	runGit(t, "", "init", "-b", "main", work)
	runGit(t, work, "config", "user.name", "Alice")
	runGit(t, work, "config", "user.email", "alice@example.com")
	writeFile(t, filepath.Join(work, "README.md"), "# Project\n")
	runGit(t, work, "add", "README.md")
	runGit(t, work, "commit", "-m", "initial commit")
	runGit(t, work, "tag", "v1.0.0")
	runGit(t, work, "tag", "v1.1.0-beta")
	runGit(t, work, "remote", "add", "origin", withCredentials(repo.CloneURL, "alice", aliceToken))
	runGit(t, work, "push", "-u", "origin", "main", "--tags")

	// Missing tag is rejected.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/releases", map[string]any{
		"tagName": "v9.9.9", "name": "Missing",
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("missing tag release status = %d, want 422", status)
	}
	// Non-writer cannot create releases.
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/project/releases", map[string]any{
		"tagName": "v1.0.0",
	}, nil); status != http.StatusForbidden {
		t.Fatalf("non-writer release status = %d, want 403", status)
	}

	var v1 releaseResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/releases", map[string]any{
		"tagName": "v1.0.0", "name": "Version 1.0.0", "body": "First release notes",
	}, &v1); status != http.StatusCreated {
		t.Fatalf("create release status = %d", status)
	}
	if v1.TagName != "v1.0.0" || v1.PublishedAt == "" || v1.Author != alice.actor.Actor.URI || v1.Draft {
		t.Fatalf("unexpected release: %+v", v1)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/releases", map[string]any{
		"tagName": "v1.0.0", "name": "Duplicate",
	}, nil); status != http.StatusConflict {
		t.Fatalf("duplicate tag release status = %d, want 409", status)
	}

	var draft releaseResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/releases", map[string]any{
		"tagName": "v1.1.0-beta", "name": "Beta", "body": "draft notes", "draft": true, "prerelease": true,
	}, &draft); status != http.StatusCreated || !draft.Draft || !draft.Prerelease || draft.PublishedAt != "" {
		t.Fatalf("create draft release status=%d release=%+v", status, draft)
	}

	// Anonymous readers only see published releases.
	var list struct {
		Releases []releaseResponse `json:"releases"`
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/repos/alice/project/releases", nil, &list); status != http.StatusOK || len(list.Releases) != 1 || list.Releases[0].TagName != "v1.0.0" {
		t.Fatalf("anonymous release list status=%d list=%+v", status, list.Releases)
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/repos/alice/project/releases?includeDrafts=1", nil, nil); status != http.StatusForbidden {
		t.Fatalf("anonymous includeDrafts status = %d, want 403", status)
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/repos/alice/project/releases/"+draft.ID, nil, nil); status != http.StatusNotFound {
		t.Fatalf("anonymous draft get status = %d, want 404", status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/releases?includeDrafts=1", nil, &list); status != http.StatusOK || len(list.Releases) != 2 {
		t.Fatalf("writer includeDrafts status=%d list=%+v", status, list.Releases)
	}
	var fetched releaseResponse
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/releases/"+v1.ID, nil, &fetched); status != http.StatusOK || fetched.Body != "First release notes" {
		t.Fatalf("get release status=%d release=%+v", status, fetched)
	}

	// Publish the draft and rename it.
	var published releaseResponse
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/repos/alice/project/releases/"+draft.ID, map[string]any{
		"draft": false, "name": "Beta 1.1",
	}, &published); status != http.StatusOK || published.Draft || published.PublishedAt == "" || published.Name != "Beta 1.1" {
		t.Fatalf("publish release status=%d release=%+v", status, published)
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/repos/alice/project/releases", nil, &list); status != http.StatusOK || len(list.Releases) != 2 {
		t.Fatalf("public release list after publish status=%d list=%+v", status, list.Releases)
	}

	if status := doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/repos/alice/project/releases/"+v1.ID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete release status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/releases/"+v1.ID, nil, nil); status != http.StatusNotFound {
		t.Fatalf("get deleted release status = %d, want 404", status)
	}

	// Protected tags reject matching tag pushes; non-admin cannot configure them.
	if status := doJSON(t, bob, http.MethodPut, inst.url+"/api/v1/repos/alice/project/tag-protections", map[string]any{
		"pattern": "release-*",
	}, nil); status != http.StatusForbidden {
		t.Fatalf("non-admin tag protection status = %d, want 403", status)
	}
	if status := doJSON(t, alice, http.MethodPut, inst.url+"/api/v1/repos/alice/project/tag-protections", map[string]any{
		"pattern": "release-*",
	}, nil); status != http.StatusOK {
		t.Fatalf("set tag protection status = %d", status)
	}
	runGit(t, work, "tag", "release-1.0")
	if out, err := gitCommand(t, work, "push", "origin", "release-1.0").CombinedOutput(); err == nil {
		t.Fatalf("protected tag push unexpectedly succeeded:\n%s", out)
	}
	runGit(t, work, "tag", "dev-1.0")
	runGit(t, work, "push", "origin", "dev-1.0")
	var tagList struct {
		Protections []struct {
			Pattern string `json:"pattern"`
		} `json:"protections"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/tag-protections", nil, &tagList); status != http.StatusOK || len(tagList.Protections) != 1 || tagList.Protections[0].Pattern != "release-*" {
		t.Fatalf("list tag protections status=%d list=%+v", status, tagList.Protections)
	}
	if status := doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/repos/alice/project/tag-protections?pattern=release-*", nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete tag protection status = %d", status)
	}
	runGit(t, work, "push", "origin", "release-1.0")
}
