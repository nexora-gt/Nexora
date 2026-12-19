//go:build integration

package tests

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

type repoDetail struct {
	URI           string   `json:"uri"`
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Visibility    string   `json:"visibility"`
	Stars         int      `json:"stars"`
	Topics        []string `json:"topics"`
	ViewerStarred bool     `json:"viewerStarred"`
}

func TestStarsTopicsSearchSessionsIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "DiscoverySocial", urlA)

	alice := newSession(t)
	bob := newSession(t)
	carol := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	register(t, bob, inst.url, "bob", "password12345")
	register(t, carol, inst.url, "carol", "password12345")

	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "project", "description": "widget toolkit", "visibility": "public", "defaultBranch": "main",
	}, &repo); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}

	// Topics: normalized, searchable, admin-only, and validated.
	if status := doJSON(t, bob, http.MethodPatch, inst.url+"/api/v1/repos/alice/project", map[string]any{
		"topics": []string{"git"},
	}, nil); status != http.StatusForbidden {
		t.Fatalf("non-admin topics update status = %d, want 403", status)
	}
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/repos/alice/project", map[string]any{
		"topics": []string{"Bad Topic!"},
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid topic status = %d, want 422", status)
	}
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/repos/alice/project", map[string]any{
		"topics": []string{"#Git", "federation", "git"},
	}, nil); status != http.StatusOK {
		t.Fatalf("set topics status = %d", status)
	}
	var detail repoDetail
	if status := doJSON(t, bob, http.MethodGet, inst.url+"/api/v1/repos/alice/project", nil, &detail); status != http.StatusOK {
		t.Fatalf("get repo status = %d", status)
	}
	if len(detail.Topics) != 2 || detail.Topics[0] != "federation" || detail.Topics[1] != "git" {
		t.Fatalf("repo topics = %+v", detail.Topics)
	}
	var explore struct {
		Repositories []repoResponse `json:"repositories"`
	}
	if status := doJSON(t, bob, http.MethodGet, inst.url+"/api/v1/explore/repositories?q=federation", nil, &explore); status != http.StatusOK || len(explore.Repositories) != 1 || explore.Repositories[0].Name != "project" {
		t.Fatalf("explore topic search status=%d repos=%+v", status, explore.Repositories)
	}

	// Stars: idempotent, visible to viewers, listed per user.
	var starStatus struct {
		Starred bool `json:"starred"`
		Count   int  `json:"count"`
	}
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/project/star", map[string]any{}, &starStatus); status != http.StatusOK || !starStatus.Starred || starStatus.Count != 1 {
		t.Fatalf("bob star status=%d resp=%+v", status, starStatus)
	}
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/project/star", map[string]any{}, &starStatus); status != http.StatusOK || starStatus.Count != 1 {
		t.Fatalf("duplicate star status=%d resp=%+v", status, starStatus)
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/repos/alice/project/star", nil, &starStatus); status != http.StatusOK || starStatus.Starred || starStatus.Count != 1 {
		t.Fatalf("anonymous star status=%d resp=%+v", status, starStatus)
	}
	if status := doJSON(t, bob, http.MethodGet, inst.url+"/api/v1/repos/alice/project", nil, &detail); status != http.StatusOK || !detail.ViewerStarred || detail.Stars != 1 {
		t.Fatalf("repo viewer star status=%d detail=%+v", status, detail)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/star", map[string]any{}, &starStatus); status != http.StatusOK || starStatus.Count != 2 {
		t.Fatalf("alice star status=%d resp=%+v", status, starStatus)
	}
	if status := doJSON(t, bob, http.MethodDelete, inst.url+"/api/v1/repos/alice/project/star", nil, &starStatus); status != http.StatusOK || starStatus.Starred || starStatus.Count != 1 {
		t.Fatalf("bob unstar status=%d resp=%+v", status, starStatus)
	}
	var starred struct {
		Repositories []repoResponse `json:"repositories"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/user/starred", nil, &starred); status != http.StatusOK || len(starred.Repositories) != 1 {
		t.Fatalf("alice starred list status=%d repos=%+v", status, starred.Repositories)
	}
	if status := doJSON(t, bob, http.MethodGet, inst.url+"/api/v1/user/starred", nil, &starred); status != http.StatusOK || len(starred.Repositories) != 0 {
		t.Fatalf("bob starred list status=%d repos=%+v", status, starred.Repositories)
	}
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/repos/alice/project/star", map[string]any{}, nil); status != http.StatusUnauthorized {
		t.Fatalf("anonymous star POST status = %d, want 401", status)
	}

	// Search: issues, users, repositories, and private visibility.
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/project/issues", map[string]any{
		"title": "Federation relay bug", "body": "searchable issue body",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create issue status = %d", status)
	}
	var privateRepo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "secret-project", "description": "private searchable notes", "visibility": "private",
	}, &privateRepo); status != http.StatusCreated {
		t.Fatalf("create private repo status = %d", status)
	}
	var search struct {
		Repositories []repoResponse `json:"repositories"`
		Issues       []struct {
			Kind            string `json:"kind"`
			Title           string `json:"title"`
			RepositoryOwner string `json:"repositoryOwner"`
			RepositoryName  string `json:"repositoryName"`
			Excerpt         string `json:"excerpt"`
		} `json:"issues"`
		Users []struct {
			Username    string `json:"username"`
			DisplayName string `json:"displayName"`
		} `json:"users"`
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/search?q=federation&type=all", nil, &search); status != http.StatusOK {
		t.Fatalf("global search status = %d", status)
	}
	if len(search.Repositories) != 1 || search.Repositories[0].Name != "project" {
		t.Fatalf("search repositories = %+v", search.Repositories)
	}
	if len(search.Issues) != 1 || search.Issues[0].Title != "Federation relay bug" || search.Issues[0].RepositoryName != "project" || !strings.Contains(search.Issues[0].Excerpt, "searchable") {
		t.Fatalf("search issues = %+v", search.Issues)
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/search?q=carol&type=users", nil, &search); status != http.StatusOK || len(search.Users) != 1 || search.Users[0].Username != "carol" {
		t.Fatalf("user search status=%d users=%+v", status, search.Users)
	}
	// Private repository is hidden from anonymous search but visible to its owner.
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/search?q=secret-project&type=repositories", nil, &search); status != http.StatusOK || len(search.Repositories) != 0 {
		t.Fatalf("anonymous private search status=%d repos=%+v", status, search.Repositories)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/search?q=secret-project&type=repositories", nil, &search); status != http.StatusOK || len(search.Repositories) != 1 {
		t.Fatalf("owner private search status=%d repos=%+v", status, search.Repositories)
	}
	if status := doJSON(t, bob, http.MethodGet, inst.url+"/api/v1/search?q=x&type=bogus", nil, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid search type status = %d, want 422", status)
	}

	// Repository archive blocks writes until unarchived.
	var archiveRepo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "archive-me", "visibility": "public", "defaultBranch": "main",
	}, &archiveRepo); status != http.StatusCreated {
		t.Fatalf("create archive repo status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/repos/alice/archive-me", map[string]any{
		"archived": true,
	}, nil); status != http.StatusOK {
		t.Fatalf("archive repo status = %d", status)
	}
	var archivedDetail repoDetail
	if status := doJSON(t, bob, http.MethodGet, inst.url+"/api/v1/repos/alice/archive-me", nil, &archivedDetail); status != http.StatusOK {
		t.Fatalf("get archived repo status = %d", status)
	}
	_ = archivedDetail
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/archive-me/issues", map[string]any{
		"title": "Should fail",
	}, nil); status != http.StatusForbidden {
		t.Fatalf("issue on archived repo status = %d, want 403", status)
	}
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/repos/alice/archive-me", map[string]any{
		"archived": false,
	}, nil); status != http.StatusOK {
		t.Fatalf("unarchive repo status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/archive-me/issues", map[string]any{
		"title": "Works again",
	}, nil); status != http.StatusCreated {
		t.Fatalf("issue after unarchive status = %d, want 201", status)
	}

	// Sessions: list, revoke another session, and revoke all other sessions.
	aliceSecond := loginSession(t, inst.url, "alice", "password12345")
	var sessionList struct {
		Sessions []struct {
			ID        string `json:"id"`
			Current   bool   `json:"current"`
			UserAgent string `json:"userAgent"`
		} `json:"sessions"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/user/sessions", nil, &sessionList); status != http.StatusOK || len(sessionList.Sessions) != 2 {
		t.Fatalf("alice sessions status=%d sessions=%+v", status, sessionList.Sessions)
	}
	currentCount := 0
	otherID := ""
	for _, session := range sessionList.Sessions {
		if session.Current {
			currentCount++
		} else {
			otherID = session.ID
		}
	}
	if currentCount != 1 || otherID == "" {
		t.Fatalf("unexpected session current flags: %+v", sessionList.Sessions)
	}
	if status := doJSON(t, bob, http.MethodDelete, inst.url+"/api/v1/user/sessions/"+otherID, nil, nil); status != http.StatusNotFound {
		t.Fatalf("bob revoking alice session status = %d, want 404", status)
	}
	if status := doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/user/sessions/"+otherID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("alice revoke second session status = %d", status)
	}
	if status := doJSON(t, aliceSecond, http.MethodGet, inst.url+"/api/v1/auth/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("revoked session auth/me status = %d, want 401", status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/auth/me", nil, nil); status != http.StatusOK {
		t.Fatalf("current session auth/me status = %d, want 200", status)
	}
	third := loginSession(t, inst.url, "alice", "password12345")
	var revokeOthers struct {
		Revoked int `json:"revoked"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/user/sessions/revoke-others", map[string]any{}, &revokeOthers); status != http.StatusOK || revokeOthers.Revoked != 1 {
		t.Fatalf("revoke others status=%d resp=%+v", status, revokeOthers)
	}
	if status := doJSON(t, third, http.MethodGet, inst.url+"/api/v1/auth/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("third session auth/me status = %d, want 401", status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/auth/me", nil, nil); status != http.StatusOK {
		t.Fatalf("kept session auth/me status = %d, want 200", status)
	}
}
