//go:build integration

package tests

import (
	"net/http"
	"os"
	"testing"
)

func TestIssuePRFiltersAndWikiSnippetsIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	_, baseURL := newSingleInstance(t, testURL)
	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, baseURL, "alice", "password12345")
	register(t, bob, baseURL, "bob", "password12345")

	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repositories", map[string]any{
		"name": "project", "visibility": "public", "defaultBranch": "main",
	}, &repo); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}

	// Create labels and two issues with different metadata.
	var bugLabel struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/labels", map[string]any{
		"name": "bug", "color": "ff0000",
	}, &bugLabel); status != http.StatusCreated {
		t.Fatalf("create label status = %d", status)
	}
	var issue1, issue2 issueResponse
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/issues", map[string]any{
		"title": "Crash on startup", "body": "stack trace",
	}, &issue1); status != http.StatusCreated {
		t.Fatalf("create issue1 status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/repos/alice/project/issues", map[string]any{
		"title": "Feature request", "body": "add dark mode",
	}, &issue2); status != http.StatusCreated {
		t.Fatalf("create issue2 status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/issues/1/labels", map[string]any{
		"labelId": bugLabel.ID,
	}, nil); status != http.StatusNoContent {
		t.Fatalf("add issue label status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/issues/1/assignees", map[string]any{
		"username": "bob",
	}, nil); status != http.StatusNoContent {
		t.Fatalf("add issue assignee status = %d", status)
	}

	// Filter issues by label, assignee, author, and text.
	var filtered struct {
		Issues []issueResponse `json:"issues"`
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/repos/alice/project/issues?label=bug", nil, &filtered); status != http.StatusOK || len(filtered.Issues) != 1 || filtered.Issues[0].Number != 1 {
		t.Fatalf("filter by label status=%d issues=%+v", status, filtered.Issues)
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/repos/alice/project/issues?assignee=bob", nil, &filtered); status != http.StatusOK || len(filtered.Issues) != 1 || filtered.Issues[0].Number != 1 {
		t.Fatalf("filter by assignee status=%d issues=%+v", status, filtered.Issues)
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/repos/alice/project/issues?author=bob", nil, &filtered); status != http.StatusOK || len(filtered.Issues) != 1 || filtered.Issues[0].Number != 2 {
		t.Fatalf("filter by author status=%d issues=%+v", status, filtered.Issues)
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/repos/alice/project/issues?q=dark", nil, &filtered); status != http.StatusOK || len(filtered.Issues) != 1 || filtered.Issues[0].Number != 2 {
		t.Fatalf("filter by text status=%d issues=%+v", status, filtered.Issues)
	}

	// Wiki revisions and search.
	if status := doJSON(t, alice, http.MethodPut, baseURL+"/api/v1/repos/alice/project/wiki/getting-started", map[string]any{
		"title": "Getting Started", "body": "first version",
	}, nil); status != http.StatusOK {
		t.Fatalf("put wiki v1 status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPut, baseURL+"/api/v1/repos/alice/project/wiki/getting-started", map[string]any{
		"title": "Getting Started", "body": "second version with keywords",
	}, nil); status != http.StatusOK {
		t.Fatalf("put wiki v2 status = %d", status)
	}
	var revisions struct {
		Revisions []struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"revisions"`
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/repos/alice/project/wiki/getting-started/revisions", nil, &revisions); status != http.StatusOK || len(revisions.Revisions) != 2 {
		t.Fatalf("wiki revisions status=%d body=%+v", status, revisions)
	}
	var wikiSearch struct {
		Pages []struct {
			Slug string `json:"slug"`
		} `json:"pages"`
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/repos/alice/project/wiki-search?q=keywords", nil, &wikiSearch); status != http.StatusOK || len(wikiSearch.Pages) != 1 || wikiSearch.Pages[0].Slug != "getting-started" {
		t.Fatalf("wiki search status=%d body=%+v", status, wikiSearch)
	}

	// Snippets: create, comment, revisions, fork.
	var snippet struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/snippets", map[string]any{
		"title": "hello", "filename": "main.go", "content": "package main", "visibility": "public",
	}, &snippet); status != http.StatusCreated {
		t.Fatalf("create snippet status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/snippets/"+snippet.ID+"/comments", map[string]any{
		"body": "nice snippet",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create snippet comment status = %d", status)
	}
	var snippetComments struct {
		Comments []struct {
			Body string `json:"body"`
		} `json:"comments"`
	}
	if status := doJSON(t, bob, http.MethodGet, baseURL+"/api/v1/snippets/"+snippet.ID+"/comments", nil, &snippetComments); status != http.StatusOK || len(snippetComments.Comments) != 1 {
		t.Fatalf("list snippet comments status=%d body=%+v", status, snippetComments)
	}
	if status := doJSON(t, alice, http.MethodPatch, baseURL+"/api/v1/snippets/"+snippet.ID, map[string]any{
		"content": "package main\n\nfunc main() {}",
	}, nil); status != http.StatusOK {
		t.Fatalf("update snippet status = %d", status)
	}
	var snippetRevisions struct {
		Revisions []struct {
			Content string `json:"content"`
		} `json:"revisions"`
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/snippets/"+snippet.ID+"/revisions", nil, &snippetRevisions); status != http.StatusOK || len(snippetRevisions.Revisions) != 2 {
		t.Fatalf("snippet revisions status=%d body=%+v", status, snippetRevisions)
	}
	var forked struct {
		ID           string `json:"id"`
		ForkedFromID string `json:"forkedFromId"`
	}
	if status := doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/snippets/"+snippet.ID+"/fork", map[string]any{}, &forked); status != http.StatusCreated || forked.ForkedFromID != snippet.ID {
		t.Fatalf("fork snippet status=%d body=%+v", status, forked)
	}

	// Instance settings: rename and disable registration.
	var settings struct {
		InstanceName        string `json:"instanceName"`
		RegistrationEnabled bool   `json:"registrationEnabled"`
	}
	if status := doJSON(t, alice, http.MethodPatch, baseURL+"/api/v1/admin/settings", map[string]any{
		"instanceName": "Renamed Forge", "registrationEnabled": false,
	}, &settings); status != http.StatusOK || settings.InstanceName != "Renamed Forge" || settings.RegistrationEnabled {
		t.Fatalf("update instance settings status=%d body=%+v", status, settings)
	}
	var instanceInfo struct {
		Name                string `json:"name"`
		RegistrationEnabled bool   `json:"registrationEnabled"`
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/instance", nil, &instanceInfo); status != http.StatusOK || instanceInfo.Name != "Renamed Forge" || instanceInfo.RegistrationEnabled {
		t.Fatalf("instance info status=%d body=%+v", status, instanceInfo)
	}
	// Registration must now be rejected for new users.
	carol := newSession(t)
	if status := doJSON(t, carol, http.MethodPost, baseURL+"/api/v1/auth/register", map[string]any{
		"username": "carol", "password": "password12345",
	}, nil); status != http.StatusForbidden {
		t.Fatalf("registration after disable status = %d, want 403", status)
	}
}
