//go:build integration

package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWikiDiffCommentsReviewsAndProfileIntegration(t *testing.T) {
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
	// Private repo owned by Alice must be visible to Alice on her profile, not to Bob.
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repositories", map[string]any{
		"name": "secret", "visibility": "private", "defaultBranch": "main",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create private repo status = %d", status)
	}
	var aliceProfile struct {
		Repositories []repoResponse `json:"repositories"`
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/users/alice", nil, &aliceProfile); status != http.StatusOK || len(aliceProfile.Repositories) != 2 {
		t.Fatalf("alice profile repos status=%d count=%d", status, len(aliceProfile.Repositories))
	}
	var bobView struct {
		Repositories []repoResponse `json:"repositories"`
	}
	if status := doJSON(t, bob, http.MethodGet, baseURL+"/api/v1/users/alice", nil, &bobView); status != http.StatusOK || len(bobView.Repositories) != 1 {
		t.Fatalf("bob view of alice profile status=%d count=%d", status, len(bobView.Repositories))
	}

	// Push a branch and create a PR, review, and issue.
	aliceToken := createToken(t, alice, baseURL, "git")
	work := filepath.Join(t.TempDir(), "work")
	runGit(t, "", "init", "-b", "main", work)
	runGit(t, work, "config", "user.name", "Alice")
	runGit(t, work, "config", "user.email", "alice@example.com")
	writeFile(t, filepath.Join(work, "README.md"), "# Project\n")
	runGit(t, work, "add", "README.md")
	runGit(t, work, "commit", "-m", "initial")
	runGit(t, work, "remote", "add", "origin", withCredentials(repo.CloneURL, "alice", aliceToken))
	runGit(t, work, "push", "-u", "origin", "main")
	runGit(t, work, "checkout", "-b", "feature")
	writeFile(t, filepath.Join(work, "feature.txt"), "feature\n")
	runGit(t, work, "add", "feature.txt")
	runGit(t, work, "commit", "-m", "feature")
	runGit(t, work, "push", "-u", "origin", "feature")

	var pull prResponse
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls", map[string]any{
		"title": "Feature", "body": "body", "sourceRef": "feature", "targetRef": "main",
	}, &pull); status != http.StatusCreated {
		t.Fatalf("create PR status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls/1/reviews", map[string]any{
		"state": "approved", "body": "LGTM",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create review status = %d", status)
	}
	var reviews struct {
		Reviews []struct {
			State string `json:"state"`
		} `json:"reviews"`
	}
	if status := doJSON(t, bob, http.MethodGet, baseURL+"/api/v1/repos/alice/project/pulls/1/reviews", nil, &reviews); status != http.StatusOK || len(reviews.Reviews) != 1 {
		t.Fatalf("list reviews status=%d body=%+v", status, reviews)
	}

	var issue issueResponse
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/issues", map[string]any{
		"title": "Issue", "body": "body",
	}, &issue); status != http.StatusCreated {
		t.Fatalf("create issue status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/repos/alice/project/issues/1/comments", map[string]any{
		"body": "hello",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create issue comment status = %d", status)
	}
	var comments struct {
		Comments []struct {
			Body string `json:"body"`
		} `json:"comments"`
	}
	if status := doJSON(t, bob, http.MethodGet, baseURL+"/api/v1/repos/alice/project/issues/1/comments", nil, &comments); status != http.StatusOK || len(comments.Comments) != 1 {
		t.Fatalf("list issue comments status=%d body=%+v", status, comments)
	}

	// Wiki revision diff.
	if status := doJSON(t, alice, http.MethodPut, baseURL+"/api/v1/repos/alice/project/wiki/guide", map[string]any{
		"title": "Guide", "body": "line one\nline two",
	}, nil); status != http.StatusOK {
		t.Fatalf("wiki v1 status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPut, baseURL+"/api/v1/repos/alice/project/wiki/guide", map[string]any{
		"title": "Guide", "body": "line one\nline two changed",
	}, nil); status != http.StatusOK {
		t.Fatalf("wiki v2 status = %d", status)
	}
	var revisions struct {
		Revisions []struct {
			ID string `json:"id"`
		} `json:"revisions"`
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/repos/alice/project/wiki/guide/revisions", nil, &revisions); status != http.StatusOK || len(revisions.Revisions) != 2 {
		t.Fatalf("wiki revisions status=%d body=%+v", status, revisions)
	}
	var diff struct {
		Diff string `json:"diff"`
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/repos/alice/project/wiki/guide/revisions/"+revisions.Revisions[0].ID+"/diff", nil, &diff); status != http.StatusOK || !strings.Contains(diff.Diff, "line two changed") {
		t.Fatalf("wiki diff status=%d body=%+v", status, diff)
	}

	// Snippet comment edit.
	var snippet struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/snippets", map[string]any{
		"title": "snip", "content": "code", "visibility": "public",
	}, &snippet); status != http.StatusCreated {
		t.Fatalf("create snippet status = %d", status)
	}
	var snippetComment struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/snippets/"+snippet.ID+"/comments", map[string]any{
		"body": "first",
	}, &snippetComment); status != http.StatusCreated {
		t.Fatalf("create snippet comment status = %d", status)
	}
	var editedComment struct {
		Body string `json:"body"`
	}
	if status := doJSON(t, bob, http.MethodPatch, baseURL+"/api/v1/snippets/"+snippet.ID+"/comments/"+snippetComment.ID, map[string]any{
		"body": "edited",
	}, &editedComment); status != http.StatusOK || editedComment.Body != "edited" {
		t.Fatalf("edit snippet comment status=%d body=%+v", status, editedComment)
	}
}

func TestActorEventsAndIssueCreatePayloadFederation(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, urlB := createFederationTestDatabases(t, testURL)
	instA := newFedInstance(t, "A", urlA)
	instB := newFedInstance(t, "B", urlB)
	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, instA.url, "alice", "password12345")
	register(t, bob, instB.url, "bob", "password12345")

	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/repositories", map[string]any{
		"name": "forge", "visibility": "public", "defaultBranch": "main",
	}, &repo); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}
	// Alice creates a label and milestone on A.
	var label struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/repos/alice/forge/labels", map[string]any{
		"name": "bug", "color": "ff0000",
	}, &label); status != http.StatusCreated {
		t.Fatalf("create label status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/repos/alice/forge/milestones", map[string]any{
		"title": "v1.0",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create milestone status = %d", status)
	}

	// Bob sends issue.create with labels, assignees, and milestone.
	payload, _ := json.Marshal(map[string]any{
		"title": "Federated issue", "body": "from B",
		"labels": []string{"bug"}, "assignees": []string{"alice"}, "milestone": "v1.0",
	})
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type": "issue.create", "object": repo.URI, "payload": json.RawMessage(payload),
	}, nil); status != http.StatusAccepted {
		t.Fatalf("issue.create activity status = %d", status)
	}
	waitFor(t, "A receives federated issue with metadata", func() bool {
		var issue struct {
			Labels []struct {
				Name string `json:"name"`
			} `json:"labels"`
			Assignees []string `json:"assignees"`
			Milestone *struct {
				Title string `json:"title"`
			} `json:"milestone"`
		}
		code := doJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/forge/issues/1", nil, &issue)
		return code == http.StatusOK && len(issue.Labels) == 1 && issue.Labels[0].Name == "bug" &&
			len(issue.Assignees) == 1 && issue.Milestone != nil && issue.Milestone.Title == "v1.0"
	})

	// Bob's registration on B emits actor.create; A should accept it if it has a target (no-op) and
	// actor.update from Alice should be delivered to instances that interacted with her.
	if status := doJSON(t, alice, http.MethodPatch, instA.url+"/api/v1/user", map[string]any{
		"displayName": "Alice Updated", "bio": "new bio",
	}, nil); status != http.StatusOK {
		t.Fatalf("update profile status = %d", status)
	}
	// B has interacted with A via inbox events from A? B sent activities to A, so A has no
	// inbox event from B for Alice. Verify actor.update was queued without error.
	var count int
	_ = instA.db.Pool.QueryRow(context.Background(), `SELECT count(*) FROM outbox_events WHERE event_type = 'actor.update'`).Scan(&count)
	if count == 0 {
		t.Fatal("expected actor.update outbox event")
	}
}
