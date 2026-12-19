//go:build integration

package tests

import (
	"context"
	"net/http"
	"os"
	"testing"

	"nexora.dev/nexora/internal/identity"
)

func TestOnlineMasterKeyRotationIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "Keyring", urlA)

	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	register(t, bob, inst.url, "bob", "password12345")

	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "project", "visibility": "public",
	}, &repo); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}
	var beforeCipher []byte
	if err := inst.db.Pool.QueryRow(context.Background(), `
		SELECT private_key_ciphertext FROM instance_keys WHERE revoked_at IS NULL`).Scan(&beforeCipher); err != nil {
		t.Fatalf("load instance ciphertext: %v", err)
	}

	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/admin/keys/master/rotate", map[string]any{}, nil); status != http.StatusForbidden {
		t.Fatalf("non-admin master key rotation status = %d, want 403", status)
	}

	var rotated struct {
		KeyID       string `json:"keyId"`
		Reencrypted int    `json:"reencrypted"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/admin/keys/master/rotate", map[string]any{}, &rotated); status != http.StatusOK {
		t.Fatalf("master key rotation status = %d", status)
	}
	if rotated.KeyID == "" || rotated.Reencrypted < 2 {
		t.Fatalf("unexpected rotation result: %+v", rotated)
	}
	var afterCipher []byte
	if err := inst.db.Pool.QueryRow(context.Background(), `
		SELECT private_key_ciphertext FROM instance_keys WHERE revoked_at IS NULL`).Scan(&afterCipher); err != nil {
		t.Fatalf("load rotated instance ciphertext: %v", err)
	}
	if string(afterCipher) == string(beforeCipher) {
		t.Fatal("instance key ciphertext was not re-encrypted")
	}
	if _, err := identity.DecryptPrivateKey(inst.masterKey, afterCipher); err == nil {
		t.Fatal("legacy raw key unexpectedly decrypts keyring ciphertext")
	}

	// The running server can still sign federation activities with the rotated
	// keyring and re-encrypted actor key (no restart required).
	activity := map[string]any{
		"type":    "issue.create",
		"object":  "https://remote.example/alice/project",
		"payload": map[string]any{"title": "hello", "body": "after rotation"},
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/federation/activities", activity, nil); status != http.StatusAccepted {
		t.Fatalf("activity after master rotation status = %d", status)
	}
	var actorKey struct {
		KeyID string `json:"keyId"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/user/keys/rotate", map[string]any{}, &actorKey); status != http.StatusOK || actorKey.KeyID == "" {
		t.Fatalf("actor key rotation after master rotation status=%d key=%+v", status, actorKey)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/federation/activities", activity, nil); status != http.StatusAccepted {
		t.Fatalf("activity after actor rotation status = %d", status)
	}
}
