package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	ErrRefNotFound       = errors.New("ref not found")
	ErrRevisionNotFound  = errors.New("revision not found")
	ErrNotTree           = errors.New("path is not a tree")
	ErrNotBlob           = errors.New("path is not a blob")
	ErrMergeConflict     = errors.New("merge conflict")
	ErrTooLarge          = errors.New("object is too large")
	ErrRefUpdateConflict = errors.New("ref update conflict")
	ErrInvalidRef        = errors.New("invalid ref")
	ErrInvalidPath       = errors.New("invalid path")
	ErrInvalidRevision   = errors.New("invalid revision")
)

var (
	hexSHARegex = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Repo represents a local bare Git repository.
type Repo struct {
	Dir string
}

// InitBare creates a bare repository and configures Nexora's internal ref rules.
func InitBare(ctx context.Context, dir, defaultBranch string) (*Repo, error) {
	if strings.TrimSpace(defaultBranch) == "" || strings.HasPrefix(defaultBranch, "-") {
		return nil, fmt.Errorf("%w: default branch", ErrInvalidRef)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return nil, fmt.Errorf("create repository parent: %w", err)
	}
	if _, stderr, err := run(ctx, "", nil, "init", "--bare", "--initial-branch="+defaultBranch, dir); err != nil {
		return nil, fmt.Errorf("git init: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	repo := &Repo{Dir: dir}
	if err := repo.configureBare(ctx); err != nil {
		return nil, err
	}
	return repo, nil
}

// ForkBare clones a bare repository using Git alternates so the fork shares
// immutable objects with its source while keeping independent refs. The source
// directory must remain available for alternates to resolve.
func ForkBare(ctx context.Context, sourceDir, destDir string) (*Repo, error) {
	if strings.TrimSpace(sourceDir) == "" || strings.TrimSpace(destDir) == "" {
		return nil, ErrInvalidPath
	}
	if err := os.MkdirAll(filepath.Dir(destDir), 0o755); err != nil {
		return nil, fmt.Errorf("create fork parent: %w", err)
	}
	if _, stderr, err := run(ctx, "", nil, "clone", "--bare", "--shared", sourceDir, destDir); err != nil {
		return nil, fmt.Errorf("git clone --shared: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	repo := &Repo{Dir: destDir}
	if err := repo.configureBare(ctx); err != nil {
		return nil, err
	}
	return repo, nil
}

func (r *Repo) configureBare(ctx context.Context) error {
	configs := [][2]string{
		{"http.receivepack", "true"},
		{"uploadpack.hideRefs", "refs/nexora"},
		{"receivepack.hideRefs", "refs/nexora"},
	}
	for _, kv := range configs {
		if _, stderr, err := run(ctx, r.Dir, nil, "config", kv[0], kv[1]); err != nil {
			return fmt.Errorf("git config %s: %w (%s)", kv[0], err, strings.TrimSpace(string(stderr)))
		}
	}
	return r.installPreReceiveHook()
}

const preReceiveHook = `#!/bin/sh
# Nexora: internal PR refs are server-managed, and protected branches/tags reject direct client pushes.
status=0
git_dir=$(git rev-parse --git-dir 2>/dev/null)
if [ -f "$git_dir/nexora-archived" ]; then
  echo "nexora: repository is archived and read-only" >&2
  exit 1
fi
protected_file="$git_dir/nexora-protected-refs"
protected_tags_file="$git_dir/nexora-protected-tags"
while read oldrev newrev refname; do
  case "$refname" in
    refs/nexora/*)
      echo "nexora: refs/nexora/* are server-managed and cannot be updated by clients" >&2
      status=1
      continue
      ;;
  esac
  case "$refname" in
    refs/heads/*)
      branch=${refname#refs/heads/}
      if [ -f "$protected_file" ]; then
        while IFS= read -r pattern; do
          [ -z "$pattern" ] && continue
          case "$branch" in
            $pattern)
              echo "nexora: branch '$branch' is protected; use a pull request" >&2
              status=1
              ;;
          esac
        done < "$protected_file"
      fi
      ;;
    refs/tags/*)
      tag=${refname#refs/tags/}
      if [ -f "$protected_tags_file" ]; then
        while IFS= read -r pattern; do
          [ -z "$pattern" ] && continue
          case "$tag" in
            $pattern)
              echo "nexora: tag '$tag' is protected and cannot be pushed" >&2
              status=1
              ;;
          esac
        done < "$protected_tags_file"
      fi
      ;;
  esac
done
exit $status
`

// InstallHooks writes the current server-side hooks into the repository.
func (r *Repo) InstallHooks() error {
	return r.installPreReceiveHook()
}

// WriteProtectedPatterns mirrors branch-protection patterns into the bare
// repository so the pre-receive hook can reject direct pushes.
func (r *Repo) WriteProtectedPatterns(patterns []string) error {
	path := filepath.Join(r.Dir, "nexora-protected-refs")
	if len(patterns) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	content := strings.Join(patterns, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return err
	}
	return nil
}

// WriteProtectedTagPatterns mirrors protected tag patterns into the bare
// repository so the pre-receive hook can reject protected tag updates.
func (r *Repo) WriteProtectedTagPatterns(patterns []string) error {
	path := filepath.Join(r.Dir, "nexora-protected-tags")
	if len(patterns) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	content := strings.Join(patterns, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return err
	}
	return nil
}

// SetArchived toggles the archived marker used by the pre-receive hook.
func (r *Repo) SetArchived(archived bool) error {
	path := filepath.Join(r.Dir, "nexora-archived")
	if archived {
		if err := os.WriteFile(path, []byte("archived\n"), 0o644); err != nil {
			return err
		}
	} else if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return r.InstallHooks()
}

func (r *Repo) installPreReceiveHook() error {
	hooksDir := filepath.Join(r.Dir, "hooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		return fmt.Errorf("create hooks dir: %w", err)
	}
	path := filepath.Join(hooksDir, "pre-receive")
	if err := os.WriteFile(path, []byte(preReceiveHook), 0o755); err != nil {
		return fmt.Errorf("write pre-receive hook: %w", err)
	}
	_ = os.Chmod(path, 0o755)
	return nil
}

func run(ctx context.Context, dir string, extraEnv []string, args ...string) (stdout, stderr []byte, err error) {
	gitArgs := make([]string, 0, len(args)+2)
	if dir != "" {
		gitArgs = append(gitArgs, "-C", dir)
	}
	gitArgs = append(gitArgs, args...)
	cmd := exec.CommandContext(ctx, "git", gitArgs...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.Env = append(cmd.Env, extraEnv...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), err
}

// ValidateBranchName checks a branch name with Git's own rules.
func ValidateBranchName(ctx context.Context, name string) error {
	if name == "" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "refs/") {
		return ErrInvalidRef
	}
	if _, stderr, err := run(ctx, "", nil, "check-ref-format", "--branch", name); err != nil {
		return fmt.Errorf("%w: %s (%s)", ErrInvalidRef, name, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// ValidatePath rejects absolute and parent-traversing paths.
func ValidatePath(path string) error {
	if path == "" {
		return nil
	}
	if strings.ContainsRune(path, 0) || strings.Contains(path, "\\") || strings.HasPrefix(path, "/") {
		return ErrInvalidPath
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return ErrInvalidPath
		}
	}
	return nil
}

// ValidateRevision rejects values that could be interpreted as options or
// revision syntax we do not want to pass to Git.
func ValidateRevision(revision string) error {
	if revision == "" || strings.HasPrefix(revision, "-") || strings.ContainsAny(revision, "\x00\r\n") {
		return ErrInvalidRevision
	}
	return nil
}

// SetDefaultBranch points HEAD at refs/heads/<branch>.
func (r *Repo) SetDefaultBranch(ctx context.Context, branch string) error {
	if err := ValidateBranchName(ctx, branch); err != nil {
		return err
	}
	if _, stderr, err := run(ctx, r.Dir, nil, "symbolic-ref", "HEAD", "refs/heads/"+branch); err != nil {
		return fmt.Errorf("set default branch: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// ResolveCommit resolves a branch, tag, or SHA to a commit SHA.
func (r *Repo) ResolveCommit(ctx context.Context, revision string) (string, error) {
	if err := ValidateRevision(revision); err != nil {
		return "", err
	}
	out, stderr, err := run(ctx, r.Dir, nil, "rev-parse", "--verify", revision+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%w: %s (%s)", ErrRevisionNotFound, revision, strings.TrimSpace(string(stderr)))
	}
	sha := strings.TrimSpace(string(out))
	if !hexSHARegex.MatchString(sha) {
		return "", fmt.Errorf("%w: %s", ErrRevisionNotFound, revision)
	}
	return sha, nil
}

// ResolveCommitOrEmpty is ResolveCommit returning an empty string when the
// revision does not exist (for example an unborn default branch).
func (r *Repo) ResolveCommitOrEmpty(ctx context.Context, revision string) (string, error) {
	sha, err := r.ResolveCommit(ctx, revision)
	if errors.Is(err, ErrRevisionNotFound) {
		return "", nil
	}
	return sha, err
}

// ResolveRef resolves an exact ref name to an object SHA.
func (r *Repo) ResolveRef(ctx context.Context, fullRef string) (string, error) {
	if err := validateFullRef(fullRef); err != nil {
		return "", err
	}
	out, stderr, err := run(ctx, r.Dir, nil, "show-ref", "--verify", "--hash", fullRef)
	if err != nil {
		return "", fmt.Errorf("%w: %s (%s)", ErrRefNotFound, fullRef, strings.TrimSpace(string(stderr)))
	}
	sha := strings.TrimSpace(string(out))
	if !hexSHARegex.MatchString(sha) {
		return "", fmt.Errorf("%w: %s", ErrRefNotFound, fullRef)
	}
	return sha, nil
}

func validateFullRef(ref string) error {
	if ref == "" || strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, "\x00\r\n ~^:?*[\\") || strings.Contains(ref, "..") {
		return ErrInvalidRef
	}
	if !strings.HasPrefix(ref, "refs/") {
		return ErrInvalidRef
	}
	return nil
}

// UpdateRef moves a ref, optionally requiring an expected old value.
func (r *Repo) UpdateRef(ctx context.Context, fullRef, newSHA, oldSHA string) error {
	if err := validateFullRef(fullRef); err != nil {
		return err
	}
	if !hexSHARegex.MatchString(newSHA) {
		return fmt.Errorf("%w: invalid SHA", ErrInvalidRef)
	}
	args := []string{"update-ref", fullRef, newSHA}
	if oldSHA != "" {
		if !hexSHARegex.MatchString(oldSHA) {
			return fmt.Errorf("%w: invalid old SHA", ErrInvalidRef)
		}
		args = append(args, oldSHA)
	}
	if _, stderr, err := run(ctx, r.Dir, nil, args...); err != nil {
		msg := strings.ToLower(string(stderr))
		if strings.Contains(msg, "old value") || strings.Contains(msg, "cannot lock ref") || strings.Contains(msg, "but expected") {
			return fmt.Errorf("%w: %s", ErrRefUpdateConflict, strings.TrimSpace(string(stderr)))
		}
		return fmt.Errorf("update ref %s: %w (%s)", fullRef, err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// DeleteRef deletes a ref.
func (r *Repo) DeleteRef(ctx context.Context, fullRef string) error {
	if err := validateFullRef(fullRef); err != nil {
		return err
	}
	if _, stderr, err := run(ctx, r.Dir, nil, "update-ref", "-d", fullRef); err != nil {
		return fmt.Errorf("delete ref %s: %w (%s)", fullRef, err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// Ref is a branch or tag summary.
type Ref struct {
	Name      string `json:"name"`
	SHA       string `json:"sha"`
	Subject   string `json:"subject"`
	Author    string `json:"author"`
	UpdatedAt string `json:"updatedAt"`
}

func (r *Repo) ListBranches(ctx context.Context) ([]Ref, error) {
	return r.listRefs(ctx, "refs/heads", "refs/heads/")
}

func (r *Repo) ListTags(ctx context.Context) ([]Ref, error) {
	return r.listRefs(ctx, "refs/tags", "refs/tags/")
}

func (r *Repo) listRefs(ctx context.Context, namespace, stripPrefix string) ([]Ref, error) {
	format := "%(refname)%00%(objectname)%00%(subject)%00%(authorname)%00%(committerdate:iso-strict)"
	out, stderr, err := run(ctx, r.Dir, nil, "for-each-ref", "--sort=-committerdate", "--format="+format, namespace)
	if err != nil {
		return nil, fmt.Errorf("list refs: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	if len(out) == 0 {
		return []Ref{}, nil
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	refs := make([]Ref, 0, len(lines))
	for _, line := range lines {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\x00")
		if len(parts) < 5 {
			continue
		}
		name := strings.TrimPrefix(parts[0], stripPrefix)
		refs = append(refs, Ref{
			Name:      name,
			SHA:       parts[1],
			Subject:   parts[2],
			Author:    parts[3],
			UpdatedAt: parts[4],
		})
	}
	return refs, nil
}

// TreeEntry is one entry in a Git tree.
type TreeEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	OID  string `json:"oid"`
	Size int64  `json:"size"`
}

// ListTree lists a directory at revision:path. Use an empty path for root.
func (r *Repo) ListTree(ctx context.Context, revision, path string) ([]TreeEntry, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	commitSHA, err := r.ResolveCommit(ctx, revision)
	if err != nil {
		return nil, err
	}
	treeish := commitSHA
	if path != "" {
		treeish = commitSHA + ":" + path
	}
	out, stderr, err := run(ctx, r.Dir, nil, "ls-tree", "-z", "-l", treeish)
	if err != nil {
		msg := strings.ToLower(string(stderr))
		if strings.Contains(msg, "not a tree") {
			return nil, ErrNotTree
		}
		return nil, fmt.Errorf("ls-tree: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	records := strings.Split(string(out), "\x00")
	entries := make([]TreeEntry, 0, len(records))
	for _, record := range records {
		if record == "" {
			continue
		}
		meta, name, ok := strings.Cut(record, "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) < 4 {
			continue
		}
		size := int64(0)
		if fields[3] != "-" {
			size, _ = strconv.ParseInt(fields[3], 10, 64)
		}
		entryPath := name
		if path != "" {
			entryPath = path + "/" + name
		}
		entries = append(entries, TreeEntry{
			Name: name,
			Path: entryPath,
			Mode: fields[0],
			Type: fields[1],
			OID:  fields[2],
			Size: size,
		})
	}
	return entries, nil
}

// ReadBlob returns file contents at revision:path, refusing objects over maxBytes.
func (r *Repo) ReadBlob(ctx context.Context, revision, path string, maxBytes int64) ([]byte, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	if path == "" {
		return nil, ErrNotBlob
	}
	commitSHA, err := r.ResolveCommit(ctx, revision)
	if err != nil {
		return nil, err
	}
	spec := commitSHA + ":" + path
	sizeOut, stderr, err := run(ctx, r.Dir, nil, "cat-file", "-s", spec)
	if err != nil {
		msg := strings.ToLower(string(stderr))
		if strings.Contains(msg, "not a valid object") || strings.Contains(msg, "exists on disk") || strings.Contains(msg, "not a blob") || strings.Contains(msg, "is a tree") {
			return nil, ErrNotBlob
		}
		return nil, fmt.Errorf("cat-file size: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(sizeOut)), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("parse blob size: %w", err)
	}
	if maxBytes > 0 && size > maxBytes {
		return nil, ErrTooLarge
	}
	out, stderr, err := run(ctx, r.Dir, nil, "cat-file", "blob", spec)
	if err != nil {
		return nil, fmt.Errorf("cat-file blob: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return out, nil
}

// CommitDetail describes a full commit.
type CommitDetail struct {
	SHA            string   `json:"sha"`
	AuthorName     string   `json:"authorName"`
	AuthorEmail    string   `json:"authorEmail"`
	AuthorDate     string   `json:"authorDate"`
	CommitterName  string   `json:"committerName"`
	CommitterEmail string   `json:"committerEmail"`
	CommitterDate  string   `json:"committerDate"`
	Parents        []string `json:"parents"`
	Message        string   `json:"message"`
}

// CommitSummary is a compact commit entry for lists.
type CommitSummary struct {
	SHA         string `json:"sha"`
	AuthorName  string `json:"authorName"`
	AuthorEmail string `json:"authorEmail"`
	AuthorDate  string `json:"authorDate"`
	Subject     string `json:"subject"`
}

const commitDetailFormat = "%H%x00%an%x00%ae%x00%aI%x00%cn%x00%ce%x00%cI%x00%P%x00%B"
const commitSummaryFormat = "%H%x1f%an%x1f%ae%x1f%aI%x1f%s%x1e"

// ShowCommit returns a full commit detail.
func (r *Repo) ShowCommit(ctx context.Context, revision string) (CommitDetail, error) {
	sha, err := r.ResolveCommit(ctx, revision)
	if err != nil {
		return CommitDetail{}, err
	}
	out, stderr, err := run(ctx, r.Dir, nil, "show", "-s", "--format="+commitDetailFormat, sha)
	if err != nil {
		return CommitDetail{}, fmt.Errorf("show commit: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	parts := strings.Split(string(out), "\x00")
	if len(parts) < 9 {
		return CommitDetail{}, errors.New("unexpected commit format")
	}
	detail := CommitDetail{
		SHA:            parts[0],
		AuthorName:     parts[1],
		AuthorEmail:    parts[2],
		AuthorDate:     parts[3],
		CommitterName:  parts[4],
		CommitterEmail: parts[5],
		CommitterDate:  parts[6],
		Message:        strings.TrimRight(parts[8], "\n"),
	}
	if strings.TrimSpace(parts[7]) != "" {
		detail.Parents = strings.Fields(parts[7])
	}
	return detail, nil
}

// Log returns commits reachable from revision, newest first.
func (r *Repo) Log(ctx context.Context, revision string, limit, offset int) ([]CommitSummary, error) {
	sha, err := r.ResolveCommit(ctx, revision)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}
	out, stderr, err := run(ctx, r.Dir, nil, "log", "--format="+commitSummaryFormat, "-n", strconv.Itoa(limit), "--skip", strconv.Itoa(offset), sha)
	if err != nil {
		return nil, fmt.Errorf("git log: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return parseCommitSummaries(out), nil
}

// LogRange returns commits in base..head, oldest first.
func (r *Repo) LogRange(ctx context.Context, baseSHA, headSHA string, limit int) ([]CommitSummary, error) {
	if !hexSHARegex.MatchString(baseSHA) || !hexSHARegex.MatchString(headSHA) {
		return nil, ErrInvalidRevision
	}
	if limit <= 0 || limit > 500 {
		limit = 250
	}
	out, stderr, err := run(ctx, r.Dir, nil, "log", "--reverse", "--format="+commitSummaryFormat, "-n", strconv.Itoa(limit), baseSHA+".."+headSHA)
	if err != nil {
		return nil, fmt.Errorf("git log range: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return parseCommitSummaries(out), nil
}

func parseCommitSummaries(out []byte) []CommitSummary {
	records := strings.Split(string(out), "\x1e")
	result := make([]CommitSummary, 0, len(records))
	for _, record := range records {
		record = strings.Trim(record, "\r\n")
		if record == "" {
			continue
		}
		parts := strings.Split(record, "\x1f")
		if len(parts) < 5 {
			continue
		}
		result = append(result, CommitSummary{
			SHA:         parts[0],
			AuthorName:  parts[1],
			AuthorEmail: parts[2],
			AuthorDate:  parts[3],
			Subject:     parts[4],
		})
	}
	return result
}

// FileDiff is a per-file diff summary.
type FileDiff struct {
	Path    string `json:"path"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
}

// DiffNumStat returns per-file added/deleted counts for base...head.
func (r *Repo) DiffNumStat(ctx context.Context, base, head string) ([]FileDiff, error) {
	if !hexSHARegex.MatchString(base) || !hexSHARegex.MatchString(head) {
		return nil, ErrInvalidRevision
	}
	out, stderr, err := run(ctx, r.Dir, nil, "diff", "--numstat", "--find-renames", base+"..."+head)
	if err != nil {
		return nil, fmt.Errorf("git diff numstat: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	var files []FileDiff
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		added, _ := strconv.Atoi(parts[0])
		deleted, _ := strconv.Atoi(parts[1])
		files = append(files, FileDiff{Path: parts[2], Added: added, Deleted: deleted})
	}
	if files == nil {
		files = []FileDiff{}
	}
	return files, nil
}

// DiffPatch returns a unified patch for base...head, capped at maxBytes.
func (r *Repo) DiffPatch(ctx context.Context, base, head string, maxBytes int64) (string, error) {
	if !hexSHARegex.MatchString(base) || !hexSHARegex.MatchString(head) {
		return "", ErrInvalidRevision
	}
	out, stderr, err := run(ctx, r.Dir, nil, "diff", "--no-color", "--find-renames", base+"..."+head)
	if err != nil {
		return "", fmt.Errorf("git diff: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	if maxBytes > 0 && int64(len(out)) > maxBytes {
		return string(out[:maxBytes]) + "\n... diff truncated ...\n", nil
	}
	return string(out), nil
}

// CommitPatch returns the patch for a single commit.
func (r *Repo) CommitPatch(ctx context.Context, revision string, maxBytes int64) (string, error) {
	sha, err := r.ResolveCommit(ctx, revision)
	if err != nil {
		return "", err
	}
	out, stderr, err := run(ctx, r.Dir, nil, "show", "--format=", "--no-color", "--patch", sha)
	if err != nil {
		return "", fmt.Errorf("git show patch: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	if maxBytes > 0 && int64(len(out)) > maxBytes {
		return string(out[:maxBytes]) + "\n... diff truncated ...\n", nil
	}
	return string(out), nil
}

// FetchLocalRef fetches a ref from another local bare repository into destRef.
func (r *Repo) FetchLocalRef(ctx context.Context, sourceDir, sourceRef, destRef string) (string, error) {
	if err := validateFullRef(sourceRef); err != nil {
		return "", err
	}
	if err := validateFullRef(destRef); err != nil {
		return "", err
	}
	_, stderr, err := run(ctx, r.Dir, nil, "fetch", "--no-tags", sourceDir, "+"+sourceRef+":"+destRef)
	if err != nil {
		return "", fmt.Errorf("git fetch local: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return r.ResolveRef(ctx, destRef)
}

// FetchRemoteRef fetches a ref from an HTTP(S) Git remote into destRef without
// using local credential helpers. The caller is responsible for validating that
// remoteURL is an allowed federation target.
func (r *Repo) FetchRemoteRef(ctx context.Context, remoteURL, sourceRef, destRef string) (string, error) {
	if err := validateFullRef(sourceRef); err != nil {
		return "", err
	}
	if err := validateFullRef(destRef); err != nil {
		return "", err
	}
	if remoteURL == "" || strings.HasPrefix(remoteURL, "-") ||
		!(strings.HasPrefix(remoteURL, "https://") || strings.HasPrefix(remoteURL, "http://")) {
		return "", fmt.Errorf("%w: invalid remote URL", ErrInvalidRef)
	}
	env := []string{
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
	}
	_, stderr, err := run(ctx, r.Dir, env,
		"-c", "credential.helper=",
		"-c", "core.askPass=",
		"fetch", "--no-tags", remoteURL, "+"+sourceRef+":"+destRef)
	if err != nil {
		return "", fmt.Errorf("git fetch remote: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return r.ResolveRef(ctx, destRef)
}

// CreateBundle writes a Git bundle containing ref to destPath. The bundle
// contains only the history reachable from ref.
func (r *Repo) CreateBundle(ctx context.Context, ref, destPath string) error {
	if err := validateFullRef(ref); err != nil {
		return err
	}
	if strings.TrimSpace(destPath) == "" || strings.HasPrefix(destPath, "-") {
		return ErrInvalidPath
	}
	if _, stderr, err := run(ctx, r.Dir, nil, "bundle", "create", destPath, ref); err != nil {
		return fmt.Errorf("git bundle create: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// FetchBundleRef fetches a ref from a local Git bundle into destRef.
func (r *Repo) FetchBundleRef(ctx context.Context, bundlePath, bundleRef, destRef string) (string, error) {
	if err := validateFullRef(bundleRef); err != nil {
		return "", err
	}
	if err := validateFullRef(destRef); err != nil {
		return "", err
	}
	if strings.TrimSpace(bundlePath) == "" || strings.HasPrefix(bundlePath, "-") {
		return "", ErrInvalidPath
	}
	env := []string{
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
	}
	_, stderr, err := run(ctx, r.Dir, env,
		"-c", "credential.helper=",
		"-c", "core.askPass=",
		"fetch", "--no-tags", bundlePath, "+"+bundleRef+":"+destRef)
	if err != nil {
		return "", fmt.Errorf("git fetch bundle: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return r.ResolveRef(ctx, destRef)
}

// Merge creates a merge commit on targetRef without checking out a worktree.
// It refuses conflicts and uses an optimistic old-value check on targetRef.
func (r *Repo) Merge(ctx context.Context, targetRef, headSHA, message, authorName, authorEmail string) (string, error) {
	if err := validateFullRef(targetRef); err != nil {
		return "", err
	}
	if !hexSHARegex.MatchString(headSHA) {
		return "", ErrInvalidRevision
	}
	currentTip, err := r.ResolveRef(ctx, targetRef)
	if err != nil {
		return "", err
	}
	treeOut, stderr, err := run(ctx, r.Dir, nil, "merge-tree", "--write-tree", currentTip, headSHA)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrMergeConflict, strings.TrimSpace(string(stderr)+string(treeOut)))
	}
	lines := strings.Split(strings.TrimSpace(string(treeOut)), "\n")
	if len(lines) == 0 || !hexSHARegex.MatchString(lines[0]) {
		return "", fmt.Errorf("%w: unexpected merge-tree output", ErrMergeConflict)
	}
	treeSHA := lines[0]
	if strings.TrimSpace(authorName) == "" {
		authorName = "Nexora"
	}
	if strings.TrimSpace(authorEmail) == "" {
		authorEmail = "nexora@localhost"
	}
	env := []string{
		"GIT_AUTHOR_NAME=" + authorName,
		"GIT_AUTHOR_EMAIL=" + authorEmail,
		"GIT_COMMITTER_NAME=" + authorName,
		"GIT_COMMITTER_EMAIL=" + authorEmail,
	}
	commitOut, stderr, err := run(ctx, r.Dir, env, "commit-tree", treeSHA, "-p", currentTip, "-p", headSHA, "-m", message)
	if err != nil {
		return "", fmt.Errorf("git commit-tree: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	mergeSHA := strings.TrimSpace(string(commitOut))
	if !hexSHARegex.MatchString(mergeSHA) {
		return "", errors.New("unexpected commit-tree output")
	}
	if err := r.UpdateRef(ctx, targetRef, mergeSHA, currentTip); err != nil {
		return "", err
	}
	return mergeSHA, nil
}

// SquashMerge applies the PR's changes as a single commit on targetRef.
func (r *Repo) SquashMerge(ctx context.Context, targetRef, headSHA, message, authorName, authorEmail string) (string, error) {
	if err := validateFullRef(targetRef); err != nil {
		return "", err
	}
	if !hexSHARegex.MatchString(headSHA) {
		return "", ErrInvalidRevision
	}
	currentTip, err := r.ResolveRef(ctx, targetRef)
	if err != nil {
		return "", err
	}
	treeOut, stderr, err := run(ctx, r.Dir, nil, "merge-tree", "--write-tree", currentTip, headSHA)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrMergeConflict, strings.TrimSpace(string(stderr)+string(treeOut)))
	}
	lines := strings.Split(strings.TrimSpace(string(treeOut)), "\n")
	if len(lines) == 0 || !hexSHARegex.MatchString(lines[0]) {
		return "", fmt.Errorf("%w: unexpected merge-tree output", ErrMergeConflict)
	}
	treeSHA := lines[0]
	if strings.TrimSpace(authorName) == "" {
		authorName = "Nexora"
	}
	if strings.TrimSpace(authorEmail) == "" {
		authorEmail = "nexora@localhost"
	}
	if strings.TrimSpace(message) == "" {
		message = "Squash merge"
	}
	env := []string{
		"GIT_AUTHOR_NAME=" + authorName,
		"GIT_AUTHOR_EMAIL=" + authorEmail,
		"GIT_COMMITTER_NAME=" + authorName,
		"GIT_COMMITTER_EMAIL=" + authorEmail,
	}
	commitOut, stderr, err := run(ctx, r.Dir, env, "commit-tree", treeSHA, "-p", currentTip, "-m", message)
	if err != nil {
		return "", fmt.Errorf("git commit-tree: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	squashSHA := strings.TrimSpace(string(commitOut))
	if !hexSHARegex.MatchString(squashSHA) {
		return "", errors.New("unexpected commit-tree output")
	}
	if err := r.UpdateRef(ctx, targetRef, squashSHA, currentTip); err != nil {
		return "", err
	}
	return squashSHA, nil
}

// RebaseCommit is one commit replayed by RebaseMerge.
type RebaseCommit struct {
	SHA         string
	AuthorName  string
	AuthorEmail string
	AuthorDate  string
	Message     string
}

const rebaseCommitFormat = "%H%x1f%an%x1f%ae%x1f%aI%x1f%B%x1e"

// RebaseCommits returns commits in base..head oldest first with full metadata.
func (r *Repo) RebaseCommits(ctx context.Context, baseSHA, headSHA string) ([]RebaseCommit, error) {
	if !hexSHARegex.MatchString(baseSHA) || !hexSHARegex.MatchString(headSHA) {
		return nil, ErrInvalidRevision
	}
	out, stderr, err := run(ctx, r.Dir, nil, "log", "--reverse", "--format="+rebaseCommitFormat, baseSHA+".."+headSHA)
	if err != nil {
		return nil, fmt.Errorf("git log for rebase: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	records := strings.Split(string(out), "\x1e")
	commits := make([]RebaseCommit, 0, len(records))
	for _, record := range records {
		record = strings.Trim(record, "\r\n")
		if record == "" {
			continue
		}
		parts := strings.SplitN(record, "\x1f", 5)
		if len(parts) < 5 {
			continue
		}
		commits = append(commits, RebaseCommit{
			SHA:         parts[0],
			AuthorName:  parts[1],
			AuthorEmail: parts[2],
			AuthorDate:  parts[3],
			Message:     strings.TrimRight(parts[4], "\n"),
		})
	}
	return commits, nil
}

// RebaseMerge replays the PR commits onto the current target tip and
// fast-forwards targetRef. Conflicts are returned as ErrMergeConflict.
func (r *Repo) RebaseMerge(ctx context.Context, targetRef, headSHA, committerName, committerEmail string) (string, error) {
	if err := validateFullRef(targetRef); err != nil {
		return "", err
	}
	if !hexSHARegex.MatchString(headSHA) {
		return "", ErrInvalidRevision
	}
	currentTip, err := r.ResolveRef(ctx, targetRef)
	if err != nil {
		return "", err
	}
	mergeBase, err := r.MergeBase(ctx, currentTip, headSHA)
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrMergeConflict, err)
	}
	commits, err := r.RebaseCommits(ctx, mergeBase, headSHA)
	if err != nil {
		return "", err
	}
	if len(commits) == 0 {
		return "", fmt.Errorf("%w: no commits to rebase", ErrMergeConflict)
	}
	if strings.TrimSpace(committerName) == "" {
		committerName = "Nexora"
	}
	if strings.TrimSpace(committerEmail) == "" {
		committerEmail = "nexora@localhost"
	}
	newTip := currentTip
	now := time.Now().UTC().Format(time.RFC3339)
	for _, commit := range commits {
		detail, err := r.ShowCommit(ctx, commit.SHA)
		if err != nil {
			return "", err
		}
		if len(detail.Parents) == 0 {
			return "", fmt.Errorf("%w: cannot rebase a root commit", ErrInvalidRevision)
		}
		parent := detail.Parents[0]
		treeOut, stderr, err := run(ctx, r.Dir, nil,
			"merge-tree", "--write-tree", "--merge-base="+parent, newTip, commit.SHA)
		if err != nil {
			return "", fmt.Errorf("%w: commit %s: %s", ErrMergeConflict, commit.SHA, strings.TrimSpace(string(stderr)+string(treeOut)))
		}
		lines := strings.Split(strings.TrimSpace(string(treeOut)), "\n")
		if len(lines) == 0 || !hexSHARegex.MatchString(lines[0]) {
			return "", fmt.Errorf("%w: unexpected merge-tree output for commit %s", ErrMergeConflict, commit.SHA)
		}
		env := []string{
			"GIT_AUTHOR_NAME=" + commit.AuthorName,
			"GIT_AUTHOR_EMAIL=" + commit.AuthorEmail,
			"GIT_AUTHOR_DATE=" + commit.AuthorDate,
			"GIT_COMMITTER_NAME=" + committerName,
			"GIT_COMMITTER_EMAIL=" + committerEmail,
			"GIT_COMMITTER_DATE=" + now,
		}
		commitOut, stderr, err := run(ctx, r.Dir, env, "commit-tree", lines[0], "-p", newTip, "-m", commit.Message)
		if err != nil {
			return "", fmt.Errorf("git commit-tree rebase: %w (%s)", err, strings.TrimSpace(string(stderr)))
		}
		newTip = strings.TrimSpace(string(commitOut))
		if !hexSHARegex.MatchString(newTip) {
			return "", errors.New("unexpected commit-tree output")
		}
	}
	if err := r.UpdateRef(ctx, targetRef, newTip, currentTip); err != nil {
		return "", err
	}
	return newTip, nil
}

// IsAncestor reports whether ancestor is reachable from descendant.
func (r *Repo) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	if !hexSHARegex.MatchString(ancestor) || !hexSHARegex.MatchString(descendant) {
		return false, ErrInvalidRevision
	}
	_, _, err := run(ctx, r.Dir, nil, "merge-base", "--is-ancestor", ancestor, descendant)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// PinPRRefs writes base and head hidden refs for a pull request.
func (r *Repo) PinPRRefs(ctx context.Context, prID, baseSHA, headSHA string) error {
	if prID == "" || strings.ContainsAny(prID, "/\\") {
		return ErrInvalidRef
	}
	if err := r.UpdateRef(ctx, "refs/nexora/pr/"+prID+"/base", baseSHA, ""); err != nil {
		return err
	}
	if err := r.UpdateRef(ctx, "refs/nexora/pr/"+prID+"/head", headSHA, ""); err != nil {
		return err
	}
	return nil
}

// MergeBase returns the merge base of two commits.
func (r *Repo) MergeBase(ctx context.Context, a, b string) (string, error) {
	if !hexSHARegex.MatchString(a) || !hexSHARegex.MatchString(b) {
		return "", ErrInvalidRevision
	}
	out, stderr, err := run(ctx, r.Dir, nil, "merge-base", a, b)
	if err != nil {
		return "", fmt.Errorf("merge-base: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	sha := strings.TrimSpace(string(out))
	if !hexSHARegex.MatchString(sha) {
		return "", ErrRevisionNotFound
	}
	return sha, nil
}

// CommitTime parses the author date string used by Git into a time.Time.
func CommitTime(value string) (time.Time, error) {
	return time.Parse(time.RFC3339, value)
}
