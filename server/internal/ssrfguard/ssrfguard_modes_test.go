package ssrfguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestParseAndValidateFakeIPCIDRs_Matrix(t *testing.T) {
	validCases := []struct {
		name      string
		input     string
		wantCanon string
		wantCount int
	}{
		{
			name:      "defaults",
			input:     DefaultFakeIPCIDRs,
			wantCanon: "198.18.0.0/15, fc00::/18",
			wantCount: 2,
		},
		{
			name:      "multiline_and_dedup_and_mask",
			input:     "198.18.0.1/15\nfc00::1/18\n198.18.1.5/15",
			wantCanon: "198.18.0.0/15, fc00::/18",
			wantCount: 2,
		},
		{
			name:      "custom_clash_mihomo_ranges",
			input:     "198.18.0.0/16, f000::/18",
			wantCanon: "198.18.0.0/16, f000::/18",
			wantCount: 2,
		},
	}
	for _, tc := range validCases {
		t.Run("valid_"+tc.name, func(t *testing.T) {
			prefixes, canon, err := ParseAndValidateFakeIPCIDRs(tc.input)
			if err != nil {
				t.Fatalf("expected valid CIDRs %q, got error: %v", tc.input, err)
			}
			if len(prefixes) != tc.wantCount || canon != tc.wantCanon {
				t.Fatalf("got prefixes=%d canon=%q, want count=%d canon=%q", len(prefixes), canon, tc.wantCount, tc.wantCanon)
			}
		})
	}

	invalidCases := []struct {
		name  string
		input string
	}{
		{"empty", ""},
		{"whitespace_only", "   \n\t  "},
		{"empty_segment", "198.18.0.0/15,,fc00::/18"},
		{"trailing_comma", "198.18.0.0/15,"},
		{"not_a_cidr", "not-a-cidr"},
		{"bare_ip_without_mask", "198.18.0.1"},
		{"wildcard_ipv4", "0.0.0.0/0"},
		{"wildcard_ipv6", "::/0"},
		{"too_broad_ipv4_slash1", "128.0.0.0/1"},
		{"too_broad_ipv4_slash7", "198.0.0.0/7"},
		{"too_broad_ipv6_slash7", "fc00::/7"},
		{"unspecified_ipv4", "0.0.0.0/8"},
		{"loopback_ipv4", "127.0.0.0/8"},
		{"loopback_ipv4_single", "127.0.0.1/32"},
		{"loopback_ipv6", "::1/128"},
		{"link_local_imds_ipv4", "169.254.0.0/16"},
		{"imds_ipv4_subrange", "169.254.169.0/24"},
		{"alibaba_imds_exact", "100.100.100.200/32"},
		{"cgnat_overlapping_alibaba_imds", "100.64.0.0/10"},
		{"aws_ipv6_imds", "fd00:ec2::254/128"},
		{"ula_fd00_overlapping_aws_imds", "fd00::/8"},
		{"gcp_ipv6_imds", "fd20:ce::254/128"},
		{"link_local_ipv6", "fe80::/10"},
		{"nat64_transition", "64:ff9b::/96"},
		{"multicast_ipv4", "224.0.0.0/4"},
		{"multicast_ipv6", "ff00::/8"},
		{"ipv4_mapped_ipv6", "::ffff:198.18.0.0/111"},
		{"ipv4_mapped_prefix_exact", "::ffff:0:0/96"},
		{"ipv4_mapped_supernet_slash95", "::fffe:0:0/95"},
	}
	for _, tc := range invalidCases {
		t.Run("invalid_"+tc.name, func(t *testing.T) {
			if _, _, err := ParseAndValidateFakeIPCIDRs(tc.input); err == nil {
				t.Fatalf("expected invalid/dangerous CIDR %q to be rejected", tc.input)
			}
		})
	}

	// Exceeding max count (17 CIDRs)
	many := make([]string, 0, MaxFakeIPCIDRCount+1)
	for i := 0; i <= MaxFakeIPCIDRCount; i++ {
		many = append(many, fmt.Sprintf("198.18.%d.0/24", i))
	}
	if _, _, err := ParseAndValidateFakeIPCIDRs(strings.Join(many, ", ")); err == nil {
		t.Fatalf("expected >%d CIDRs to be rejected", MaxFakeIPCIDRCount)
	}
}

func TestOutboundPolicy_StrictModeFakeIPGuidanceAndIsolation(t *testing.T) {
	ctx := context.Background()
	strictPol := DefaultOutboundPolicy()

	for _, fakeIP := range []string{"198.18.0.10", "fc00::10"} {
		_, err := ResolveAndCheckHost(ctx, "example.com", Options{
			Policy: &strictPol,
			Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr(fakeIP)}, nil
			},
		})
		if !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("strict mode must block DNS-resolved Fake-IP %s, got %v", fakeIP, err)
		}
		adminMsg := AdminMessage(err)
		if !strings.Contains(adminMsg, "管理后台 → 系统 → 出站网络防护") || !strings.Contains(adminMsg, "兼容透明代理（Fake-IP）") {
			t.Fatalf("strict mode AdminMessage for %s missing guidance: %q", fakeIP, adminMsg)
		}
		userMsg := UserMessage(err)
		for _, leaked := range []string{"198.18", "fc00", "sing-box", "管理后台", "SSRF"} {
			if strings.Contains(userMsg, leaked) {
				t.Fatalf("strict mode UserMessage must not leak %q: %q", leaked, userMsg)
			}
		}
	}
}

func TestOutboundPolicy_TransparentProxyMode_FullMatrix(t *testing.T) {
	ctx := context.Background()
	tpPol, err := NewOutboundPolicy(ModeTransparentProxy, DefaultFakeIPCIDRs)
	if err != nil {
		t.Fatalf("NewOutboundPolicy: %v", err)
	}

	// 1. Legitimate public domain resolving to Fake-IPv4, Fake-IPv6, dual-stack Fake-IP, or public+Fake-IP -> ALLOWED.
	allowedDNS := [][]string{
		{"198.18.0.10"},
		{"198.19.255.254"},
		{"fc00::10"},
		{"fc00:3fff::1"},
		{"198.18.0.10", "fc00::10"},
		{"93.184.216.34", "198.18.0.10"},
	}
	for _, addrs := range allowedDNS {
		parsed := make([]netip.Addr, len(addrs))
		for i, a := range addrs {
			parsed[i] = netip.MustParseAddr(a)
		}
		ips, rErr := ResolveAndCheckHost(ctx, "api.example.com", Options{
			Policy: &tpPol,
			Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
				return parsed, nil
			},
		})
		if rErr != nil || len(ips) != len(parsed) {
			t.Fatalf("transparent_proxy must allow domain resolving to %v, got ips=%v err=%v", addrs, ips, rErr)
		}
	}

	// 2. Literal Fake-IP (including non-canonical IPv4) & reserved internal hostnames -> 100% BLOCKED.
	blockedStatic := []string{
		"http://198.18.0.10/",
		"https://198.18.0.10/",
		"https://[fc00::1]/",
		"http://3323068426/",     // decimal 198.18.0.10
		"http://0xc612000a/",     // hex 198.18.0.10
		"http://198.18.10/",      // short form
		"http://0306.022.0.012/", // octal
		"https://127.0.0.1/",
		"https://10.1.1.201/",
		"https://192.168.1.1/",
		"https://[::1]/",
		"https://localhost/",
		"https://sub.localhost/",
		"https://nas.local/",
		"https://db.internal/",
		"https://169.254.169.254/",
		"https://100.100.100.200/",
		"https://[fd00:ec2::254]/",
		"https://metadata.google.internal/",
		"https://example.com:22/",
		"https://example.com:6379/",
	}
	for _, rawURL := range blockedStatic {
		if _, vErr := ValidateURL(rawURL, Options{Policy: &tpPol, AllowInsecureHTTP: true}); !errors.Is(vErr, ErrSSRFBlocked) {
			t.Fatalf("transparent_proxy must block static URL %q, got %v", rawURL, vErr)
		}
	}

	// Even if a malicious/local DNS returns Fake-IP for localhost/*.local/*.internal, it MUST be blocked before DNS.
	for _, reservedHost := range []string{"localhost", "a.localhost", "nas.local", "service.internal", "198.18.0.10", "fc00::1"} {
		if _, rErr := ResolveAndCheckHost(ctx, reservedHost, Options{
			Policy: &tpPol,
			Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("198.18.0.10")}, nil
			},
		}); !errors.Is(rErr, ErrSSRFBlocked) {
			t.Fatalf("transparent_proxy must block reserved/literal host %q, got %v", reservedHost, rErr)
		}
	}

	// 3. Mixed DNS results (Fake-IP + real private/loopback/metadata/non-FakeIP-ULA) -> 100% BLOCKED.
	mixedDNS := [][]string{
		{"198.18.0.10", "10.0.0.1"},
		{"198.18.0.10", "127.0.0.1"},
		{"198.18.0.10", "192.168.1.1"},
		{"198.18.0.10", "169.254.169.254"},
		{"198.18.0.10", "100.100.100.200"},
		{"198.18.0.10", "fd00:ec2::254"},
		{"198.18.0.10", "fd12:3456::1"}, // outside fc00::/18
		{"fc00::10", "::1"},
	}
	for _, addrs := range mixedDNS {
		parsed := make([]netip.Addr, len(addrs))
		for i, a := range addrs {
			parsed[i] = netip.MustParseAddr(a)
		}
		if _, rErr := ResolveAndCheckHost(ctx, "mixed.example.com", Options{
			Policy: &tpPol,
			Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
				return parsed, nil
			},
		}); !errors.Is(rErr, ErrSSRFBlocked) {
			t.Fatalf("transparent_proxy must block mixed DNS %v, got %v", addrs, rErr)
		}
	}

	// 4. Custom Fake-IP CIDR overrides default prefixes cleanly.
	customPol, err := NewOutboundPolicy(ModeTransparentProxy, "198.18.0.0/16, f000::/18")
	if err != nil {
		t.Fatalf("custom policy: %v", err)
	}
	if _, err := ResolveAndCheckHost(ctx, "custom.example.com", Options{
		Policy: &customPol,
		Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("f000::42")}, nil
		},
	}); err != nil {
		t.Fatalf("custom CIDR should allow f000::42, got %v", err)
	}
	if _, err := ResolveAndCheckHost(ctx, "custom.example.com", Options{
		Policy: &customPol,
		Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("fc00::42")}, nil
		},
	}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("custom CIDR should reject fc00::42 outside configured range, got %v", err)
	}
}

func TestOutboundPolicy_BasicMode_AllowsPrivateButEnforcesPermanentBaseline(t *testing.T) {
	ctx := context.Background()
	basicPol, err := NewOutboundPolicy(ModeBasic, DefaultFakeIPCIDRs)
	if err != nil {
		t.Fatalf("basic policy: %v", err)
	}

	// Allowed in basic mode: Fake-IP (literal & DNS), private/loopback, HTTP/HTTPS on 80/443/>=1024 non-sensitive ports.
	allowedURLs := []string{
		"http://198.18.0.10/",
		"https://198.18.0.10/",
		"https://[fc00::10]/",
		"http://127.0.0.1:8080/api",
		"http://10.1.1.201:80/mcp",
		"https://192.168.1.50:443/mcp",
		"http://[::1]:8080/",
		"http://localhost:3000/v1",
		"http://nas.local:8080/",
		"http://example.com/",
	}
	for _, rawURL := range allowedURLs {
		u, vErr := ValidateURL(rawURL, Options{Policy: &basicPol})
		if vErr != nil {
			t.Fatalf("basic mode must allow %q, got %v", rawURL, vErr)
		}
		if _, parseErr := netip.ParseAddr(u.Hostname()); parseErr == nil {
			if _, rErr := ResolveAndCheckHostForScheme(ctx, u.Hostname(), u.Scheme, Options{Policy: &basicPol}); rErr != nil {
				t.Fatalf("basic mode ResolveAndCheckHostForScheme must allow %q, got %v", rawURL, rErr)
			}
		}
	}

	// Permanently blocked in basic mode: cloud metadata, link-local, multicast, 0.0.0.0/8, IPv6 transition,
	// non-HTTP(S) schemes, userinfo, non-canonical IPv4, all 22 sensitive ports, and <1024 non-80/443 ports.
	permanentlyBlockedURLs := []string{
		"http://169.254.169.254/latest/meta-data/",
		"https://169.254.169.254/latest/meta-data/",
		"http://169.254.0.1/",
		"http://100.100.100.200/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://[fd20:ce::254]/computeMetadata/v1/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://sub.metadata.google.internal/",
		"http://metadata.goog/",
		"http://metadata.aws.internal/",
		"http://instance-data/",
		"http://[fe80::1]/",
		"http://0.0.0.0:8080/",
		"http://0.1.2.3:8080/",
		"http://[::]:8080/",
		"http://[64:ff9b::127.0.0.1]/",
		"http://[64:ff9b:1::1]/",
		"http://[2002:7f00:0001::1]/",
		"http://[2001::1]/",
		"http://[100::1]/",
		"http://[::127.0.0.1]/",
		"http://[::ffff:169.254.169.254]/",
		"http://[::ffff:100.100.100.200]/",
		"http://224.0.0.1:8080/",
		"http://[ff02::1]:8080/",
		"http://255.255.255.255:8080/",
		"file:///etc/passwd",
		"gopher://127.0.0.1:6379/_INFO",
		"ftp://127.0.0.1/file",
		"dict://127.0.0.1:6379/INFO",
		"http://user:pass@127.0.0.1:8080/",
		"http://2130706433/",
		"http://0x7f000001/",
		"http://127.0.0.1:81/",
		"http://127.0.0.1:444/",
		"http://127.0.0.1:1023/",
	}
	for port := range sensitiveBlockedPorts {
		permanentlyBlockedURLs = append(permanentlyBlockedURLs, fmt.Sprintf("http://127.0.0.1:%d/", port))
	}
	for _, rawURL := range permanentlyBlockedURLs {
		if _, vErr := ValidateURL(rawURL, Options{Policy: &basicPol}); !errors.Is(vErr, ErrSSRFBlocked) {
			t.Fatalf("basic mode MUST permanently block %q, got %v", rawURL, vErr)
		}
	}

	// DNS resolving to cloud metadata or link-local MUST also be blocked in basic mode!
	for _, badIP := range []string{"169.254.169.254", "100.100.100.200", "fd00:ec2::254", "fe80::1", "0.0.0.0", "64:ff9b::1"} {
		if _, rErr := ResolveAndCheckHostForScheme(ctx, "evil.example.com", "http", Options{
			Policy: &basicPol,
			Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr(badIP)}, nil
			},
		}); !errors.Is(rErr, ErrSSRFBlocked) {
			t.Fatalf("basic mode MUST permanently block DNS -> %s, got %v", badIP, rErr)
		}
	}
}

func TestRedirectSafeHTTPClient_TransparentProxyBlocksPrivateAndLiteralFakeIPRedirects(t *testing.T) {
	// Verify CheckRedirect blocks every disallowed redirect target in transparent_proxy mode,
	// while allowing redirects to another public domain resolving to Fake-IP.
	tpPol, err := NewOutboundPolicy(ModeTransparentProxy, DefaultFakeIPCIDRs)
	if err != nil {
		t.Fatalf("policy: %v", err)
	}
	client := NewRedirectSafeHTTPClient(RedirectSafeOptions{
		Options: Options{
			AllowInsecureHTTP: true,
			Policy:            &tpPol,
			Resolver: func(_ context.Context, _ string, host string) ([]netip.Addr, error) {
				switch host {
				case "hop2.example.com":
					return []netip.Addr{netip.MustParseAddr("198.18.0.22")}, nil
				case "rebind.example.com":
					return []netip.Addr{netip.MustParseAddr("10.1.1.201")}, nil
				case "mixed.example.com":
					return []netip.Addr{netip.MustParseAddr("198.18.0.22"), netip.MustParseAddr("127.0.0.1")}, nil
				default:
					return []netip.Addr{netip.MustParseAddr("198.18.0.10")}, nil
				}
			},
		},
	})

	originReq := httptest.NewRequest(http.MethodGet, "https://origin.example.com/start", nil)
	originReq.Header.Set("Authorization", "Bearer secret")

	blockedTargets := []string{
		"http://127.0.0.1/secret",
		"http://10.1.1.201/internal",
		"http://198.18.0.99/literal-fakeip",
		"https://[fc00::99]/literal-fakeip6",
		"http://localhost/admin",
		"http://nas.local/api",
		"http://169.254.169.254/latest/meta-data/",
		"http://rebind.example.com/private",
		"http://mixed.example.com/mixed",
	}
	for _, target := range blockedTargets {
		nextReq := httptest.NewRequest(http.MethodGet, target, nil)
		if err := client.CheckRedirect(nextReq, []*http.Request{originReq}); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("expected redirect to %q blocked in transparent_proxy, got %v", target, err)
		}
	}

	// Redirect to another public domain resolving to Fake-IP MUST succeed and strip Authorization cross-origin.
	okReq := httptest.NewRequest(http.MethodGet, "https://hop2.example.com/page", nil)
	okReq.Header.Set("Authorization", "Bearer secret")
	if err := client.CheckRedirect(okReq, []*http.Request{originReq}); err != nil {
		t.Fatalf("expected redirect to Fake-IP resolved public domain allowed, got %v", err)
	}
	if okReq.Header.Get("Authorization") != "" {
		t.Fatalf("expected Authorization header stripped on cross-origin redirect")
	}
}

func TestGlobalPolicy_HotSwitchConcurrencyRace(t *testing.T) {
	t.Cleanup(func() { SetGlobalPolicy(DefaultOutboundPolicy()) })
	SetGlobalPolicy(DefaultOutboundPolicy())

	strictPol := DefaultOutboundPolicy()
	tpPol, _ := NewOutboundPolicy(ModeTransparentProxy, DefaultFakeIPCIDRs)
	basicPol, _ := NewOutboundPolicy(ModeBasic, DefaultFakeIPCIDRs)
	policies := []OutboundPolicy{strictPol, tpPol, basicPol}

	cachedClient := NewSafeHTTPClient(Options{
		Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("198.18.0.10")}, nil
		},
	})
	if cachedClient == nil {
		t.Fatal("nil client")
	}

	var wg sync.WaitGroup
	// Concurrent writers flipping global policy atomically.
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				SetGlobalPolicy(policies[(id+i)%len(policies)])
			}
		}(w)
	}
	// Concurrent readers verifying ValidateURL, ResolveAndCheckHost, and always-blocked invariants.
	for r := 0; r < 8; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			for i := 0; i < 200; i++ {
				_ = GetGlobalPolicy()
				_, _ = ValidateURL("https://example.com/mcp", Options{})
				_, _ = ResolveAndCheckHost(ctx, "example.com", Options{
					Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
						return []netip.Addr{netip.MustParseAddr("198.18.0.10")}, nil
					},
				})
				// Permanent baseline MUST NEVER be bypassed even mid-switch!
				if _, err := ValidateURL("http://169.254.169.254/latest/meta-data/", Options{}); !errors.Is(err, ErrSSRFBlocked) {
					t.Errorf("cloud metadata bypassed during concurrent policy switch: %v", err)
				}
			}
		}()
	}
	wg.Wait()
}

func TestSafeHTTPClient_KeepAlivePoolRotatedOnGlobalPolicyTighten(t *testing.T) {
	t.Cleanup(func() { SetGlobalPolicy(DefaultOutboundPolicy()) })

	var newConns atomic.Int32
	var reqCount atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	parsed, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}
	targetURL := "http://keepalive.example.com:" + parsed.Port() + "/ping"

	client := NewSafeHTTPClient(Options{
		AllowInsecureHTTP: true,
		DisableProxy:      true,
		Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		},
	})

	basicPol, err := NewOutboundPolicy(ModeBasic, DefaultFakeIPCIDRs)
	if err != nil {
		t.Fatalf("basic policy: %v", err)
	}
	SetGlobalPolicy(basicPol)

	// 1. Establish and reuse a Keep-Alive connection in basic mode.
	for i := 0; i < 2; i++ {
		resp, doErr := client.Get(targetURL)
		if doErr != nil {
			t.Fatalf("basic mode request #%d failed: %v", i+1, doErr)
		}
		_, _ = ReadLimitedBody(resp.Body, 1024)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("basic mode request #%d status=%d", i+1, resp.StatusCode)
		}
	}
	if reqCount.Load() != 2 || newConns.Load() != 1 {
		t.Fatalf("expected 2 requests reusing 1 keep-alive connection, got reqs=%d conns=%d", reqCount.Load(), newConns.Load())
	}

	// 2. Hot-tighten global policy to strict -> next request on SAME client MUST NOT reuse idle connection!
	SetGlobalPolicy(DefaultOutboundPolicy())
	if resp, doErr := client.Get(targetURL); !errors.Is(doErr, ErrSSRFBlocked) {
		if resp != nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("expected strict hot-tighten to immediately block pooled keep-alive client, got resp=%v err=%v", resp, doErr)
	}
	if reqCount.Load() != 2 {
		t.Fatalf("strict mode leaked request to server via keep-alive pool: reqCount=%d", reqCount.Load())
	}

	// 3. Re-open basic -> succeeds; then tighten to transparent_proxy -> loopback 127.0.0.1 immediately blocked!
	SetGlobalPolicy(basicPol)
	resp, doErr := client.Get(targetURL)
	if doErr != nil {
		t.Fatalf("basic mode reopen failed: %v", doErr)
	}
	_, _ = ReadLimitedBody(resp.Body, 1024)
	_ = resp.Body.Close()
	if reqCount.Load() != 3 {
		t.Fatalf("expected reqCount=3 after basic reopen, got %d", reqCount.Load())
	}

	tpPol, err := NewOutboundPolicy(ModeTransparentProxy, DefaultFakeIPCIDRs)
	if err != nil {
		t.Fatalf("tp policy: %v", err)
	}
	SetGlobalPolicy(tpPol)
	if resp2, doErr2 := client.Get(targetURL); !errors.Is(doErr2, ErrSSRFBlocked) {
		if resp2 != nil {
			_ = resp2.Body.Close()
		}
		t.Fatalf("expected transparent_proxy hot-tighten to block loopback on pooled client, got resp=%v err=%v", resp2, doErr2)
	}
	if reqCount.Load() != 3 {
		t.Fatalf("transparent_proxy leaked loopback request via keep-alive pool: reqCount=%d", reqCount.Load())
	}
}

func TestCheckResolvedIP_FakeIPStillEnforcesAllowInsecureHTTPFalse(t *testing.T) {
	ctx := context.Background()
	tpPol, err := NewOutboundPolicy(ModeTransparentProxy, DefaultFakeIPCIDRs)
	if err != nil {
		t.Fatalf("tp policy: %v", err)
	}
	strictPol := DefaultOutboundPolicy()

	for _, fakeIP := range []string{"198.18.0.10", "fc00::10"} {
		resolver := func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(fakeIP)}, nil
		}
		// AllowInsecureHTTP=false + http:// + Fake-IP MUST be blocked in transparent_proxy!
		if _, rErr := ResolveAndCheckHostForScheme(ctx, "api.example.com", "http", Options{
			AllowPrivate:      false,
			AllowInsecureHTTP: false,
			Policy:            &tpPol,
			Resolver:          resolver,
		}); !errors.Is(rErr, ErrSSRFBlocked) {
			t.Fatalf("expected http:// + AllowInsecureHTTP=false + Fake-IP (%s) blocked in transparent_proxy, got %v", fakeIP, rErr)
		}
		// Same Fake-IP over https:// MUST succeed!
		if _, rErr := ResolveAndCheckHostForScheme(ctx, "api.example.com", "https", Options{
			AllowPrivate:      false,
			AllowInsecureHTTP: false,
			Policy:            &tpPol,
			Resolver:          resolver,
		}); rErr != nil {
			t.Fatalf("expected https:// + Fake-IP (%s) allowed in transparent_proxy, got %v", fakeIP, rErr)
		}
		// Same Fake-IP over http:// with AllowInsecureHTTP=true MUST succeed!
		if _, rErr := ResolveAndCheckHostForScheme(ctx, "api.example.com", "http", Options{
			AllowPrivate:      false,
			AllowInsecureHTTP: true,
			Policy:            &tpPol,
			Resolver:          resolver,
		}); rErr != nil {
			t.Fatalf("expected http:// + AllowInsecureHTTP=true + Fake-IP (%s) allowed in transparent_proxy, got %v", fakeIP, rErr)
		}
	}

	// Legacy AllowFakeIPBenchmarkNet=true MUST also still enforce AllowInsecureHTTP=false!
	if _, rErr := ResolveAndCheckHostForScheme(ctx, "api.example.com", "http", Options{
		AllowPrivate:            false,
		AllowInsecureHTTP:       false,
		AllowFakeIPBenchmarkNet: true,
		Policy:                  &strictPol,
		Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("198.18.0.10")}, nil
		},
	}); !errors.Is(rErr, ErrSSRFBlocked) {
		t.Fatalf("expected http:// + AllowInsecureHTTP=false + AllowFakeIPBenchmarkNet blocked, got %v", rErr)
	}
}
