package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResolveClientIP(t *testing.T) {
	trusted := parseTrustedProxies([]string{"127.0.0.1/32", "::1/128", "172.16.0.0/12"})

	tests := []struct {
		name       string
		remoteAddr string
		headers    map[string]string
		want       string
	}{
		{
			name:       "untrusted peer ignores forwarding headers",
			remoteAddr: "203.0.113.10:1234",
			headers:    map[string]string{"CF-Connecting-IP": "198.51.100.7", "X-Forwarded-For": "198.51.100.8"},
			want:       "203.0.113.10",
		},
		{
			name:       "loopback cloudflared trusts CF-Connecting-IP",
			remoteAddr: "127.0.0.1:54321",
			headers:    map[string]string{"CF-Connecting-IP": "203.0.113.9", "X-Forwarded-For": "198.51.100.1"},
			want:       "203.0.113.9",
		},
		{
			name:       "ipv6 cloudflared peer",
			remoteAddr: "[::1]:54321",
			headers:    map[string]string{"CF-Connecting-IP": "2001:db8::10"},
			want:       "2001:db8::10",
		},
		{
			name:       "invalid CF header falls back to XFF",
			remoteAddr: "127.0.0.1:54321",
			headers:    map[string]string{"CF-Connecting-IP": "not-an-ip", "X-Forwarded-For": "203.0.113.11, 127.0.0.1"},
			want:       "203.0.113.11",
		},
		{
			name:       "trusted docker bridge range",
			remoteAddr: "172.18.0.2:44444",
			headers:    map[string]string{"CF-Connecting-IP": "198.51.100.20"},
			want:       "198.51.100.20",
		},
		{
			name:       "XFF skips trusted proxy hops from the right",
			remoteAddr: "127.0.0.1:54321",
			headers:    map[string]string{"X-Forwarded-For": "198.51.100.30, 172.18.0.2"},
			want:       "198.51.100.30",
		},
		{
			name:       "Forwarded header fallback",
			remoteAddr: "127.0.0.1:54321",
			headers:    map[string]string{"Forwarded": "for=198.51.100.40;proto=https"},
			want:       "198.51.100.40",
		},
		{
			name:       "X-Real-IP fallback",
			remoteAddr: "127.0.0.1:54321",
			headers:    map[string]string{"X-Real-IP": "198.51.100.50"},
			want:       "198.51.100.50",
		},
		{
			name:       "no headers uses remote address",
			remoteAddr: "127.0.0.1:54321",
			want:       "127.0.0.1",
		},
		{
			name:       "relay internal peer is not trusted",
			remoteAddr: "relay.internal:0",
			headers:    map[string]string{"CF-Connecting-IP": "198.51.100.60"},
			want:       "relay.internal",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://forge.example/api/v1/instance", nil)
			req.RemoteAddr = tc.remoteAddr
			for key, value := range tc.headers {
				req.Header.Set(key, value)
			}
			if got := resolveClientIP(req, trusted); got != tc.want {
				t.Fatalf("resolveClientIP = %q, want %q", got, tc.want)
			}
			req = withClientIP(req, resolveClientIP(req, trusted))
			if got := clientIP(req); got != tc.want {
				t.Fatalf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
}
