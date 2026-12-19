//go:build integration

package tests

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"testing"
)

func uploadReleaseAsset(t *testing.T, session *userSession, target, filename, contentType string, data []byte) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, filename))
	header.Set("Content-Type", contentType)
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	req, err := http.NewRequest(http.MethodPost, target, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("X-CSRF-Token", session.csrf)
	resp, err := session.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

func TestReleaseAssetsIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "ReleaseAssets", urlA)
	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	register(t, bob, inst.url, "bob", "password12345")
	aliceToken := createToken(t, alice, inst.url, "alice-git")

	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "project", "visibility": "public", "defaultBranch": "main",
	}, &repo); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}
	work := filepath.Join(t.TempDir(), "work")
	runGit(t, "", "init", "-b", "main", work)
	runGit(t, work, "config", "user.name", "Alice")
	runGit(t, work, "config", "user.email", "alice@example.com")
	writeFile(t, filepath.Join(work, "README.md"), "# Project\n")
	runGit(t, work, "add", "README.md")
	runGit(t, work, "commit", "-m", "initial commit")
	runGit(t, work, "tag", "v1.0.0")
	runGit(t, work, "tag", "v2.0.0")
	runGit(t, work, "remote", "add", "origin", withCredentials(repo.CloneURL, "alice", aliceToken))
	runGit(t, work, "push", "-u", "origin", "main", "--tags")

	var rel, draft releaseResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/releases", map[string]any{
		"tagName": "v1.0.0", "name": "v1.0.0",
	}, &rel); status != http.StatusCreated {
		t.Fatalf("create release status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/releases", map[string]any{
		"tagName": "v2.0.0", "name": "v2.0.0 draft", "draft": true,
	}, &draft); status != http.StatusCreated {
		t.Fatalf("create draft release status = %d", status)
	}

	assetURL := inst.url + "/api/v1/repos/alice/project/releases/" + rel.ID + "/assets"
	content := []byte("hello release asset\n")
	// Non-writer cannot upload.
	if status, _ := uploadReleaseAsset(t, bob, assetURL, "hello.txt", "text/plain", content); status != http.StatusForbidden {
		t.Fatalf("non-writer asset upload status = %d, want 403", status)
	}
	status, body := uploadReleaseAsset(t, alice, assetURL, "hello.txt", "text/plain", content)
	if status != http.StatusCreated {
		t.Fatalf("upload asset status=%d body=%s", status, body)
	}
	var asset struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		ContentType string `json:"contentType"`
		Size        int64  `json:"size"`
		UploadedBy  string `json:"uploadedBy"`
	}
	if err := json.Unmarshal(body, &asset); err != nil || asset.Name != "hello.txt" || asset.Size != int64(len(content)) || asset.ContentType != "text/plain" || asset.UploadedBy != alice.actor.Actor.URI {
		t.Fatalf("unexpected asset response: %s (err=%v)", body, err)
	}
	// Duplicate names are rejected.
	if status, _ := uploadReleaseAsset(t, alice, assetURL, "hello.txt", "text/plain", content); status != http.StatusConflict {
		t.Fatalf("duplicate asset upload status = %d, want 409", status)
	}
	// Release detail and asset list include the asset.
	var fetched struct {
		Assets []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"assets"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/releases/"+rel.ID, nil, &fetched); status != http.StatusOK || len(fetched.Assets) != 1 || fetched.Assets[0].Name != "hello.txt" {
		t.Fatalf("release detail assets status=%d assets=%+v", status, fetched.Assets)
	}

	// Anonymous download works for published releases.
	downloadURL := assetURL + "/" + asset.ID
	resp, err := http.Get(downloadURL)
	if err != nil {
		t.Fatal(err)
	}
	downloaded, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(downloaded, content) {
		t.Fatalf("public asset download status=%d body=%q", resp.StatusCode, downloaded)
	}
	if disposition := resp.Header.Get("Content-Disposition"); disposition == "" {
		t.Fatal("missing Content-Disposition header")
	}

	// Draft release assets are hidden from anonymous callers.
	draftAssetURL := inst.url + "/api/v1/repos/alice/project/releases/" + draft.ID + "/assets"
	status, body = uploadReleaseAsset(t, alice, draftAssetURL, "internal.bin", "application/octet-stream", []byte{1, 2, 3})
	if status != http.StatusCreated {
		t.Fatalf("draft asset upload status=%d body=%s", status, body)
	}
	var draftAsset struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &draftAsset); err != nil {
		t.Fatal(err)
	}
	if status := doJSON(t, newSession(t), http.MethodGet, draftAssetURL+"/"+draftAsset.ID, nil, nil); status != http.StatusNotFound {
		t.Fatalf("anonymous draft asset download status = %d, want 404", status)
	}
	if status := doJSON(t, alice, http.MethodGet, draftAssetURL+"/"+draftAsset.ID, nil, nil); status != http.StatusOK {
		t.Fatalf("writer draft asset download status = %d, want 200", status)
	}

	// Delete asset removes metadata and file.
	if status := doJSON(t, alice, http.MethodDelete, downloadURL, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete asset status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodGet, downloadURL, nil, nil); status != http.StatusNotFound {
		t.Fatalf("deleted asset download status = %d, want 404", status)
	}
}
