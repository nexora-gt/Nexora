package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDefaults(t *testing.T) {
	t.Setenv("NEXORA_EXTERNAL_URL", "https://forge.example/")
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ExternalURL != "https://forge.example" {
		t.Fatalf("ExternalURL = %q", cfg.ExternalURL)
	}
	if cfg.Domain() != "forge.example" {
		t.Fatalf("Domain = %q", cfg.Domain())
	}
	if !cfg.IsHTTPS() {
		t.Fatal("expected HTTPS")
	}
	if cfg.MasterKeyFile == "" {
		t.Fatal("MasterKeyFile should default")
	}
}

func TestLoadFileAndEnvOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nexora.json")
	data := []byte(`{
		"external_url": "http://127.0.0.1:9000",
		"listen_addr": "127.0.0.1:9000",
		"database_url": "postgres://example",
		"data_dir": "` + filepath.ToSlash(filepath.Join(dir, "var")) + `",
		"instance_name": "Test Forge",
		"registration_enabled": false,
		"session_ttl_hours": 12
	}`)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEXORA_INSTANCE_NAME", "Env Forge")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.InstanceName != "Env Forge" {
		t.Fatalf("InstanceName = %q", cfg.InstanceName)
	}
	if cfg.RegistrationEnabled {
		t.Fatal("registration should be disabled")
	}
	if cfg.SessionTTLHours != 12 {
		t.Fatalf("SessionTTLHours = %d", cfg.SessionTTLHours)
	}
	if cfg.ExternalURL != "http://127.0.0.1:9000" {
		t.Fatalf("ExternalURL = %q", cfg.ExternalURL)
	}
}

func TestLoadRejectsPathInExternalURL(t *testing.T) {
	t.Setenv("NEXORA_EXTERNAL_URL", "https://forge.example/subpath")
	if _, err := Load(""); err == nil {
		t.Fatal("expected error for external URL with path")
	}
}

func TestTrustedProxiesDefaultsAndEnv(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[0] != "127.0.0.1/32" || cfg.TrustedProxies[1] != "::1/128" {
		t.Fatalf("default trusted proxies = %#v", cfg.TrustedProxies)
	}
	t.Setenv("NEXORA_TRUSTED_PROXIES", "127.0.0.1, 10.0.0.5, 172.16.0.0/12")
	cfg, err = Load("")
	if err != nil {
		t.Fatalf("Load with env: %v", err)
	}
	want := []string{"127.0.0.1/32", "10.0.0.5/32", "172.16.0.0/12"}
	if len(cfg.TrustedProxies) != len(want) {
		t.Fatalf("trusted proxies = %#v, want %#v", cfg.TrustedProxies, want)
	}
	for i := range want {
		if cfg.TrustedProxies[i] != want[i] {
			t.Fatalf("trusted proxies = %#v, want %#v", cfg.TrustedProxies, want)
		}
	}
	t.Setenv("NEXORA_TRUSTED_PROXIES", "")
	cfg, err = Load("")
	if err != nil {
		t.Fatalf("Load with empty env: %v", err)
	}
	if len(cfg.TrustedProxies) != 0 {
		t.Fatalf("empty env should disable trusted proxies: %#v", cfg.TrustedProxies)
	}
}

func TestLoadRejectsInvalidTrustedProxy(t *testing.T) {
	t.Setenv("NEXORA_TRUSTED_PROXIES", "not-an-ip")
	if _, err := Load(""); err == nil {
		t.Fatal("expected error for invalid trusted proxy")
	}
}
