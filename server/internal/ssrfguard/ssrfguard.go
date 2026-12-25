package ssrfguard

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultRequestTimeout        = 20 * time.Second
	DefaultDialTimeout           = 5 * time.Second
	DefaultTLSHandshakeTimeout   = 5 * time.Second
	DefaultResponseHeaderTimeout = 15 * time.Second
	DefaultMaxResponseBytes      = 2 << 20 // 2 MiB
)

var (
	ErrSSRFBlocked       = errors.New("outbound request blocked by SSRF protection")
	ErrResponseTooLarge  = errors.New("remote response exceeded size limit")
	ErrRedirectDisallowed = errors.New("redirects are disallowed")
)

type LookupNetIPFunc func(ctx context.Context, network, host string) ([]netip.Addr, error)

// Options controls outbound SSRF enforcement.
// Personal remote MCP servers MUST ALWAYS run with AllowPrivate=false.
type Options struct {
	AllowPrivate          bool
	AllowInsecureHTTP     bool
	// AllowFakeIPBenchmarkNet (OPS-3) allows DNS-resolved 198.18.0.0/15 Fake-IP gateway addresses
	// while STILL strictly rejecting literal 198.18.x.x hostnames and all RFC1918/loopback/CGNAT/metadata IPs.
	AllowFakeIPBenchmarkNet bool
	DisableProxy            bool
	Timeout                 time.Duration
	DialTimeout             time.Duration
	TLSHandshakeTimeout     time.Duration
	ResponseHeaderTimeout   time.Duration
	Resolver                LookupNetIPFunc
	ProxyFunc               func(*http.Request) (*url.URL, error)
	TLSClientConfig         *tls.Config
}

// RedirectSafeOptions configures NewRedirectSafeHTTPClient (used by web_fetch).
type RedirectSafeOptions struct {
	Options
	MaxRedirects int // defaults to 5
}

var fakeIPBenchmarkPrefix = netip.MustParsePrefix("198.18.0.0/15")

var cloudMetadataPrefixes = mustParsePrefixes(
	"169.254.0.0/16",
	"fe80::/10",
	"fd00:ec2::254/128",
)

// IsCloudMetadataIP reports whether ip targets a cloud instance metadata or link-local endpoint
// (IPv4 link-local 169.254.0.0/16, IPv6 link-local fe80::/10, or AWS IPv6 IMDS fd00:ec2::254),
// which MUST remain blocked even when AllowPrivate is enabled (e.g. admin-configured SearXNG).
func IsCloudMetadataIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.WithZone("").Unmap()
	for _, p := range cloudMetadataPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func validateCloudMetadataHost(host string) error {
	lower := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if lower == "metadata.google.internal" {
		return fmt.Errorf("%w: cloud metadata host %q is blocked", ErrSSRFBlocked, host)
	}
	if ip, err := netip.ParseAddr(lower); err == nil {
		if IsCloudMetadataIP(ip) {
			return fmt.Errorf("%w: cloud metadata ip %s is blocked", ErrSSRFBlocked, ip.Unmap().String())
		}
	}
	return nil
}

var blockedPrefixes = mustParsePrefixes(
	// IPv4 loopback, private, link-local/metadata, CGNAT, unspecified, multicast, broadcast, reserved
	"0.0.0.0/8",
	"10.0.0.0/8",
	"100.64.0.0/10",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.0.0.0/24",
	"192.0.2.0/24",
	"192.168.0.0/16",
	"198.18.0.0/15",
	"198.51.100.0/24",
	"203.0.113.0/24",
	"224.0.0.0/4",
	"240.0.0.0/4",
	"255.255.255.255/32",
	// IPv6 unspecified, loopback, IPv4-compatible, NAT64, Teredo, 6to4, unique-local, link-local, AWS IPv6 metadata, multicast, discard, doc
	"::/96",
	"::1/128",
	"64:ff9b::/96",
	"64:ff9b:1::/48",
	"100::/64",
	"2001::/32",
	"2001:db8::/32",
	"2002::/16",
	"fc00::/7",
	"fe80::/10",
	"fd00:ec2::254/128",
	"ff00::/8",
)

var sensitiveBlockedPorts = map[int]struct{}{
	22: {}, 23: {}, 25: {}, 53: {}, 110: {}, 135: {}, 139: {}, 143: {}, 445: {},
	1433: {}, 1521: {}, 2375: {}, 2376: {}, 3306: {}, 3389: {}, 5432: {}, 6379: {},
	9200: {}, 9300: {}, 11211: {}, 27017: {},
}

func mustParsePrefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}

// IsBlockedIP reports whether ip (after Unmap of IPv4-mapped IPv6) falls into any non-public or sensitive range.
func IsBlockedIP(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return true
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// ValidateURL performs static validation of scheme, userinfo, hostname, literal IP, and port.
func ValidateURL(rawURL string, opts Options) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty url", ErrSSRFBlocked)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid url: %v", ErrSSRFBlocked, err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	switch scheme {
	case "https":
		// always allowed
	case "http":
		if !opts.AllowInsecureHTTP {
			return nil, fmt.Errorf("%w: only https:// endpoints are permitted", ErrSSRFBlocked)
		}
	default:
		return nil, fmt.Errorf("%w: unsupported scheme %q", ErrSSRFBlocked, u.Scheme)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: embedded URL credentials are forbidden", ErrSSRFBlocked)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil, fmt.Errorf("%w: missing hostname", ErrSSRFBlocked)
	}

	if err := validatePort(u, scheme, opts); err != nil {
		return nil, err
	}

	if err := validateCloudMetadataHost(host); err != nil {
		return nil, err
	}
	if !opts.AllowPrivate {
		if err := validatePublicHost(host); err != nil {
			return nil, err
		}
	}
	return u, nil
}

func validatePort(u *url.URL, scheme string, opts Options) error {
	rawPort := strings.TrimSpace(u.Port())
	if rawPort == "" {
		return nil
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("%w: invalid port %q", ErrSSRFBlocked, rawPort)
	}
	if opts.AllowPrivate {
		return nil
	}
	if _, blocked := sensitiveBlockedPorts[port]; blocked {
		return fmt.Errorf("%w: port %d is blocked", ErrSSRFBlocked, port)
	}
	if port == 443 || (scheme == "http" && opts.AllowInsecureHTTP && port == 80) {
		return nil
	}
	if port < 1024 {
		return fmt.Errorf("%w: privileged port %d is blocked", ErrSSRFBlocked, port)
	}
	return nil
}

func isNumericIPv4Label(part string) bool {
	if part == "" {
		return false
	}
	if strings.HasPrefix(part, "0x") || strings.HasPrefix(part, "0X") {
		if len(part) <= 2 {
			return false
		}
		for i := 2; i < len(part); i++ {
			c := part[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(part); i++ {
		if part[i] < '0' || part[i] > '9' {
			return false
		}
	}
	return true
}

// isNonCanonicalIPv4Host statically detects BSD/inet_aton non-canonical IPv4 hostnames
// such as decimal integers (2130706433), hex (0x7f000001), short form (127.1), or octal (0177.0.0.1).
func isNonCanonicalIPv4Host(lower string) bool {
	parts := strings.Split(lower, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return false
	}
	for _, p := range parts {
		if !isNumericIPv4Label(p) {
			return false
		}
	}
	if len(parts) != 4 {
		return true
	}
	for _, p := range parts {
		if strings.HasPrefix(p, "0x") || strings.HasPrefix(p, "0X") {
			return true
		}
		if len(p) > 1 && p[0] == '0' {
			return true
		}
	}
	// All 4 parts are canonical decimal numbers; reject if not a valid IPv4 (e.g., 999.0.0.1).
	_, err := netip.ParseAddr(lower)
	return err != nil
}

func validatePublicHost(host string) error {
	lower := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if lower == "" ||
		lower == "localhost" ||
		lower == "ip6-localhost" ||
		lower == "ip6-loopback" ||
		lower == "metadata.google.internal" ||
		strings.HasSuffix(lower, ".localhost") ||
		strings.HasSuffix(lower, ".local") ||
		strings.HasSuffix(lower, ".internal") {
		return fmt.Errorf("%w: host %q is not allowed", ErrSSRFBlocked, host)
	}
	if isNonCanonicalIPv4Host(lower) {
		return fmt.Errorf("%w: non-canonical IPv4 host %q is not allowed", ErrSSRFBlocked, host)
	}
	if ip, err := netip.ParseAddr(lower); err == nil {
		if IsBlockedIP(ip) {
			return fmt.Errorf("%w: ip %s is blocked", ErrSSRFBlocked, ip.Unmap().String())
		}
	}
	return nil
}

// ResolveAndCheckHost resolves all IPs for host and verifies none are blocked (unless opts.AllowPrivate is true).
func ResolveAndCheckHost(ctx context.Context, host string, opts Options) ([]netip.Addr, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, fmt.Errorf("%w: empty host", ErrSSRFBlocked)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !opts.AllowPrivate && ip.Zone() != "" {
			return nil, fmt.Errorf("%w: zoned ip %s is blocked", ErrSSRFBlocked, ip.String())
		}
		unmapped := ip.Unmap()
		if IsCloudMetadataIP(unmapped) {
			return nil, fmt.Errorf("%w: cloud metadata ip %s is blocked", ErrSSRFBlocked, unmapped.String())
		}
		if !opts.AllowPrivate && IsBlockedIP(unmapped) {
			return nil, fmt.Errorf("%w: ip %s is blocked", ErrSSRFBlocked, unmapped.String())
		}
		return []netip.Addr{unmapped}, nil
	}
	if err := validateCloudMetadataHost(host); err != nil {
		return nil, err
	}
	if !opts.AllowPrivate {
		if err := validatePublicHost(host); err != nil {
			return nil, err
		}
	}
	resolver := opts.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver.LookupNetIP
	}
	ips, err := resolver(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolve host %q: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%w: host %q resolved to no IP addresses", ErrSSRFBlocked, host)
	}
	verified := make([]netip.Addr, 0, len(ips))
	for _, rawIP := range ips {
		if !opts.AllowPrivate && rawIP.Zone() != "" {
			return nil, fmt.Errorf("%w: host %q resolved to zoned ip %s", ErrSSRFBlocked, host, rawIP.String())
		}
		ip := rawIP.Unmap()
		if IsCloudMetadataIP(ip) {
			return nil, fmt.Errorf("%w: host %q resolved to cloud metadata ip %s", ErrSSRFBlocked, host, ip.String())
		}
		if !opts.AllowPrivate && IsBlockedIP(ip) {
			if opts.AllowFakeIPBenchmarkNet && fakeIPBenchmarkPrefix.Contains(ip) {
				verified = append(verified, ip)
				continue
			}
			return nil, fmt.Errorf("%w: host %q resolved to blocked ip %s", ErrSSRFBlocked, host, ip.String())
		}
		verified = append(verified, ip)
	}
	return verified, nil
}

type proxyCtxKey struct{}

// NewSafeHTTPClient constructs an *http.Client hardened against SSRF, DNS rebinding, redirect header leakage, and slowloris.
func NewSafeHTTPClient(opts Options) *http.Client {
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultRequestTimeout
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = DefaultDialTimeout
	}
	if opts.TLSHandshakeTimeout <= 0 {
		opts.TLSHandshakeTimeout = DefaultTLSHandshakeTimeout
	}
	if opts.ResponseHeaderTimeout <= 0 {
		opts.ResponseHeaderTimeout = DefaultResponseHeaderTimeout
	}
	var proxyFn func(*http.Request) (*url.URL, error)
	if !opts.DisableProxy {
		proxyFn = opts.ProxyFunc
		if proxyFn == nil {
			proxyFn = http.ProxyFromEnvironment
		}
	}

	dialer := &net.Dialer{
		Timeout:   opts.DialTimeout,
		KeepAlive: 30 * time.Second,
	}

	baseTransport := &http.Transport{
		Proxy:                 proxyFn,
		TLSHandshakeTimeout:   opts.TLSHandshakeTimeout,
		ResponseHeaderTimeout: opts.ResponseHeaderTimeout,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSClientConfig:       opts.TLSClientConfig,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			// When dialing a configured Homelab proxy, the target URL has already been
			// validated & DNS-checked in safeRoundTripper before delegating to Transport.
			if allowedProxyAddr, ok := ctx.Value(proxyCtxKey{}).(string); ok && allowedProxyAddr != "" && addr == allowedProxyAddr {
				return dialer.DialContext(ctx, network, addr)
			}

			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid dial address %q", ErrSSRFBlocked, addr)
			}
			ips, err := ResolveAndCheckHost(ctx, host, opts)
			if err != nil {
				return nil, err
			}
			var lastErr error
			for _, ip := range ips {
				conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			if lastErr == nil {
				lastErr = fmt.Errorf("%w: no reachable verified IP for %q", ErrSSRFBlocked, host)
			}
			return nil, lastErr
		},
	}

	rt := &safeRoundTripper{
		opts:      opts,
		proxyFn:   proxyFn,
		transport: baseTransport,
	}

	return &http.Client{
		Transport: rt,
		Timeout:   opts.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// NewRedirectSafeHTTPClient constructs an SSRF-hardened *http.Client that follows up to
// MaxRedirects (default 5) redirects while re-running ValidateURL + ResolveAndCheckHost on
// every hop and stripping Authorization/Cookie/Proxy-Authorization headers on cross-origin hops.
func NewRedirectSafeHTTPClient(opts RedirectSafeOptions) *http.Client {
	maxRedirects := opts.MaxRedirects
	if maxRedirects <= 0 {
		maxRedirects = 5
	}
	client := NewSafeHTTPClient(opts.Options)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return fmt.Errorf("%w: exceeded max redirects (%d)", ErrRedirectDisallowed, maxRedirects)
		}
		if _, err := ValidateURL(req.URL.String(), opts.Options); err != nil {
			return err
		}
		if !opts.AllowPrivate || !opts.DisableProxy {
			if _, err := ResolveAndCheckHost(req.Context(), req.URL.Hostname(), opts.Options); err != nil {
				return err
			}
		}
		if len(via) > 0 && !sameOrigin(via[len(via)-1].URL, req.URL) {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			req.Header.Del("Proxy-Authorization")
		}
		return nil
	}
	return client
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Hostname(), b.Hostname()) &&
		effectivePort(a) == effectivePort(b)
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func (rt *safeRoundTripper) CloseIdleConnections() {
	if rt != nil && rt.transport != nil {
		rt.transport.CloseIdleConnections()
	}
}

type safeRoundTripper struct {
	opts      Options
	proxyFn   func(*http.Request) (*url.URL, error)
	transport *http.Transport
}

func (rt *safeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("%w: nil request", ErrSSRFBlocked)
	}
	if _, err := ValidateURL(req.URL.String(), rt.opts); err != nil {
		return nil, err
	}

	// Pre-flight DNS verification runs BEFORE any proxy is contacted, so even with HTTP_PROXY/HTTPS_PROXY
	// set in a Homelab environment, personal MCP requests can NEVER probe internal/private assets via proxy.
	if !rt.opts.AllowPrivate {
		if _, err := ResolveAndCheckHost(req.Context(), req.URL.Hostname(), rt.opts); err != nil {
			return nil, err
		}
	}

	// Determine if the request will route through a configured outbound proxy.
	if rt.proxyFn != nil {
		proxyURL, err := rt.proxyFn(req)
		if err != nil {
			return nil, err
		}
		if proxyURL != nil {
			// When AllowPrivate=true and a proxy is used, DialContext dials the proxy rather than
			// the target host directly; precheck the target host here so DNS-resolved cloud metadata
			// endpoints (169.254.0.0/16, fe80::/10, fd00:ec2::254) can never be reached via proxy.
			if rt.opts.AllowPrivate {
				if _, err := ResolveAndCheckHost(req.Context(), req.URL.Hostname(), rt.opts); err != nil {
					return nil, err
				}
			}
			proxyHostPort := proxyURL.Host
			if _, _, splitErr := net.SplitHostPort(proxyHostPort); splitErr != nil {
				defaultPort := "80"
				if strings.EqualFold(proxyURL.Scheme, "https") {
					defaultPort = "443"
				}
				proxyHostPort = net.JoinHostPort(proxyURL.Hostname(), defaultPort)
			}
			req = req.Clone(context.WithValue(req.Context(), proxyCtxKey{}, proxyHostPort))
		}
	}

	return rt.transport.RoundTrip(req)
}

// ReadLimitedBody reads at most maxBytes from r, failing with ErrResponseTooLarge if exceeded.
func ReadLimitedBody(r io.Reader, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxResponseBytes
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: limit %d bytes", ErrResponseTooLarge, maxBytes)
	}
	return data, nil
}
