//go:build integration

package tests

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
)

type lfsBatchResponse struct {
	Transfer string `json:"transfer"`
	Objects  []struct {
		OID     string `json:"oid"`
		Size    int64  `json:"size"`
		Actions map[string]struct {
			Href   string            `json:"href"`
			Header map[string]string `json:"header"`
		} `json:"actions"`
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	} `json:"objects"`
}

func lfsRequest(t *testing.T, method, target, username, password string, body []byte, contentType string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, target, reader)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if username != "" {
		req.SetBasicAuth(username, password)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func lfsBatch(t *testing.T, baseURL, username, password, operation, oid string, size int64) (int, lfsBatchResponse) {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{
		"operation": operation,
		"transfers": []string{"basic"},
		"objects":   []map[string]any{{"oid": oid, "size": size}},
	})
	status, data := lfsRequest(t, http.MethodPost, baseURL, username, password, payload, "application/vnd.git-lfs+json")
	var resp lfsBatchResponse
	if status == http.StatusOK {
		if err := json.Unmarshal(data, &resp); err != nil {
			t.Fatalf("decode LFS batch: %v: %s", err, data)
		}
	}
	return status, resp
}

func TestLFSIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "LFS", urlA)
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
	batchURL := inst.url + "/alice/project.git/info/lfs/objects/batch"
	content := []byte("large binary file contents for LFS\n")
	sum := sha256.Sum256(content)
	oid := hex.EncodeToString(sum[:])
	size := int64(len(content))

	// Upload batch returns upload action.
	status, uploadBatch := lfsBatch(t, batchURL, "alice", aliceToken, "upload", oid, size)
	if status != http.StatusOK || len(uploadBatch.Objects) != 1 || uploadBatch.Objects[0].Actions["upload"].Href == "" {
		t.Fatalf("upload batch status=%d resp=%+v", status, uploadBatch)
	}
	uploadAction := uploadBatch.Objects[0].Actions["upload"]
	if uploadAction.Header["Authorization"] == "" {
		t.Fatalf("upload action missing Authorization header: %+v", uploadAction)
	}
	// Wrong bytes for the OID are rejected.
	if status, _ := lfsRequest(t, http.MethodPut, uploadAction.Href, "alice", aliceToken, []byte("wrong content"), "application/octet-stream"); status != http.StatusUnprocessableEntity {
		t.Fatalf("mismatched OID upload status = %d, want 422", status)
	}
	if status, data := lfsRequest(t, http.MethodPut, uploadAction.Href, "alice", aliceToken, content, "application/octet-stream"); status != http.StatusOK {
		t.Fatalf("upload object status=%d body=%s", status, data)
	}
	// Upload batch for existing object has no upload action.
	_, existingBatch := lfsBatch(t, batchURL, "alice", aliceToken, "upload", oid, size)
	if len(existingBatch.Objects) != 1 || existingBatch.Objects[0].Actions["upload"].Href != "" {
		t.Fatalf("existing object upload batch = %+v", existingBatch)
	}

	// Download batch + object fetch.
	status, downloadBatch := lfsBatch(t, batchURL, "alice", aliceToken, "download", oid, size)
	if status != http.StatusOK || downloadBatch.Objects[0].Actions["download"].Href == "" {
		t.Fatalf("download batch status=%d resp=%+v", status, downloadBatch)
	}
	downloadHref := downloadBatch.Objects[0].Actions["download"].Href
	if status, data := lfsRequest(t, http.MethodGet, downloadHref, "alice", aliceToken, nil, ""); status != http.StatusOK || !bytes.Equal(data, content) {
		t.Fatalf("download object status=%d body=%q", status, data)
	}
	// Private repo rejects anonymous and unauthorized users.
	if status, _ := lfsBatch(t, batchURL, "", "", "download", oid, size); status != http.StatusUnauthorized {
		t.Fatalf("anonymous private LFS batch status = %d, want 401", status)
	}
	if status, _ := lfsBatch(t, batchURL, "bob", bobToken, "upload", oid, size); status != http.StatusForbidden {
		t.Fatalf("non-member upload batch status = %d, want 403", status)
	}
	if status, _ := lfsRequest(t, http.MethodGet, downloadHref, "", "", nil, ""); status != http.StatusUnauthorized {
		t.Fatalf("anonymous private object download status = %d, want 401", status)
	}
	// Missing object download reports per-object error.
	missingOID := "0000000000000000000000000000000000000000000000000000000000000000"
	status, missingBatch := lfsBatch(t, batchURL, "alice", aliceToken, "download", missingOID, 10)
	if status != http.StatusOK || len(missingBatch.Objects) != 1 || missingBatch.Objects[0].Error == nil || missingBatch.Objects[0].Error.Code != 404 {
		t.Fatalf("missing object batch status=%d resp=%+v", status, missingBatch)
	}
}
