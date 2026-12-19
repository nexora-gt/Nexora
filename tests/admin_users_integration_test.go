//go:build integration

package tests

import (
	"net/http"
	"os"
	"testing"
)

func TestAdminUserControlsIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "AdminUsers", urlA)

	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	register(t, bob, inst.url, "bob", "password12345")
	bobToken := createToken(t, bob, inst.url, "bob-token")

	// Non-admin cannot update users.
	if status := doJSON(t, bob, http.MethodPatch, inst.url+"/api/v1/admin/users/bob", map[string]any{
		"isAdmin": true,
	}, nil); status != http.StatusForbidden {
		t.Fatalf("non-admin user update status = %d, want 403", status)
	}
	// Self-demotion and self-disable are rejected.
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/admin/users/alice", map[string]any{
		"isAdmin": false,
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("self-demotion status = %d, want 422", status)
	}
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/admin/users/alice", map[string]any{
		"disabled": true,
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("self-disable status = %d, want 422", status)
	}

	// Disable bob: sessions and tokens stop working, login is rejected.
	var updated struct {
		User struct {
			Username string `json:"username"`
			IsAdmin  bool   `json:"isAdmin"`
			Disabled bool   `json:"disabled"`
		} `json:"user"`
	}
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/admin/users/bob", map[string]any{
		"disabled": true,
	}, &updated); status != http.StatusOK || !updated.User.Disabled {
		t.Fatalf("disable bob status=%d resp=%+v", status, updated)
	}
	if status := doJSON(t, bob, http.MethodGet, inst.url+"/api/v1/auth/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("disabled bob session status = %d, want 401", status)
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/auth/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("anonymous me status = %d", status)
	}
	// Bearer token is revoked by disable.
	{
		req, _ := http.NewRequest(http.MethodGet, inst.url+"/api/v1/auth/me", nil)
		req.Header.Set("Authorization", "Bearer "+bobToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("disabled bob token status = %d, want 401", resp.StatusCode)
		}
	}
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/auth/login", map[string]any{
		"username": "bob", "password": "password12345",
	}, nil); status != http.StatusUnauthorized {
		t.Fatalf("disabled bob login status = %d, want 401", status)
	}
	var users struct {
		Users []struct {
			Username string `json:"username"`
			Disabled bool   `json:"disabled"`
			IsAdmin  bool   `json:"isAdmin"`
		} `json:"users"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/admin/users", nil, &users); status != http.StatusOK {
		t.Fatalf("list admin users status = %d", status)
	}
	foundDisabled := false
	for _, user := range users.Users {
		if user.Username == "bob" && user.Disabled {
			foundDisabled = true
		}
	}
	if !foundDisabled {
		t.Fatalf("disabled bob missing from admin users: %+v", users.Users)
	}

	// Re-enable and promote bob; bob can then access admin APIs.
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/admin/users/bob", map[string]any{
		"disabled": false, "isAdmin": true,
	}, &updated); status != http.StatusOK || updated.User.Disabled || !updated.User.IsAdmin {
		t.Fatalf("enable/promote bob status=%d resp=%+v", status, updated)
	}
	bobLogin := loginSession(t, inst.url, "bob", "password12345")
	if status := doJSON(t, bobLogin, http.MethodGet, inst.url+"/api/v1/admin/stats", nil, nil); status != http.StatusOK {
		t.Fatalf("promoted bob admin stats status = %d, want 200", status)
	}
	// Last admin cannot be removed: first demote bob, then alice remains sole admin.
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/admin/users/bob", map[string]any{
		"isAdmin": false,
	}, nil); status != http.StatusOK {
		t.Fatalf("demote bob status = %d", status)
	}
	if status := doJSON(t, bobLogin, http.MethodGet, inst.url+"/api/v1/admin/stats", nil, nil); status != http.StatusForbidden {
		t.Fatalf("demoted bob admin stats status = %d, want 403", status)
	}
	// Unknown user is 404.
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/admin/users/nobody", map[string]any{
		"disabled": true,
	}, nil); status != http.StatusNotFound {
		t.Fatalf("unknown user update status = %d, want 404", status)
	}
}
