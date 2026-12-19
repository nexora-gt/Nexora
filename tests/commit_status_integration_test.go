//go:build integration

package tests

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestCommitStatusesAndRequiredChecksIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "CommitStatuses", urlA)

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
	runGit(t, work, "remote", "add", "origin", withCredentials(repo.CloneURL, "alice", aliceToken))
	runGit(t, work, "push", "-u", "origin", "main")
	headSHA := runGit(t, work, "rev-parse", "HEAD")

	runGit(t, work, "checkout", "-b", "feature/checks")
	writeFile(t, filepath.Join(work, "feature.txt"), "feature\n")
	runGit(t, work, "add", "feature.txt")
	runGit(t, work, "commit", "-m", "feature change")
	runGit(t, work, "push", "-u", "origin", "feature/checks")

	// Two issues linked by closing keywords in the PR body.
	var issue1, issue2 issueResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/issues", map[string]any{"title": "Bug one"}, &issue1); status != http.StatusCreated {
		t.Fatalf("create issue1 status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/issues", map[string]any{"title": "Bug two"}, &issue2); status != http.StatusCreated {
		t.Fatalf("create issue2 status = %d", status)
	}

	// Configure branch protection with a required status check and 0 approvals.
	var protection struct {
		Pattern           string   `json:"pattern"`
		RequiredApprovals int      `json:"requiredApprovals"`
		RequiredChecks    []string `json:"requiredChecks"`
	}
	if status := doJSON(t, alice, http.MethodPut, inst.url+"/api/v1/repos/alice/project/branch-protections", map[string]any{
		"pattern": "main", "requiredApprovals": 0, "requiredChecks": []string{"ci/build"},
	}, &protection); status != http.StatusOK || len(protection.RequiredChecks) != 1 || protection.RequiredChecks[0] != "ci/build" {
		t.Fatalf("set branch protection status=%d protection=%+v", status, protection)
	}

	var pr prResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls", map[string]any{
		"title": "Feature with checks", "body": "Closes #1, fixes #2", "sourceRef": "feature/checks", "targetRef": "main",
	}, &pr); status != http.StatusCreated {
		t.Fatalf("create PR status = %d", status)
	}
	prHead := pr.HeadSHA
	if prHead == "" {
		prHead = headSHA
		// PR head is the feature branch commit.
		prHead = runGit(t, work, "rev-parse", "HEAD")
	}

	// PR conversation/line comments.
	var createdComment struct {
		ID   string `json:"id"`
		Body string `json:"body"`
		Path string `json:"path"`
		Line *int   `json:"line"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/comments", map[string]any{
		"body": "looks good on this line", "path": "feature.txt", "line": 1, "side": "new",
	}, &createdComment); status != http.StatusCreated || createdComment.ID == "" || createdComment.Line == nil || *createdComment.Line != 1 {
		t.Fatalf("create PR comment status=%d comment=%+v", status, createdComment)
	}
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/comments", map[string]any{
		"body": "anonymous",
	}, nil); status != http.StatusUnauthorized {
		t.Fatalf("anonymous PR comment status = %d, want 401", status)
	}
	if status := doJSON(t, bob, http.MethodPatch, inst.url+"/api/v1/repos/alice/project/pulls/1/comments/"+createdComment.ID, map[string]any{
		"body": "hijack",
	}, nil); status != http.StatusForbidden && status != http.StatusNotFound {
		t.Fatalf("non-participant PR comment edit status = %d", status)
	}
	var updatedComment struct {
		Body string `json:"body"`
	}
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/repos/alice/project/pulls/1/comments/"+createdComment.ID, map[string]any{
		"body": "updated comment",
	}, &updatedComment); status != http.StatusOK || updatedComment.Body != "updated comment" {
		t.Fatalf("update PR comment status=%d comment=%+v", status, updatedComment)
	}
	var commentList struct {
		Comments []struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"comments"`
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/repos/alice/project/pulls/1/comments", nil, &commentList); status != http.StatusOK || len(commentList.Comments) != 1 || commentList.Comments[0].Body != "updated comment" {
		t.Fatalf("public PR comments status=%d comments=%+v", status, commentList.Comments)
	}

	// Combined status with no statuses is pending with total 0.	// Combined status with no statuses is pending with total 0.
	var combined struct {
		SHA        string `json:"sha"`
		State      string `json:"state"`
		TotalCount int    `json:"totalCount"`
		Statuses   []struct {
			Context string `json:"context"`
			State   string `json:"state"`
		} `json:"statuses"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/commits/"+prHead+"/status", nil, &combined); status != http.StatusOK || combined.State != "pending" || combined.TotalCount != 0 {
		t.Fatalf("empty combined status status=%d combined=%+v", status, combined)
	}

	// Non-writers cannot post statuses; invalid values are rejected.
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/project/commits/"+prHead+"/statuses", map[string]any{
		"context": "ci/build", "state": "success",
	}, nil); status != http.StatusForbidden {
		t.Fatalf("non-writer status post = %d, want 403", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/commits/"+prHead+"/statuses", map[string]any{
		"context": "ci/build", "state": "bogus",
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid status state = %d, want 422", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/commits/deadbeefdeadbeefdeadbeefdeadbeefdeadbeef/statuses", map[string]any{
		"context": "ci/build", "state": "success",
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("unknown commit status = %d, want 422", status)
	}

	// Pending status blocks merge.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/commits/"+prHead+"/statuses", map[string]any{
		"context": "ci/build", "state": "pending", "description": "running", "targetUrl": "https://ci.example/runs/1",
	}, nil); status != http.StatusCreated {
		t.Fatalf("post pending status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/merge", map[string]any{}, nil); status != http.StatusConflict {
		t.Fatalf("merge with pending check status = %d, want 409", status)
	}
	// Failure blocks merge too, and upsert keeps a single row for the context.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/commits/"+prHead+"/statuses", map[string]any{
		"context": "ci/build", "state": "failure", "description": "tests failed",
	}, nil); status != http.StatusCreated {
		t.Fatalf("post failure status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/commits/"+prHead+"/status", nil, &combined); status != http.StatusOK || combined.State != "failure" || combined.TotalCount != 1 {
		t.Fatalf("combined failure status=%d combined=%+v", status, combined)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/merge", map[string]any{}, nil); status != http.StatusConflict {
		t.Fatalf("merge with failing check status = %d, want 409", status)
	}

	// Enable auto-merge; a passing status should trigger the merge automatically.
	var autoMergePR struct {
		AutoMerge bool `json:"autoMerge"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/auto-merge", map[string]any{
		"enabled": true, "method": "merge",
	}, &autoMergePR); status != http.StatusOK || !autoMergePR.AutoMerge {
		t.Fatalf("enable auto-merge status=%d pr=%+v", status, autoMergePR)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/commits/"+prHead+"/statuses", map[string]any{
		"context": "ci/build", "state": "success", "description": "all green", "targetUrl": "https://ci.example/runs/1",
	}, nil); status != http.StatusCreated {
		t.Fatalf("post success status = %d", status)
	}
	var prDetail struct {
		State       string `json:"state"`
		ChecksState string `json:"checksState"`
		Checks      []struct {
			Context string `json:"context"`
			State   string `json:"state"`
		} `json:"checks"`
	}
	waitFor(t, "auto-merge merges after successful status", func() bool {
		code, err := fetchJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/pulls/1", &prDetail)
		return err == nil && code == http.StatusOK && prDetail.State == "merged"
	})
	if prDetail.ChecksState != "success" || len(prDetail.Checks) != 1 || prDetail.Checks[0].Context != "ci/build" {
		t.Fatalf("PR detail checks = %+v", prDetail)
	}
	pr.State = prDetail.State

	// Closing keywords closed both linked issues.
	var closed1, closed2 issueResponse
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/issues/1", nil, &closed1); status != http.StatusOK || closed1.State != "closed" {
		t.Fatalf("linked issue1 state=%q (status=%d)", closed1.State, status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/issues/2", nil, &closed2); status != http.StatusOK || closed2.State != "closed" {
		t.Fatalf("linked issue2 state=%q (status=%d)", closed2.State, status)
	}
	// Combined status is public-readable.
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/repos/alice/project/commits/"+prHead+"/status", nil, &combined); status != http.StatusOK || combined.State != "success" {
		t.Fatalf("public combined status=%d combined=%+v", status, combined)
	}
}
