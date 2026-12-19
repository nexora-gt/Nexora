package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_TERMINAL_PROMPT=0",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func setupBareAndWork(t *testing.T) (*Repo, string, string) {
	t.Helper()
	root := t.TempDir()
	bareDir := filepath.Join(root, "repo.git")
	bare, err := InitBare(context.Background(), bareDir, "main")
	if err != nil {
		t.Fatalf("InitBare: %v", err)
	}
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "init", "-b", "main")
	runGitTest(t, work, "config", "user.name", "Test")
	runGitTest(t, work, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hello nexora\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "README.md")
	runGitTest(t, work, "commit", "-m", "initial commit")
	runGitTest(t, work, "remote", "add", "origin", bareDir)
	runGitTest(t, work, "push", "origin", "main")
	return bare, work, bareDir
}

func TestInitBareAndReadOperations(t *testing.T) {
	ctx := context.Background()
	repo, _, bareDir := setupBareAndWork(t)
	for _, cfg := range [][2]string{
		{"uploadpack.hideRefs", "refs/nexora"},
		{"receivepack.hideRefs", "refs/nexora"},
		{"http.receivepack", "true"},
	} {
		got := runGitTest(t, bareDir, "config", "--get", cfg[0])
		if got != cfg[1] {
			t.Errorf("config %s = %q, want %q", cfg[0], got, cfg[1])
		}
	}

	sha, err := repo.ResolveCommit(ctx, "main")
	if err != nil {
		t.Fatalf("ResolveCommit: %v", err)
	}
	branches, err := repo.ListBranches(ctx)
	if err != nil || len(branches) != 1 || branches[0].Name != "main" {
		t.Fatalf("ListBranches = %+v, %v", branches, err)
	}
	tree, err := repo.ListTree(ctx, "main", "")
	if err != nil || len(tree) != 1 || tree[0].Name != "README.md" || tree[0].Type != "blob" {
		t.Fatalf("ListTree = %+v, %v", tree, err)
	}
	content, err := repo.ReadBlob(ctx, "main", "README.md", 1024)
	if err != nil || string(content) != "hello nexora\n" {
		t.Fatalf("ReadBlob = %q, %v", content, err)
	}
	commit, err := repo.ShowCommit(ctx, sha)
	if err != nil || commit.SHA != sha || len(commit.Parents) != 0 {
		t.Fatalf("ShowCommit = %+v, %v", commit, err)
	}
	logs, err := repo.Log(ctx, "main", 10, 0)
	if err != nil || len(logs) != 1 || logs[0].Subject != "initial commit" {
		t.Fatalf("Log = %+v, %v", logs, err)
	}
	ancestor, err := repo.IsAncestor(ctx, sha, sha)
	if err != nil || !ancestor {
		t.Fatalf("IsAncestor = %v, %v", ancestor, err)
	}
}

func TestMergeAndConflict(t *testing.T) {
	ctx := context.Background()
	repo, work, _ := setupBareAndWork(t)

	runGitTest(t, work, "checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(work, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "feature.txt")
	runGitTest(t, work, "commit", "-m", "add feature")
	runGitTest(t, work, "push", "origin", "feature")

	base, err := repo.ResolveCommit(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	head, err := repo.ResolveRef(ctx, "refs/heads/feature")
	if err != nil {
		t.Fatal(err)
	}
	mergeSHA, err := repo.Merge(ctx, "refs/heads/main", head, "Merge feature", "Alice", "alice@example.com")
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	detail, err := repo.ShowCommit(ctx, mergeSHA)
	if err != nil || len(detail.Parents) != 2 || detail.Parents[0] != base || detail.Parents[1] != head {
		t.Fatalf("merge commit = %+v, %v", detail, err)
	}

	// Conflicting branches.
	runGitTest(t, work, "checkout", "main")
	runGitTest(t, work, "pull", "origin", "main")
	runGitTest(t, work, "checkout", "-b", "conflict-a")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("from a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "commit", "-am", "change from a")
	runGitTest(t, work, "push", "origin", "conflict-a")

	runGitTest(t, work, "checkout", "main")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("from main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "commit", "-am", "change from main")
	runGitTest(t, work, "push", "origin", "main")

	conflictHead, err := repo.ResolveRef(ctx, "refs/heads/conflict-a")
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.Merge(ctx, "refs/heads/main", conflictHead, "Merge conflict", "Alice", "alice@example.com")
	if !errors.Is(err, ErrMergeConflict) {
		t.Fatalf("Merge conflict error = %v, want ErrMergeConflict", err)
	}
}

func TestSquashAndRebaseMerge(t *testing.T) {
	ctx := context.Background()
	repo, work, _ := setupBareAndWork(t)

	// Build a feature branch with two commits while main advances separately.
	runGitTest(t, work, "checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(work, "feature1.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "feature1.txt")
	runGitTest(t, work, "commit", "-m", "feature one")
	if err := os.WriteFile(filepath.Join(work, "feature2.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "feature2.txt")
	runGitTest(t, work, "commit", "-m", "feature two")
	runGitTest(t, work, "push", "origin", "feature")

	runGitTest(t, work, "checkout", "main")
	if err := os.WriteFile(filepath.Join(work, "main-advance.txt"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "main-advance.txt")
	runGitTest(t, work, "commit", "-m", "main advance")
	runGitTest(t, work, "push", "origin", "main")

	oldMain, err := repo.ResolveRef(ctx, "refs/heads/main")
	if err != nil {
		t.Fatal(err)
	}
	featureTip, err := repo.ResolveRef(ctx, "refs/heads/feature")
	if err != nil {
		t.Fatal(err)
	}
	rebasedHead, err := repo.RebaseMerge(ctx, "refs/heads/main", featureTip, "Alice", "alice@example.com")
	if err != nil {
		t.Fatalf("RebaseMerge: %v", err)
	}
	if rebasedHead == featureTip {
		t.Fatal("rebase should create new commits")
	}
	if ok, err := repo.IsAncestor(ctx, oldMain, rebasedHead); err != nil || !ok {
		t.Fatalf("old main should be ancestor of rebased head: %v %v", ok, err)
	}
	rebasedTip, err := repo.ResolveRef(ctx, "refs/heads/main")
	if err != nil || rebasedTip != rebasedHead {
		t.Fatalf("main tip = %q, want %q (%v)", rebasedTip, rebasedHead, err)
	}
	commits, err := repo.LogRange(ctx, oldMain, rebasedHead, 10)
	if err != nil || len(commits) != 2 || commits[0].Subject != "feature one" || commits[1].Subject != "feature two" {
		t.Fatalf("rebased commits = %+v, %v", commits, err)
	}
	if data, err := repo.ReadBlob(ctx, "main", "feature1.txt", 1024); err != nil || string(data) != "one\n" {
		t.Fatalf("rebased feature1 = %q, %v", data, err)
	}
	if data, err := repo.ReadBlob(ctx, "main", "main-advance.txt", 1024); err != nil || string(data) != "main\n" {
		t.Fatalf("main advance missing after rebase = %q, %v", data, err)
	}

	// Squash two commits into one on top of the updated main.
	runGitTest(t, work, "checkout", "main")
	runGitTest(t, work, "fetch", "origin")
	runGitTest(t, work, "reset", "--hard", "origin/main")
	runGitTest(t, work, "checkout", "-b", "squash-feature")
	if err := os.WriteFile(filepath.Join(work, "squash1.txt"), []byte("s1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "squash1.txt")
	runGitTest(t, work, "commit", "-m", "squash one")
	if err := os.WriteFile(filepath.Join(work, "squash2.txt"), []byte("s2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, work, "add", "squash2.txt")
	runGitTest(t, work, "commit", "-m", "squash two")
	runGitTest(t, work, "push", "origin", "squash-feature")
	squashTip, err := repo.ResolveRef(ctx, "refs/heads/squash-feature")
	if err != nil {
		t.Fatal(err)
	}
	beforeSquash := rebasedHead
	squashHead, err := repo.SquashMerge(ctx, "refs/heads/main", squashTip, "Squash feature (#1)", "Bob", "bob@example.com")
	if err != nil {
		t.Fatalf("SquashMerge: %v", err)
	}
	detail, err := repo.ShowCommit(ctx, squashHead)
	if err != nil || len(detail.Parents) != 1 || detail.Parents[0] != beforeSquash || detail.Message != "Squash feature (#1)" {
		t.Fatalf("squash commit = %+v, %v", detail, err)
	}
	squashedCommits, err := repo.LogRange(ctx, beforeSquash, squashHead, 10)
	if err != nil || len(squashedCommits) != 1 {
		t.Fatalf("squashed history = %+v, %v", squashedCommits, err)
	}
}

func TestPinPRRefs(t *testing.T) {
	ctx := context.Background()
	repo, _, bareDir := setupBareAndWork(t)
	head, err := repo.ResolveCommit(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	prID := "0195f0f3-7c1e-7b2a-9d3e-1a2b3c4d5e6f"
	if err := repo.PinPRRefs(ctx, prID, head, head); err != nil {
		t.Fatalf("PinPRRefs: %v", err)
	}
	refs := runGitTest(t, bareDir, "show-ref")
	if !strings.Contains(refs, "refs/nexora/pr/"+prID+"/head") || !strings.Contains(refs, "refs/nexora/pr/"+prID+"/base") {
		t.Fatalf("pinned refs missing: %s", refs)
	}
	branches, err := repo.ListBranches(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(branches) != 1 {
		t.Fatalf("internal refs leaked into branches: %+v", branches)
	}
}
