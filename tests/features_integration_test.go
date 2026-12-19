//go:build integration

package tests

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nexora.dev/nexora/internal/ratelimit"
)

func TestPRStrategiesDraftsSearchAndAdminIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "Features", urlA)

	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	register(t, bob, inst.url, "bob", "password12345")
	aliceToken := createToken(t, alice, inst.url, "alice-git")
	bobToken := createToken(t, bob, inst.url, "bob-git")

	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "project", "description": "searchable widget toolkit", "visibility": "public", "defaultBranch": "main",
	}, &repo); status != http.StatusCreated {
		t.Fatalf("create repository status = %d", status)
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

	// --- Draft PR ---
	runGit(t, work, "checkout", "-b", "feature/draft")
	writeFile(t, filepath.Join(work, "draft.txt"), "draft\n")
	runGit(t, work, "add", "draft.txt")
	runGit(t, work, "commit", "-m", "draft change")
	runGit(t, work, "push", "-u", "origin", "feature/draft")
	var draftPR fedPull
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls", map[string]any{
		"title": "Draft change", "body": "work in progress", "sourceRef": "feature/draft", "targetRef": "main", "draft": true,
	}, &draftPR); status != http.StatusCreated || !draftPR.Draft {
		t.Fatalf("create draft PR status=%d pr=%+v", status, draftPR)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/merge", map[string]any{}, nil); status != http.StatusConflict {
		t.Fatalf("merge draft PR status = %d, want 409", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/ready", map[string]any{}, &draftPR); status != http.StatusOK || draftPR.Draft {
		t.Fatalf("mark ready status=%d pr=%+v", status, draftPR)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/close", map[string]any{}, &draftPR); status != http.StatusOK || draftPR.State != "closed" {
		t.Fatalf("close draft PR status=%d pr=%+v", status, draftPR)
	}

	// --- Squash merge ---
	runGit(t, work, "checkout", "main")
	runGit(t, work, "checkout", "-b", "feature/squash")
	writeFile(t, filepath.Join(work, "squash-a.txt"), "a\n")
	runGit(t, work, "add", "squash-a.txt")
	runGit(t, work, "commit", "-m", "squash commit one")
	writeFile(t, filepath.Join(work, "squash-b.txt"), "b\n")
	runGit(t, work, "add", "squash-b.txt")
	runGit(t, work, "commit", "-m", "squash commit two")
	runGit(t, work, "push", "-u", "origin", "feature/squash")
	var squashPR fedPull
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls", map[string]any{
		"title": "Squash PR", "body": "squash body", "sourceRef": "feature/squash", "targetRef": "main",
	}, &squashPR); status != http.StatusCreated {
		t.Fatalf("create squash PR status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/2/merge", map[string]any{
		"method": "squash",
	}, &squashPR); status != http.StatusOK || squashPR.State != "merged" || squashPR.MergeMethod != "squash" || squashPR.MergedSHA == "" {
		t.Fatalf("squash merge status=%d pr=%+v", status, squashPR)
	}
	runGit(t, work, "checkout", "main")
	runGit(t, work, "fetch", "origin")
	runGit(t, work, "reset", "--hard", "origin/main")
	if _, err := os.Stat(filepath.Join(work, "squash-a.txt")); err != nil {
		t.Fatalf("squash file a missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, "squash-b.txt")); err != nil {
		t.Fatalf("squash file b missing: %v", err)
	}
	subject := runGit(t, work, "log", "-1", "--format=%s")
	if !strings.Contains(subject, "Squash PR (#") {
		t.Fatalf("squash commit subject = %q", subject)
	}

	// --- Rebase merge ---
	runGit(t, work, "checkout", "-b", "feature/rebase")
	writeFile(t, filepath.Join(work, "rebase-a.txt"), "ra\n")
	runGit(t, work, "add", "rebase-a.txt")
	runGit(t, work, "commit", "-m", "rebase commit one")
	writeFile(t, filepath.Join(work, "rebase-b.txt"), "rb\n")
	runGit(t, work, "add", "rebase-b.txt")
	runGit(t, work, "commit", "-m", "rebase commit two")
	runGit(t, work, "push", "-u", "origin", "feature/rebase")

	runGit(t, work, "checkout", "main")
	writeFile(t, filepath.Join(work, "main-after.txt"), "main advanced\n")
	runGit(t, work, "add", "main-after.txt")
	runGit(t, work, "commit", "-m", "main advances before rebase")
	runGit(t, work, "push", "origin", "main")

	var rebasePR fedPull
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls", map[string]any{
		"title": "Rebase PR", "body": "rebase body", "sourceRef": "feature/rebase", "targetRef": "main",
	}, &rebasePR); status != http.StatusCreated {
		t.Fatalf("create rebase PR status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/3/merge", map[string]any{
		"method": "rebase",
	}, &rebasePR); status != http.StatusOK || rebasePR.State != "merged" || rebasePR.MergeMethod != "rebase" || rebasePR.MergedSHA == "" {
		t.Fatalf("rebase merge status=%d pr=%+v", status, rebasePR)
	}
	runGit(t, work, "fetch", "origin")
	runGit(t, work, "reset", "--hard", "origin/main")
	for _, name := range []string{"rebase-a.txt", "rebase-b.txt", "main-after.txt"} {
		if _, err := os.Stat(filepath.Join(work, name)); err != nil {
			t.Fatalf("rebased file %s missing: %v", name, err)
		}
	}
	if merges := strings.TrimSpace(runGit(t, work, "log", "--merges", "--format=%H")); merges != "" {
		// The initial squash PR is a single commit; rebase PR must not add a merge commit.
		t.Fatalf("unexpected merge commits after rebase: %s", merges)
	}
	logSubjects := runGit(t, work, "log", "-4", "--format=%s")
	for _, want := range []string{"rebase commit one", "rebase commit two", "main advances before rebase"} {
		if !strings.Contains(logSubjects, want) {
			t.Fatalf("rebase history missing %q:\n%s", want, logSubjects)
		}
	}

	// --- Issue templates and milestones ---
	var template struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/issue-templates", map[string]any{
		"name": "bug-report", "title": "Bug: ", "body": "Steps to reproduce:\n",
	}, &template); status != http.StatusCreated || template.ID == "" {
		t.Fatalf("create issue template status=%d template=%+v", status, template)
	}
	var templatesResp struct {
		Templates []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"templates"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/issue-templates", nil, &templatesResp); status != http.StatusOK || len(templatesResp.Templates) != 1 || templatesResp.Templates[0].Name != "bug-report" {
		t.Fatalf("list templates status=%d templates=%+v", status, templatesResp.Templates)
	}
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/project/issue-templates", map[string]any{
		"name": "unauthorized", "title": "x",
	}, nil); status != http.StatusForbidden {
		t.Fatalf("non-writer create template status = %d, want 403", status)
	}
	if status := doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/repos/alice/project/issue-templates/"+template.ID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete template status = %d", status)
	}

	var milestone struct {
		ID     string `json:"id"`
		Number int    `json:"number"`
		Title  string `json:"title"`
		State  string `json:"state"`
		DueOn  string `json:"dueOn"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/milestones", map[string]any{
		"title": "v1.0", "description": "first release", "dueOn": "2027-01-01",
	}, &milestone); status != http.StatusCreated || milestone.Number != 1 || milestone.State != "open" || !strings.HasPrefix(milestone.DueOn, "2027-01-01") {
		t.Fatalf("create milestone status=%d milestone=%+v", status, milestone)
	}
	var newIssue struct {
		ID     string `json:"id"`
		Number int    `json:"number"`
		URI    string `json:"uri"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/issues", map[string]any{
		"title": "Milestone issue", "body": "tracked",
	}, &newIssue); status != http.StatusCreated || newIssue.Number == 0 {
		t.Fatalf("create issue for milestone status=%d issue=%+v", status, newIssue)
	}
	var issueWithMilestone struct {
		Milestone *struct {
			ID     string `json:"id"`
			Number int    `json:"number"`
			Title  string `json:"title"`
		} `json:"milestone"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/issues/1/milestone", map[string]any{
		"milestoneId": milestone.ID,
	}, &issueWithMilestone); status != http.StatusOK || issueWithMilestone.Milestone == nil || issueWithMilestone.Milestone.Title != "v1.0" {
		t.Fatalf("set issue milestone status=%d issue=%+v", status, issueWithMilestone)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/milestones/1/state", map[string]any{
		"state": "closed",
	}, &milestone); status != http.StatusOK || milestone.State != "closed" {
		t.Fatalf("close milestone status=%d milestone=%+v", status, milestone)
	}

	// --- Branch protection (required approvals on current head) ---
	runGit(t, work, "checkout", "main")
	runGit(t, work, "fetch", "origin")
	runGit(t, work, "reset", "--hard", "origin/main")
	runGit(t, work, "checkout", "-b", "feature/protected")
	writeFile(t, filepath.Join(work, "protected.txt"), "protected change\n")
	runGit(t, work, "add", "protected.txt")
	runGit(t, work, "commit", "-m", "protected feature")
	runGit(t, work, "push", "-u", "origin", "feature/protected")
	var protectedPR fedPull
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls", map[string]any{
		"title": "Protected change", "body": "needs approval", "sourceRef": "feature/protected", "targetRef": "main",
	}, &protectedPR); status != http.StatusCreated {
		t.Fatalf("create protected PR status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPut, inst.url+"/api/v1/repos/alice/project/branch-protections", map[string]any{
		"pattern": "main", "requiredApprovals": 1,
	}, nil); status != http.StatusOK {
		t.Fatalf("set branch protection status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/4/merge", map[string]any{
		"method": "merge",
	}, nil); status != http.StatusConflict {
		t.Fatalf("merge without approval status = %d, want 409", status)
	}
	runGit(t, work, "checkout", "main")
	writeFile(t, filepath.Join(work, "direct-protected.txt"), "direct\n")
	runGit(t, work, "add", "direct-protected.txt")
	runGit(t, work, "commit", "-m", "direct push to protected branch")
	if out, err := gitCommand(t, work, "push", "origin", "main").CombinedOutput(); err == nil {
		t.Fatalf("direct push to protected branch unexpectedly succeeded:\n%s", out)
	}
	runGit(t, work, "reset", "--hard", "origin/main")
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/4/reviews", map[string]any{
		"state": "approved", "body": "approved",
	}, nil); status != http.StatusCreated {
		t.Fatalf("approval review status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/4/merge", map[string]any{
		"method": "merge",
	}, &protectedPR); status != http.StatusOK || protectedPR.State != "merged" {
		t.Fatalf("merge after approval status=%d pr=%+v", status, protectedPR)
	}
	if status := doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/repos/alice/project/branch-protections?pattern=main", nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete branch protection status = %d", status)
	}

	// --- Code search, blame, and file history ---
	var codeSearchResp struct {
		Results []struct {
			Path string `json:"path"`
			Line int    `json:"line"`
		} `json:"results"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/search/code?q=Project&ref=main", nil, &codeSearchResp); status != http.StatusOK || len(codeSearchResp.Results) == 0 || codeSearchResp.Results[0].Path != "README.md" {
		t.Fatalf("code search status=%d results=%+v", status, codeSearchResp.Results)
	}
	var blameResp struct {
		Lines []struct {
			Line    int    `json:"line"`
			Content string `json:"content"`
		} `json:"lines"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/blob/blame?ref=main&path=README.md", nil, &blameResp); status != http.StatusOK || len(blameResp.Lines) == 0 || !strings.Contains(blameResp.Lines[0].Content, "Project") {
		t.Fatalf("blame status=%d lines=%+v", status, blameResp.Lines)
	}
	var historyResp struct {
		Commits []struct {
			SHA string `json:"sha"`
		} `json:"commits"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/file-history?ref=main&path=README.md", nil, &historyResp); status != http.StatusOK || len(historyResp.Commits) == 0 {
		t.Fatalf("file history status=%d commits=%d", status, len(historyResp.Commits))
	}

	// --- Fork with Git alternates sharing ---
	var fork repoResponse
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/project/forks", map[string]any{
		"name": "project-fork",
	}, &fork); status != http.StatusCreated || fork.Owner.Username != "bob" {
		t.Fatalf("fork repository status=%d fork=%+v", status, fork)
	}
	alternatesPath := filepath.Join(inst.cfg.DataDir, "repos", fork.ID+".git", "objects", "info", "alternates")
	if _, err := os.Stat(alternatesPath); err != nil {
		t.Fatalf("fork alternates missing: %v", err)
	}
	forkWork := filepath.Join(t.TempDir(), "fork")
	runGit(t, "", "clone", "-q", fork.CloneURL, forkWork)
	if _, err := os.Stat(filepath.Join(forkWork, "README.md")); err != nil {
		t.Fatalf("fork missing source file: %v", err)
	}
	runGit(t, forkWork, "config", "user.name", "Bob")
	runGit(t, forkWork, "config", "user.email", "bob@example.com")
	writeFile(t, filepath.Join(forkWork, "fork-only.txt"), "fork\n")
	runGit(t, forkWork, "add", "fork-only.txt")
	runGit(t, forkWork, "commit", "-m", "fork commit")
	runGit(t, forkWork, "push", withCredentials(fork.CloneURL, "bob", bobToken), "main")

	// --- Shared PostgreSQL rate limiter ---
	pgLimiter := ratelimit.NewPostgres(inst.db.Pool, 2)
	ctx := context.Background()
	if !pgLimiter.Allow(ctx, "feature-test-key") || !pgLimiter.Allow(ctx, "feature-test-key") || pgLimiter.Allow(ctx, "feature-test-key") {
		t.Fatal("postgres rate limiter did not enforce the per-minute bucket")
	}

	// --- Explore search ---
	var searchResp struct {
		Repositories []repoResponse `json:"repositories"`
	}
	if code, err := fetchJSON(t, nil, http.MethodGet, inst.url+"/api/v1/explore/repositories?q="+url.QueryEscape("searchable"), &searchResp); err != nil || code != http.StatusOK || len(searchResp.Repositories) != 1 || searchResp.Repositories[0].Name != "project" {
		t.Fatalf("search hit: code=%d err=%v repos=%+v", code, err, searchResp.Repositories)
	}
	searchResp.Repositories = nil
	if code, err := fetchJSON(t, nil, http.MethodGet, inst.url+"/api/v1/explore/repositories?q="+url.QueryEscape("does-not-exist"), &searchResp); err != nil || code != http.StatusOK || len(searchResp.Repositories) != 0 {
		t.Fatalf("search miss: code=%d err=%v repos=%+v", code, err, searchResp.Repositories)
	}

	// --- Admin APIs ---
	var stats struct {
		Users              int `json:"users"`
		PublicRepositories int `json:"publicRepositories"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/admin/stats", nil, &stats); status != http.StatusOK || stats.Users != 2 || stats.PublicRepositories != 2 {
		t.Fatalf("admin stats status=%d stats=%+v", status, stats)
	}
	var usersResp struct {
		Users []struct {
			Username string `json:"username"`
			IsAdmin  bool   `json:"isAdmin"`
		} `json:"users"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/admin/users", nil, &usersResp); status != http.StatusOK || len(usersResp.Users) != 2 {
		t.Fatalf("admin users status=%d users=%+v", status, usersResp.Users)
	}
	if status := doJSON(t, bob, http.MethodGet, inst.url+"/api/v1/admin/users", nil, nil); status != http.StatusForbidden {
		t.Fatalf("non-admin admin users status = %d, want 403", status)
	}
	var auditResp struct {
		Entries []struct {
			Action string `json:"action"`
		} `json:"entries"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/admin/audit?limit=100", nil, &auditResp); status != http.StatusOK || len(auditResp.Entries) == 0 {
		t.Fatalf("admin audit status=%d entries=%d", status, len(auditResp.Entries))
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/admin/instance-blocks", map[string]any{
		"origin": "https://blocked.example", "reason": "test",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create admin block status = %d", status)
	}
	var blocksResp struct {
		Blocks []struct {
			Domain string `json:"domain"`
		} `json:"blocks"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/admin/instance-blocks", nil, &blocksResp); status != http.StatusOK || len(blocksResp.Blocks) != 1 || blocksResp.Blocks[0].Domain != "blocked.example" {
		t.Fatalf("admin blocks status=%d blocks=%+v", status, blocksResp.Blocks)
	}
	if status := doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/admin/instance-blocks/blocked.example", nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete admin block status = %d", status)
	}
	var deliveriesResp struct {
		Deliveries []any `json:"deliveries"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/admin/deliveries", nil, &deliveriesResp); status != http.StatusOK {
		t.Fatalf("admin deliveries status = %d", status)
	}
}
