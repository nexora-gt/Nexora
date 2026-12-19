//go:build integration

package tests

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"
)

type lfsLockEntry struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	LockedAt string `json:"locked_at"`
	Owner    struct {
		Name string `json:"name"`
	} `json:"owner"`
}

type lfsLockResponse struct {
	Lock       *lfsLockEntry  `json:"lock"`
	Locks      []lfsLockEntry `json:"locks"`
	Ours       []lfsLockEntry `json:"ours"`
	Theirs     []lfsLockEntry `json:"theirs"`
	NextCursor string         `json:"next_cursor"`
	Message    string         `json:"message"`
}

func lfsLocksCall(t *testing.T, method, url, username, token string, body any) (int, lfsLockResponse, []byte) {
	t.Helper()
	var payload []byte
	contentType := ""
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		contentType = "application/vnd.git-lfs+json"
	}
	status, data := lfsRequest(t, method, url, username, token, payload, contentType)
	var out lfsLockResponse
	if len(data) > 0 {
		_ = json.Unmarshal(data, &out)
	}
	return status, out, data
}

func TestLFSLocksIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "LFSLocks", urlA)
	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	register(t, bob, inst.url, "bob", "password12345")
	aliceToken := createToken(t, alice, inst.url, "alice-git")
	bobToken := createToken(t, bob, inst.url, "bob-git")
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "project", "visibility": "private", "defaultBranch": "main",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/members", map[string]any{
		"username": "bob", "role": "write",
	}, nil); status != http.StatusNoContent {
		t.Fatalf("add collaborator status = %d", status)
	}

	locksURL := inst.url + "/alice/project.git/info/lfs/locks"
	verifyURL := locksURL + "/verify"

	// Anonymous access to a private repository is rejected.
	if status, _, _ := lfsLocksCall(t, http.MethodGet, locksURL, "", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("anonymous list locks status = %d, want 401", status)
	}
	if status, _, _ := lfsLocksCall(t, http.MethodPost, locksURL, "", "", map[string]any{"path": "anon.txt"}); status != http.StatusUnauthorized {
		t.Fatalf("anonymous lock status = %d, want 401", status)
	}

	// Create a lock as alice.
	status, created, data := lfsLocksCall(t, http.MethodPost, locksURL, "alice", aliceToken, map[string]any{"path": "assets/logo.bin"})
	if status != http.StatusCreated || created.Lock == nil || created.Lock.ID == "" || created.Lock.Path != "assets/logo.bin" || created.Lock.Owner.Name != "alice" || created.Lock.LockedAt == "" {
		t.Fatalf("create lock status=%d body=%s", status, data)
	}
	lockID := created.Lock.ID

	// Duplicate lock for the same path is a conflict.
	status, duplicate, data := lfsLocksCall(t, http.MethodPost, locksURL, "bob", bobToken, map[string]any{"path": "assets/logo.bin"})
	if status != http.StatusConflict || duplicate.Lock == nil || duplicate.Lock.ID != lockID {
		t.Fatalf("duplicate lock status=%d body=%s", status, data)
	}

	// Path validation.
	if status, _, _ := lfsLocksCall(t, http.MethodPost, locksURL, "alice", aliceToken, map[string]any{"path": "../escape"}); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid lock path status = %d, want 422", status)
	}

	// List and path filter.
	status, listed, data := lfsLocksCall(t, http.MethodGet, locksURL+"?path=assets%2Flogo.bin", "bob", bobToken, nil)
	if status != http.StatusOK || len(listed.Locks) != 1 || listed.Locks[0].ID != lockID {
		t.Fatalf("list locks status=%d body=%s", status, data)
	}

	// Verify splits into ours/theirs.
	status, verifiedBob, data := lfsLocksCall(t, http.MethodPost, verifyURL, "bob", bobToken, map[string]any{"limit": 100})
	if status != http.StatusOK || len(verifiedBob.Ours) != 0 || len(verifiedBob.Theirs) != 1 || verifiedBob.Theirs[0].ID != lockID {
		t.Fatalf("bob verify status=%d body=%s", status, data)
	}
	status, verifiedAlice, data := lfsLocksCall(t, http.MethodPost, verifyURL, "alice", aliceToken, map[string]any{"limit": 100})
	if status != http.StatusOK || len(verifiedAlice.Ours) != 1 || len(verifiedAlice.Theirs) != 0 {
		t.Fatalf("alice verify status=%d body=%s", status, data)
	}

	// Bob cannot unlock Alice's lock without force.
	status, _, _ = lfsLocksCall(t, http.MethodPost, locksURL+"/"+lockID+"/unlock", "bob", bobToken, map[string]any{"force": false})
	if status != http.StatusForbidden {
		t.Fatalf("bob unlock alice lock status = %d, want 403", status)
	}
	// Alice unlocks her own lock.
	status, unlocked, data := lfsLocksCall(t, http.MethodPost, locksURL+"/"+lockID+"/unlock", "alice", aliceToken, map[string]any{})
	if status != http.StatusOK || unlocked.Lock == nil || unlocked.Lock.ID != lockID {
		t.Fatalf("alice unlock status=%d body=%s", status, data)
	}
	status, listed, _ = lfsLocksCall(t, http.MethodGet, locksURL, "alice", aliceToken, nil)
	if status != http.StatusOK || len(listed.Locks) != 0 {
		t.Fatalf("locks after unlock status=%d locks=%+v", status, listed.Locks)
	}

	// Repository admin can force-unlock another user's lock.
	status, bobLock, data := lfsLocksCall(t, http.MethodPost, locksURL, "bob", bobToken, map[string]any{"path": "docs/readme.md"})
	if status != http.StatusCreated || bobLock.Lock == nil {
		t.Fatalf("bob lock status=%d body=%s", status, data)
	}
	status, unlocked, data = lfsLocksCall(t, http.MethodPost, locksURL+"/"+bobLock.Lock.ID+"/unlock", "alice", aliceToken, map[string]any{"force": true})
	if status != http.StatusOK || unlocked.Lock == nil || unlocked.Lock.Owner.Name != "bob" {
		t.Fatalf("admin force unlock status=%d body=%s", status, data)
	}

	// Pagination with next_cursor.
	for _, path := range []string{"a.txt", "b.txt"} {
		if status, _, data := lfsLocksCall(t, http.MethodPost, locksURL, "alice", aliceToken, map[string]any{"path": path}); status != http.StatusCreated {
			t.Fatalf("create lock %s status=%d body=%s", path, status, data)
		}
	}
	status, page1, data := lfsLocksCall(t, http.MethodGet, locksURL+"?limit=1", "alice", aliceToken, nil)
	if status != http.StatusOK || len(page1.Locks) != 1 || page1.NextCursor == "" {
		t.Fatalf("page1 status=%d body=%s", status, data)
	}
	status, page2, data := lfsLocksCall(t, http.MethodGet, locksURL+"?limit=1&cursor="+page1.NextCursor, "alice", aliceToken, nil)
	if status != http.StatusOK || len(page2.Locks) != 1 || page2.Locks[0].ID == page1.Locks[0].ID {
		t.Fatalf("page2 status=%d body=%s", status, data)
	}
}
