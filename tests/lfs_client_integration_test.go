//go:build integration

package tests

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLFSClientEndToEndIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("git-lfs is not installed")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "LFSClient", urlA)
	alice := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	aliceToken := createToken(t, alice, inst.url, "alice-git")
	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "lfs-project", "visibility": "public", "defaultBranch": "main",
	}, &repo); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}

	work := filepath.Join(t.TempDir(), "work")
	runGit(t, "", "init", "-b", "main", work)
	runGit(t, work, "config", "user.name", "Alice")
	runGit(t, work, "config", "user.email", "alice@example.com")
	runGit(t, work, "lfs", "install", "--local")
	runGit(t, work, "lfs", "track", "*.bin")
	writeFile(t, filepath.Join(work, "README.md"), "# LFS Project\n")
	binaryContent := []byte("binary-lfs-payload-0123456789\x00\x01\x02")
	writeFile(t, filepath.Join(work, "data.bin"), string(binaryContent))
	runGit(t, work, "add", ".gitattributes", "README.md", "data.bin")
	runGit(t, work, "commit", "-m", "add lfs binary")
	runGit(t, work, "remote", "add", "origin", withCredentials(repo.CloneURL, "alice", aliceToken))
	runGit(t, work, "push", "-u", "origin", "main")

	// Clone with a fresh repository and verify git-lfs smudges the object.
	cloneDir := filepath.Join(t.TempDir(), "clone")
	runGit(t, "", "clone", "-q", withCredentials(repo.CloneURL, "alice", aliceToken), cloneDir)
	runGit(t, cloneDir, "lfs", "install", "--local")
	runGit(t, cloneDir, "lfs", "pull")
	if got := readFile(t, filepath.Join(cloneDir, "data.bin")); got != string(binaryContent) {
		t.Fatalf("LFS smudged content mismatch: got %q want %q", got, binaryContent)
	}
	if got := readFile(t, filepath.Join(cloneDir, "README.md")); got != "# LFS Project\n" {
		t.Fatalf("README mismatch: %q", got)
	}
	// Real git-lfs lock / locks / unlock round-trip against the locking API.
	if out := runGit(t, cloneDir, "lfs", "lock", "data.bin"); !strings.Contains(out, "data.bin") {
		t.Fatalf("git lfs lock output = %q", out)
	}
	if out := runGit(t, cloneDir, "lfs", "locks"); !strings.Contains(out, "data.bin") || !strings.Contains(out, "alice") {
		t.Fatalf("git lfs locks output = %q", out)
	}
	if out := runGit(t, cloneDir, "lfs", "unlock", "data.bin"); !strings.Contains(out, "data.bin") {
		t.Fatalf("git lfs unlock output = %q", out)
	}
	// The stored Git blob must be an LFS pointer, not the raw binary.
	pointerDir := filepath.Join(t.TempDir(), "pointer")
	runGit(t, "", "-c", "filter.lfs.smudge=cat", "-c", "filter.lfs.required=false", "clone", "-q", repo.CloneURL, pointerDir)
	if data, err := os.ReadFile(filepath.Join(pointerDir, "data.bin")); err != nil {
		t.Fatalf("read pointer: %v", err)
	} else if string(data) == string(binaryContent) {
		t.Fatal("repository stored raw binary instead of an LFS pointer")
	}
}
