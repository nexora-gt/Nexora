//go:build integration

package tests

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

type notificationItem struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	Actor        string `json:"actor"`
	SubjectType  string `json:"subjectType"`
	SubjectURI   string `json:"subjectUri"`
	Title        string `json:"title"`
	Body         string `json:"body"`
	Read         bool   `json:"read"`
	RepositoryID string `json:"repositoryId"`
}

func listNotifications(t *testing.T, session *userSession, baseURL, query string) ([]notificationItem, int) {
	t.Helper()
	var out struct {
		Notifications []notificationItem `json:"notifications"`
		UnreadCount   int                `json:"unreadCount"`
	}
	code, err := fetchJSON(t, session, http.MethodGet, baseURL+"/api/v1/notifications"+query, &out)
	if err != nil || code != http.StatusOK {
		t.Fatalf("list notifications query=%q status=%d err=%v", query, code, err)
	}
	return out.Notifications, out.UnreadCount
}

func TestNotificationsIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "Notifications", urlA)

	alice := newSession(t)
	bob := newSession(t)
	carol := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	register(t, bob, inst.url, "bob", "password12345")
	register(t, carol, inst.url, "carol", "password12345")
	aliceToken := createToken(t, alice, inst.url, "alice-git")
	bobToken := createToken(t, bob, inst.url, "bob-git")

	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "project", "visibility": "public", "defaultBranch": "main",
	}, &repo); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}
	// bob needs write access for PR creation and review notifications later.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/members", map[string]any{
		"username": "bob", "role": "write",
	}, nil); status != http.StatusNoContent {
		t.Fatalf("add bob member status = %d", status)
	}

	// Push an initial commit to the repository.
	work := filepath.Join(t.TempDir(), "work")
	runGit(t, "", "init", "-b", "main", work)
	runGit(t, work, "config", "user.name", "Alice")
	runGit(t, work, "config", "user.email", "alice@example.com")
	writeFile(t, filepath.Join(work, "README.md"), "# Project\n")
	runGit(t, work, "add", "README.md")
	runGit(t, work, "commit", "-m", "initial commit")
	runGit(t, work, "remote", "add", "origin", withCredentials(repo.CloneURL, "alice", aliceToken))
	runGit(t, work, "push", "-u", "origin", "main")

	// Bob opens an issue mentioning carol.
	var issue issueResponse
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/project/issues", map[string]any{
		"title": "Bug report", "body": "cc @carol please look",
	}, &issue); status != http.StatusCreated {
		t.Fatalf("create issue status = %d", status)
	}
	ownerItems, ownerUnread := listNotifications(t, alice, inst.url, "")
	if len(ownerItems) != 1 || ownerItems[0].Type != "issue.create" || ownerItems[0].Actor != bob.actor.Actor.URI || ownerUnread != 1 {
		t.Fatalf("alice notifications after issue create = %+v unread=%d", ownerItems, ownerUnread)
	}
	carolItems, _ := listNotifications(t, carol, inst.url, "?unread=1")
	if len(carolItems) != 1 || carolItems[0].Type != "mention" || carolItems[0].Actor != bob.actor.Actor.URI {
		t.Fatalf("carol mention notifications = %+v", carolItems)
	}
	bobItems, _ := listNotifications(t, bob, inst.url, "")
	if len(bobItems) != 0 {
		t.Fatalf("bob should not be notified of own issue: %+v", bobItems)
	}

	// Alice comments mentioning carol; bob (issue author) and carol (mentioned) both get notified.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/issues/1/comments", map[string]any{
		"body": "thanks @carol",
	}, nil); status != http.StatusCreated {
		t.Fatalf("alice comment status = %d", status)
	}
	bobItems, _ = listNotifications(t, bob, inst.url, "")
	if len(bobItems) != 1 || bobItems[0].Type != "issue.comment" || bobItems[0].Actor != alice.actor.Actor.URI {
		t.Fatalf("bob comment notification = %+v", bobItems)
	}
	carolItems, _ = listNotifications(t, carol, inst.url, "")
	if len(carolItems) != 2 || carolItems[0].Type != "mention" || carolItems[0].Actor != alice.actor.Actor.URI {
		t.Fatalf("carol mention after comment = %+v", carolItems)
	}

	// Mark one read and unread count updates; read-all clears the rest; delete removes one.
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/notifications/"+bobItems[0].ID+"/read", map[string]any{}, nil); status != http.StatusNoContent {
		t.Fatalf("mark notification read status = %d", status)
	}
	_, bobUnread := listNotifications(t, bob, inst.url, "")
	if bobUnread != 0 {
		t.Fatalf("bob unread count after read = %d", bobUnread)
	}
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/notifications/read-all", map[string]any{}, nil); status != http.StatusOK {
		t.Fatalf("read-all status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodDelete, inst.url+"/api/v1/notifications/"+bobItems[0].ID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete notification status = %d", status)
	}
	var count struct {
		UnreadCount int `json:"unreadCount"`
	}
	if status := doJSON(t, bob, http.MethodGet, inst.url+"/api/v1/notifications/unread-count", nil, &count); status != http.StatusOK || count.UnreadCount != 0 {
		t.Fatalf("unread-count status=%d count=%d", status, count.UnreadCount)
	}
	// Another user cannot mark bob's notifications.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/notifications/"+ownerItems[0].ID+"/read", map[string]any{}, nil); status != http.StatusNoContent {
		t.Fatalf("alice mark own notification status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/notifications/"+ownerItems[0].ID+"/read", map[string]any{}, nil); status != http.StatusNotFound {
		t.Fatalf("bob marking alice notification status = %d, want 404", status)
	}

	// PR lifecycle notifications: create -> owner, review -> author, merge -> author.
	runGit(t, work, "checkout", "-b", "feature/notify")
	writeFile(t, filepath.Join(work, "feature.txt"), "feature\n")
	runGit(t, work, "add", "feature.txt")
	runGit(t, work, "commit", "-m", "add feature")
	runGit(t, work, "push", "-u", "origin", "feature/notify")
	var pr prResponse
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls", map[string]any{
		"title": "Add feature", "body": "please review @alice", "sourceRef": "feature/notify", "targetRef": "main",
	}, &pr); status != http.StatusCreated {
		t.Fatalf("create PR status = %d", status)
	}
	ownerItems, _ = listNotifications(t, alice, inst.url, "")
	foundPRCreate := false
	for _, item := range ownerItems {
		if item.Type == "pull_request.create" && item.Actor == bob.actor.Actor.URI {
			foundPRCreate = true
		}
	}
	if !foundPRCreate {
		t.Fatalf("alice missing pull_request.create notification: %+v", ownerItems)
	}

	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/reviews", map[string]any{
		"state": "approved", "body": "looks good",
	}, nil); status != http.StatusCreated {
		t.Fatalf("review PR status = %d", status)
	}
	bobItems, _ = listNotifications(t, bob, inst.url, "")
	foundReview := false
	for _, item := range bobItems {
		if item.Type == "pull_request.review" && item.Actor == alice.actor.Actor.URI {
			foundReview = true
		}
	}
	if !foundReview {
		t.Fatalf("bob missing pull_request.review notification: %+v", bobItems)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/merge", map[string]any{}, &pr); status != http.StatusOK {
		t.Fatalf("merge PR status = %d", status)
	}
	bobItems, _ = listNotifications(t, bob, inst.url, "")
	foundMerge := false
	for _, item := range bobItems {
		if item.Type == "pull_request.merge" && item.Actor == alice.actor.Actor.URI {
			foundMerge = true
		}
	}
	if !foundMerge {
		t.Fatalf("bob missing pull_request.merge notification: %+v", bobItems)
	}
	_ = bobToken
}
