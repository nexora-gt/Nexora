//go:build integration

package tests

import (
	"net/http"
	"os"
	"testing"
)

func TestOrganizationIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "Organizations", urlA)

	alice := newSession(t)
	bob := newSession(t)
	carol := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	register(t, bob, inst.url, "bob", "password12345")
	register(t, carol, inst.url, "carol", "password12345")

	var created struct {
		Actor struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			Kind     string `json:"kind"`
			URI      string `json:"uri"`
		} `json:"actor"`
		Role string `json:"role"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/orgs", map[string]any{
		"slug": "acme", "displayName": "Acme Labs", "bio": "Shared org",
	}, &created); status != http.StatusCreated {
		t.Fatalf("create organization status = %d", status)
	}
	if created.Actor.Username != "acme" || created.Actor.Kind != "organization" || created.Role != "owner" {
		t.Fatalf("unexpected organization response: %+v", created)
	}

	var memberships struct {
		Organizations []struct {
			Role         string `json:"role"`
			Organization struct {
				Username string `json:"username"`
			} `json:"organization"`
		} `json:"organizations"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/user/orgs", nil, &memberships); status != http.StatusOK {
		t.Fatalf("list my organizations status = %d", status)
	}
	if len(memberships.Organizations) != 1 || memberships.Organizations[0].Role != "owner" || memberships.Organizations[0].Organization.Username != "acme" {
		t.Fatalf("unexpected organizations: %+v", memberships.Organizations)
	}

	// Non-members cannot create repositories owned by the organization.
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "unauthorized", "owner": "acme",
	}, nil); status != http.StatusForbidden {
		t.Fatalf("non-member org repo create status = %d, want 403", status)
	}

	// Promote bob to admin.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/orgs/acme/members", map[string]any{
		"username": "bob", "role": "admin",
	}, nil); status != http.StatusNoContent {
		t.Fatalf("add bob as admin status = %d", status)
	}
	// Org admins cannot grant or modify owners.
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/orgs/acme/members", map[string]any{
		"username": "carol", "role": "owner",
	}, nil); status != http.StatusForbidden {
		t.Fatalf("admin granting owner status = %d, want 403", status)
	}

	var orgRepo repoResponse
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "shared", "owner": "acme", "visibility": "public",
	}, &orgRepo); status != http.StatusCreated || orgRepo.Owner.Username != "acme" {
		t.Fatalf("org admin create repo status=%d repo=%+v", status, orgRepo)
	}

	var repoView struct {
		ViewerRole string `json:"viewerRole"`
		Owner      struct {
			Username string `json:"username"`
			Kind     string `json:"kind"`
		} `json:"owner"`
	}
	if status := doJSON(t, bob, http.MethodGet, inst.url+"/api/v1/repos/acme/shared", nil, &repoView); status != http.StatusOK || repoView.ViewerRole != "admin" || repoView.Owner.Kind != "organization" {
		t.Fatalf("org repo get status=%d view=%+v", status, repoView)
	}

	// Plain members can read but cannot create repositories or manage members.
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/orgs/acme/members", map[string]any{
		"username": "carol", "role": "member",
	}, nil); status != http.StatusNoContent {
		t.Fatalf("add carol as member status = %d", status)
	}
	if status := doJSON(t, carol, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "nope", "owner": "acme",
	}, nil); status != http.StatusForbidden {
		t.Fatalf("member org repo create status = %d, want 403", status)
	}
	if status := doJSON(t, carol, http.MethodGet, inst.url+"/api/v1/repos/acme/shared", nil, &repoView); status != http.StatusOK || repoView.ViewerRole != "read" {
		t.Fatalf("member can read org repo status=%d view=%+v", status, repoView)
	}

	// The last owner cannot be demoted or removed.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/orgs/acme/members", map[string]any{
		"username": "alice", "role": "admin",
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("demote last owner status = %d, want 422", status)
	}
	if status := doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/orgs/acme/members/alice", nil, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("remove last owner status = %d, want 422", status)
	}

	// Owner can promote bob to owner, after which bob can manage owners.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/orgs/acme/members", map[string]any{
		"username": "bob", "role": "owner",
	}, nil); status != http.StatusNoContent {
		t.Fatalf("promote bob to owner status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodDelete, inst.url+"/api/v1/orgs/acme/members/carol", nil, nil); status != http.StatusNoContent {
		t.Fatalf("owner remove member status = %d", status)
	}

	// Org page endpoint exposes public repositories and viewer role.
	var orgView struct {
		ViewerRole   string         `json:"viewerRole"`
		Repositories []repoResponse `json:"repositories"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/orgs/acme", nil, &orgView); status != http.StatusOK {
		t.Fatalf("get org status = %d", status)
	}
	if len(orgView.Repositories) != 1 || orgView.Repositories[0].Name != "shared" || orgView.ViewerRole != "owner" {
		t.Fatalf("unexpected org view: %+v", orgView)
	}
}
