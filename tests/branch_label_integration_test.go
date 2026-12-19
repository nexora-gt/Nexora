//go:build integration

package tests

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestBranchAndLabelManagementIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "BranchesLabels", urlA)
	alice := newSession(t)
	bob := newSession(t)
	carol := newSession(t)
	anon := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	register(t, bob, inst.url, "bob", "password12345")
	register(t, carol, inst.url, "carol", "password12345")
	aliceToken := createToken(t, alice, inst.url, "alice-git")

	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "project", "visibility": "public", "defaultBranch": "main",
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

	baseAPI := inst.url + "/api/v1/repos/alice/project"

	// Add bob as a collaborator with write access.
	if status := doJSON(t, alice, http.MethodPost, baseAPI+"/members", map[string]any{
		"username": "bob", "role": "write",
	}, nil); status != http.StatusNoContent {
		t.Fatalf("add collaborator status = %d", status)
	}

	// ---- Branches ----
	var createdBranch struct {
		Name string `json:"name"`
		SHA  string `json:"sha"`
		From string `json:"from"`
	}
	status := doJSON(t, bob, http.MethodPost, baseAPI+"/branches", map[string]any{
		"name": "feature/demo", "from": "main",
	}, &createdBranch)
	if status != http.StatusCreated || createdBranch.Name != "feature/demo" || createdBranch.SHA == "" || createdBranch.From != "main" {
		t.Fatalf("create branch status=%d resp=%+v", status, createdBranch)
	}
	var branches struct {
		Branches []struct {
			Name string `json:"name"`
		} `json:"branches"`
		DefaultBranch string `json:"defaultBranch"`
	}
	if status := doJSON(t, anon, http.MethodGet, baseAPI+"/branches", nil, &branches); status != http.StatusOK {
		t.Fatalf("list branches status = %d", status)
	}
	found := false
	for _, branch := range branches.Branches {
		if branch.Name == "feature/demo" {
			found = true
		}
	}
	if !found || branches.DefaultBranch != "main" {
		t.Fatalf("branches response = %+v", branches)
	}
	// Duplicate branch, invalid name, and non-member write are rejected.
	if status := doJSON(t, bob, http.MethodPost, baseAPI+"/branches", map[string]any{"name": "feature/demo"}, nil); status != http.StatusConflict {
		t.Fatalf("duplicate branch status = %d, want 409", status)
	}
	if status := doJSON(t, bob, http.MethodPost, baseAPI+"/branches", map[string]any{"name": "bad name"}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid branch name status = %d, want 422", status)
	}
	if status := doJSON(t, carol, http.MethodPost, baseAPI+"/branches", map[string]any{"name": "carol-branch"}, nil); status != http.StatusForbidden {
		t.Fatalf("non-member create branch status = %d, want 403", status)
	}
	// Missing source.
	if status := doJSON(t, bob, http.MethodPost, baseAPI+"/branches", map[string]any{"name": "other", "from": "does-not-exist"}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("missing source status = %d, want 422", status)
	}
	// Default branch and protected branches cannot be deleted.
	if status := doJSON(t, alice, http.MethodDelete, baseAPI+"/branches?name=main", nil, nil); status != http.StatusConflict {
		t.Fatalf("delete default branch status = %d, want 409", status)
	}
	if status := doJSON(t, alice, http.MethodPut, baseAPI+"/branch-protections", map[string]any{
		"pattern": "release/*", "requiredApprovals": 1,
	}, nil); status != http.StatusOK {
		t.Fatalf("set branch protection status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, baseAPI+"/branches", map[string]any{"name": "release/v1"}, nil); status != http.StatusCreated {
		t.Fatalf("create release branch status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodDelete, baseAPI+"/branches?name="+url.QueryEscape("release/v1"), nil, nil); status != http.StatusConflict {
		t.Fatalf("delete protected branch status = %d, want 409", status)
	}
	if status := doJSON(t, bob, http.MethodDelete, baseAPI+"/branches?name="+url.QueryEscape("feature/demo"), nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete branch status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodDelete, baseAPI+"/branches?name="+url.QueryEscape("feature/demo"), nil, nil); status != http.StatusNotFound {
		t.Fatalf("delete missing branch status = %d, want 404", status)
	}

	// ---- Labels ----
	var label struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Color       string `json:"color"`
		Description string `json:"description"`
	}
	status = doJSON(t, bob, http.MethodPost, baseAPI+"/labels", map[string]any{
		"name": "bug", "color": "ff0000", "description": "Bug report",
	}, &label)
	if status != http.StatusCreated || label.ID == "" || label.Name != "bug" || label.Color != "ff0000" {
		t.Fatalf("create label status=%d label=%+v", status, label)
	}
	// Update label (name, color with leading #, description).
	status = doJSON(t, bob, http.MethodPatch, baseAPI+"/labels/"+label.ID, map[string]any{
		"name": "defect", "color": "#00ff00", "description": "Updated description",
	}, &label)
	if status != http.StatusOK || label.Name != "defect" || label.Color != "00ff00" || label.Description != "Updated description" {
		t.Fatalf("update label status=%d label=%+v", status, label)
	}
	// Invalid color and non-member update are rejected.
	if status := doJSON(t, bob, http.MethodPatch, baseAPI+"/labels/"+label.ID, map[string]any{"color": "xyz"}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid label color status = %d, want 422", status)
	}
	if status := doJSON(t, carol, http.MethodPatch, baseAPI+"/labels/"+label.ID, map[string]any{"name": "hijack"}, nil); status != http.StatusForbidden {
		t.Fatalf("non-member update label status = %d, want 403", status)
	}
	// Duplicate label name conflict on update.
	var otherLabel struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, bob, http.MethodPost, baseAPI+"/labels", map[string]any{"name": "other"}, &otherLabel); status != http.StatusCreated {
		t.Fatalf("create second label status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPatch, baseAPI+"/labels/"+otherLabel.ID, map[string]any{"name": "defect"}, nil); status != http.StatusConflict {
		t.Fatalf("duplicate label update status = %d, want 409", status)
	}
	// Attach to an issue, then delete and verify the association is removed.
	var issue issueResponse
	if status := doJSON(t, alice, http.MethodPost, baseAPI+"/issues", map[string]any{"title": "Label test", "body": "body"}, &issue); status != http.StatusCreated {
		t.Fatalf("create issue status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, baseAPI+"/issues/1/labels", map[string]any{"labelId": label.ID}, nil); status != http.StatusNoContent {
		t.Fatalf("add label to issue status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodDelete, baseAPI+"/labels/"+label.ID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete label status = %d", status)
	}
	var issueDetail struct {
		Labels []struct {
			ID string `json:"id"`
		} `json:"labels"`
	}
	if status := doJSON(t, anon, http.MethodGet, baseAPI+"/issues/1", nil, &issueDetail); status != http.StatusOK {
		t.Fatalf("get issue status = %d", status)
	}
	if len(issueDetail.Labels) != 0 {
		t.Fatalf("label association remained after delete: %+v", issueDetail.Labels)
	}
	if status := doJSON(t, bob, http.MethodDelete, baseAPI+"/labels/"+label.ID, nil, nil); status != http.StatusNotFound {
		t.Fatalf("delete missing label status = %d, want 404", status)
	}
}
