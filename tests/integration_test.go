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
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/httpapi"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/storage"
)

type authResponse struct {
	Actor struct {
		Username string `json:"username"`
		URI      string `json:"uri"`
		IsAdmin  bool   `json:"isAdmin"`
	} `json:"actor"`
	CSRFToken string `json:"csrfToken"`
}

type repoResponse struct {
	ID       string `json:"id"`
	URI      string `json:"uri"`
	Name     string `json:"name"`
	CloneURL string `json:"cloneUrl"`
	Owner    struct {
		Username string `json:"username"`
	} `json:"owner"`
}

type issueResponse struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Title  string `json:"title"`
}

type prResponse struct {
	Number           int    `json:"number"`
	State            string `json:"state"`
	Title            string `json:"title"`
	MergedSHA        string `json:"mergedSha"`
	SourceRepository string `json:"sourceRepository"`
	HeadSHA          string `json:"headSha"`
}

type userSession struct {
	client *http.Client
	csrf   string
	actor  authResponse
}

func TestCoreForgeIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	parsed, err := url.Parse(testURL)
	if err != nil {
		t.Fatalf("parse test database URL: %v", err)
	}
	if !strings.Contains(strings.ToLower(parsed.Path), "test") {
		t.Fatalf("refusing to reset non-test database %q", parsed.Path)
	}

	ctx := context.Background()
	db, err := storage.Open(ctx, testURL)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer db.Close()
	if _, err := db.Pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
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
	cfg.InstanceName = "Nexora Test"
	cfg.RegistrationEnabled = true
	cfg.MaxBodyBytes = 1 << 20
	cfg.FederationAllowPrivateNetworks = true
	masterKey, err := identity.LoadOrCreateMasterKey(cfg.MasterKeyFile)
	if err != nil {
		t.Fatalf("master key: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	api, err := httpapi.New(cfg, db, masterKey, nil, logger)
	if err != nil {
		t.Fatalf("httpapi.New: %v", err)
	}
	defer api.Close()
	ts := &httptest.Server{Listener: listener, Config: &http.Server{Handler: api}}
	ts.Start()
	defer ts.Close()

	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, baseURL, "alice", "password12345")
	register(t, bob, baseURL, "bob", "password12345")

	// Alice creates a public repository.
	var repo repoResponse
	status := doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repositories", map[string]any{
		"name": "project", "description": "integration", "visibility": "public", "defaultBranch": "main",
	}, &repo)
	if status != http.StatusCreated {
		t.Fatalf("create repository status = %d", status)
	}
	if repo.CloneURL != baseURL+"/alice/project.git" {
		t.Fatalf("clone URL = %q", repo.CloneURL)
	}

	// Alice creates a PAT and uses real Git to push.
	aliceToken := createToken(t, alice, baseURL, "git-test")
	work := filepath.Join(t.TempDir(), "work")
	runGit(t, "", "init", "-b", "main", work)
	runGit(t, work, "config", "user.name", "Alice")
	runGit(t, work, "config", "user.email", "alice@example.com")
	writeFile(t, filepath.Join(work, "README.md"), "# Project\n\nInitial commit.\n")
	runGit(t, work, "add", "README.md")
	runGit(t, work, "commit", "-m", "initial commit")
	authURL := withCredentials(repo.CloneURL, "alice", aliceToken)
	runGit(t, work, "remote", "add", "origin", authURL)
	runGit(t, work, "push", "-u", "origin", "main")

	// Public anonymous clone must work and must not expose internal PR refs.
	anonClone := filepath.Join(t.TempDir(), "anonymous")
	runGit(t, "", "clone", "-q", repo.CloneURL, anonClone)
	if got := strings.TrimSpace(readFile(t, filepath.Join(anonClone, "README.md"))); !strings.HasPrefix(got, "# Project") {
		t.Fatalf("README after clone = %q", got)
	}
	lsRemote := runGit(t, "", "ls-remote", repo.CloneURL)
	if strings.Contains(lsRemote, "refs/nexora/") {
		t.Fatalf("internal refs leaked in ls-remote:\n%s", lsRemote)
	}
	if !strings.Contains(lsRemote, "refs/heads/main") {
		t.Fatalf("main branch not advertised:\n%s", lsRemote)
	}

	// Feature branch.
	runGit(t, work, "checkout", "-b", "feature/hello")
	writeFile(t, filepath.Join(work, "feature.txt"), "hello from feature\n")
	runGit(t, work, "add", "feature.txt")
	runGit(t, work, "commit", "-m", "add feature")
	runGit(t, work, "push", "-u", "origin", "feature/hello")

	// Bob can open and comment on a public issue; Alice closes it.
	var issue issueResponse
	status = doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/repos/alice/project/issues", map[string]any{
		"title": "First issue", "body": "Found a bug.",
	}, &issue)
	if status != http.StatusCreated || issue.Number != 1 {
		t.Fatalf("create issue status=%d number=%d", status, issue.Number)
	}
	status = doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/issues/1/comments", map[string]any{
		"body": "Thanks, looking into it.",
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("add comment status = %d", status)
	}
	status = doJSON(t, bob, http.MethodPatch, baseURL+"/api/v1/repos/alice/project/issues/1", map[string]any{
		"state": "closed",
	}, &issue)
	if status != http.StatusOK || issue.State != "closed" {
		t.Fatalf("close issue status=%d state=%q", status, issue.State)
	}

	// Direct branch PR: create, diff, review, merge.
	var pull prResponse
	status = doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls", map[string]any{
		"title": "Add feature", "body": "Please review", "sourceRef": "feature/hello", "targetRef": "main",
	}, &pull)
	if status != http.StatusCreated || pull.Number != 1 || pull.State != "open" {
		t.Fatalf("create PR status=%d pull=%+v", status, pull)
	}
	var diff struct {
		Files []struct {
			Path string `json:"path"`
		} `json:"files"`
		Patch string `json:"patch"`
	}
	status = doJSON(t, bob, http.MethodGet, baseURL+"/api/v1/repos/alice/project/pulls/1/diff", nil, &diff)
	if status != http.StatusOK || len(diff.Files) != 1 || diff.Files[0].Path != "feature.txt" || !strings.Contains(diff.Patch, "+hello from feature") {
		t.Fatalf("PR diff status=%d diff=%+v", status, diff)
	}
	status = doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls/1/reviews", map[string]any{
		"state": "approved", "body": "LGTM",
	}, nil)
	if status != http.StatusCreated {
		t.Fatalf("review status = %d", status)
	}
	// Bob is not a collaborator, so merging must be forbidden.
	status = doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls/1/merge", map[string]any{}, nil)
	if status != http.StatusForbidden {
		t.Fatalf("non-member merge status = %d, want 403", status)
	}
	status = doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls/1/merge", map[string]any{}, &pull)
	if status != http.StatusOK || pull.State != "merged" || pull.MergedSHA == "" {
		t.Fatalf("merge status=%d pull=%+v", status, pull)
	}

	// Hidden ref pushes are rejected by the pre-receive hook.
	pushCmd := gitCommand(t, work, "push", "origin", "main:refs/nexora/pr/hack")
	if out, err := pushCmd.CombinedOutput(); err == nil {
		t.Fatalf("push to internal ref unexpectedly succeeded:\n%s", out)
	}

	// Fork-based PR from another local repository.
	var fork repoResponse
	status = doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/repositories", map[string]any{
		"name": "project-fork", "visibility": "public", "defaultBranch": "main",
	}, &fork)
	if status != http.StatusCreated {
		t.Fatalf("create fork status = %d", status)
	}
	bobToken := createToken(t, bob, baseURL, "bob-git")
	forkWork := filepath.Join(t.TempDir(), "fork")
	runGit(t, "", "clone", "-q", repo.CloneURL, forkWork)
	runGit(t, forkWork, "config", "user.name", "Bob")
	runGit(t, forkWork, "config", "user.email", "bob@example.com")
	writeFile(t, filepath.Join(forkWork, "fork.txt"), "from fork\n")
	runGit(t, forkWork, "add", "fork.txt")
	runGit(t, forkWork, "commit", "-m", "fork change")
	forkURL := withCredentials(fork.CloneURL, "bob", bobToken)
	runGit(t, forkWork, "remote", "add", "fork", forkURL)
	runGit(t, forkWork, "push", "-u", "fork", "main")
	runGit(t, forkWork, "checkout", "-b", "fork-feature")
	writeFile(t, filepath.Join(forkWork, "fork2.txt"), "fork feature\n")
	runGit(t, forkWork, "add", "fork2.txt")
	runGit(t, forkWork, "commit", "-m", "fork feature")
	runGit(t, forkWork, "push", "fork", "fork-feature")

	var forkPull prResponse
	status = doJSON(t, bob, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls", map[string]any{
		"title": "Fork feature", "body": "from a fork", "sourceRepository": "bob/project-fork",
		"sourceRef": "fork-feature", "targetRef": "main",
	}, &forkPull)
	if status != http.StatusCreated || forkPull.SourceRepository != baseURL+"/bob/project-fork" {
		t.Fatalf("fork PR status=%d pull=%+v", status, forkPull)
	}
	status = doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/project/pulls/2/merge", map[string]any{}, &forkPull)
	if status != http.StatusOK || forkPull.State != "merged" {
		t.Fatalf("fork PR merge status=%d pull=%+v", status, forkPull)
	}
	// The target repository now contains the fork's file.
	mergedClone := filepath.Join(t.TempDir(), "merged")
	runGit(t, "", "clone", "-q", repo.CloneURL, mergedClone)
	if _, err := os.Stat(filepath.Join(mergedClone, "fork2.txt")); err != nil {
		t.Fatalf("fork file missing after merge: %v", err)
	}

	// Private repository: hidden from Bob until granted read, and read-only for Bob.
	var privateRepo repoResponse
	status = doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repositories", map[string]any{
		"name": "private-project", "visibility": "private", "defaultBranch": "main",
	}, &privateRepo)
	if status != http.StatusCreated {
		t.Fatalf("create private repo status = %d", status)
	}
	status = doJSON(t, bob, http.MethodGet, baseURL+"/api/v1/repos/alice/private-project", nil, nil)
	if status != http.StatusNotFound {
		t.Fatalf("unauthenticated private read status = %d, want 404", status)
	}
	status = doJSON(t, alice, http.MethodPost, baseURL+"/api/v1/repos/alice/private-project/members", map[string]any{
		"username": "bob", "role": "read",
	}, nil)
	if status != http.StatusNoContent {
		t.Fatalf("add member status = %d", status)
	}
	status = doJSON(t, bob, http.MethodGet, baseURL+"/api/v1/repos/alice/private-project", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("member private read status = %d, want 200", status)
	}
	privateClone := filepath.Join(t.TempDir(), "private")
	privateURL := withCredentials(privateRepo.CloneURL, "bob", bobToken)
	runGit(t, "", "clone", "-q", privateURL, privateClone)
	writeFile(t, filepath.Join(privateClone, "secret.txt"), "secret\n")
	runGit(t, privateClone, "config", "user.name", "Bob")
	runGit(t, privateClone, "config", "user.email", "bob@example.com")
	runGit(t, privateClone, "add", "secret.txt")
	runGit(t, privateClone, "commit", "-m", "bob cannot push this")
	push := gitCommand(t, privateClone, "push", "origin", "HEAD:main")
	if out, err := push.CombinedOutput(); err == nil {
		t.Fatalf("read-only member push unexpectedly succeeded:\n%s", out)
	}

	// Anonymous private clone must fail.
	anonPrivate := filepath.Join(t.TempDir(), "anon-private")
	if out, err := gitCommand(t, "", "clone", "-q", privateRepo.CloneURL, anonPrivate).CombinedOutput(); err == nil {
		t.Fatalf("anonymous private clone unexpectedly succeeded:\n%s", out)
	}
}

func newSession(t *testing.T) *userSession {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &userSession{client: &http.Client{Jar: jar, Timeout: 30 * time.Second}}
}

func register(t *testing.T, session *userSession, baseURL, username, password string) {
	t.Helper()
	var resp authResponse
	status := doJSON(t, session, http.MethodPost, baseURL+"/api/v1/auth/register", map[string]any{
		"username": username, "password": password,
	}, &resp)
	if status != http.StatusCreated {
		t.Fatalf("register %s status = %d", username, status)
	}
	if resp.CSRFToken == "" {
		t.Fatalf("register %s returned no csrf token", username)
	}
	session.csrf = resp.CSRFToken
	session.actor = resp
}

func createToken(t *testing.T, session *userSession, baseURL, name string) string {
	t.Helper()
	var resp struct {
		Token string `json:"token"`
	}
	status := doJSON(t, session, http.MethodPost, baseURL+"/api/v1/tokens", map[string]any{"name": name}, &resp)
	if status != http.StatusCreated || !strings.HasPrefix(resp.Token, "nxr_") {
		t.Fatalf("create token status=%d token=%q", status, resp.Token)
	}
	return resp.Token
}

func doJSON(t *testing.T, session *userSession, method, target string, body any, out any) int {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, target, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if session != nil && method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("X-CSRF-Token", session.csrf)
	}
	client := session.client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil && len(data) > 0 && resp.StatusCode < 300 {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("decode %s %s response: %v\n%s", method, target, err, data)
		}
	}
	if resp.StatusCode >= 500 {
		t.Fatalf("%s %s returned %d: %s", method, target, resp.StatusCode, data)
	}
	return resp.StatusCode
}

func withCredentials(cloneURL, username, password string) string {
	u, err := url.Parse(cloneURL)
	if err != nil {
		return cloneURL
	}
	u.User = url.UserPassword(username, password)
	return u.String()
}

func gitCommand(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	gitArgs := make([]string, 0, len(args)+2)
	if dir != "" {
		gitArgs = append(gitArgs, "-C", dir)
	}
	gitArgs = append(gitArgs, args...)
	cmd := exec.Command("git", gitArgs...)
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	return cmd
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := gitCommand(t, dir, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
