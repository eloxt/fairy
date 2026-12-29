package webtools

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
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

func TestV261_ToolProvider_SanitizesSSRFBlockedErrorsForLLM(t *testing.T) {
	t.Cleanup(func() { ssrfguard.SetGlobalPolicy(ssrfguard.DefaultOutboundPolicy()) })
	ssrfguard.SetGlobalPolicy(ssrfguard.DefaultOutboundPolicy())

	fakeIPResolver := func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("198.18.0.10")}, nil
	}

	st := store.NewMemoryStore()
	svc := NewService(
		st,
		"test-secret-key-32-bytes-ok-12345",
		WithFetchHTTPClient(ssrfguard.NewRedirectSafeHTTPClient(ssrfguard.RedirectSafeOptions{
			Options: ssrfguard.Options{
				AllowPrivate:      false,
				AllowInsecureHTTP: true,
				DisableProxy:      true,
				Resolver:          fakeIPResolver,
			},
		})),
		WithSearchHTTPClient(ssrfguard.NewSafeHTTPClient(ssrfguard.Options{
			AllowPrivate:      false,
			AllowInsecureHTTP: true,
			DisableProxy:      true,
			Resolver:          fakeIPResolver,
		})),
	)

	// Enable Exa pointing at a public domain that resolves to Fake-IP in strict mode.
	if _, err := svc.UpdateConfig(context.Background(), protocol.UpdateWebSearchConfigRequest{
		Enabled:  true,
		Provider: protocol.WebSearchProviderExa,
		BaseURL:  "https://search.example.com",
		APIKey:   "exa-fakeip-test-key-1234",
	}); err != nil {
		t.Fatalf("UpdateConfig exa: %v", err)
	}

	prov := svc.NewToolProvider()
	forbiddenTerms := []string{
		"SSRF", "ssrf", "fake-ip", "Fake-IP", "strict mode",
		"未勾选", "允许访问本地或内网地址", "198.18", "169.254",
		"sing-box", "Clash", "Mihomo", "管理后台", "private ip blocked",
	}

	assertSanitized := func(t *testing.T, label string, res agent.ToolExecutionResult, err error) {
		t.Helper()
		if !errors.Is(err, ssrfguard.ErrSSRFBlocked) {
			t.Fatalf("%s: expected ErrSSRFBlocked, got %v", label, err)
		}
		if !res.IsError || strings.TrimSpace(res.Content) == "" {
			t.Fatalf("%s: expected non-empty error tool content, got %+v", label, res)
		}
		if res.Content != ssrfguard.MsgBlockedSecurity {
			t.Fatalf("%s: expected neutral blocked message %q, got %q", label, ssrfguard.MsgBlockedSecurity, res.Content)
		}
		for _, bad := range forbiddenTerms {
			if strings.Contains(res.Content, bad) {
				t.Fatalf("%s: LLM tool output leaked forbidden term %q in %q", label, bad, res.Content)
			}
		}
	}

	// 1. web_fetch hitting literal loopback, cloud metadata, and Fake-IP DNS in strict mode.
	for _, target := range []string{
		"http://127.0.0.1:8080/internal",
		"http://169.254.169.254/latest/meta-data/",
		"https://docs.example.com/page",
	} {
		argsJSON, _ := json.Marshal(map[string]any{"url": target})
		res, err := prov.Execute(context.Background(), agent.ExecutionContext{}, llm.ToolCall{
			ID:        "call-fetch",
			Name:      "web_fetch",
			Arguments: argsJSON,
		})
		assertSanitized(t, "web_fetch("+target+")", res, err)
	}

	// 2. web_search hitting Fake-IP DNS in strict mode.
	searchArgs, _ := json.Marshal(map[string]any{"query": "fairy ssrf test"})
	sRes, sErr := prov.Execute(context.Background(), agent.ExecutionContext{}, llm.ToolCall{
		ID:        "call-search",
		Name:      "web_search",
		Arguments: searchArgs,
	})
	assertSanitized(t, "web_search(fakeip)", sRes, sErr)
}
