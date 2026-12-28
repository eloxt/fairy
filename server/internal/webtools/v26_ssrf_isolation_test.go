package webtools

import (
	"context"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/store"
)

// TestV26_WebFetch_PhysicallyIsolatedFromMCPAllowPrivateIP verifies that web_fetch always runs
// with AllowPrivate=false and blocks loopback, RFC1918, and cloud metadata IPs unconditionally.
func TestV26_WebFetch_PhysicallyIsolatedFromMCPAllowPrivateIP(t *testing.T) {
	st := store.NewMemoryStore()
	svc := NewService(st, "test-secret-key-32-bytes-ok-12345")

	blocked := []string{
		"http://127.0.0.1:8080/internal",
		"http://10.0.0.1/admin",
		"http://192.168.1.1/status",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://[::1]:8080/",
	}
	for _, target := range blocked {
		_, err := svc.Fetch(context.Background(), target, "", store.Model{})
		if err == nil {
			t.Fatalf("web_fetch MUST block %q unconditionally, but succeeded", target)
		}
		if strings.Contains(strings.ToLower(err.Error()), "connection refused") {
			t.Fatalf("web_fetch attempted to dial blocked target %q instead of SSRF-blocking: %v", target, err)
		}
	}
}
