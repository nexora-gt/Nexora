package httpapi

import (
	"context"
	"net/http"
	"strings"

	"nexora.dev/nexora/internal/relay"
)

// startRelayReceiver starts the outbound long-poll worker that receives
// tunneled requests from the configured relay. When no relay is configured
// this is a no-op.
func (s *Server) startRelayReceiver() {
	client := relay.NewClient(s.cfg, s.logger)
	if client == nil {
		return
	}
	s.relayClient = client
	if _, err := client.Token(); err != nil {
		s.logger.Warn("relay is configured but its token is not available; run --register-relay or configure relay_token",
			"relay", s.cfg.RelayURL, "error", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.relayCancel = cancel
	go client.Serve(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !relayDispatchPathAllowed(r) {
			writeError(w, http.StatusNotFound, "not_found", "resource not found")
			return
		}
		s.ServeHTTP(w, r)
	}))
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
