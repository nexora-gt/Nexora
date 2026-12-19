//go:build integration

package tests

import (
	"net/http"
	"os"
	"testing"
)

func TestTokenScopesAndExpiryIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "TokenScopes", urlA)

	alice := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")

	var repo repoResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "secret", "visibility": "private", "defaultBranch": "main",
	}, &repo); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}

	// Invalid scope and expiry are rejected.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/tokens", map[string]any{
		"name": "bad", "scopes": []string{"admin"},
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid scope status = %d, want 422", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/tokens", map[string]any{
		"name": "bad-expiry", "expiresInDays": -1,
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid expiry status = %d, want 422", status)
	}

	// API-only token works for the REST API and not for Git.
	var apiToken struct {
		Token    string `json:"token"`
		Metadata struct {
			Scopes    []string `json:"scopes"`
			ExpiresAt *string  `json:"expiresAt"`
		} `json:"metadata"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/tokens", map[string]any{
		"name": "api-only", "scopes": []string{"api"}, "expiresInDays": 30,
	}, &apiToken); status != http.StatusCreated || len(apiToken.Metadata.Scopes) != 1 || apiToken.Metadata.Scopes[0] != "api" || apiToken.Metadata.ExpiresAt == nil {
		t.Fatalf("create api token status=%d resp=%+v", status, apiToken)
	}
	req, _ := http.NewRequest(http.MethodGet, inst.url+"/api/v1/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+apiToken.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("api-only token API status = %d, want 200", resp.StatusCode)
	}
	if out, err := gitCommand(t, "", "ls-remote", withCredentials(repo.CloneURL, "alice", apiToken.Token)).CombinedOutput(); err == nil {
		t.Fatalf("api-only token unexpectedly cloned private repo:\n%s", out)
	}

	// Git-only token works for Git and not for the REST API.
	var gitToken struct {
		Token string `json:"token"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/tokens", map[string]any{
		"name": "git-only", "scopes": []string{"git"},
	}, &gitToken); status != http.StatusCreated {
		t.Fatalf("create git token status = %d", status)
	}
	req, _ = http.NewRequest(http.MethodGet, inst.url+"/api/v1/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+gitToken.Token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("git-only token API status = %d, want 401", resp.StatusCode)
	}
	if out, err := gitCommand(t, "", "ls-remote", withCredentials(repo.CloneURL, "alice", gitToken.Token)).CombinedOutput(); err != nil {
		t.Fatalf("git-only token git ls-remote failed: %v\n%s", err, out)
	}

	// Token list exposes scopes and expiry metadata.
	var listed struct {
		Tokens []struct {
			Name      string   `json:"name"`
			Scopes    []string `json:"scopes"`
			ExpiresAt *string  `json:"expiresAt"`
		} `json:"tokens"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/tokens", nil, &listed); status != http.StatusOK || len(listed.Tokens) != 2 {
		t.Fatalf("list tokens status=%d tokens=%+v", status, listed.Tokens)
	}
	foundScoped := false
	for _, token := range listed.Tokens {
		if token.Name == "api-only" && len(token.Scopes) == 1 && token.Scopes[0] == "api" && token.ExpiresAt != nil {
			foundScoped = true
		}
	}
	if !foundScoped {
		t.Fatalf("token list missing scoped token metadata: %+v", listed.Tokens)
	}
}
