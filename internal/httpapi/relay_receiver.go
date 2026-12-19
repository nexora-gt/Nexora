package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"nexora.dev/nexora/internal/config"
	"nexora.dev/nexora/internal/relay"
)

// relayRuntimeState describes the currently active relay transport without
// exposing the instance token.
type relayRuntimeState struct {
	URL             string
	TokenConfigured bool
	Source          string // "database", "config", or "none"
	UpdatedAt       *time.Time
	UpdatedBy       string
}

// applyRelayRuntime installs a new relay client for both outbound federation
// delivery and inbound long-poll receiving, stopping any previous receiver.
func (s *Server) applyRelayRuntime(cfg config.Config, state relayRuntimeState) {
	client := relay.NewClient(cfg, s.logger)
	state.URL = strings.TrimRight(strings.TrimSpace(cfg.RelayURL), "/")
	state.TokenConfigured = false
	if client != nil {
		if _, err := client.Token(); err != nil {
			s.logger.Warn("relay is configured but its token is not available; run --register-relay, configure relay_token, or use the instance admin relay settings",
				"relay", state.URL, "error", err)
		} else {
			state.TokenConfigured = true
		}
	}

	s.relayMu.Lock()
	if s.relayCancel != nil {
		s.relayCancel()
		s.relayCancel = nil
	}
	s.relayClient = client
	s.relayState = state
	if client == nil {
		s.relayMu.Unlock()
		if s.fed != nil {
			s.fed.SetRelayClient(nil)
		}
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.relayCancel = cancel
	s.relayMu.Unlock()

	if s.fed != nil {
		s.fed.SetRelayClient(client)
	}
	go client.Serve(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !relayDispatchPathAllowed(r) {
			writeError(w, http.StatusNotFound, "not_found", "resource not found")
			return
		}
		s.ServeHTTP(w, r)
	}))
}

func (s *Server) relayRuntime() (relayRuntimeState, *relay.Client) {
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	return s.relayState, s.relayClient
}

// relayDispatchPathAllowed restricts which endpoints a relay tunnel may invoke.
// Federation inbox and public discovery/documents are allowed; local API and
// other state-changing endpoints are not reachable through the tunnel.
func relayDispatchPathAllowed(r *http.Request) bool {
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/") {
		return false
	}
	if strings.HasPrefix(p, "/federation/") {
		switch p {
		case "/federation/v1/inbox":
			return r.Method == http.MethodPost
		case "/federation/v1/git/bundles":
			return r.Method == http.MethodGet || r.Method == http.MethodHead
		default:
			return false
		}
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	return false
}
