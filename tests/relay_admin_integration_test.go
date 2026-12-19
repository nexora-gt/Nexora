//go:build integration

package tests

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"nexora.dev/nexora/internal/httpapi"
)

func TestAdminRelaySettingsIntegration(t *testing.T) {
	testURL := os.Getenv("NEXORA_TEST_DATABASE_URL")
	if testURL == "" {
		t.Skip("NEXORA_TEST_DATABASE_URL is not set")
	}
	urlA, _ := createFederationTestDatabases(t, testURL)
	relayServer := newStubRelay(t)
	inst := newFedInstance(t, "RelayAdmin", urlA)
	alice := newSession(t)
	bob := newSession(t)
	register(t, alice, inst.url, "alice", "password12345")
	register(t, bob, inst.url, "bob", "password12345")

	type relayStatus struct {
		Configured                  bool   `json:"configured"`
		RelayURL                    string `json:"relayUrl"`
		TokenConfigured             bool   `json:"tokenConfigured"`
		RegistrationTokenConfigured bool   `json:"registrationTokenConfigured"`
		Source                      string `json:"source"`
		InstanceID                  string `json:"instanceId"`
		UpdatedAt                   string `json:"updatedAt"`
		UpdatedBy                   string `json:"updatedBy"`
	}
	var status relayStatus
	statusCode := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/admin/relay", nil, &status)
	if statusCode != http.StatusOK || status.Configured || status.RelayURL != "" || status.TokenConfigured {
		t.Fatalf("initial relay status=%d body=%+v", statusCode, status)
	}
	// Non-admins cannot view or change relay settings.
	if statusCode := doJSON(t, bob, http.MethodGet, inst.url+"/api/v1/admin/relay", nil, nil); statusCode != http.StatusForbidden {
		t.Fatalf("non-admin relay status = %d, want 403", statusCode)
	}
	if statusCode := doJSON(t, bob, http.MethodPost, inst.url+"/api/v1/admin/relay/register", map[string]any{
		"relayUrl": relayServer.server.URL, "registrationToken": "join-secret",
	}, nil); statusCode != http.StatusForbidden {
		t.Fatalf("non-admin relay register = %d, want 403", statusCode)
	}

	// Input validation and relay-side registration errors are surfaced.
	if statusCode := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/admin/relay/register", map[string]any{
		"relayUrl": "ftp://relay.example", "registrationToken": "join-secret",
	}, nil); statusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid relay URL status = %d, want 422", statusCode)
	}
	if statusCode := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/admin/relay/register", map[string]any{
		"relayUrl": relayServer.server.URL, "registrationToken": "wrong",
	}, nil); statusCode != http.StatusForbidden {
		t.Fatalf("invalid registration token status = %d, want 403", statusCode)
	}

	// Register the instance through the admin API.
	statusCode = doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/admin/relay/register", map[string]any{
		"relayUrl": relayServer.server.URL, "registrationToken": "join-secret",
	}, &status)
	if statusCode != http.StatusOK || !status.Configured || status.RelayURL != relayServer.server.URL ||
		!status.TokenConfigured || status.Source != "database" || status.InstanceID == "" || status.UpdatedAt == "" {
		t.Fatalf("register relay status=%d body=%+v", statusCode, status)
	}
	if status.UpdatedBy != alice.actor.Actor.URI {
		t.Fatalf("relay updatedBy = %q, want %q", status.UpdatedBy, alice.actor.Actor.URI)
	}
	// Token is stored encrypted, not as plaintext.
	var plaintextRows int
	if err := inst.db.Pool.QueryRow(t.Context(), `
		SELECT count(*) FROM instance_relay_settings
		WHERE id = 1 AND token_ciphertext IS NOT NULL AND encode(token_ciphertext, 'escape') LIKE '%nrel_%'`).Scan(&plaintextRows); err != nil {
		t.Fatalf("check encrypted relay token: %v", err)
	}
	if plaintextRows != 0 {
		t.Fatal("relay token was stored unencrypted")
	}

	// Instance info reflects the active relay.
	var instanceInfo struct {
		RelayURL             string `json:"relayUrl"`
		RelayEnabled         bool   `json:"relayEnabled"`
		RelayTokenConfigured bool   `json:"relayTokenConfigured"`
	}
	if statusCode := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/instance", nil, &instanceInfo); statusCode != http.StatusOK ||
		instanceInfo.RelayURL != relayServer.server.URL || !instanceInfo.RelayEnabled || !instanceInfo.RelayTokenConfigured {
		t.Fatalf("instance relay info status=%d body=%+v", statusCode, instanceInfo)
	}

	// Registering the same origin again returns a clear conflict.
	if statusCode := doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/admin/relay/register", map[string]any{
		"relayUrl": relayServer.server.URL, "registrationToken": "join-secret",
	}, nil); statusCode != http.StatusConflict {
		t.Fatalf("duplicate relay registration status = %d, want 409", statusCode)
	}

	// Rotate the relay token through the relay API and persist the new token.
	statusCode = doJSON(t, alice, http.MethodPost, inst.url+"/api/v1/admin/relay/rotate-token", map[string]any{}, &status)
	if statusCode != http.StatusOK || !status.Configured || !status.TokenConfigured {
		t.Fatalf("rotate relay token status=%d body=%+v", statusCode, status)
	}

	// Disconnect overrides any config-file relay_url and stops using the relay.
	statusCode = doJSON(t, alice, http.MethodDelete, inst.url+"/api/v1/admin/relay", nil, &status)
	if statusCode != http.StatusOK || status.Configured || status.RelayURL != "" || status.TokenConfigured || status.Source != "database" {
		t.Fatalf("disconnect relay status=%d body=%+v", statusCode, status)
	}
	if statusCode := doJSON(t, alice, http.MethodGet, inst.url+"/api/v1/instance", nil, &instanceInfo); statusCode != http.StatusOK ||
		instanceInfo.RelayEnabled || instanceInfo.RelayURL != "" {
		t.Fatalf("instance relay info after disconnect status=%d body=%+v", statusCode, instanceInfo)
	}

	// Manually configure an existing instance token.
	statusCode = doJSON(t, alice, http.MethodPut, inst.url+"/api/v1/admin/relay", map[string]any{
		"relayUrl": relayServer.server.URL, "token": "nrel_existing_token",
	}, &status)
	if statusCode != http.StatusOK || !status.Configured || status.RelayURL != relayServer.server.URL || !status.TokenConfigured {
		t.Fatalf("configure relay status=%d body=%+v", statusCode, status)
	}
	if statusCode := doJSON(t, alice, http.MethodPut, inst.url+"/api/v1/admin/relay", map[string]any{
		"relayUrl": relayServer.server.URL, "token": "",
	}, nil); statusCode != http.StatusUnprocessableEntity {
		t.Fatalf("empty relay token status = %d, want 422", statusCode)
	}

	// A fresh server process with no relay in its config must load the
	// persisted relay settings (URL and encrypted token) from the database.
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	reloaded, err := httpapi.New(inst.cfg, inst.db, inst.masterKey, nil, logger)
	if err != nil {
		t.Fatalf("reload server with stored relay settings: %v", err)
	}
	reloadedServer := httptest.NewServer(reloaded)
	defer reloadedServer.Close()
	defer reloaded.Close()
	var reloadedStatus relayStatus
	if statusCode := doJSON(t, alice, http.MethodGet, reloadedServer.URL+"/api/v1/admin/relay", nil, &reloadedStatus); statusCode != http.StatusOK {
		t.Fatalf("reloaded relay status=%d", statusCode)
	}
	if !reloadedStatus.Configured || reloadedStatus.RelayURL != relayServer.server.URL || !reloadedStatus.TokenConfigured || reloadedStatus.Source != "database" {
		t.Fatalf("reloaded relay status = %+v", reloadedStatus)
	}
}
