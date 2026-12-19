//go:build integration

package tests

import (
	"net/http"
	"os"
	"testing"
)

func loginSession(t *testing.T, baseURL, username, password string) *userSession {
	t.Helper()
	session := newSession(t)
	var resp authResponse
	status := doJSON(t, session, http.MethodPost, baseURL+"/api/v1/auth/login", map[string]any{
		"username": username, "password": password,
	}, &resp)
	if status != http.StatusOK {
		t.Fatalf("login %s status = %d", username, status)
	}
	session.csrf = resp.CSRFToken
	session.actor = resp
	return session
}

func TestAccountEmailAndPasswordIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "Accounts", urlA)

	alice := newSession(t)
	var reg authResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/auth/register", map[string]any{
		"username": "alice", "password": "password12345", "email": "Alice@Example.com",
	}, &reg); status != http.StatusCreated {
		t.Fatalf("register alice status = %d", status)
	}
	alice.csrf = reg.CSRFToken
	alice.actor = reg

	var me struct {
		Email string `json:"email"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/auth/me", nil, &me); status != http.StatusOK || me.Email != "alice@example.com" {
		t.Fatalf("me status=%d email=%q", status, me.Email)
	}

	bob := newSession(t)
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/auth/register", map[string]any{
		"username": "bob", "password": "password12345", "email": "bob@example.com",
	}, &reg); status != http.StatusCreated {
		t.Fatalf("register bob status = %d", status)
	}
	bob.csrf = reg.CSRFToken
	bob.actor = reg

	// Duplicate and invalid emails are rejected.
	if status := doJSON(t, alice, http.MethodPut, inst.url+"/api/v1/user/email", map[string]any{"email": "bob@example.com"}, nil); status != http.StatusConflict {
		t.Fatalf("duplicate email status = %d, want 409", status)
	}
	if status := doJSON(t, alice, http.MethodPut, inst.url+"/api/v1/user/email", map[string]any{"email": "not-an-email"}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid email status = %d, want 422", status)
	}

	// Password change keeps the current session but revokes others.
	second := loginSession(t, inst.url, "alice", "password12345")
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/user/password", map[string]any{
		"currentPassword": "wrong-password", "newPassword": "newpassword12345",
	}, nil); status != http.StatusUnauthorized {
		t.Fatalf("wrong current password status = %d, want 401", status)
	}
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/user/password", map[string]any{
		"currentPassword": "password12345", "newPassword": "newpassword12345",
	}, nil); status != http.StatusNoContent {
		t.Fatalf("change password status = %d, want 204", status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/auth/me", nil, nil); status != http.StatusOK {
		t.Fatalf("current session after password change status = %d, want 200", status)
	}
	if status := doJSON(t, second, http.MethodGet, inst.url+"/api/v1/auth/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("other session after password change status = %d, want 401", status)
	}
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/auth/login", map[string]any{
		"username": "alice", "password": "password12345",
	}, nil); status != http.StatusUnauthorized {
		t.Fatalf("old password login status = %d, want 401", status)
	}

	// Unknown email returns the same response without a token.
	anon := newSession(t)
	var unknown struct {
		ResetToken string `json:"resetToken"`
	}
	if status := doJSON(t, anon, http.MethodPost, inst.url+"/api/v1/auth/password-reset/request", map[string]any{
		"email": "nobody@example.com",
	}, &unknown); status != http.StatusAccepted || unknown.ResetToken != "" {
		t.Fatalf("unknown email reset status=%d token=%q", status, unknown.ResetToken)
	}
	var requested struct {
		ResetToken string `json:"resetToken"`
	}
	if status := doJSON(t, anon, http.MethodPost, inst.url+"/api/v1/auth/password-reset/request", map[string]any{
		"email": "alice@example.com",
	}, &requested); status != http.StatusAccepted || requested.ResetToken == "" {
		t.Fatalf("known email reset status=%d token=%q", status, requested.ResetToken)
	}
	if status := doJSON(t, anon, http.MethodPost, inst.url+"/api/v1/auth/password-reset/confirm", map[string]any{
		"token": "bogus", "newPassword": "resetpassword123",
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("bogus reset token status = %d, want 422", status)
	}
	if status := doJSON(t, anon, http.MethodPost, inst.url+"/api/v1/auth/password-reset/confirm", map[string]any{
		"token": requested.ResetToken, "newPassword": "resetpassword123",
	}, nil); status != http.StatusNoContent {
		t.Fatalf("confirm reset status = %d, want 204", status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/auth/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("session after reset status = %d, want 401", status)
	}
	if status := doJSON(t, anon, http.MethodPost, inst.url+"/api/v1/auth/password-reset/confirm", map[string]any{
		"token": requested.ResetToken, "newPassword": "anotherpassword123",
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("reused reset token status = %d, want 422", status)
	}
	loginSession(t, inst.url, "alice", "resetpassword123")
}
