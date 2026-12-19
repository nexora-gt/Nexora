package federation

import (
	"net"
	"testing"
)

func TestValidateRemoteURLProductionPolicy(t *testing.T) {
	cases := []struct {
		url       string
		allow     bool
		wantError bool
	}{
		{"https://forge.example/users/alice", false, false},
		{"http://forge.example/users/alice", false, true},
		{"https://127.0.0.1/users/alice", false, true},
		{"https://10.0.0.5/users/alice", false, true},
		{"https://169.254.169.254/latest/meta-data", false, true},
		{"https://[::1]/users/alice", false, true},
		{"https://localhost/users/alice", false, true},
		{"http://127.0.0.1:8080/users/alice", true, false},
		{"ftp://forge.example/file", true, true},
	}
	for _, tc := range cases {
		err := validateRemoteURL(tc.url, tc.allow)
		if (err != nil) != tc.wantError {
			t.Errorf("validateRemoteURL(%q, %v) error = %v, wantError = %v", tc.url, tc.allow, err, tc.wantError)
		}
	}
}

func TestDisallowedIPRanges(t *testing.T) {
	disallowed := []string{
		"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.10",
		"169.254.169.254", "100.64.0.1", "0.0.0.0", "::1", "fc00::1", "fe80::1",
	}
	for _, raw := range disallowed {
		if ip := net.ParseIP(raw); ip == nil || !disallowedIP(ip) {
			t.Errorf("expected %s to be disallowed", raw)
		}
	}
	allowed := []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"}
	for _, raw := range allowed {
		if ip := net.ParseIP(raw); ip == nil || disallowedIP(ip) {
			t.Errorf("expected %s to be allowed", raw)
		}
	}
}
