//go:build integration

package tests

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nexora.dev/nexora/internal/federation"
	"nexora.dev/nexora/internal/federation/signing"
	"nexora.dev/nexora/internal/identity"
)

func TestPrivateFederationIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, urlB := createFederationTestDatabases(t, testURL)
	instA := newFedInstance(t, "Private A", urlA)
	instB := newFedInstance(t, "Private B", urlB)

	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, instA.url, "alice", "password12345")
	register(t, bob, instB.url, "bob", "password12345")
	aliceToken := createToken(t, alice, instA.url, "alice-git")
	bobToken := createToken(t, bob, instB.url, "bob-git")

	var vault, target repoResponse
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/repositories", map[string]any{
		"name": "vault", "visibility": "private", "defaultBranch": "main",
	}, &vault); status != http.StatusCreated {
		t.Fatalf("create private vault status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repositories", map[string]any{
		"name": "target", "visibility": "public", "defaultBranch": "main",
	}, &target); status != http.StatusCreated {
		t.Fatalf("create target status = %d", status)
	}

	// A private source repository with a feature branch, plus a public target
	// repository that shares the initial commit history.
	work := filepath.Join(t.TempDir(), "vault-work")
	runGit(t, "", "init", "-b", "main", work)
	runGit(t, work, "config", "user.name", "Alice")
	runGit(t, work, "config", "user.email", "alice@example.com")
	writeFile(t, filepath.Join(work, "README.md"), "# Vault\n\nPrivate source.\n")
	runGit(t, work, "add", "README.md")
	runGit(t, work, "commit", "-m", "initial commit")
	runGit(t, work, "remote", "add", "origin", withCredentials(vault.CloneURL, "alice", aliceToken))
	runGit(t, work, "push", "-u", "origin", "main")
	runGit(t, work, "remote", "add", "target", withCredentials(target.CloneURL, "bob", bobToken))
	runGit(t, work, "push", "target", "main")

	runGit(t, work, "checkout", "-b", "feature/secret")
	writeFile(t, filepath.Join(work, "secret.txt"), "top secret\n")
	runGit(t, work, "add", "secret.txt")
	runGit(t, work, "commit", "-m", "add secret feature")
	secretHead := runGit(t, work, "rev-parse", "HEAD")
	runGit(t, work, "push", "origin", "feature/secret")

	// Private repository metadata must not be public.
	req, err := http.NewRequest(http.MethodGet, instA.url+"/alice/vault", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", federation.MediaType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("private repository NP document status = %d, want 404", resp.StatusCode)
	}

	// Before any grant, B cannot create issues on A's private repository.
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type":    "issue.create",
		"object":  vault.URI,
		"payload": map[string]any{"title": "unauthorized issue", "body": "should not be created"},
	}, nil); status != http.StatusAccepted {
		t.Fatalf("create unauthorized activity status = %d", status)
	}
	waitForCountAtLeast(t, instA, 1, `
		SELECT count(*) FROM inbox_events
		WHERE event_type = 'issue.create' AND origin = $1 AND status = 'rejected'`, instB.url)
	if count := queryCount(t, instA, `SELECT count(*) FROM issues WHERE repository_id = $1`, vault.ID); count != 0 {
		t.Fatalf("unauthorized remote created %d issues", count)
	}

	// Grant Bob write access and wait for B to receive the private grant event.
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/repos/alice/vault/grants", map[string]any{
		"actor": bob.actor.Actor.URI,
		"role":  "write",
	}, nil); status != http.StatusCreated {
		t.Fatalf("grant write status = %d", status)
	}
	waitForCountAtLeast(t, instB, 1, `
		SELECT count(*) FROM remote_repository_grants
		WHERE repository_uri = $1 AND actor_uri = $2 AND revoked_at IS NULL`,
		vault.URI, bob.actor.Actor.URI)

	// Bob creates and comments on an issue in the private repository.
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type":    "issue.create",
		"object":  vault.URI,
		"payload": map[string]any{"title": "Private issue", "body": "secret issue body"},
	}, nil); status != http.StatusAccepted {
		t.Fatalf("create private issue activity status = %d", status)
	}
	waitFor(t, "A creates private federated issue", func() bool {
		var list struct {
			Issues []fedIssue `json:"issues"`
		}
		code, err := fetchJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/vault/issues", &list)
		return err == nil && code == http.StatusOK && len(list.Issues) == 1 && list.Issues[0].Title == "Private issue"
	})
	var privateIssue fedIssue
	if code, err := fetchJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/vault/issues/1", &privateIssue); err != nil || code != http.StatusOK {
		t.Fatalf("get private issue: code=%d err=%v", code, err)
	}
	waitFor(t, "B caches private issue event for granted actor", func() bool {
		return hasFederatedEvent(t, bob, instB.url, "issue.create", instA.url, func(payload map[string]any) bool {
			issueObj, _ := payload["issue"].(map[string]any)
			return issueObj != nil && issueObj["uri"] == privateIssue.URI
		})
	})

	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type":    "issue.comment",
		"object":  privateIssue.URI,
		"payload": map[string]any{"body": "private comment from B"},
	}, nil); status != http.StatusAccepted {
		t.Fatalf("create private comment activity status = %d", status)
	}
	waitFor(t, "A records private comment", func() bool {
		var detail fedIssue
		code, err := fetchJSON(t, alice, http.MethodGet, instA.url+"/api/v1/repos/alice/vault/issues/1", &detail)
		return err == nil && code == http.StatusOK && hasComment(detail, bob.actor.Actor.URI, "private comment from B")
	})
	waitFor(t, "B receives private comment event", func() bool {
		return hasFederatedEvent(t, bob, instB.url, "issue.comment", instA.url, func(payload map[string]any) bool {
			return payload["body"] == "private comment from B"
		})
	})

	// TTL purge: expire one private cache row and invoke the admin cleanup.
	var expiredID string
	if err := instB.db.Pool.QueryRow(context.Background(), `
		SELECT id::text FROM inbox_events
		WHERE visibility = 'private' AND repository_uri = $1 AND event_type = 'issue.comment'
		ORDER BY received_at DESC LIMIT 1`, vault.URI).Scan(&expiredID); err != nil {
		t.Fatalf("find private comment cache row: %v", err)
	}
	if _, err := instB.db.Pool.Exec(context.Background(),
		`UPDATE inbox_events SET expires_at = now() - interval '1 minute' WHERE id = $1`, expiredID); err != nil {
		t.Fatal(err)
	}
	var cleanupResp struct {
		PurgedEvents int64 `json:"purgedEvents"`
	}
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/admin/federation/cleanup", map[string]any{}, &cleanupResp); status != http.StatusOK || cleanupResp.PurgedEvents < 1 {
		t.Fatalf("cleanup status=%d purged=%d", status, cleanupResp.PurgedEvents)
	}
	if count := queryCount(t, instB, `SELECT count(*) FROM inbox_events WHERE id = $1`, expiredID); count != 0 {
		t.Fatalf("expired private event still cached")
	}
	if count := queryCount(t, instB, `
		SELECT count(*) FROM inbox_events WHERE visibility = 'private' AND repository_uri = $1`, vault.URI); count == 0 {
		t.Fatalf("expected other private cache rows to remain after partial expiry cleanup")
	}

	// Cross-instance PR from A's private repository to B's public target.
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":   "pull_request.create",
		"object": target.URI,
		"payload": map[string]any{
			"title":            "Private source PR",
			"body":             "proposed from a private repository",
			"sourceRepository": vault.URI,
			"sourceRef":        "feature/secret",
			"targetRef":        "main",
			"headSha":          secretHead,
			"confirmPublish":   true,
		},
	}, nil); status != http.StatusAccepted {
		t.Fatalf("create private-source PR activity status = %d", status)
	}
	var pr fedPull
	waitFor(t, "B creates PR from private source via bundle capability", func() bool {
		var list struct {
			Pulls []fedPull `json:"pulls"`
		}
		code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/target/pulls", &list)
		if err != nil || code != http.StatusOK || len(list.Pulls) != 1 {
			return false
		}
		code, err = fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/target/pulls/1", &pr)
		return err == nil && code == http.StatusOK && pr.State == "open" && pr.HeadSHA == secretHead
	})
	if pr.SourceRepository != vault.URI || pr.SourceRef != "feature/secret" || len(pr.Commits) == 0 {
		t.Fatalf("private-source PR = %+v", pr)
	}
	var prDiff struct {
		Patch string `json:"patch"`
	}
	if code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/target/pulls/1/diff", &prDiff); err != nil || code != http.StatusOK || !strings.Contains(prDiff.Patch, "+top secret") {
		t.Fatalf("private-source PR diff code=%d err=%v patch=%q", code, err, prDiff.Patch)
	}
	waitFor(t, "A receives PR create event", func() bool {
		return hasFederatedEvent(t, alice, instA.url, "pull_request.create", instB.url, func(payload map[string]any) bool {
			prObj, _ := payload["pullRequest"].(map[string]any)
			return prObj != nil && prObj["uri"] == pr.URI
		})
	})

	// Push another commit to the private branch and update the PR through a
	// fresh capability.
	writeFile(t, filepath.Join(work, "secret2.txt"), "more secret\n")
	runGit(t, work, "add", "secret2.txt")
	runGit(t, work, "commit", "-m", "second secret commit")
	updatedSecretHead := runGit(t, work, "rev-parse", "HEAD")
	runGit(t, work, "push", "origin", "feature/secret")
	if status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":   "pull_request.update",
		"object": pr.URI,
		"payload": map[string]any{
			"title":            "Private source PR updated",
			"body":             "updated from private repository",
			"sourceRepository": vault.URI,
			"sourceRef":        "feature/secret",
			"targetRef":        "main",
			"headSha":          updatedSecretHead,
			"confirmPublish":   true,
		},
	}, nil); status != http.StatusAccepted {
		t.Fatalf("private PR update activity status = %d", status)
	}
	waitFor(t, "B applies private-source PR update", func() bool {
		var detail fedPull
		code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/target/pulls/1", &detail)
		if err != nil || code != http.StatusOK {
			return false
		}
		if detail.HeadSHA != updatedSecretHead || detail.Title != "Private source PR updated" || len(detail.Commits) != 2 {
			return false
		}
		pr = detail
		return true
	})
	if code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/target/pulls/1/diff", &prDiff); err != nil || code != http.StatusOK || !strings.Contains(prDiff.Patch, "+more secret") {
		t.Fatalf("private-source PR diff after update code=%d err=%v patch=%q", code, err, prDiff.Patch)
	}

	// A capability is bound to the target origin: a different signer is rejected.
	var capToken string
	if err := instA.db.Pool.QueryRow(context.Background(), `
		SELECT payload->>'sourceCapability' FROM outbox_events
		WHERE event_type = 'pull_request.create'
		ORDER BY created_at DESC LIMIT 1`).Scan(&capToken); err != nil || capToken == "" {
		t.Fatalf("load issued capability token: %v", err)
	}
	keyA, privA := instanceSigningKey(t, instA)
	wrongOriginStatus := sendSignedBundleRequest(t, instA.url, keyA, privA, capToken)
	if wrongOriginStatus != http.StatusForbidden {
		t.Fatalf("capability used with wrong signer origin status = %d, want 403", wrongOriginStatus)
	}

	// Target owner may merge the PR; the private commits become target history.
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repos/bob/target/pulls/1/merge", map[string]any{}, &pr); status != http.StatusOK || pr.State != "merged" {
		t.Fatalf("merge private-source PR status=%d state=%q", status, pr.State)
	}

	// Revoke Bob's grant. B must purge private cache, acknowledge, and reject
	// further activities from Bob.
	revokeURL := instA.url + "/api/v1/repos/alice/vault/grants?actor=" + url.QueryEscape(bob.actor.Actor.URI) + "&reason=done"
	if status := doJSON(t, alice, http.MethodDelete, revokeURL, nil, nil); status != http.StatusNoContent {
		t.Fatalf("revoke grant status = %d", status)
	}
	waitForCountAtLeast(t, instB, 1, `
		SELECT count(*) FROM remote_repository_grants
		WHERE repository_uri = $1 AND actor_uri = $2 AND revoked_at IS NOT NULL`,
		vault.URI, bob.actor.Actor.URI)
	waitFor(t, "B purges private cached events after revoke", func() bool {
		return queryCount(t, instB, `
			SELECT count(*) FROM inbox_events
			WHERE visibility = 'private' AND repository_uri = $1`, vault.URI) == 0
	})
	waitFor(t, "A receives repository.revoke.ack", func() bool {
		return queryCount(t, instA, `
			SELECT count(*) FROM inbox_events
			WHERE event_type = 'repository.revoke.ack' AND origin = $1 AND status = 'processed'`, instB.url) >= 1
	})

	// A revoked actor cannot use cached access, and new activities are rejected.
	beforeRejected := queryCount(t, instA, `
		SELECT count(*) FROM inbox_events
		WHERE event_type = 'issue.comment' AND origin = $1 AND status = 'rejected'`, instB.url)
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/federation/activities", map[string]any{
		"type":    "issue.comment",
		"object":  privateIssue.URI,
		"payload": map[string]any{"body": "after revoke"},
	}, nil); status != http.StatusAccepted {
		t.Fatalf("post-revoke activity status = %d", status)
	}
	waitFor(t, "A rejects post-revoke private comment", func() bool {
		return queryCount(t, instA, `
			SELECT count(*) FROM inbox_events
			WHERE event_type = 'issue.comment' AND origin = $1 AND status = 'rejected'`, instB.url) > beforeRejected
	})
	waitFor(t, "B receives no private events after revoke", func() bool {
		return queryCount(t, instB, `
			SELECT count(*) FROM inbox_events
			WHERE visibility = 'private' AND repository_uri = $1`, vault.URI) == 0
	})
	if count := queryCount(t, instA, `SELECT count(*) FROM issue_comments WHERE issue_id = $1`, privateIssue.ID); count != 1 {
		t.Fatalf("issue comments after revoked activity = %d, want 1", count)
	}

	// Master key rotation re-encrypts all stored private keys and keeps a backup.
	oldKey := append([]byte(nil), instA.masterKey...)
	backupPath, err := identity.RotateMasterKeyFile(context.Background(), instA.db, instA.cfg.MasterKeyFile)
	if err != nil {
		t.Fatalf("RotateMasterKeyFile: %v", err)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("master key backup missing: %v", err)
	}
	newKey, err := identity.LoadOrCreateMasterKey(instA.cfg.MasterKeyFile)
	if err != nil {
		t.Fatalf("load rotated master key: %v", err)
	}
	var rotatedCipher []byte
	if err := instA.db.Pool.QueryRow(context.Background(), `
		SELECT private_key_ciphertext FROM instance_keys
		WHERE revoked_at IS NULL ORDER BY created_at DESC LIMIT 1`).Scan(&rotatedCipher); err != nil {
		t.Fatalf("load rotated instance key: %v", err)
	}
	if _, err := identity.DecryptPrivateKey(oldKey, rotatedCipher); err == nil {
		t.Fatal("old master key still decrypts re-encrypted instance key")
	}
	if _, err := identity.DecryptPrivateKey(newKey, rotatedCipher); err != nil {
		t.Fatalf("new master key failed to decrypt instance key: %v", err)
	}
}

func queryCount(t *testing.T, inst *fedInstance, query string, args ...any) int {
	t.Helper()
	var count int
	if err := inst.db.Pool.QueryRow(context.Background(), query, args...).Scan(&count); err != nil {
		t.Fatalf("query count: %v", err)
	}
	return count
}

func waitForCountAtLeast(t *testing.T, inst *fedInstance, want int, query string, args ...any) {
	t.Helper()
	waitFor(t, fmt.Sprintf("count >= %d", want), func() bool {
		var count int
		err := inst.db.Pool.QueryRow(context.Background(), query, args...).Scan(&count)
		return err == nil && count >= want
	})
}

func sendSignedBundleRequest(t *testing.T, baseURL, keyID string, privateKey ed25519.PrivateKey, token string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/federation/v1/git/bundles", bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/x-git-bundle")
	req.Header.Set("User-Agent", "nexora-test/0.1.0")
	if err := signing.SignRequest(req, keyID, privateKey, time.Now().UTC()); err != nil {
		t.Fatalf("sign bundle request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET bundle: %v", err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}
