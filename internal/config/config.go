package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is the runtime configuration for a Nexora instance.
type Config struct {
	ExternalURL          string `json:"external_url"`
	ListenAddr           string `json:"listen_addr"`
	DatabaseURL          string `json:"database_url"`
	DataDir              string `json:"data_dir"`
	InstanceName         string `json:"instance_name"`
	RegistrationEnabled  bool   `json:"registration_enabled"`
	SessionCookieName    string `json:"session_cookie_name"`
	SessionTTLHours      int    `json:"session_ttl_hours"`
	MaxBodyBytes         int64  `json:"max_body_bytes"`
	MasterKeyFile        string `json:"master_key_file"`
	PrivateCacheTTLHours int    `json:"private_cache_ttl_hours"`

	APIRateLimitPerMinute        int    `json:"api_rate_limit_per_minute"`
	AuthRateLimitPerMinute       int    `json:"auth_rate_limit_per_minute"`
	FederationRateLimitPerMinute int    `json:"federation_rate_limit_per_minute"`
	RateLimitBackend             string `json:"rate_limit_backend"`
	SSHListenAddr                string `json:"ssh_listen_addr"`
	SSHHostKeyFile               string `json:"ssh_host_key_file"`

	SMTPHost                  string `json:"smtp_host"`
	SMTPPort                  int    `json:"smtp_port"`
	SMTPUsername              string `json:"smtp_username"`
	SMTPPassword              string `json:"smtp_password"`
	SMTPFrom                  string `json:"smtp_from"`
	PasswordResetTTLMinutes   int    `json:"password_reset_ttl_minutes"`
	PasswordResetReturnToken  bool   `json:"password_reset_return_token"`
	EmailNotificationsEnabled bool   `json:"email_notifications_enabled"`

	// Relay settings. When RelayURL is set, federation requests are routed
	// through the relay first (with direct HTTPS fallback), and the instance
	// long-polls the relay for tunneled requests.
	RelayURL               string `json:"relay_url"`
	RelayToken             string `json:"relay_token"`
	RelayTokenFile         string `json:"relay_token_file"`
	RelayRegistrationToken string `json:"relay_registration_token"`

	// FederationAllowPrivateNetworks is for local development and tests only.
	// It must remain false in production.
	FederationAllowPrivateNetworks bool `json:"federation_allow_private_networks"`

	// TrustedProxies lists IP addresses or CIDR ranges of reverse proxies whose
	// forwarding headers (CF-Connecting-IP, True-Client-IP, X-Forwarded-For,
	// X-Real-IP) may be trusted for client IP extraction. Loopback is trusted by
	// default so a local cloudflared/nginx/Caddy works out of the box.
	TrustedProxies []string `json:"trusted_proxies"`
}

// Default returns development-friendly defaults. The database URL can be
// overridden with NEXORA_DATABASE_URL.
func Default() Config {
	return Config{
		ExternalURL:                    "http://localhost:8080",
		ListenAddr:                     "127.0.0.1:8080",
		DatabaseURL:                    "postgres://nexora:nexora@localhost:5432/nexora_dev?sslmode=disable",
		DataDir:                        "data",
		InstanceName:                   "Nexora",
		RegistrationEnabled:            true,
		SessionCookieName:              "nexora_session",
		SessionTTLHours:                24 * 7,
		MaxBodyBytes:                   1 << 20,
		PrivateCacheTTLHours:           24,
		APIRateLimitPerMinute:          600,
		AuthRateLimitPerMinute:         30,
		FederationRateLimitPerMinute:   300,
		RateLimitBackend:               "memory",
		SSHListenAddr:                  "127.0.0.1:2222",
		SMTPPort:                       587,
		PasswordResetTTLMinutes:        60,
		FederationAllowPrivateNetworks: false,
		TrustedProxies:                 []string{"127.0.0.1/32", "::1/128"},
	}
}

// Load reads a JSON config file when path is non-empty, applies environment
// overrides, fills defaults, and validates the result.
func Load(path string) (Config, error) {
	cfg := Default()

	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("read config %s: %w", path, err)
		}
		if err := json.Unmarshal(data, &cfg); err != nil {
			return Config{}, fmt.Errorf("parse config %s: %w", path, err)
		}
	}

	applyEnv(&cfg)
	if err := cfg.normalize(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func applyEnv(cfg *Config) {
	if v := os.Getenv("NEXORA_EXTERNAL_URL"); v != "" {
		cfg.ExternalURL = v
	}
	if v := os.Getenv("NEXORA_LISTEN_ADDR"); v != "" {
		cfg.ListenAddr = v
	}
	if v := os.Getenv("NEXORA_DATABASE_URL"); v != "" {
		cfg.DatabaseURL = v
	}
	if v := os.Getenv("NEXORA_DATA_DIR"); v != "" {
		cfg.DataDir = v
	}
	if v := os.Getenv("NEXORA_INSTANCE_NAME"); v != "" {
		cfg.InstanceName = v
	}
	if v := os.Getenv("NEXORA_SESSION_COOKIE_NAME"); v != "" {
		cfg.SessionCookieName = v
	}
	if v := os.Getenv("NEXORA_MASTER_KEY_FILE"); v != "" {
		cfg.MasterKeyFile = v
	}
	if v, ok := lookupBool("NEXORA_REGISTRATION_ENABLED"); ok {
		cfg.RegistrationEnabled = v
	}
	if v, ok := lookupInt("NEXORA_SESSION_TTL_HOURS"); ok {
		cfg.SessionTTLHours = v
	}
	if v, ok := lookupInt("NEXORA_PRIVATE_CACHE_TTL_HOURS"); ok {
		cfg.PrivateCacheTTLHours = v
	}
	if v, ok := lookupInt("NEXORA_API_RATE_LIMIT_PER_MINUTE"); ok {
		cfg.APIRateLimitPerMinute = v
	}
	if v, ok := lookupInt("NEXORA_AUTH_RATE_LIMIT_PER_MINUTE"); ok {
		cfg.AuthRateLimitPerMinute = v
	}
	if v, ok := lookupInt("NEXORA_FEDERATION_RATE_LIMIT_PER_MINUTE"); ok {
		cfg.FederationRateLimitPerMinute = v
	}
	if v := os.Getenv("NEXORA_RATE_LIMIT_BACKEND"); v != "" {
		cfg.RateLimitBackend = v
	}
	if v, ok := os.LookupEnv("NEXORA_SSH_LISTEN_ADDR"); ok {
		cfg.SSHListenAddr = v
	}
	if v := os.Getenv("NEXORA_SSH_HOST_KEY_FILE"); v != "" {
		cfg.SSHHostKeyFile = v
	}
	if v, ok := lookupInt("NEXORA_MAX_BODY_BYTES"); ok {
		cfg.MaxBodyBytes = int64(v)
	}
	if v, ok := lookupBool("NEXORA_FEDERATION_ALLOW_PRIVATE_NETWORKS"); ok {
		cfg.FederationAllowPrivateNetworks = v
	}
	if v := os.Getenv("NEXORA_SMTP_HOST"); v != "" {
		cfg.SMTPHost = v
	}
	if v, ok := lookupInt("NEXORA_SMTP_PORT"); ok {
		cfg.SMTPPort = v
	}
	if v := os.Getenv("NEXORA_SMTP_USERNAME"); v != "" {
		cfg.SMTPUsername = v
	}
	if v := os.Getenv("NEXORA_SMTP_PASSWORD"); v != "" {
		cfg.SMTPPassword = v
	}
	if v := os.Getenv("NEXORA_SMTP_FROM"); v != "" {
		cfg.SMTPFrom = v
	}
	if v, ok := lookupInt("NEXORA_PASSWORD_RESET_TTL_MINUTES"); ok {
		cfg.PasswordResetTTLMinutes = v
	}
	if v, ok := lookupBool("NEXORA_PASSWORD_RESET_RETURN_TOKEN"); ok {
		cfg.PasswordResetReturnToken = v
	}
	if v, ok := lookupBool("NEXORA_EMAIL_NOTIFICATIONS_ENABLED"); ok {
		cfg.EmailNotificationsEnabled = v
	}
	if v := os.Getenv("NEXORA_RELAY_URL"); v != "" {
		cfg.RelayURL = v
	}
	if v := os.Getenv("NEXORA_RELAY_TOKEN"); v != "" {
		cfg.RelayToken = v
	}
	if v := os.Getenv("NEXORA_RELAY_TOKEN_FILE"); v != "" {
		cfg.RelayTokenFile = v
	}
	if v := os.Getenv("NEXORA_RELAY_REGISTRATION_TOKEN"); v != "" {
		cfg.RelayRegistrationToken = v
	}
	if v, ok := os.LookupEnv("NEXORA_TRUSTED_PROXIES"); ok {
		cfg.TrustedProxies = splitProxyList(v)
	}
}

func splitProxyList(value string) []string {
	parts := strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func lookupBool(name string) (bool, bool) {
	v, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(v) == "" {
		return false, false
	}
	parsed, err := strconv.ParseBool(v)
	if err != nil {
		return false, false
	}
	return parsed, true
}

func lookupInt(name string) (int, bool) {
	v, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(v) == "" {
		return 0, false
	}
	parsed, err := strconv.Atoi(v)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

func (c *Config) normalize() error {
	c.ExternalURL = strings.TrimRight(strings.TrimSpace(c.ExternalURL), "/")
	if c.ExternalURL == "" {
		return errors.New("external_url must not be empty")
	}
	u, err := url.Parse(c.ExternalURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("invalid external_url %q", c.ExternalURL)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("external_url scheme must be http or https: %q", c.ExternalURL)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("external_url must not contain a path: %q", c.ExternalURL)
	}
	c.ExternalURL = u.Scheme + "://" + u.Host

	if strings.TrimSpace(c.ListenAddr) == "" {
		return errors.New("listen_addr must not be empty")
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return errors.New("data_dir must not be empty")
	}
	c.DataDir = filepath.Clean(c.DataDir)
	if c.SessionCookieName == "" {
		c.SessionCookieName = "nexora_session"
	}
	if c.SessionTTLHours <= 0 {
		c.SessionTTLHours = 24 * 7
	}
	if c.MaxBodyBytes <= 0 {
		c.MaxBodyBytes = 1 << 20
	}
	if c.PrivateCacheTTLHours <= 0 {
		c.PrivateCacheTTLHours = 24
	}
	if c.MasterKeyFile == "" {
		c.MasterKeyFile = filepath.Join(c.DataDir, "master.key")
	}
	if c.SSHHostKeyFile == "" {
		c.SSHHostKeyFile = filepath.Join(c.DataDir, "ssh_host_ed25519_key")
	}
	c.RateLimitBackend = strings.ToLower(strings.TrimSpace(c.RateLimitBackend))
	if c.RateLimitBackend == "" {
		c.RateLimitBackend = "memory"
	}
	if c.RateLimitBackend != "memory" && c.RateLimitBackend != "postgres" {
		return fmt.Errorf("rate_limit_backend must be memory or postgres: %q", c.RateLimitBackend)
	}
	if c.SMTPPort <= 0 {
		c.SMTPPort = 587
	}
	if c.PasswordResetTTLMinutes <= 0 {
		c.PasswordResetTTLMinutes = 60
	}
	if c.SMTPFrom == "" {
		c.SMTPFrom = "noreply@" + c.Domain()
	}
	c.RelayURL = strings.TrimRight(strings.TrimSpace(c.RelayURL), "/")
	if c.RelayURL != "" {
		u, err := url.Parse(c.RelayURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("invalid relay_url %q", c.RelayURL)
		}
		if u.Path != "" && u.Path != "/" {
			return fmt.Errorf("relay_url must not contain a path: %q", c.RelayURL)
		}
		c.RelayURL = u.Scheme + "://" + u.Host
	}
	if c.RelayTokenFile == "" {
		c.RelayTokenFile = filepath.Join(c.DataDir, "relay.token")
	}
	trusted, err := NormalizeTrustedProxies(c.TrustedProxies)
	if err != nil {
		return err
	}
	c.TrustedProxies = trusted
	return nil
}

// NormalizeTrustedProxies validates IP addresses and CIDR ranges and returns
// canonical CIDR strings.
func NormalizeTrustedProxies(entries []string) ([]string, error) {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			_, network, err := net.ParseCIDR(entry)
			if err != nil {
				return nil, fmt.Errorf("invalid trusted_proxies entry %q: %w", entry, err)
			}
			out = append(out, network.String())
			continue
		}
		ip := net.ParseIP(entry)
		if ip == nil {
			return nil, fmt.Errorf("invalid trusted_proxies entry %q: not an IP address or CIDR", entry)
		}
		if v4 := ip.To4(); v4 != nil {
			out = append(out, v4.String()+"/32")
		} else {
			out = append(out, ip.String()+"/128")
		}
	}
	return out, nil
}

// ExternalOrigin returns scheme://host without a trailing slash.
func (c Config) ExternalOrigin() string {
	u, err := url.Parse(c.ExternalURL)
	if err != nil {
		return c.ExternalURL
	}
	return u.Scheme + "://" + u.Host
}

// Domain returns the host portion of ExternalURL, including a non-default port.
func (c Config) Domain() string {
	u, err := url.Parse(c.ExternalURL)
	if err != nil {
		return ""
	}
	return u.Host
}

func (c Config) IsHTTPS() bool {
	return strings.HasPrefix(c.ExternalURL, "https://")
}

func (c Config) SessionTTL() time.Duration {
	return time.Duration(c.SessionTTLHours) * time.Hour
}

func (c Config) PrivateCacheTTL() time.Duration {
	return time.Duration(c.PrivateCacheTTLHours) * time.Hour
}

// EnsureDataDirs creates the configured runtime directories.
func (c Config) EnsureDataDirs() error {
	for _, dir := range []string{c.DataDir, filepath.Join(c.DataDir, "repos"), filepath.Join(c.DataDir, "spool")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create data directory %s: %w", dir, err)
		}
	}
	if dir := filepath.Dir(c.MasterKeyFile); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create master key directory %s: %w", dir, err)
		}
	}
	if dir := filepath.Dir(c.RelayTokenFile); c.RelayTokenFile != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create relay token directory %s: %w", dir, err)
		}
	}
	return nil
}
