//go:build integration

package tests

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testTOTPCode(secret string, at time.Time) string {
	normalized := secret
	for len(normalized)%8 != 0 {
		normalized += "="
	}
	key, err := base32.StdEncoding.DecodeString(normalized)
	if err != nil {
		panic(err)
	}
	counter := uint64(at.Unix() / 30)
	mac := hmac.New(sha1.New, key)
	buf := make([]byte, 8)
	binary.BigEndian.PutUint64(buf, counter)
	_, _ = mac.Write(buf)
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := (int(sum[offset]&0x7f) << 24) | (int(sum[offset+1]) << 16) | (int(sum[offset+2]) << 8) | int(sum[offset+3])
	return fmt.Sprintf("%06d", value%1000000)
}

func TestWikiAndSnippetsIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "WikiSnippets", urlA)
	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	register(t, bob, inst.url, "bob", "password12345")
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repositories", map[string]any{
		"name": "project", "visibility": "public",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create repo status = %d", status)
	}

	// Wiki API.
	var page struct {
		Slug  string `json:"slug"`
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if status := doJSON(t, alice, http.MethodPut, inst.url+"/api/v1/repos/alice/project/wiki/Home", map[string]any{
		"title": "Home", "body": "Welcome to the wiki",
	}, &page); status != http.StatusOK || page.Slug != "home" || page.Title != "Home" {
		t.Fatalf("put wiki status=%d page=%+v", status, page)
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/repos/alice/project/wiki/home", nil, &page); status != http.StatusOK || page.Body != "Welcome to the wiki" {
		t.Fatalf("get wiki status=%d page=%+v", status, page)
	}
	if status := doJSON(t, bob, http.MethodPut, inst.url+"/api/v1/repos/alice/project/wiki/other", map[string]any{
		"title": "Other", "body": "nope",
	}, nil); status != http.StatusForbidden {
		t.Fatalf("non-writer wiki put status = %d, want 403", status)
	}
	var wikiList struct {
		Pages []struct {
			Slug string `json:"slug"`
		} `json:"pages"`
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/repos/alice/project/wiki", nil, &wikiList); status != http.StatusOK || len(wikiList.Pages) != 1 {
		t.Fatalf("list wiki status=%d pages=%+v", status, wikiList.Pages)
	}
	if status := doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/repos/alice/project/wiki/home", nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete wiki status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/wiki/home", nil, nil); status != http.StatusNotFound {
		t.Fatalf("deleted wiki status = %d, want 404", status)
	}

	// Snippets API.
	var publicSnippet, privateSnippet struct {
		ID         string `json:"id"`
		Title      string `json:"title"`
		Visibility string `json:"visibility"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/snippets", map[string]any{
		"title": "Hello", "filename": "hello.go", "content": "package main", "visibility": "public",
	}, &publicSnippet); status != http.StatusCreated || publicSnippet.ID == "" {
		t.Fatalf("create public snippet status=%d snippet=%+v", status, publicSnippet)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/snippets", map[string]any{
		"title": "Secret", "content": "hidden", "visibility": "private",
	}, &privateSnippet); status != http.StatusCreated {
		t.Fatalf("create private snippet status = %d", status)
	}
	var snippets struct {
		Snippets []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"snippets"`
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/snippets", nil, &snippets); status != http.StatusOK || len(snippets.Snippets) != 1 || snippets.Snippets[0].ID != publicSnippet.ID {
		t.Fatalf("anonymous snippet list status=%d snippets=%+v", status, snippets.Snippets)
	}
	if status := doJSON(t, newSession(t), http.MethodGet, inst.url+"/api/v1/snippets/"+privateSnippet.ID, nil, nil); status != http.StatusNotFound {
		t.Fatalf("anonymous private snippet status = %d, want 404", status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/snippets/"+privateSnippet.ID, nil, nil); status != http.StatusOK {
		t.Fatalf("owner private snippet status = %d, want 200", status)
	}
	if status := doJSON(t, bob, http.MethodPatch, inst.url+"/api/v1/snippets/"+publicSnippet.ID, map[string]any{
		"title": "Hijack",
	}, nil); status != http.StatusForbidden {
		t.Fatalf("non-owner snippet patch status = %d, want 403", status)
	}
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/snippets/"+publicSnippet.ID, map[string]any{
		"title": "Hello updated",
	}, &publicSnippet); status != http.StatusOK || publicSnippet.Title != "Hello updated" {
		t.Fatalf("owner snippet patch status=%d snippet=%+v", status, publicSnippet)
	}
	if status := doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/snippets/"+publicSnippet.ID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete snippet status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/snippets/"+publicSnippet.ID, nil, nil); status != http.StatusNotFound {
		t.Fatalf("deleted snippet status = %d, want 404", status)
	}
}

func TestEmailVerificationIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "EmailVerify", urlA)
	alice := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	if status := doJSON(t, alice, http.MethodPut, inst.url+"/api/v1/user/email", map[string]any{
		"email": "alice@example.com",
	}, nil); status != http.StatusOK {
		t.Fatalf("set email status = %d", status)
	}
	var requested struct {
		VerificationToken string `json:"verificationToken"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/user/email/verification/request", map[string]any{}, &requested); status != http.StatusAccepted || requested.VerificationToken == "" {
		t.Fatalf("request verification status=%d resp=%+v", status, requested)
	}
	var me struct {
		Email         string `json:"email"`
		EmailVerified bool   `json:"emailVerified"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/auth/me", nil, &me); status != http.StatusOK || me.Email != "alice@example.com" || me.EmailVerified {
		t.Fatalf("me before verify status=%d me=%+v", status, me)
	}
	anon := newSession(t)
	if status := doJSON(t, anon, http.MethodPost, inst.url+"/api/v1/auth/email/verify", map[string]any{
		"token": requested.VerificationToken,
	}, nil); status != http.StatusNoContent {
		t.Fatalf("verify email status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/auth/me", nil, &me); status != http.StatusOK || !me.EmailVerified {
		t.Fatalf("me after verify status=%d me=%+v", status, me)
	}
	if status := doJSON(t, anon, http.MethodPost, inst.url+"/api/v1/auth/email/verify", map[string]any{
		"token": requested.VerificationToken,
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("reused verification token status = %d, want 422", status)
	}
}

func TestTOTPIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "TOTP", urlA)
	alice := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")

	var setup struct {
		Secret string `json:"secret"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/user/totp/setup", map[string]any{}, &setup); status != http.StatusOK || setup.Secret == "" {
		t.Fatalf("totp setup status=%d setup=%+v", status, setup)
	}
	code := testTOTPCode(setup.Secret, time.Now())
	var enabled struct {
		RecoveryCodes []string `json:"recoveryCodes"`
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/user/totp/enable", map[string]any{
		"code": code,
	}, &enabled); status != http.StatusOK || len(enabled.RecoveryCodes) != 8 {
		t.Fatalf("totp enable status=%d resp=%+v", status, enabled)
	}
	// Login without code is rejected once TOTP is enabled.
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/auth/login", map[string]any{
		"username": "alice", "password": "password12345",
	}, nil); status != http.StatusUnauthorized {
		t.Fatalf("login without totp status = %d, want 401", status)
	}
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/auth/login", map[string]any{
		"username": "alice", "password": "password12345", "code": testTOTPCode(setup.Secret, time.Now()),
	}, nil); status != http.StatusOK {
		t.Fatalf("login with totp status = %d, want 200", status)
	}
	// Recovery code can be used once.
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/auth/login", map[string]any{
		"username": "alice", "password": "password12345", "code": enabled.RecoveryCodes[0],
	}, nil); status != http.StatusOK {
		t.Fatalf("login with recovery code status = %d, want 200", status)
	}
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/auth/login", map[string]any{
		"username": "alice", "password": "password12345", "code": enabled.RecoveryCodes[0],
	}, nil); status != http.StatusUnauthorized {
		t.Fatalf("reused recovery code login status = %d, want 401", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/user/totp/disable", map[string]any{
		"code": enabled.RecoveryCodes[1],
	}, nil); status != http.StatusNoContent {
		t.Fatalf("disable totp status = %d", status)
	}
	if status := doJSON(t, newSession(t), http.MethodPost, inst.url+"/api/v1/auth/login", map[string]any{
		"username": "alice", "password": "password12345",
	}, nil); status != http.StatusOK {
		t.Fatalf("login after disabling totp status = %d, want 200", status)
	}
}

func TestCodeOwnersIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "CodeOwners", urlA)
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
	writeFile(t, filepath.Join(work, "CODEOWNERS"), "*.txt @bob\n")
	runGit(t, work, "add", "README.md", "CODEOWNERS")
	runGit(t, work, "commit", "-m", "initial commit with CODEOWNERS")
	runGit(t, work, "remote", "add", "origin", withCredentials(repo.CloneURL, "alice", aliceToken))
	runGit(t, work, "push", "-u", "origin", "main")

	runGit(t, work, "checkout", "-b", "feature/codeowners")
	writeFile(t, filepath.Join(work, "notes.txt"), "owner protected\n")
	runGit(t, work, "add", "notes.txt")
	runGit(t, work, "commit", "-m", "add owned file")
	runGit(t, work, "push", "-u", "origin", "feature/codeowners")

	var pr prResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls", map[string]any{
		"title": "CODEOWNERS PR", "sourceRef": "feature/codeowners", "targetRef": "main",
	}, &pr); status != http.StatusCreated {
		t.Fatalf("create PR status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/merge", map[string]any{}, nil); status != http.StatusConflict {
		t.Fatalf("merge without code owner approval status = %d, want 409", status)
	}
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/reviews", map[string]any{
		"state": "approved", "body": "owner approved",
	}, nil); status != http.StatusCreated {
		t.Fatalf("code owner review status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/pulls/1/merge", map[string]any{}, &pr); status != http.StatusOK || pr.State != "merged" {
		t.Fatalf("merge with code owner approval status=%d pr=%+v", status, pr)
	}
}
