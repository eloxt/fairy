package ssrfguard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestIsBlockedIP_FullMatrix(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"127.255.255.254",
		"10.0.0.1",
		"10.1.1.42",
		"172.16.0.1",
		"172.31.255.254",
		"192.168.0.1",
		"192.168.1.100",
		"169.254.169.254",
		"169.254.0.1",
		"100.64.0.1",
		"100.127.255.254",
		"0.0.0.0",
		"224.0.0.1",
		"255.255.255.255",
		"198.18.0.1",
		"::1",
		"::",
		"fc00::1",
		"fd12:3456::1",
		"fe80::1",
		"fd00:ec2::254",
		"ff02::1",
		"::ffff:127.0.0.1",
		"::ffff:10.1.1.5",
		"::ffff:169.254.169.254",
		"::127.0.0.1",
		"64:ff9b::127.0.0.1",
		"64:ff9b:1::1",
		"2001::1",
		"2002:7f00:0001::1",
		"fe80::1%en0",
		"2606:4700:4700::1111%en0",
	}
	for _, raw := range blocked {
		ip := netip.MustParseAddr(raw)
		if !IsBlockedIP(ip) {
			t.Errorf("expected IP %s to be blocked", raw)
		}
	}

	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"2606:4700:4700::1111",
		"::ffff:8.8.8.8",
	}
	for _, raw := range allowed {
		ip := netip.MustParseAddr(raw)
		if IsBlockedIP(ip) {
			t.Errorf("expected public IP %s to be allowed", raw)
		}
	}
}

func TestValidateURL_SchemeUserinfoHostPorts(t *testing.T) {
	badURLs := []string{
		"",
		"http://example.com/mcp",
		"ftp://example.com/mcp",
		"https://user:pass@example.com/mcp",
		"https://localhost/mcp",
		"https://sub.localhost/mcp",
		"https://mybox.local/mcp",
		"https://metadata.google.internal/computeMetadata/v1/",
		"https://127.0.0.1/mcp",
		"https://10.1.1.5/mcp",
		"https://172.16.0.9/mcp",
		"https://192.168.1.2/mcp",
		"https://169.254.169.254/latest/meta-data/",
		"https://[::1]/mcp",
		"https://[fc00::1]/mcp",
		"https://example.com:22/mcp",
		"https://example.com:5432/mcp",
		"https://example.com:6379/mcp",
		"https://example.com:80/mcp",
	}
	for _, raw := range badURLs {
		if _, err := ValidateURL(raw, Options{}); err == nil {
			t.Errorf("expected ValidateURL(%q) to be rejected", raw)
		}
	}

	goodURLs := []string{
		"https://mcp.example.com/v1",
		"https://mcp.example.com:8443/sse",
		"https://8.8.8.8/mcp",
	}
	for _, raw := range goodURLs {
		if _, err := ValidateURL(raw, Options{}); err != nil {
			t.Errorf("expected ValidateURL(%q) to pass, got %v", raw, err)
		}
	}

	// Admin shared MCP with AllowPrivate=true can access internal hostnames/IPs.
	if _, err := ValidateURL("https://10.1.1.10:8443/mcp", Options{AllowPrivate: true}); err != nil {
		t.Errorf("expected AllowPrivate=true to permit internal HTTPS URL: %v", err)
	}
}

func TestSafeHTTPClient_BlocksDNSRebindingAtDialTime(t *testing.T) {
	// Case 1: Single-resolution DNS Pinning — DialContext resolves ONCE and never performs a second lookup
	// that could rebind to another IP.
	var pinCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	srvURL, _ := url.Parse(srv.URL)

	pinResolver := func(_ context.Context, _, host string) ([]netip.Addr, error) {
		n := pinCalls.Add(1)
		if n == 1 {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		// If a second resolution ever happened, this would fail or rebind.
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	}
	pinClient := NewSafeHTTPClient(Options{
		AllowPrivate:        true,
		AllowHTTPForPrivate: true,
		DisableProxy:        true,
		Resolver:            pinResolver,
	})
	reqPin, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://rebind-once.internal:"+srvURL.Port()+"/mcp", nil)
	respPin, err := pinClient.Do(reqPin)
	if err != nil {
		t.Fatalf("expected single-resolution pinned dial to succeed, got err=%v", err)
	}
	respPin.Body.Close()
	if pinCalls.Load() != 1 {
		t.Fatalf("expected single-resolution DNS pinning (calls == 1), got calls=%d", pinCalls.Load())
	}

	// Case 2: Public-only client resolving to loopback at dial time is blocked with ErrSSRFBlocked.
	var blockCalls atomic.Int32
	rebindResolver := func(_ context.Context, _, host string) ([]netip.Addr, error) {
		blockCalls.Add(1)
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	client := NewSafeHTTPClient(Options{
		Resolver:  rebindResolver,
		ProxyFunc: func(*http.Request) (*url.URL, error) { return nil, nil },
	})
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://rebind.example.com/mcp", nil)
	_, err = client.Do(req)
	if err == nil || !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked on private dial target, got err=%v", err)
	}
	if blockCalls.Load() != 1 {
		t.Fatalf("expected single lookup in DialContext, calls=%d", blockCalls.Load())
	}
}

func TestSafeHTTPClient_BlocksPrivateTargetsEvenWithProxyConfigured(t *testing.T) {
	var proxyHit atomic.Int32
	fakeProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer fakeProxy.Close()
	proxyURL, _ := url.Parse(fakeProxy.URL)

	// Hostname resolves to Homelab private IP 10.1.1.25.
	homelabResolver := func(_ context.Context, _, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.1.1.25")}, nil
	}

	client := NewSafeHTTPClient(Options{
		AllowPrivate: false,
		Resolver:     homelabResolver,
		ProxyFunc:    func(*http.Request) (*url.URL, error) { return proxyURL, nil },
	})
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://intranet.example.com/secret", nil)
	_, err := client.Do(req)
	if err == nil || !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked for private host even when proxy is configured, got %v", err)
	}
	if proxyHit.Load() != 0 {
		t.Fatalf("proxy must NEVER be contacted for blocked private target, hits=%d", proxyHit.Load())
	}
}

func TestSafeHTTPClient_BlocksRedirectsToPreventAuthHeaderLeakage(t *testing.T) {
	var leakedAuth atomic.Value
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakedAuth.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
	}))
	defer redirectSrv.Close()

	client := NewSafeHTTPClient(Options{
		AllowPrivate:      true,
		AllowInsecureHTTP: true,
		ProxyFunc:         func(*http.Request) (*url.URL, error) { return nil, nil },
	})
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, redirectSrv.URL+"/mcp", nil)
	req.Header.Set("Authorization", "Bearer super-secret-token")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do returned unexpected error: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 returned unfollowed, got %d", resp.StatusCode)
	}
	if leakedAuth.Load() != nil {
		t.Fatalf("redirect target must never be contacted or receive Authorization header")
	}
}

func TestReadLimitedBody_EnforcesLimit(t *testing.T) {
	data, err := ReadLimitedBody(strings.NewReader("hello"), 10)
	if err != nil || string(data) != "hello" {
		t.Fatalf("unexpected read: %q err=%v", string(data), err)
	}
	if _, err := ReadLimitedBody(strings.NewReader("01234567890"), 10); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("expected ErrResponseTooLarge, got %v", err)
	}
}

func TestP0_3_DisableProxyIgnoresEnvAndZonedIPv4MappedIPv6Blocked(t *testing.T) {
	// 1. DisableProxy: true must ignore HTTP_PROXY/HTTPS_PROXY and never hit proxy.
	var proxyHit atomic.Int32
	fakeProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer fakeProxy.Close()

	t.Setenv("HTTP_PROXY", fakeProxy.URL)
	t.Setenv("HTTPS_PROXY", fakeProxy.URL)
	t.Setenv("NO_PROXY", "")

	client := NewSafeHTTPClient(Options{
		AllowPrivate: false,
		DisableProxy: true,
		Resolver: func(_ context.Context, _, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		},
	})
	if tr, ok := client.Transport.(*http.Transport); ok && tr.Proxy != nil {
		t.Fatalf("expected http.Transport.Proxy == nil when DisableProxy=true")
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://user-mcp.example.com/mcp", nil)
	_, err := client.Do(req)
	if err == nil || !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked with DisableProxy=true, got %v", err)
	}
	if proxyHit.Load() != 0 {
		t.Fatalf("proxy must never be contacted when DisableProxy=true, hits=%d", proxyHit.Load())
	}

	// 2. Zoned IPv4-mapped IPv6 addresses (both private and public) must be rejected before Unmap().
	for _, zoned := range []string{"::ffff:127.0.0.1%eth0", "::ffff:8.8.8.8%eth0", "fe80::1%lo0"} {
		if _, err := ResolveAndCheckHost(context.Background(), zoned, Options{}); err == nil || !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("expected ResolveAndCheckHost(%q) to block zoned IP, got %v", zoned, err)
		}
	}
	// Also test resolver returning a zoned IPv4-mapped IPv6 address for a hostname.
	zonedResolver := func(_ context.Context, _, _ string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("::ffff:8.8.8.8%eth0")}, nil
	}
	if _, err := ResolveAndCheckHost(context.Background(), "sneaky.example.com", Options{Resolver: zonedResolver}); err == nil || !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected resolved zoned IPv4-mapped IPv6 to be blocked, got %v", err)
	}
}

func TestP2_1_RejectNonCanonicalIPv4Hostnames(t *testing.T) {
	nonCanonical := []string{
		"https://2130706433/mcp",
		"https://0x7f000001/mcp",
		"https://0x7f.0.0.1/mcp",
		"https://127.1/mcp",
		"https://127.0.1/mcp",
		"https://0177.0.0.1/mcp",
		"https://017700000001/mcp",
		"https://10.1/mcp",
	}
	for _, raw := range nonCanonical {
		if _, err := ValidateURL(raw, Options{}); err == nil || !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("expected ValidateURL(%q) to reject non-canonical IPv4 with ErrSSRFBlocked, got %v", raw, err)
		}
	}
}

func TestV24A_OPS3_FakeIPBenchmarkNetAndRedirectSafeHTTPClient(t *testing.T) {
	ctx := context.Background()

	// 1. Default (AllowFakeIPBenchmarkNet=false): DNS-resolved 198.18.0.10 is blocked.
	fakeIPResolver := func(_ context.Context, _, _ string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("198.18.0.10")}, nil
	}
	if _, err := ResolveAndCheckHost(ctx, "docs.example.com", Options{Resolver: fakeIPResolver}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected 198.18.0.10 blocked by default, got %v", err)
	}

	// 2. AllowFakeIPBenchmarkNet=true: DNS-resolved 198.18.0.10 is allowed,
	//    but literal 198.18.0.10 AND all RFC1918/loopback/metadata/CGNAT remain strictly blocked!
	ips, err := ResolveAndCheckHost(ctx, "docs.example.com", Options{
		AllowFakeIPBenchmarkNet: true,
		Resolver:                fakeIPResolver,
	})
	if err != nil || len(ips) != 1 || ips[0].String() != "198.18.0.10" {
		t.Fatalf("expected DNS-resolved 198.18.0.10 allowed when OPS-3 enabled, got %v err=%v", ips, err)
	}
	if _, err := ValidateURL("https://198.18.0.10/secret", Options{AllowFakeIPBenchmarkNet: true}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected literal 198.18.0.10 rejected even when OPS-3 enabled, got %v", err)
	}
	if _, err := ResolveAndCheckHost(ctx, "198.18.0.10", Options{AllowFakeIPBenchmarkNet: true}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected literal 198.18.0.10 rejected by ResolveAndCheckHost even when OPS-3 enabled, got %v", err)
	}
	for _, stillBlocked := range []string{"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "100.64.0.1", "169.254.169.254", "::1", "fc00::1", "fe80::1"} {
		res := func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(stillBlocked)}, nil
		}
		if _, err := ResolveAndCheckHost(ctx, "evil.example.com", Options{AllowFakeIPBenchmarkNet: true, Resolver: res}); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("expected %s STILL blocked with OPS-3 enabled, got %v", stillBlocked, err)
		}
	}

	// 3. NewRedirectSafeHTTPClient: blocks 3xx redirects to private/metadata IPs and enforces max 5 hops.
	var hopCount atomic.Int32
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/to-metadata":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		case "/to-loopback":
			http.Redirect(w, r, "http://127.0.0.1/admin", http.StatusFound)
		case "/loop":
			n := hopCount.Add(1)
			http.Redirect(w, r, "/loop?n="+strings.Repeat("x", int(n)), http.StatusFound)
		case "/cross-start":
			http.Redirect(w, r, r.URL.Query().Get("target"), http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer redirSrv.Close()

	// Test cross-origin header stripping + max redirects on AllowPrivate=true local test servers.
	var gotAuth, gotCookie string
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotCookie = r.Header.Get("Cookie")
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	crossClient := NewRedirectSafeHTTPClient(RedirectSafeOptions{
		Options: Options{
			AllowPrivate:      true,
			AllowInsecureHTTP: true,
			DisableProxy:      true,
		},
		MaxRedirects: 5,
	})
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, redirSrv.URL+"/cross-start?target="+url.QueryEscape(targetSrv.URL+"/ok"), nil)
	req.Header.Set("Authorization", "Bearer top-secret")
	req.Header.Set("Cookie", "sid=abc")
	resp, err := crossClient.Do(req)
	if err != nil {
		t.Fatalf("cross-origin redirect failed: %v", err)
	}
	resp.Body.Close()
	if gotAuth != "" || gotCookie != "" {
		t.Fatalf("expected Authorization & Cookie stripped on cross-origin redirect, got auth=%q cookie=%q", gotAuth, gotCookie)
	}

	// Exceeding max 5 redirects fails with ErrRedirectDisallowed.
	hopCount.Store(0)
	loopReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, redirSrv.URL+"/loop", nil)
	if _, err := crossClient.Do(loopReq); !errors.Is(err, ErrRedirectDisallowed) {
		t.Fatalf("expected ErrRedirectDisallowed after >5 hops, got %v", err)
	}

	// Per-hop SSRF check on CheckRedirect rejects redirect to metadata/loopback even if first hop passed.
	strictClient := NewRedirectSafeHTTPClient(RedirectSafeOptions{
		Options: Options{
			AllowPrivate:      false,
			AllowInsecureHTTP: true,
			DisableProxy:      true,
		},
		MaxRedirects: 5,
	})
	fakePrev, _ := http.NewRequest(http.MethodGet, "https://public.example.com/start", nil)
	for _, evilTarget := range []string{"http://127.0.0.1/x", "http://169.254.169.254/latest", "http://10.0.0.1/x", "http://[::1]/x", "http://198.18.0.1/x"} {
		nextReq, _ := http.NewRequest(http.MethodGet, evilTarget, nil)
		if err := strictClient.CheckRedirect(nextReq, []*http.Request{fakePrev}); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("expected CheckRedirect to block %s with ErrSSRFBlocked, got %v", evilTarget, err)
		}
	}
}

func TestP2_2_AllowPrivateStillBlocksCloudMetadataIMDS(t *testing.T) {
	ctx := context.Background()
	privOpts := Options{AllowPrivate: true, AllowInsecureHTTP: true}

	// Regular internal RFC1918 host remains allowed under AllowPrivate=true.
	if _, err := ValidateURL("http://10.1.1.10:8080/search", privOpts); err != nil {
		t.Fatalf("expected RFC1918 host allowed under AllowPrivate=true, got %v", err)
	}

	// Cloud IMDS literals and metadata hostnames MUST be blocked even with AllowPrivate=true.
	for _, imds := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://169.254.170.2/v2/credentials",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
	} {
		if _, err := ValidateURL(imds, privOpts); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("P2-2: expected ValidateURL(%q, AllowPrivate=true) blocked with ErrSSRFBlocked, got %v", imds, err)
		}
	}

	// DNS resolving to IMDS IP MUST also be blocked under AllowPrivate=true.
	for _, resolvedIP := range []string{"169.254.169.254", "fe80::1", "fe80::1%eth0", "fd00:ec2::254"} {
		opts := privOpts
		opts.Resolver = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(resolvedIP)}, nil
		}
		if _, err := ResolveAndCheckHost(ctx, "internal-svc.local", opts); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("P2-2: expected ResolveAndCheckHost resolving to %s blocked with ErrSSRFBlocked even with AllowPrivate=true, got %v", resolvedIP, err)
		}
	}

	// IsCloudMetadataIP must handle zoned IPv6 link-local and IPv4-mapped metadata IPs cleanly.
	for _, raw := range []string{"fe80::1", "fe80::1%en0", "::ffff:169.254.169.254%eth0", "::ffff:169.254.169.254", "fd00:ec2::254"} {
		if !IsCloudMetadataIP(netip.MustParseAddr(raw)) {
			t.Fatalf("expected IsCloudMetadataIP(%q) = true", raw)
		}
	}

	// AllowPrivate=true + DisableProxy=false (proxy enabled) MUST precheck DNS and block cloud metadata
	// BEFORE ever contacting the proxy!
	var proxyHits atomic.Int32
	fakeProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer fakeProxy.Close()
	proxyURL, _ := url.Parse(fakeProxy.URL)

	for _, metaIP := range []string{"169.254.169.254", "fe80::1", "fd00:ec2::254"} {
		client := NewSafeHTTPClient(Options{
			AllowPrivate:      true,
			AllowInsecureHTTP: true,
			DisableProxy:      false,
			ProxyFunc:         func(*http.Request) (*url.URL, error) { return proxyURL, nil },
			Resolver: func(context.Context, string, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr(metaIP)}, nil
			},
		})
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://evil-imds.internal/latest/meta-data/", nil)
		if _, err := client.Do(req); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("expected pre-proxy block for AllowPrivate=true resolving to %s, got %v", metaIP, err)
		}
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("proxy MUST NEVER be contacted for cloud metadata targets even with AllowPrivate=true, hits=%d", proxyHits.Load())
	}
}

func TestV26_SSRF_22PortsPermanentBlacklistAndHTTPPrivateGate(t *testing.T) {
	ctx := context.Background()
	privOpts := Options{
		AllowPrivate:        true,
		AllowHTTPForPrivate: true,
		AllowInsecureHTTP:   false,
		DisableProxy:        true,
	}

	// 1. All 22 high-risk infrastructure ports (including 2379 etcd) MUST be permanently blocked
	//    even when AllowPrivate=true and targeting 127.0.0.1.
	all22Ports := []int{
		22, 23, 25, 53, 110, 135, 139, 143, 445,
		1433, 1521, 2375, 2376, 2379, 3306, 3389, 5432, 6379,
		9200, 9300, 11211, 27017,
	}
	if len(all22Ports) != 22 || len(sensitiveBlockedPorts) != 22 {
		t.Fatalf("expected exactly 22 blocked infrastructure ports, map has %d", len(sensitiveBlockedPorts))
	}
	for _, port := range all22Ports {
		rawURL := "http://127.0.0.1:" + strconv.Itoa(port) + "/mcp"
		_, err := ValidateURL(rawURL, privOpts)
		if !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("expected port %d permanently blocked even with AllowPrivate=true, got err=%v", port, err)
		}
		userMsg := UserMessage(err)
		if userMsg != MsgBlockedSecurity {
			t.Fatalf("unexpected user message for blocked port %d: %q", port, userMsg)
		}
		for _, forbidden := range []string{"SSRF", "RFC1918", "169.254", strconv.Itoa(port)} {
			if strings.Contains(userMsg, forbidden) {
				t.Fatalf("user message leaked technical detail %q: %q", forbidden, userMsg)
			}
		}
	}

	// 2. Permanent IP blacklist (including Alibaba Cloud IMDS 100.100.100.200 and IPv4-mapped IPv6)
	//    MUST be permanently blocked regardless of AllowPrivate=true.
	alwaysBlockedIPs := []string{
		"169.254.169.254",
		"169.254.170.2",
		"100.100.100.200",
		"::ffff:169.254.169.254",
		"::ffff:100.100.100.200",
		"fe80::1",
		"fe80::1%en0",
		"fd00:ec2::254",
		"0.0.0.0",
		"0.1.2.3",
		"::",
		"224.0.0.1",
		"ff02::1",
		"240.0.0.1",
		"255.255.255.255",
	}
	for _, rawIP := range alwaysBlockedIPs {
		addr := netip.MustParseAddr(rawIP)
		if !IsAlwaysBlockedIP(addr) {
			t.Fatalf("expected IsAlwaysBlockedIP(%q) == true", rawIP)
		}
		if IsAllowedPrivateIP(addr) {
			t.Fatalf("expected IsAllowedPrivateIP(%q) == false", rawIP)
		}
		opts := privOpts
		opts.Resolver = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{addr}, nil
		}
		if _, err := ResolveAndCheckHostForScheme(ctx, "sneaky.internal", "http", opts); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("expected resolved %s blocked under AllowPrivate=true, got %v", rawIP, err)
		}
	}
	// Literal Alibaba Cloud IMDS and IPv4-mapped IPv6 URLs must fail ValidateURL even with AllowPrivate=true.
	for _, badURL := range []string{
		"http://100.100.100.200/latest/meta-data/",
		"https://100.100.100.200/latest/meta-data/",
		"http://[::ffff:169.254.169.254]/latest/meta-data/",
		"http://[::ffff:100.100.100.200]/latest/meta-data/",
		"http://0.0.0.0:8080/mcp",
		"http://[::]:8080/mcp",
		"http://224.0.0.1:8080/mcp",
		"http://255.255.255.255:8080/mcp",
		"http://metadata.google.internal/computeMetadata/v1/",
	} {
		_, err := ValidateURL(badURL, privOpts)
		if !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("expected ValidateURL(%q, AllowPrivate=true) blocked, got %v", badURL, err)
		}
		if msg := UserMessage(err); msg != MsgBlockedSecurity {
			t.Fatalf("expected sanitized MsgBlockedSecurity for %q, got %q", badURL, msg)
		}
	}

	// 3. Allowed private/local IPs (including CGNAT/Tailscale other than 100.100.100.200 and ULA other than fd00:ec2::254).
	allowedPrivIPs := []string{
		"127.0.0.1",
		"::1",
		"10.0.0.8",
		"172.16.5.4",
		"192.168.1.50",
		"fd12:3456::1",
		"100.64.0.1",
		"100.100.100.201",
	}
	for _, rawIP := range allowedPrivIPs {
		addr := netip.MustParseAddr(rawIP)
		if !IsAllowedPrivateIP(addr) {
			t.Fatalf("expected IsAllowedPrivateIP(%q) == true", rawIP)
		}
	}

	// 4. Plaintext http:// gate under AllowPrivate=true + AllowHTTPForPrivate=true:
	//    - Allowed for private IPs (127.0.0.1, 192.168.1.50)
	//    - Rejected for public literal IP (http://8.8.8.8/mcp) with "公网地址请使用 https://"
	//    - Rejected for mixed public+private DNS ([127.0.0.1, 93.184.216.34]) over http:// with "公网地址请使用 https://"
	//    - Allowed for public DNS over https://
	for _, okHTTP := range []string{"http://127.0.0.1:8080/mcp", "http://192.168.1.50:3000/mcp", "http://[::1]:8080/mcp"} {
		if _, err := ValidateURL(okHTTP, privOpts); err != nil {
			t.Fatalf("expected private http URL %q allowed with AllowPrivate+AllowHTTPForPrivate, got %v", okHTTP, err)
		}
	}
	if _, err := ValidateURL("http://8.8.8.8/mcp", privOpts); !errors.Is(err, ErrSSRFBlocked) || UserMessage(err) != MsgPublicMustHTTPS {
		t.Fatalf("expected http://8.8.8.8/mcp rejected with %q, got err=%v msg=%q", MsgPublicMustHTTPS, err, UserMessage(err))
	}

	mixedOpts := privOpts
	mixedOpts.Resolver = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{
			netip.MustParseAddr("127.0.0.1"),
			netip.MustParseAddr("93.184.216.34"),
		}, nil
	}
	mixedClient := NewSafeHTTPClient(mixedOpts)
	reqMixedHTTP, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://dual-stack.example.com/mcp", nil)
	if _, err := mixedClient.Do(reqMixedHTTP); !errors.Is(err, ErrSSRFBlocked) || UserMessage(err) != MsgPublicMustHTTPS {
		t.Fatalf("expected mixed public+private http:// rejected with %q, got err=%v msg=%q", MsgPublicMustHTTPS, err, UserMessage(err))
	}
	// Over https://, ResolveAndCheckHostForScheme allows mixed public+private when AllowPrivate=true.
	if ips, err := ResolveAndCheckHostForScheme(ctx, "dual-stack.example.com", "https", mixedOpts); err != nil || len(ips) != 2 {
		t.Fatalf("expected mixed public+private https:// allowed with AllowPrivate=true, got ips=%v err=%v", ips, err)
	}

	// 5. AllowPrivate=false rejects http:// and private https:// with MsgPrivateNotAllowed.
	strictOpts := Options{AllowPrivate: false, AllowHTTPForPrivate: false, DisableProxy: true}
	for _, blockedStrict := range []string{"http://127.0.0.1:8080/mcp", "https://127.0.0.1:8443/mcp", "https://192.168.1.50/mcp", "http://example.com/mcp"} {
		_, err := ValidateURL(blockedStrict, strictOpts)
		if !errors.Is(err, ErrSSRFBlocked) || UserMessage(err) != MsgPrivateNotAllowed {
			t.Fatalf("expected %q rejected with %q, got err=%v msg=%q", blockedStrict, MsgPrivateNotAllowed, err, UserMessage(err))
		}
	}
}

func TestR2_SSRFGuard_IPv6TransitionPortsAndMetadataGoog(t *testing.T) {
	ctx := context.Background()
	privOpts := Options{
		AllowPrivate:        true,
		AllowHTTPForPrivate: true,
		DisableProxy:        true,
	}

	// [P1-1] IPv6 transition/translation prefixes MUST be permanently blocked even under AllowPrivate=true,
	// while IPv6 loopback ::1 remains explicitly allowed.
	transitionIPs := []string{
		"64:ff9b::169.254.169.254",
		"64:ff9b::100.100.100.200",
		"64:ff9b:1::10.0.0.1",
		"::169.254.169.254",
		"::127.0.0.1",
		"2002:a9fe:a9fe::1",
		"2001:0:4136:e378::1",
		"100::1",
	}
	for _, rawIP := range transitionIPs {
		addr := netip.MustParseAddr(rawIP)
		if !IsAlwaysBlockedIP(addr) {
			t.Fatalf("P1-1: expected IsAlwaysBlockedIP(%q) == true", rawIP)
		}
		if IsAllowedPrivateIP(addr) {
			t.Fatalf("P1-1: expected IsAllowedPrivateIP(%q) == false", rawIP)
		}
		if _, err := ValidateURL("http://["+rawIP+"]/mcp", privOpts); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("P1-1: expected literal [%s] blocked under AllowPrivate=true, got %v", rawIP, err)
		}
		opts := privOpts
		opts.Resolver = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{addr}, nil
		}
		if _, err := ResolveAndCheckHostForScheme(ctx, "nat64.internal", "http", opts); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("P1-1: expected DNS-resolved %s blocked under AllowPrivate=true, got %v", rawIP, err)
		}
	}
	if IsAlwaysBlockedIP(netip.MustParseAddr("::1")) || !IsAllowedPrivateIP(netip.MustParseAddr("::1")) {
		t.Fatalf("P1-1: ::1 must remain allowed when AllowPrivate=true")
	}
	if _, err := ValidateURL("http://[::1]:8080/mcp", privOpts); err != nil {
		t.Fatalf("P1-1: expected http://[::1]:8080/mcp allowed, got %v", err)
	}

	// [P2-2] AllowPrivate=true permits only ports 80, 443, and 1024..65535 minus 22 sensitive ports;
	// other privileged ports <1024 (e.g. 1, 79, 514) MUST be rejected.
	for _, blockedPrivPort := range []int{1, 79, 514, 993} {
		rawURL := "http://127.0.0.1:" + strconv.Itoa(blockedPrivPort) + "/mcp"
		if _, err := ValidateURL(rawURL, privOpts); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("P2-2: expected privileged port %d blocked under AllowPrivate=true, got %v", blockedPrivPort, err)
		}
	}
	for _, okURL := range []string{
		"http://127.0.0.1:80/mcp",
		"https://127.0.0.1:443/mcp",
		"http://127.0.0.1:1024/mcp",
		"http://127.0.0.1:8080/mcp",
	} {
		if _, err := ValidateURL(okURL, privOpts); err != nil {
			t.Fatalf("P2-2: expected %q allowed under AllowPrivate=true, got %v", okURL, err)
		}
	}

	// [P2-3] GCP metadata alias metadata.goog and subdomains MUST be statically blocked even under AllowPrivate=true.
	for _, metaURL := range []string{
		"http://metadata.goog/computeMetadata/v1/",
		"https://metadata.goog/computeMetadata/v1/",
		"http://sub.metadata.goog/computeMetadata/v1/",
		"https://sub.metadata.goog/computeMetadata/v1/",
	} {
		if _, err := ValidateURL(metaURL, privOpts); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("P2-3: expected %q blocked under AllowPrivate=true, got %v", metaURL, err)
		}
	}
}

func TestV32_LocalizedMessages(t *testing.T) {
	_, privErr := ValidateURL("https://10.0.0.1/mcp", Options{})
	if got := UserMessageForLocale(privErr, "zh-CN"); got != MsgPrivateNotAllowed {
		t.Fatalf("zh UserMessage = %q, want %q", got, MsgPrivateNotAllowed)
	}
	if got := UserMessageForLocale(privErr, "en"); got != MsgPrivateNotAllowedEn {
		t.Fatalf("en UserMessage = %q, want %q", got, MsgPrivateNotAllowedEn)
	}

	_, httpErr := ValidateURL("http://8.8.8.8/mcp", Options{AllowPrivate: true, AllowHTTPForPrivate: true})
	if got := UserMessageForLocale(httpErr, "zh-CN"); got != MsgPublicMustHTTPS {
		t.Fatalf("zh public http = %q, want %q", got, MsgPublicMustHTTPS)
	}
	if got := UserMessageForLocale(httpErr, "en"); got != MsgPublicMustHTTPSEn {
		t.Fatalf("en public http = %q, want %q", got, MsgPublicMustHTTPSEn)
	}

	if got := UserMessageForLocale(ErrRedirectDisallowed, "en"); got != MsgRedirectDisallowedEn {
		t.Fatalf("en redirect = %q, want %q", got, MsgRedirectDisallowedEn)
	}
	if got := UserMessageForLocale(ErrSSRFBlocked, "en"); got != MsgBlockedSecurityEn {
		t.Fatalf("en generic ssrf = %q, want %q", got, MsgBlockedSecurityEn)
	}
	if got := AdminMessageForLocale(privErr, "en"); got != MsgPrivateNotAllowedEn {
		t.Fatalf("en AdminMessage = %q, want %q", got, MsgPrivateNotAllowedEn)
	}
}

