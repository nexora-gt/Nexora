//go:build integration

package tests

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/httpapi"
	"nexora.dev/nexora/internal/identity"
	"nexora.dev/nexora/internal/relay"
	"nexora.dev/nexora/internal/storage"
)

type stubRelayReq struct {
	ID          string
	Sender      string
	Target      string
	Method      string
	Path        string
	Headers     map[string][]string
	Body        []byte
	Dispatched  bool
	Done        chan struct{}
	Status      int
	RespHeaders map[string][]string
	RespBody    []byte
}

// stubRelay is a small in-test implementation of the NP/1 relay protocol used
// to exercise Nexora's relay client and receiver without depending on the
// separate relay repository.
type stubRelay struct {
	t       *testing.T
	server  *httptest.Server
	mu      sync.Mutex
	tokens  map[string]string // origin -> token
	origins map[string]string // token -> origin
	queue   []*stubRelayReq
	reqs    map[string]*stubRelayReq
	counts  map[string]int
	next    int
}

func newStubRelay(t *testing.T) *stubRelay {
	t.Helper()
	sr := &stubRelay{
		t:       t,
		tokens:  map[string]string{},
		origins: map[string]string{},
		reqs:    map[string]*stubRelayReq{},
		counts:  map[string]int{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/v1/instances/register", sr.handleRegister)
	mux.HandleFunc("POST /relay/v1/instances/rotate-token", sr.handleRotateToken)
	mux.HandleFunc("POST /relay/v1/connect", sr.handleConnect)
	mux.HandleFunc("POST /relay/v1/tunnel/request", sr.handleTunnelRequest)
	mux.HandleFunc("POST /relay/v1/tunnel/response", sr.handleTunnelResponse)
	sr.server = httptest.NewServer(mux)
	t.Cleanup(sr.server.Close)
	return sr
}

func (sr *stubRelay) writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set(relay.RelayResultHeader, relay.RelayResultError)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": message}})
}

func (sr *stubRelay) authenticate(r *http.Request) (string, bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(header) < 7 || !strings.EqualFold(header[:7], "bearer ") {
		return "", false
	}
	sr.mu.Lock()
	defer sr.mu.Unlock()
	origin, ok := sr.origins[strings.TrimSpace(header[7:])]
	return origin, ok
}

func (sr *stubRelay) handleRegister(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Origin            string `json:"origin"`
		Name              string `json:"name"`
		RegistrationToken string `json:"registration_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		sr.writeError(w, http.StatusBadRequest, "invalid_json", "invalid body")
		return
	}
	if input.RegistrationToken != "join-secret" {
		sr.writeError(w, http.StatusForbidden, "invalid_registration_token", "bad registration token")
		return
	}
	sr.mu.Lock()
	defer sr.mu.Unlock()
	if _, exists := sr.tokens[input.Origin]; exists {
		sr.writeError(w, http.StatusConflict, "origin_already_registered", "already registered")
		return
	}
	sr.next++
	token := "nrel_test_" + input.Origin[strings.LastIndex(input.Origin, "/")+1:] + "_" + strings.Repeat("x", sr.next)
	sr.tokens[input.Origin] = token
	sr.origins[token] = input.Origin
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"instanceId": "inst-" + input.Origin,
		"origin":     input.Origin,
		"name":       input.Name,
		"token":      token,
		"relay":      sr.server.URL,
	})
}

func (sr *stubRelay) handleRotateToken(w http.ResponseWriter, r *http.Request) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(header) < 7 || !strings.EqualFold(header[:7], "bearer ") {
		sr.writeError(w, http.StatusUnauthorized, "unauthorized", "bad token")
		return
	}
	oldToken := strings.TrimSpace(header[7:])
	sr.mu.Lock()
	defer sr.mu.Unlock()
	origin, ok := sr.origins[oldToken]
	if !ok {
		sr.writeError(w, http.StatusUnauthorized, "unauthorized", "bad token")
		return
	}
	delete(sr.origins, oldToken)
	sr.next++
	newToken := "nrel_rotated_" + strconv.Itoa(sr.next) + "_" + strings.Repeat("y", sr.next)
	sr.tokens[origin] = newToken
	sr.origins[newToken] = origin
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"origin": origin, "token": newToken, "relay": sr.server.URL})
}

func (sr *stubRelay) count(methodPath string) int {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	return sr.counts[methodPath]
}

func (sr *stubRelay) handleTunnelRequest(w http.ResponseWriter, r *http.Request) {
	sender, ok := sr.authenticate(r)
	if !ok {
		sr.writeError(w, http.StatusUnauthorized, "unauthorized", "bad token")
		return
	}
	var input struct {
		Target    string              `json:"target"`
		Method    string              `json:"method"`
		Path      string              `json:"path"`
		Headers   map[string][]string `json:"headers"`
		Body      string              `json:"body"`
		TimeoutMS int                 `json:"timeout_ms"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		sr.writeError(w, http.StatusBadRequest, "invalid_json", "invalid body")
		return
	}
	body, _ := base64.StdEncoding.DecodeString(input.Body)
	sr.mu.Lock()
	if _, exists := sr.tokens[input.Target]; !exists {
		sr.mu.Unlock()
		sr.writeError(w, http.StatusNotFound, "target_not_registered", "target not registered")
		return
	}
	sr.next++
	id := "req-" + strings.Repeat("r", sr.next)
	pathForCount := input.Path
	if idx := strings.Index(pathForCount, "?"); idx >= 0 {
		pathForCount = pathForCount[:idx]
	}
	sr.counts[input.Method+" "+pathForCount]++
	req := &stubRelayReq{
		ID:      id,
		Sender:  sender,
		Target:  input.Target,
		Method:  input.Method,
		Path:    input.Path,
		Headers: input.Headers,
		Body:    body,
		Done:    make(chan struct{}),
	}
	sr.reqs[id] = req
	sr.queue = append(sr.queue, req)
	sr.mu.Unlock()

	timeout := time.Duration(input.TimeoutMS) * time.Millisecond
	if timeout <= 0 || timeout > 5*time.Second {
		timeout = 5 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-req.Done:
		for key, values := range req.RespHeaders {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.Header().Set(relay.RelayResultHeader, relay.RelayResultProxied)
		w.WriteHeader(req.Status)
		_, _ = w.Write(req.RespBody)
	case <-timer.C:
		sr.mu.Lock()
		delete(sr.reqs, id)
		sr.mu.Unlock()
		sr.writeError(w, http.StatusGatewayTimeout, "target_timeout", "target timed out")
	case <-r.Context().Done():
		sr.mu.Lock()
		delete(sr.reqs, id)
		sr.mu.Unlock()
	}
}

func (sr *stubRelay) handleConnect(w http.ResponseWriter, r *http.Request) {
	origin, ok := sr.authenticate(r)
	if !ok {
		sr.writeError(w, http.StatusUnauthorized, "unauthorized", "bad token")
		return
	}
	var input struct {
		WaitSeconds *int `json:"wait_seconds"`
	}
	_ = json.NewDecoder(r.Body).Decode(&input)
	wait := 20
	if input.WaitSeconds != nil {
		wait = *input.WaitSeconds
	}
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	for {
		sr.mu.Lock()
		var found []*stubRelayReq
		var remaining []*stubRelayReq
		for _, req := range sr.queue {
			if req.Target == origin && !req.Dispatched && len(found) < 10 {
				req.Dispatched = true
				found = append(found, req)
			} else {
				remaining = append(remaining, req)
			}
		}
		sr.queue = remaining
		sr.mu.Unlock()
		if len(found) > 0 {
			out := make([]map[string]any, 0, len(found))
			for _, req := range found {
				out = append(out, map[string]any{
					"id":      req.ID,
					"sender":  req.Sender,
					"method":  req.Method,
					"path":    req.Path,
					"headers": req.Headers,
					"body":    base64.StdEncoding.EncodeToString(req.Body),
				})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"requests": out})
			return
		}
		if wait == 0 || time.Now().After(deadline) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"requests": []any{}})
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (sr *stubRelay) handleTunnelResponse(w http.ResponseWriter, r *http.Request) {
	origin, ok := sr.authenticate(r)
	if !ok {
		sr.writeError(w, http.StatusUnauthorized, "unauthorized", "bad token")
		return
	}
	var input struct {
		ID      string              `json:"id"`
		Status  int                 `json:"status"`
		Headers map[string][]string `json:"headers"`
		Body    string              `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		sr.writeError(w, http.StatusBadRequest, "invalid_json", "invalid body")
		return
	}
	body, _ := base64.StdEncoding.DecodeString(input.Body)
	sr.mu.Lock()
	req, exists := sr.reqs[input.ID]
	if !exists || req.Target != origin {
		sr.mu.Unlock()
		sr.writeError(w, http.StatusNotFound, "request_not_found", "no such request")
		return
	}
	req.Status = input.Status
	req.RespHeaders = input.Headers
	req.RespBody = body
	delete(sr.reqs, input.ID)
	close(req.Done)
	sr.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func newRelayBackedInstance(t *testing.T, name, fakeOrigin, databaseURL, relayURL string) *fedInstance {
	t.Helper()
	reg, err := relay.Register(context.Background(), relayURL, fakeOrigin, name, "join-secret")
	if err != nil {
		t.Fatalf("register relay instance %s: %v", name, err)
	}
	dataDir := t.TempDir()
	cfg := config.Default()
	cfg.ExternalURL = fakeOrigin
	cfg.ListenAddr = "127.0.0.1:0"
	cfg.DatabaseURL = databaseURL
	cfg.DataDir = dataDir
	cfg.MasterKeyFile = filepath.Join(dataDir, "master.key")
	cfg.InstanceName = name
	cfg.RegistrationEnabled = true
	cfg.MaxBodyBytes = 1 << 20
	cfg.FederationAllowPrivateNetworks = true
	cfg.RelayURL = relayURL
	cfg.RelayToken = reg.Token

	ctx := context.Background()
	db, err := storage.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open %s database: %v", name, err)
	}
	if err := db.Migrate(ctx); err != nil {
		db.Close()
		t.Fatalf("migrate %s: %v", name, err)
	}
	masterKey, err := identity.LoadOrCreateMasterKey(cfg.MasterKeyFile)
	if err != nil {
		db.Close()
		t.Fatalf("master key %s: %v", name, err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	api, err := httpapi.New(cfg, db, masterKey, nil, logger)
	if err != nil {
		db.Close()
		t.Fatalf("httpapi.New %s: %v", name, err)
	}
	server := httptest.NewServer(api)
	t.Cleanup(func() {
		server.Close()
		api.Close()
		db.Close()
	})
	return &fedInstance{name: name, cfg: cfg, db: db, masterKey: masterKey, api: api, server: server, url: server.URL}
}

func TestRelayFederationIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, urlB := createFederationTestDatabases(t, testURL)
	relayServer := newStubRelay(t)
	originA := "https://instance-a.invalid"
	originB := "https://instance-b.invalid"
	instA := newRelayBackedInstance(t, "Relay A", originA, urlA, relayServer.server.URL)
	instB := newRelayBackedInstance(t, "Relay B", originB, urlB, relayServer.server.URL)

	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, instA.url, "alice", "password12345")
	register(t, bob, instB.url, "bob", "password12345")
	if alice.actor.Actor.URI != originA+"/users/alice" {
		t.Fatalf("alice URI = %q", alice.actor.Actor.URI)
	}
	if bob.actor.Actor.URI != originB+"/users/bob" {
		t.Fatalf("bob URI = %q", bob.actor.Actor.URI)
	}

	var repoB repoResponse
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repositories", map[string]any{
		"name": "forge", "visibility": "public", "defaultBranch": "main",
	}, &repoB); status != http.StatusCreated {
		t.Fatalf("create repo on relayed instance B status = %d", status)
	}
	if repoB.URI != originB+"/bob/forge" {
		t.Fatalf("repoB URI = %q", repoB.URI)
	}

	// A creates a federated issue on B. Both instances' public origins are
	// non-resolvable; the only working transport is the relay tunnel.
	status := doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":   "issue.create",
		"object": repoB.URI,
		"payload": map[string]any{
			"title": "Through the relay",
			"body":  "created via relay tunnel",
		},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("create issue activity status = %d", status)
	}

	var issue fedIssue
	waitFor(t, "B creates issue delivered via relay", func() bool {
		var list struct {
			Issues []fedIssue `json:"issues"`
		}
		code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/forge/issues", &list)
		if err != nil || code != http.StatusOK || len(list.Issues) != 1 {
			return false
		}
		issue = list.Issues[0]
		return issue.Title == "Through the relay" && issue.Author == alice.actor.Actor.URI
	})
	if relayServer.count("GET /.well-known/nexora") == 0 {
		t.Fatal("discovery was not routed through the relay")
	}
	if relayServer.count("POST /federation/v1/inbox") == 0 {
		t.Fatal("inbox delivery was not routed through the relay")
	}

	// B publishes the authoritative event back to A through the relay.
	waitFor(t, "A receives issue.create event via relay", func() bool {
		return hasFederatedEvent(t, alice, instA.url, "issue.create", originB, func(payload map[string]any) bool {
			issueObj, _ := payload["issue"].(map[string]any)
			return issueObj != nil && issueObj["uri"] == issue.URI
		})
	})

	// Local comment on B reaches A through the relay.
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repos/bob/forge/issues/1/comments", map[string]any{
		"body": "local reply via relay",
	}, nil); status != http.StatusCreated {
		t.Fatalf("local comment on B status = %d", status)
	}
	waitFor(t, "A receives local comment event via relay", func() bool {
		return hasFederatedEvent(t, alice, instA.url, "issue.comment", originB, func(payload map[string]any) bool {
			return payload["body"] == "local reply via relay"
		})
	})

	// Private repository events and remote comments also traverse the relay.
	var vault repoResponse
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repositories", map[string]any{
		"name": "vault", "visibility": "private", "defaultBranch": "main",
	}, &vault); status != http.StatusCreated {
		t.Fatalf("create private repo status = %d", status)
	}
	if status := doJSON(t, bob, http.MethodPost, instB.url+"/api/v1/repos/bob/vault/grants", map[string]any{
		"actor": alice.actor.Actor.URI, "role": "write",
	}, nil); status != http.StatusCreated {
		t.Fatalf("grant alice on private repo status = %d", status)
	}
	status = doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":   "issue.create",
		"object": vault.URI,
		"payload": map[string]any{
			"title": "Private via relay",
			"body":  "secret body",
		},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("private issue activity status = %d", status)
	}
	var privateIssue fedIssue
	waitFor(t, "B creates private issue from relayed activity", func() bool {
		var list struct {
			Issues []fedIssue `json:"issues"`
		}
		code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/vault/issues", &list)
		if err != nil || code != http.StatusOK || len(list.Issues) != 1 {
			return false
		}
		privateIssue = list.Issues[0]
		return privateIssue.Title == "Private via relay"
	})
	waitFor(t, "A caches private issue event from relay", func() bool {
		return queryCount(t, instA, `
			SELECT count(*) FROM inbox_events
			WHERE event_type = 'issue.create' AND origin = $1 AND visibility = 'private' AND status = 'processed'`,
			originB) > 0
	})
	status = doJSON(t, alice, http.MethodPost, instA.url+"/api/v1/federation/activities", map[string]any{
		"type":    "issue.comment",
		"object":  privateIssue.URI,
		"payload": map[string]any{"body": "private comment via relay"},
	}, nil)
	if status != http.StatusAccepted {
		t.Fatalf("private comment activity status = %d", status)
	}
	waitFor(t, "B receives private comment via relay", func() bool {
		var detail fedIssue
		code, err := fetchJSON(t, bob, http.MethodGet, instB.url+"/api/v1/repos/bob/vault/issues/1", &detail)
		return err == nil && code == http.StatusOK && hasComment(detail, alice.actor.Actor.URI, "private comment via relay")
	})
}
