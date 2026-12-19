// Package relay implements the client side of the Nexora relay tunnel. The
// relay is treated as an untrusted transport: NP/1 requests keep their original
// end-to-end signatures and headers, and the target instance verifies them as
// if the request had arrived directly.
package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nexora.dev/nexora/internal/config"
)

const (
	RelayResultHeader      = "X-Nexora-Relay-Result"
	RelayResultProxied     = "proxied"
	RelayResultError       = "error"
	tunnelRequestTimeout   = 15 * time.Second
	longPollWaitSeconds    = 20
	longPollRequestTimeout = 30 * time.Second
	responsePostTimeout    = 20 * time.Second
)

// Error is a structured relay-side error response.
type Error struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *Error) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("relay error (HTTP %d): %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("relay error %s (HTTP %d): %s", e.Code, e.StatusCode, e.Message)
}

type relayContextKey struct{}

// WithRelayedContext marks a request as having arrived through a relay tunnel.
func WithRelayedContext(ctx context.Context, senderOrigin string) context.Context {
	return context.WithValue(ctx, relayContextKey{}, senderOrigin)
}

// RelayedFrom reports the sender origin when the request was tunneled by a relay.
func RelayedFrom(ctx context.Context) (string, bool) {
	sender, ok := ctx.Value(relayContextKey{}).(string)
	return sender, ok
}

type wireRequest struct {
	Target    string              `json:"target"`
	Method    string              `json:"method"`
	Path      string              `json:"path"`
	Headers   map[string][]string `json:"headers"`
	Body      string              `json:"body"`
	TimeoutMS int                 `json:"timeout_ms,omitempty"`
}

type deliveredRequest struct {
	ID      string              `json:"id"`
	Sender  string              `json:"sender"`
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Headers map[string][]string `json:"headers"`
	Body    string              `json:"body"`
}

type wireResponse struct {
	ID      string              `json:"id"`
	Status  int                 `json:"status"`
	Headers map[string][]string `json:"headers"`
	Body    string              `json:"body"`
}

// Client talks to one relay configured for this Nexora instance.
type Client struct {
	cfg     config.Config
	baseURL string
	origin  string
	http    *http.Client
	logger  *slog.Logger
}

// NewClient returns nil when relay_url is not configured.
func NewClient(cfg config.Config, logger *slog.Logger) *Client {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.RelayURL), "/")
	if baseURL == "" {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 0,
		IdleConnTimeout:       60 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &Client{
		cfg:     cfg,
		baseURL: baseURL,
		origin:  cfg.ExternalOrigin(),
		http:    &http.Client{Transport: transport},
		logger:  logger,
	}
}

// Token resolves the relay instance token from config or the token file.
func (c *Client) Token() (string, error) {
	if token := strings.TrimSpace(c.cfg.RelayToken); token != "" {
		return token, nil
	}
	path := strings.TrimSpace(c.cfg.RelayTokenFile)
	if path == "" {
		return "", errors.New("relay token is not configured")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read relay token file: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New("relay token file is empty")
	}
	return token, nil
}

// Registration is the result of registering this instance with a relay.
type Registration struct {
	InstanceID string `json:"instanceId"`
	Origin     string `json:"origin"`
	Name       string `json:"name"`
	Token      string `json:"token"`
	Relay      string `json:"relay"`
}

// Register registers an instance origin with a relay and returns its token.
func Register(ctx context.Context, relayURL, origin, name, registrationToken string) (Registration, error) {
	relayURL = strings.TrimRight(strings.TrimSpace(relayURL), "/")
	if relayURL == "" {
		return Registration{}, errors.New("relay_url is not configured")
	}
	payload := map[string]string{
		"origin":             origin,
		"name":               name,
		"registration_token": registrationToken,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Registration{}, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, relayURL+"/relay/v1/instances/register", bytes.NewReader(body))
	if err != nil {
		return Registration{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "nexora-relay-client/0.1.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Registration{}, fmt.Errorf("register with relay: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return Registration{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Registration{}, parseRelayError(resp.StatusCode, data)
	}
	var result Registration
	if err := json.Unmarshal(data, &result); err != nil {
		return Registration{}, fmt.Errorf("decode relay registration: %w", err)
	}
	if result.Token == "" {
		return Registration{}, errors.New("relay registration returned no token")
	}
	return result, nil
}

// RotateToken asks the relay to rotate the instance token. The old token is
// invalid immediately after a successful call.
func RotateToken(ctx context.Context, relayURL, currentToken string) (string, error) {
	relayURL = strings.TrimRight(strings.TrimSpace(relayURL), "/")
	if relayURL == "" {
		return "", errors.New("relay_url is not configured")
	}
	if strings.TrimSpace(currentToken) == "" {
		return "", errors.New("relay token is empty")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, relayURL+"/relay/v1/instances/rotate-token", strings.NewReader("{}"))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(currentToken))
	req.Header.Set("User-Agent", "nexora-relay-client/0.1.0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("rotate relay token: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", parseRelayError(resp.StatusCode, data)
	}
	var result struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("decode relay token rotation: %w", err)
	}
	if strings.TrimSpace(result.Token) == "" {
		return "", errors.New("relay token rotation returned no token")
	}
	return result.Token, nil
}

// WriteTokenFile atomically writes the relay token with 0600 permissions.
func WriteTokenFile(path, token string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("relay token file path is empty")
	}
	if strings.TrimSpace(token) == "" {
		return errors.New("relay token is empty")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create relay token directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".relay-token-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.WriteString(strings.TrimSpace(token) + "\n"); err != nil {
		tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	_ = os.Chmod(tmpPath, 0o600)
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace relay token file: %w", err)
	}
	return nil
}

// Tunnel forwards one NP/1 HTTP request through the relay. The original
// headers and body are preserved. On a relay-side failure the request body is
// restored so the caller may fall back to a direct HTTPS request.
func (c *Client) Tunnel(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil || !req.URL.IsAbs() {
		return nil, errors.New("relay tunnel requires an absolute request URL")
	}
	var bodyBytes []byte
	if req.Body != nil {
		var err error
		bodyBytes, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read request body for relay: %w", err)
		}
		req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}
	target := strings.ToLower(req.URL.Scheme) + "://" + strings.ToLower(req.URL.Host)
	if target == strings.ToLower(c.origin) {
		return nil, &Error{StatusCode: http.StatusUnprocessableEntity, Code: "self_target", Message: "cannot tunnel a request to the local instance"}
	}
	headers := make(map[string][]string, len(req.Header))
	for key, values := range req.Header {
		headers[key] = append([]string(nil), values...)
	}
	payload, err := json.Marshal(wireRequest{
		Target:    target,
		Method:    req.Method,
		Path:      req.URL.RequestURI(),
		Headers:   headers,
		Body:      base64.StdEncoding.EncodeToString(bodyBytes),
		TimeoutMS: int(tunnelRequestTimeout / time.Millisecond),
	})
	if err != nil {
		return nil, err
	}
	token, err := c.Token()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(req.Context(), tunnelRequestTimeout+5*time.Second)
	defer cancel()
	relayReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/relay/v1/tunnel/request", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	relayReq.Header.Set("Content-Type", "application/json")
	relayReq.Header.Set("Authorization", "Bearer "+token)
	relayReq.Header.Set("User-Agent", "nexora-relay-client/0.1.0")
	resp, err := c.http.Do(relayReq)
	if err != nil {
		return nil, fmt.Errorf("relay tunnel request: %w", err)
	}
	if strings.EqualFold(resp.Header.Get(RelayResultHeader), RelayResultProxied) {
		return resp, nil
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	return nil, parseRelayError(resp.StatusCode, data)
}

func parseRelayError(status int, data []byte) error {
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &envelope); err == nil && envelope.Error.Code != "" {
		return &Error{StatusCode: status, Code: envelope.Error.Code, Message: envelope.Error.Message}
	}
	message := strings.TrimSpace(string(data))
	if message == "" {
		message = http.StatusText(status)
	}
	return &Error{StatusCode: status, Code: "relay_error", Message: message}
}

// Serve long-polls the relay and dispatches each tunneled request directly to
// handler, then posts the captured HTTP response back to the relay.
func (c *Client) Serve(ctx context.Context, handler http.Handler) {
	backoff := time.Second
	for ctx.Err() == nil {
		delivered, err := c.connect(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			c.logger.Warn("relay connect failed", "relay", c.baseURL, "error", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 10*time.Second {
				backoff *= 2
				if backoff > 10*time.Second {
					backoff = 10 * time.Second
				}
			}
			continue
		}
		backoff = time.Second
		for _, item := range delivered {
			if ctx.Err() != nil {
				return
			}
			c.handleTunneled(ctx, handler, item)
		}
	}
}

func (c *Client) connect(ctx context.Context) ([]deliveredRequest, error) {
	token, err := c.Token()
	if err != nil {
		return nil, err
	}
	body := []byte(fmt.Sprintf(`{"wait_seconds":%d}`, longPollWaitSeconds))
	reqCtx, cancel := context.WithTimeout(ctx, longPollRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.baseURL+"/relay/v1/connect", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "nexora-relay-client/0.1.0")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseRelayError(resp.StatusCode, data)
	}
	var out struct {
		Requests []deliveredRequest `json:"requests"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("decode relay connect response: %w", err)
	}
	return out.Requests, nil
}

func (c *Client) handleTunneled(ctx context.Context, handler http.Handler, item deliveredRequest) {
	requestBody, err := base64.StdEncoding.DecodeString(item.Body)
	if err != nil {
		c.postTunnelResponse(ctx, item.ID, http.StatusBadRequest, http.Header{"Content-Type": {"text/plain"}}, []byte("invalid relayed body"))
		return
	}
	req, err := http.NewRequestWithContext(WithRelayedContext(ctx, item.Sender), item.Method, "http://relay.internal"+item.Path, bytes.NewReader(requestBody))
	if err != nil {
		c.postTunnelResponse(ctx, item.ID, http.StatusBadRequest, http.Header{"Content-Type": {"text/plain"}}, []byte("invalid relayed request"))
		return
	}
	req.Header = http.Header{}
	for key, values := range item.Headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	req.RemoteAddr = "relay.internal:0"

	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				c.logger.Error("panic while handling relayed request", "path", item.Path, "panic", recovered)
				rec = httptest.NewRecorder()
				rec.Header().Set("Content-Type", "text/plain; charset=utf-8")
				rec.WriteHeader(http.StatusInternalServerError)
				_, _ = rec.WriteString("internal error")
			}
		}()
		handler.ServeHTTP(rec, req)
	}()
	status := rec.Code
	if status == 0 {
		status = http.StatusOK
	}
	headers := make(map[string][]string, len(rec.Header()))
	for key, values := range rec.Header() {
		headers[key] = append([]string(nil), values...)
	}
	c.postTunnelResponse(ctx, item.ID, status, http.Header(headers), rec.Body.Bytes())
}

func (c *Client) postTunnelResponse(ctx context.Context, id string, status int, headers http.Header, body []byte) {
	token, err := c.Token()
	if err != nil {
		c.logger.Warn("relay token unavailable for response", "error", err)
		return
	}
	headerMap := make(map[string][]string, len(headers))
	for key, values := range headers {
		headerMap[key] = append([]string(nil), values...)
	}
	payload, err := json.Marshal(wireResponse{
		ID:      id,
		Status:  status,
		Headers: headerMap,
		Body:    base64.StdEncoding.EncodeToString(body),
	})
	if err != nil {
		c.logger.Error("encode relay response", "error", err)
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, responsePostTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.baseURL+"/relay/v1/tunnel/response", bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "nexora-relay-client/0.1.0")
	resp, err := c.http.Do(req)
	if err != nil {
		c.logger.Warn("post relay tunnel response failed", "request", id, "error", err)
		return
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		c.logger.Warn("relay rejected tunnel response", "request", id, "status", resp.StatusCode, "body", strings.TrimSpace(string(data)))
	}
}
