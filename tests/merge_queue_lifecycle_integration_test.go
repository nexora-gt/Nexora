//go:build integration

package tests

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestMergeQueueIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "MergeQueue", urlA)
	alice := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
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
	runGit(t, work, "remote", "add", "origin", withCredentials(repo.CloneURL, "alice", aliceToken))
	runGit(t, work, "push", "-u", "origin", "main")
	runGit(t, work, "checkout", "-b", "feature/queue")
	writeFile(t, filepath.Join(work, "queue.txt"), "queued change\n")
	runGit(t, work, "add", "queue.txt")
	runGit(t, work, "commit", "-m", "queued feature")
	runGit(t, work, "push", "-u", "origin", "feature/queue")
	var pr prResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls", map[string]any{
		"title": "Queued PR", "sourceRef": "feature/queue", "targetRef": "main",
	}, &pr); status != http.StatusCreated {
		t.Fatalf("create PR status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPut, inst.url+"/api/v1/repos/alice/project/branch-protections", map[string]any{
		"pattern": "main", "requiredApprovals": 0, "requiredChecks": []string{"ci/build"},
	}, nil); status != http.StatusOK {
		t.Fatalf("set branch protection status = %d", status)
	}
	var entry struct {
		PullRequestID string `json:"pullRequestId"`
		Status        string `json:"status"`
		Method        string `json:"method"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/merge-queue", map[string]any{
		"method": "squash",
	}, &entry); status != http.StatusOK || entry.Status != "queued" || entry.Method != "squash" {
		t.Fatalf("enqueue merge status=%d entry=%+v", status, entry)
	}
	var queue struct {
		Entries []struct {
			Number int `json:"number"`
		} `json:"entries"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/merge-queue", nil, &queue); status != http.StatusOK || len(queue.Entries) != 1 || queue.Entries[0].Number != 1 {
		t.Fatalf("list merge queue status=%d queue=%+v", status, queue.Entries)
	}
	// Still open while the required check is missing.
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/pulls/1", nil, &pr); status != http.StatusOK || pr.State != "open" {
		t.Fatalf("PR before check status=%d pr=%+v", status, pr)
	}
	headSHA := pr.HeadSHA
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/commits/"+headSHA+"/statuses", map[string]any{
		"context": "ci/build", "state": "success", "description": "green",
	}, nil); status != http.StatusCreated {
		t.Fatalf("post status status = %d", status)
	}
	var mergedDetail fedPull
	waitFor(t, "merge queue merges PR after check success", func() bool {
		var detail fedPull
		code, err := fetchJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/pulls/1", &detail)
		if err != nil || code != http.StatusOK {
			return false
		}
		mergedDetail = detail
		return detail.State == "merged"
	})
	if mergedDetail.MergeMethod != "squash" {
		t.Fatalf("merge method = %q, want squash", mergedDetail.MergeMethod)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/merge-queue", nil, &queue); status != http.StatusOK || len(queue.Entries) != 0 {
		t.Fatalf("queue after merge status=%d entries=%+v", status, queue.Entries)
	}
}

func TestRepositoryLifecycleFederationIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, urlB := createFederationTestDatabases(t, testURL)
	instA := newFedInstance(t, "Lifecycle A", urlA)
	instB := newFedInstance(t, "Lifecycle B", urlB)
	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, instA.url, "alice", "password12345")
	register(t, bob, instB.url, "bob", "password12345")
	var repoB repoResponse
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repositories", map[string]any{
		"name": "forge", "description": "initial", "visibility": "public", "defaultBranch": "main",
	}, &repoB); status != http.StatusCreated {
		t.Fatalf("create B repo status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type": "repository.follow", "object": repoB.URI, "payload": map[string]any{},
	}, nil); status != http.StatusAccepted {
		t.Fatalf("follow activity status = %d", status)
	}
	waitFor(t, "B records A's repository follow", func() bool {
		return queryCount(t, instB, `SELECT count(*) FROM repository_subscriptions WHERE actor_uri = $1`, alice.actor.Actor.URI) == 1
	})
	if status := doJSON(t, bob, http.MethodPatch, instB.url+"/api/v1/repos/bob/forge", map[string]any{
		"description": "updated description",
	}, nil); status != http.StatusOK {
		t.Fatalf("update B repo status = %d", status)
	}
	waitFor(t, "A receives repository.update event", func() bool {
		return hasFederatedEvent(t, alice, instA.url, "repository.update", instB.url, func(payload map[string]any) bool {
			repo, _ := payload["repository"].(map[string]any)
			return repo != nil && repo["uri"] == repoB.URI && repo["description"] == "updated description"
		})
	})
	if status := doJSON(t, bob, http.MethodDelete, instB.url+"/api/v1/repos/bob/forge", nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete B repo status = %d", status)
	}
	waitFor(t, "A receives repository.delete event", func() bool {
		return hasFederatedEvent(t, alice, instA.url, "repository.delete", instB.url, func(payload map[string]any) bool {
			repo, _ := payload["repository"].(map[string]any)
			return repo != nil && repo["uri"] == repoB.URI && payload["deletedAt"] != nil
		})
	})
}
