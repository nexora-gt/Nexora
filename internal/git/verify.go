package git

import (
	"context"
	"fmt"
	"strings"
)

// CommitSignature describes the signature metadata embedded in a commit.
type CommitSignature struct {
	Signed   bool   `json:"signed"`
	Verified bool   `json:"verified"`
	Signer   string `json:"signer,omitempty"`
	KeyType  string `json:"keyType,omitempty"`
	Status   string `json:"status"`
	Message  string `json:"message,omitempty"`
}

// VerifyCommitSignature inspects a commit's gpgsig header and reports whether
// it is signed. Cryptographic verification is delegated to `git verify-commit`
// when the signer's key is available in the local Git configuration; otherwise
// the commit is reported as signed but unverified.
func (r *Repo) VerifyCommitSignature(ctx context.Context, revision string) (CommitSignature, error) {
	sha, err := r.ResolveCommit(ctx, revision)
	if err != nil {
		return CommitSignature{}, err
	}
	out, _, err := run(ctx, r.Dir, nil, "cat-file", "commit", sha)
	if err != nil {
		return CommitSignature{}, fmt.Errorf("read commit: %w", err)
	}
	text := string(out)
	if !strings.Contains(text, "\ngpgsig ") && !strings.Contains(text, "\ngpgsig-sha256 ") {
		return CommitSignature{Signed: false, Verified: false, Status: "unsigned"}, nil
	}
	// git verify-commit writes its human-readable result to stderr.
	verifyOut, verifyErrOut, verifyErr := run(ctx, r.Dir, nil, "verify-commit", "--raw", sha)
	message := strings.TrimSpace(string(verifyErrOut))
	if message == "" {
		message = strings.TrimSpace(string(verifyOut))
	}
	if verifyErr != nil {
		return CommitSignature{
			Signed:   true,
			Verified: false,
			Status:   "unverified",
			Message:  "signature present but could not be verified with locally trusted keys",
		}, nil
	}
	signer := ""
	keyType := "gpg"
	for _, line := range strings.Split(message, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "Good signature from "):
			signer = strings.Trim(strings.TrimPrefix(trimmed, "Good signature from "), `"`)
		case strings.HasPrefix(trimmed, `Good "git" signature for `):
			keyType = "ssh"
			signer = strings.Trim(strings.TrimPrefix(trimmed, `Good "git" signature for `), `"`)
		case strings.HasPrefix(trimmed, `Good "ssh" signature for `):
			keyType = "ssh"
			signer = strings.Trim(strings.TrimPrefix(trimmed, `Good "ssh" signature for `), `"`)
		}
	}
	return CommitSignature{
		Signed:   true,
		Verified: true,
		Signer:   signer,
		KeyType:  keyType,
		Status:   "verified",
		Message:  message,
	}, nil
}
