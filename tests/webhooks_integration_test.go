//go:build integration

package tests

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type webhookRequestRecord struct {
	Event     string
	Delivery  string
	Signature string
	Body      []byte
}

type webhookReceiver struct {
	server   *httptest.Server
	mu       sync.Mutex
	fail     bool
	requests []webhookRequestRecord
}

func newWebhookReceiver(t *testing.T) *webhookReceiver {
	t.Helper()
	r := &webhookReceiver{}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.requests = append(r.requests, webhookRequestRecord{
			Event:     req.Header.Get("X-Nexora-Event"),
			Delivery:  req.Header.Get("X-Nexora-Delivery"),
			Signature: req.Header.Get("X-Nexora-Signature"),
			Body:      body,
		})
		fail := r.fail
		r.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("temporary failure"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(r.server.Close)
	return r
}

func (r *webhookReceiver) setFail(fail bool) {
	r.mu.Lock()
	r.fail = fail
	r.mu.Unlock()
}

func (r *webhookReceiver) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

func (r *webhookReceiver) last() (webhookRequestRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.requests) == 0 {
		return webhookRequestRecord{}, false
	}
	return r.requests[len(r.requests)-1], true
}

func (r *webhookReceiver) findByEvent(event string) (webhookRequestRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.requests) - 1; i >= 0; i-- {
		if r.requests[i].Event == event {
			return r.requests[i], true
		}
	}
	return webhookRequestRecord{}, false
}

func verifyWebhookSignature(secret string, body []byte, signature string) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(signature))
}

type webhookResponse struct {
	ID      string   `json:"id"`
	URL     string   `json:"url"`
	Secret  string   `json:"secret"`
	Events  []string `json:"events"`
	Active  bool     `json:"active"`
	Created string   `json:"createdBy"`
}

type webhookDeliveryResponse struct {
	ID             string `json:"id"`
	Event          string `json:"event"`
	Status         string `json:"status"`
	Attempts       int    `json:"attempts"`
	LastStatusCode *int   `json:"lastStatusCode"`
	LastError      string `json:"lastError"`
	Payload        string `json:"payload"`
}

func listWebhookDeliveries(t *testing.T, session *userSession, baseURL, repoPath, webhookID string) []webhookDeliveryResponse {
	t.Helper()
	var out struct {
		Deliveries []webhookDeliveryResponse `json:"deliveries"`
	}
	code, err := fetchJSON(t, session, http.MethodGet, baseURL+"/api/v1/repos/"+repoPath+"/webhooks/"+webhookID+"/deliveries", &out)
	if err != nil || code != http.StatusOK {
		t.Fatalf("list webhook deliveries status=%d err=%v", code, err)
	}
	return out.Deliveries
}

func TestWebhooksIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	inst := newFedInstance(t, "Webhooks", urlA)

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
	runGit(t, work, "remote", "add", "origin", withCredentials(repo.CloneURL, "alice", aliceToken))
	runGit(t, work, "push", "-u", "origin", "main", "--tags")

	receiver := newWebhookReceiver(t)
	receiver.setFail(true)

	// Only repository admins may manage webhooks.
	if status := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/repos/alice/project/webhooks", map[string]any{
		"url": receiver.server.URL,
	}, nil); status != http.StatusForbidden {
		t.Fatalf("non-admin create webhook status = %d, want 403", status)
	}
	// Invalid URL and event category are rejected.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/webhooks", map[string]any{
		"url": "ftp://example.com/hook",
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid webhook url status = %d, want 422", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/webhooks", map[string]any{
		"url": receiver.server.URL, "events": []string{"bogus"},
	}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid webhook event status = %d, want 422", status)
	}

	var hook webhookResponse
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/webhooks", map[string]any{
		"url": receiver.server.URL, "events": []string{"issues", "pull_requests", "releases", "push"},
	}, &hook); status != http.StatusCreated {
		t.Fatalf("create webhook status = %d", status)
	}
	if hook.ID == "" || hook.Secret == "" || !hook.Active || len(hook.Events) != 4 {
		t.Fatalf("unexpected webhook: %+v", hook)
	}
	var storedSecret string
	if err := inst.db.Pool.QueryRow(context.Background(), `SELECT secret FROM webhooks WHERE id::text = $1`, hook.ID).Scan(&storedSecret); err != nil {
		t.Fatalf("load stored webhook secret: %v", err)
	}
	if storedSecret == hook.Secret || !strings.HasPrefix(storedSecret, "enc:v1:") {
		t.Fatalf("webhook secret is not encrypted at rest: %q", storedSecret)
	}

	var list struct {
		Webhooks []webhookResponse `json:"webhooks"`
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/webhooks", nil, &list); status != http.StatusOK || len(list.Webhooks) != 1 || list.Webhooks[0].Secret != "" {
		t.Fatalf("list webhooks status=%d list=%+v", status, list.Webhooks)
	}
	if status := doJSON(t, bob, http.MethodGet, inst.url+"/api/v1/repos/alice/project/webhooks", nil, nil); status != http.StatusForbidden {
		t.Fatalf("non-admin list webhooks status = %d, want 403", status)
	}

	// Issue creation is delivered; the first attempt fails with 500 and is retried.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/issues", map[string]any{
		"title": "Webhook issue", "body": "hello hooks",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create issue status = %d", status)
	}
	waitFor(t, "webhook receiver gets first attempt", func() bool { return receiver.count() >= 1 })
	var failedDelivery webhookDeliveryResponse
	waitFor(t, "webhook delivery recorded failure", func() bool {
		for _, d := range listWebhookDeliveries(t, alice, inst.url, "alice/project", hook.ID) {
			if d.Event == "issue.create" && d.Status == "failed" && d.Attempts == 1 && d.LastStatusCode != nil && *d.LastStatusCode == 500 {
				failedDelivery = d
				return true
			}
		}
		return false
	})
	record, _ := receiver.findByEvent("issue.create")
	if !verifyWebhookSignature(hook.Secret, record.Body, record.Signature) {
		t.Fatalf("invalid webhook signature on issue.create: %s", record.Signature)
	}
	if record.Delivery != failedDelivery.ID {
		t.Fatalf("delivery header = %q, want %q", record.Delivery, failedDelivery.ID)
	}
	var issuePayload struct {
		Event      string `json:"event"`
		DeliveryID string `json:"deliveryId"`
		Repository struct {
			URI string `json:"uri"`
		} `json:"repository"`
		Issue struct {
			Title string `json:"title"`
		} `json:"issue"`
	}
	if err := json.Unmarshal(record.Body, &issuePayload); err != nil || issuePayload.Event != "issue.create" || issuePayload.Issue.Title != "Webhook issue" || issuePayload.Repository.URI != repo.URI {
		t.Fatalf("unexpected webhook payload: %s", record.Body)
	}

	// Manual retry succeeds once the receiver recovers.
	receiver.setFail(false)
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/webhooks/"+hook.ID+"/deliveries/"+failedDelivery.ID+"/retry", map[string]any{}, nil); status != http.StatusNoContent {
		t.Fatalf("retry webhook delivery status = %d", status)
	}
	waitFor(t, "webhook retry delivered", func() bool {
		for _, d := range listWebhookDeliveries(t, alice, inst.url, "alice/project", hook.ID) {
			if d.ID == failedDelivery.ID && d.Status == "delivered" {
				return true
			}
		}
		return false
	})

	// Comment and release events are also delivered.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/issues/1/comments", map[string]any{
		"body": "hook comment",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create comment status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/releases", map[string]any{
		"tagName": "v1.0.0", "name": "v1.0.0", "body": "release notes",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create release status = %d", status)
	}
	waitFor(t, "webhook receiver gets issue.comment and release.create", func() bool {
		_, hasComment := receiver.findByEvent("issue.comment")
		_, hasRelease := receiver.findByEvent("release.create")
		return hasComment && hasRelease
	})
	commentReq, _ := receiver.findByEvent("issue.comment")
	if !verifyWebhookSignature(hook.Secret, commentReq.Body, commentReq.Signature) {
		t.Fatal("invalid webhook signature on issue.comment")
	}

	// Ping endpoint queues a test delivery.
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/webhooks/"+hook.ID+"/ping", map[string]any{}, nil); status != http.StatusAccepted {
		t.Fatalf("ping webhook status = %d", status)
	}
	waitFor(t, "webhook receiver gets ping", func() bool {
		_, ok := receiver.findByEvent("ping")
		return ok
	})

	// Git push emits a push webhook with ref updates.
	writeFile(t, filepath.Join(work, "webhook-push.txt"), "push\n")
	runGit(t, work, "add", "webhook-push.txt")
	runGit(t, work, "commit", "-m", "push for webhook")
	runGit(t, work, "push", "origin", "main")
	waitFor(t, "webhook receiver gets push event", func() bool {
		_, ok := receiver.findByEvent("push")
		return ok
	})
	pushReq, _ := receiver.findByEvent("push")
	if !verifyWebhookSignature(hook.Secret, pushReq.Body, pushReq.Signature) {
		t.Fatal("invalid webhook signature on push")
	}
	var pushPayload struct {
		RefUpdates []struct {
			Ref    string `json:"ref"`
			OldSHA string `json:"oldSha"`
			NewSHA string `json:"newSha"`
		} `json:"refUpdates"`
	}
	if err := json.Unmarshal(pushReq.Body, &pushPayload); err != nil || len(pushPayload.RefUpdates) == 0 {
		t.Fatalf("unexpected push payload: %s", pushReq.Body)
	}
	foundMain := false
	for _, update := range pushPayload.RefUpdates {
		if update.Ref == "refs/heads/main" && update.NewSHA != "" && update.OldSHA != update.NewSHA {
			foundMain = true
		}
	}
	if !foundMain {
		t.Fatalf("push payload missing main update: %+v", pushPayload.RefUpdates)
	}

	// Disabled webhooks do not receive new deliveries.
	if status := doJSON(t, alice, http.MethodPatch, inst.url+"/api/v1/repos/alice/project/webhooks/"+hook.ID, map[string]any{
		"active": false,
	}, &hook); status != http.StatusOK || hook.Active {
		t.Fatalf("disable webhook status=%d hook=%+v", status, hook)
	}
	before := receiver.count()
	if status := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/repos/alice/project/issues", map[string]any{
		"title": "No delivery when disabled",
	}, nil); status != http.StatusCreated {
		t.Fatalf("create second issue status = %d", status)
	}
	// Give the worker a brief moment; no request should arrive.
	waitFor(t, "disabled webhook receives no delivery", func() bool { return receiver.count() == before })

	if status := doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/repos/alice/project/webhooks/"+hook.ID, nil, nil); status != http.StatusNoContent {
		t.Fatalf("delete webhook status = %d", status)
	}
	if status := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/repos/alice/project/webhooks", nil, &list); status != http.StatusOK || len(list.Webhooks) != 0 {
		t.Fatalf("list webhooks after delete status=%d list=%+v", status, list.Webhooks)
	}
}
