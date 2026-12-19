package git

import (
	"context"
	"errors"
	"strings"
)

// ReadFileAtRevision returns the raw contents of a file at a commit revision.
func (r *Repo) ReadFileAtRevision(ctx context.Context, revision, filePath string) ([]byte, error) {
	sha, err := r.ResolveCommit(ctx, revision)
	if err != nil {
		return nil, err
	}
	if err := ValidatePath(filePath); err != nil {
		return nil, err
	}
	out, stderr, err := run(ctx, r.Dir, nil, "show", sha+":"+filePath)
	if err != nil {
		msg := strings.ToLower(string(stderr))
		if strings.Contains(msg, "does not exist") || strings.Contains(msg, "exists on disk") || strings.Contains(msg, "unknown revision") {
			return nil, ErrNotBlob
		}
		return nil, err
	}
	return out, nil
}

// DiffNames lists file paths changed between two commits.
func (r *Repo) DiffNames(ctx context.Context, baseSHA, headSHA string) ([]string, error) {
	base, err := r.ResolveCommit(ctx, baseSHA)
	if err != nil {
		return nil, err
	}
	head, err := r.ResolveCommit(ctx, headSHA)
	if err != nil {
		return nil, err
	}
	out, stderr, err := run(ctx, r.Dir, nil, "diff", "--name-only", "--no-renames", base, head)
	if err != nil {
		return nil, errors.New("diff names: " + strings.TrimSpace(string(stderr)))
	}
	names := make([]string, 0)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			names = append(names, line)
		}
	}
	return names, nil
}
