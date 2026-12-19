package git

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// CodeSearchResult is one content or filename match from SearchCode.
type CodeSearchResult struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
	Kind string `json:"kind"`
}

var grepLinePattern = regexp.MustCompile(`^[0-9a-f]{40}:(.+?):(\d+):(.*)$`)

// SearchCode searches tracked text files at revision for a fixed literal
// query, and also matches filenames. Results are capped at maxResults.
func (r *Repo) SearchCode(ctx context.Context, revision, query string, maxResults int) ([]CodeSearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("%w: search query is required", ErrInvalidRevision)
	}
	if maxResults <= 0 || maxResults > 200 {
		maxResults = 50
	}
	commitSHA, err := r.ResolveCommit(ctx, revision)
	if err != nil {
		return nil, err
	}
	results := make([]CodeSearchResult, 0)
	out, stderr, err := run(ctx, r.Dir, nil, "grep", "-n", "-I", "-F", "-e", query, commitSHA)
	if err != nil {
		var exitErr *exec.ExitError
		if !(errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && len(strings.TrimSpace(string(stderr))) == 0) {
			return nil, fmt.Errorf("git grep: %w (%s)", err, strings.TrimSpace(string(stderr)))
		}
	} else {
		for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
			if line == "" {
				continue
			}
			matches := grepLinePattern.FindStringSubmatch(line)
			if len(matches) != 4 {
				continue
			}
			lineNo, _ := strconv.Atoi(matches[2])
			results = append(results, CodeSearchResult{
				Path: matches[1],
				Line: lineNo,
				Text: strings.TrimRight(matches[3], "\r"),
				Kind: "content",
			})
			if len(results) >= maxResults {
				return results, nil
			}
		}
	}

	namesOut, stderr, err := run(ctx, r.Dir, nil, "ls-tree", "-r", "--name-only", "-z", commitSHA)
	if err != nil {
		return nil, fmt.Errorf("git ls-tree: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	lowerQuery := strings.ToLower(query)
	seenPath := map[string]struct{}{}
	for _, result := range results {
		seenPath[result.Path] = struct{}{}
	}
	for _, name := range strings.Split(string(namesOut), "\x00") {
		if name == "" {
			continue
		}
		if !strings.Contains(strings.ToLower(name), lowerQuery) {
			continue
		}
		if _, exists := seenPath[name]; exists {
			continue
		}
		results = append(results, CodeSearchResult{Path: name, Line: 0, Text: name, Kind: "path"})
		if len(results) >= maxResults {
			break
		}
	}
	return results, nil
}

// BlameLine is one annotated line from Blame.
type BlameLine struct {
	Line       int    `json:"line"`
	SHA        string `json:"sha"`
	Author     string `json:"author"`
	AuthorTime string `json:"authorTime"`
	Summary    string `json:"summary"`
	Content    string `json:"content"`
}

// Blame returns porcelain blame information for a text file.
func (r *Repo) Blame(ctx context.Context, revision, path string) ([]BlameLine, error) {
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
	out, stderr, err := run(ctx, r.Dir, nil, "blame", "--line-porcelain", commitSHA, "--", path)
	if err != nil {
		return nil, fmt.Errorf("git blame: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	lines := make([]BlameLine, 0)
	var current BlameLine
	var authorUnix int64
	for _, raw := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(raw, "\t") {
			if authorUnix > 0 {
				current.AuthorTime = time.Unix(authorUnix, 0).UTC().Format(time.RFC3339)
			}
			current.Content = strings.TrimPrefix(raw, "\t")
			lines = append(lines, current)
			current = BlameLine{}
			authorUnix = 0
			continue
		}
		fields := strings.Fields(raw)
		if len(fields) >= 3 && len(fields[0]) == 40 && isHexString(fields[0]) {
			current.SHA = fields[0]
			if lineNo, convErr := strconv.Atoi(fields[2]); convErr == nil {
				current.Line = lineNo
			}
			continue
		}
		switch {
		case strings.HasPrefix(raw, "author "):
			current.Author = strings.TrimPrefix(raw, "author ")
		case strings.HasPrefix(raw, "author-time "):
			authorUnix, _ = strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(raw, "author-time ")), 10, 64)
		case strings.HasPrefix(raw, "summary "):
			current.Summary = strings.TrimPrefix(raw, "summary ")
		}
	}
	return lines, nil
}

func isHexString(value string) bool {
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return len(value) > 0
}

// FileHistory returns commits affecting path, following renames.
func (r *Repo) FileHistory(ctx context.Context, revision, path string, limit int) ([]CommitSummary, error) {
	if err := ValidatePath(path); err != nil {
		return nil, err
	}
	if path == "" {
		return nil, ErrInvalidPath
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	commitSHA, err := r.ResolveCommit(ctx, revision)
	if err != nil {
		return nil, err
	}
	out, stderr, err := run(ctx, r.Dir, nil, "log", "--follow", "--format="+commitSummaryFormat,
		"-n", strconv.Itoa(limit), commitSHA, "--", path)
	if err != nil {
		return nil, fmt.Errorf("git log file history: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return parseCommitSummaries(out), nil
}
