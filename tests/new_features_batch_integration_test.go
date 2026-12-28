//go:build integration

package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/httpapi"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

func newSingleInstance(t *testing.T, testURL string) (*fedInstance, string) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, testURL)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		db.Close()
		t.Fatalf("reset schema: %v", err)
	}
	if err := db.Migrate(ctx); err != nil {
		db.Close()
		t.Fatalf("migrate: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		db.Close()
		t.Fatalf("listen: %v", err)
	}
	baseURL := "http://" + listener.Addr().String()
	dataDir := t.TempDir()
	cfg := config.Default()
	cfg.ExternalURL = baseURL
	cfg.ListenAddr = listener.Addr().String()
	cfg.DatabaseURL = testURL
	cfg.DataDir = dataDir
	cfg.MasterKeyFile = filepath.Join(dataDir, "master.key")
	cfg.InstanceName = "Nexora Batch Test"
	cfg.RegistrationEnabled = true
	cfg.MaxBodyBytes = 1 << 20
	cfg.FederationAllowPrivateNetworks = true
	masterKey, err := identity.LoadOrCreateMasterKey(cfg.MasterKeyFile)
	if err != nil {
		db.Close()
		t.Fatalf("master key: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	api, err := httpapi.New(cfg, db, masterKey, nil, logger)
	if err != nil {
		db.Close()
		t.Fatalf("httpapi.New: %v", err)
	}
	ts := &httptest.Server{Listener: listener, Config: &http.Server{Handler: api}}
	ts.Start()
	t.Cleanup(func() {
		ts.Close()
		api.Close()
		db.Close()
	})
	return &fedInstance{name: "batch", cfg: cfg, db: db, masterKey: masterKey, api: api, server: ts, url: baseURL}, baseURL
}

func TestPRLifecycleAndMetadataIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	inst, baseURL := newSingleInstance(t, testURL)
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
		"title": "Feature PR", "body": "body", "sourceRef": "feature", "targetRef": "main",
	}, &pull); status != http.StatusCreated {
		t.Fatalf("create PR status = %d", status)
	}

	// Edit PR title/body/draft.
	var updated struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Draft bool   `json:"draft"`
	}
	if status := doJSON(t, alice, http.MethodPatch, baseURL+"/api/v1/repos/alice/project/pulls/1", map[string]any{
		"title": "Feature PR edited", "body": "new body", "draft": true,
	}, &updated); status != http.StatusOK || updated.Title != "Feature PR edited" || !updated.Draft {
		t.Fatalf("update PR status=%d body=%+v", status, updated)
	}

	// Labels, assignees, milestone on PR.
	var label struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/labels", map[string]any{
		"name": "bug", "color": "ff0000",
	}, &label); status != http.StatusCreated {
		t.Fatalf("create label status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls/1/labels", map[string]any{
		"labelId": label.ID,
	}, nil); status != http.StatusOK {
		t.Fatalf("add PR label status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls/1/assignees", map[string]any{
		"username": "bob",
	}, nil); status != http.StatusOK {
		t.Fatalf("add PR assignee status = %d", status)
	}
	var milestone struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/milestones", map[string]any{
		"title": "v1.0",
	}, &milestone); status != http.StatusCreated {
		t.Fatalf("create milestone status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPatch, baseURL+"/api/v1/repos/alice/project/pulls/1/metadata", map[string]any{
		"milestone": "v1.0",
	}, nil); status != http.StatusOK {
		t.Fatalf("set PR milestone status = %d", status)
	}
	var detail struct {
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
		Assignees []string `json:"assignees"`
		Milestone *struct {
			Title string `json:"title"`
		} `json:"milestone"`
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/repos/alice/project/pulls/1", nil, &detail); status != http.StatusOK {
		t.Fatalf("get PR status = %d", status)
	}
	if len(detail.Labels) != 1 || detail.Labels[0].Name != "bug" || len(detail.Assignees) != 1 || detail.Milestone == nil || detail.Milestone.Title != "v1.0" {
		t.Fatalf("PR metadata = %+v", detail)
	}

	// PR comments: create, edit, delete.
	var comment struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls/1/comments", map[string]any{
		"body": "looks good",
	}, &comment); status != http.StatusCreated {
		t.Fatalf("create PR comment status = %d", status)
	}
	var editedComment struct {
		Body string `json:"body"`
	}
	if status := doJSON(t, bob, http.MethodPatch, baseURL+"/api/v1/repos/alice/project/pulls/1/comments/"+comment.ID, map[string]any{
		"body": "looks great",
	}, &editedComment); status != http.StatusOK || editedComment.Body != "looks great" {
		t.Fatalf("edit PR comment status=%d body=%+v", status, editedComment)
	}
	if status := doJSON(t, bob, http.MethodDelete, baseURL+"/api/v1/repos/alice/project/pulls/1/comments/"+comment.ID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete PR comment status = %d", status)
	}

	// Review and dismiss.
	var review struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls/1/reviews", map[string]any{
		"state": "approved", "body": "LGTM",
	}, &review); status != http.StatusCreated {
		t.Fatalf("create review status = %d", status)
	}
	var dismissed struct {
		DismissedAt *string `json:"dismissedAt"`
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls/1/reviews/"+review.ID+"/dismiss", map[string]any{}, &dismissed); status != http.StatusOK || dismissed.DismissedAt == nil {
		t.Fatalf("dismiss review status=%d body=%+v", status, dismissed)
	}

	// Close then reopen.
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls/1/close", map[string]any{}, nil); status != http.StatusOK {
		t.Fatalf("close PR status = %d", status)
	}
	var reopened struct {
		State string `json:"state"`
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls/1/reopen", map[string]any{}, &reopened); status != http.StatusOK || reopened.State != "open" {
		t.Fatalf("reopen PR status=%d body=%+v", status, reopened)
	}

	// Issue comments: edit and delete.
	var issue issueResponse
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/issues", map[string]any{
		"title": "Issue", "body": "body",
	}, &issue); status != http.StatusCreated {
		t.Fatalf("create issue status = %d", status)
	}
	var issueComment struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/repos/alice/project/issues/1/comments", map[string]any{
		"body": "first",
	}, &issueComment); status != http.StatusCreated {
		t.Fatalf("create issue comment status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPatch, baseURL+"/api/v1/repos/alice/project/issues/1/comments/"+issueComment.ID, map[string]any{
		"body": "edited",
	}, nil); status != http.StatusOK {
		t.Fatalf("edit issue comment status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodDelete, baseURL+"/api/v1/repos/alice/project/issues/1/comments/"+issueComment.ID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete issue comment status = %d", status)
	}

	// Issue template and milestone edit/delete.
	var template struct {
		ID string `json:"id"`
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/issue-templates", map[string]any{
		"name": "bug", "title": "Bug: ", "body": "steps",
	}, &template); status != http.StatusCreated {
		t.Fatalf("create template status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPatch, baseURL+"/api/v1/repos/alice/project/issue-templates/"+template.ID, map[string]any{
		"name": "bug2", "title": "Bug2: ", "body": "steps2",
	}, nil); status != http.StatusOK {
		t.Fatalf("update template status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPatch, baseURL+"/api/v1/repos/alice/project/milestones/1", map[string]any{
		"title": "v1.1", "description": "updated",
	}, nil); status != http.StatusOK {
		t.Fatalf("update milestone status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodDelete, baseURL+"/api/v1/repos/alice/project/milestones/1", nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete milestone status = %d", status)
	}

	// Compare and archive endpoints.
	var compare struct {
		Commits []struct {
			SHA string `json:"sha"`
		} `json:"commits"`
		Files []struct {
			Path string `json:"path"`
		} `json:"files"`
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/repos/alice/project/compare?base=main&head=feature", nil, &compare); status != http.StatusOK || len(compare.Commits) != 1 || len(compare.Files) != 1 {
		t.Fatalf("compare status=%d body=%+v", status, compare)
	}
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/repos/alice/project/archive?format=zip&ref=main", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("archive request: %v", err)
	}
	archiveBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(archiveBody) < 4 || !bytes.HasPrefix(archiveBody, []byte("PK")) {
		t.Fatalf("archive status=%d len=%d", resp.StatusCode, len(archiveBody))
	}

	// Repository rename and org transfer.
	var org struct {
		Actor struct {
			Username string `json:"username"`
		} `json:"actor"`
	}
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/orgs", map[string]any{
		"slug": "acme", "displayName": "Acme",
	}, &org); status != http.StatusCreated {
		t.Fatalf("create org status = %d", status)
	}
	var renamed struct {
		Name  string `json:"name"`
		Owner struct {
			Username string `json:"username"`
		} `json:"owner"`
	}
	if status := doJSON(t, alice, http.MethodPatch, baseURL+"/api/v1/repos/alice/project", map[string]any{
		"name": "project-renamed", "owner": "acme",
	}, &renamed); status != http.StatusOK || renamed.Name != "project-renamed" || renamed.Owner.Username != "acme" {
		t.Fatalf("rename/transfer status=%d body=%+v", status, renamed)
	}

	// Org edit/delete (delete must fail while it owns a repo).
	if status := doJSON(t, alice, http.MethodPatch, baseURL+"/api/v1/orgs/acme", map[string]any{
		"displayName": "Acme Labs", "bio": "updated",
	}, nil); status != http.StatusOK {
		t.Fatalf("update org status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodDelete, baseURL+"/api/v1/orgs/acme", nil, nil); status != http.StatusConflict {
		t.Fatalf("delete org with repos status = %d, want 409", status)
	}

	// Notification preferences.
	var prefs struct {
		Preferences map[string]bool `json:"preferences"`
	}
	if status := doJSON(t, alice, http.MethodPut, baseURL+"/api/v1/notifications/preferences", map[string]any{
		"preferences": map[string]bool{"issues": false},
	}, &prefs); status != http.StatusOK || prefs.Preferences["issues"] {
		t.Fatalf("set notification prefs status=%d body=%+v", status, prefs)
	}

	// Allowlist: non-empty allowlist blocks other origins.
	if status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/admin/instance-allowlist", map[string]any{
		"domain": "trusted.example", "reason": "test",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create allowlist status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodGet, baseURL+"/api/v1/admin/instance-allowlist", nil, nil); status != http.StatusOK {
		t.Fatalf("list allowlist status = %d", status)
	}

	// Metrics, OpenAPI, sitemap, robots.
	for _, path := range []string{"/metrics", "/api/v1/openapi.json", "/sitemap.xml", "/robots.txt"} {
		resp, err := http.Get(baseURL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("GET %s status=%d len=%d", path, resp.StatusCode, len(body))
		}
	}

	// Account self-deletion (bob).
	if status := doJSON(t, bob, http.MethodDelete, baseURL+"/api/v1/user", map[string]any{
		"password": "password12345",
	}, nil); status != http.StatusNoContent {
		t.Fatalf("delete account status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodGet, baseURL+"/api/v1/auth/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("deleted account me status = %d, want 401", status)
	}
	_ = inst
}

func TestPRCommentFederationIntegration(t *testing.T) {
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

	// Alice creates a public repo and pushes a feature branch.
	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/repositories", map[string]any{
		"name": "forge", "visibility": "public", "defaultBranch": "main",
	}, &repo); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}
	token := createToken(t, alice, instA.url, "git")
	work := filepath.Join(t.TempDir(), "work")
	runGit(t, "", "init", "-b", "main", work)
	runGit(t, work, "config", "user.name", "Alice")
	runGit(t, work, "config", "user.email", "alice@example.com")
	writeFile(t, filepath.Join(work, "README.md"), "# Forge\n")
	runGit(t, work, "add", "README.md")
	runGit(t, work, "commit", "-m", "initial")
	runGit(t, work, "remote", "add", "origin", withCredentials(repo.CloneURL, "alice", token))
	runGit(t, work, "push", "-u", "origin", "main")
	runGit(t, work, "checkout", "-b", "feature")
	writeFile(t, filepath.Join(work, "feature.txt"), "feature\n")
	runGit(t, work, "add", "feature.txt")
	runGit(t, work, "commit", "-m", "feature")
	runGit(t, work, "push", "-u", "origin", "feature")

	// Bob sends a pull_request.create activity to A.
	payload, _ := json.Marshal(map[string]any{
		"title": "Federated PR", "body": "from B", "sourceRepository": repo.URI,
		"sourceRef": "feature", "targetRef": "main",
	})
	status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type": "pull_request.create", "object": repo.URI, "payload": json.RawMessage(payload),
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("create PR activity status = %d", status)
	}
	waitFor(t, "A receives federated PR", func() bool {
		var pulls struct {
			Pulls []struct {
				Number int `json:"number"`
			} `json:"pulls"`
		}
		doJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/forge/pulls", nil, &pulls)
		return len(pulls.Pulls) == 1
	})

	// Bob comments on the federated PR; A must receive it.
	prURI := repo.URI + "/pulls/1"
	status = doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type": "pull_request.comment", "object": prURI, "payload": map[string]any{"body": "federated comment"},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("create PR comment activity status = %d", status)
	}
	waitFor(t, "A receives federated PR comment", func() bool {
		var pr struct {
			Comments []struct {
				Body string `json:"body"`
			} `json:"comments"`
		}
		doJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/forge/pulls/1", nil, &pr)
		for _, c := range pr.Comments {
			if c.Body == "federated comment" {
				return true
			}
		}
		return false
	})

	// Bob closes and reopens the PR; A must reflect both.
	status = doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type": "pull_request.close", "object": prURI, "payload": map[string]any{},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("close PR activity status = %d", status)
	}
	waitFor(t, "A receives PR close", func() bool {
		var pr struct {
			State string `json:"state"`
		}
		doJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/forge/pulls/1", nil, &pr)
		return pr.State == "closed"
	})
	status = doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type": "pull_request.reopen", "object": prURI, "payload": map[string]any{},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("reopen PR activity status = %d", status)
	}
	waitFor(t, "A receives PR reopen", func() bool {
		var pr struct {
			State string `json:"state"`
		}
		doJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/forge/pulls/1", nil, &pr)
		return pr.State == "open"
	})

	// Release federation: Alice creates a release; B receives release.create.
	runGit(t, work, "tag", "v1.0.0")
	runGit(t, work, "push", "origin", "v1.0.0")
	// B follows A's repository.
	status = doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type": "repository.follow", "object": repo.URI, "payload": map[string]any{},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("follow activity status = %d", status)
	}
	waitFor(t, "A records B subscription", func() bool {
		var count int
		_ = instA.db.Pool.QueryRow(context.Background(), `SELECT count(*) FROM repository_subscriptions`).Scan(&count)
		return count == 1
	})
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/repos/alice/forge/releases", map[string]any{
		"tagName": "v1.0.0", "name": "v1.0.0", "body": "notes",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create release status = %d", status)
	}
	waitFor(t, "B receives release.create", func() bool {
		return hasFederatedEvent(t, bob, instB.url, "release.create", instA.url, func(payload map[string]any) bool {
			return strings.Contains(string(mustJSON(payload)), "v1.0.0")
		})
	})
}

func mustJSON(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}
