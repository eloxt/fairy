package ssrfguard

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

// MailProtocol identifies the target mail transport protocol for TCP SSRF validation.
type MailProtocol string

const (
	MailProtocolIMAP MailProtocol = "imap"
	MailProtocolSMTP MailProtocol = "smtp"
)

// TCPDialOptions configures SSRF-safe TCP/TLS dialing for mail (IMAP/SMTP) connections.
type TCPDialOptions struct {
	Protocol       MailProtocol
	AllowPrivateIP bool
	Timeout        time.Duration
	Resolver       LookupNetIPFunc
	Policy         *OutboundPolicy
	TLSConfig      *tls.Config
	// DialContext optionally overrides the raw TCP dialer after DNS resolution & IP validation (for tests).
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
}

var mailPrivateAllowedPrefixes = mustParsePrefixes(
	"10.0.0.0/8",     // RFC 1918
	"172.16.0.0/12",  // RFC 1918
	"192.168.0.0/16", // RFC 1918
	"fc00::/7",       // IPv6 ULA (AWS/GCP IPv6 metadata already blocked by IsAlwaysBlockedIP)
)

var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// mailReservedBlockedPrefixes blocks IETF documentation, special-purpose, and 6to4 relay anycast ranges.
var mailReservedBlockedPrefixes = mustParsePrefixes(
	"192.0.0.0/24",    // IETF Protocol Assignments
	"192.0.2.0/24",    // TEST-NET-1
	"192.88.99.0/24",  // 6to4 Relay Anycast
	"198.51.100.0/24", // TEST-NET-2
	"203.0.113.0/24",  // TEST-NET-3
	"2001:db8::/32",   // IPv6 Documentation
)

// ValidateMailTargetPort enforces strict mail port rules:
//   - Port 25 (plaintext SMTP relay) is PERMANENTLY blocked (public and private).
//   - All sensitive infrastructure ports (3306, 5432, 6379, 9200, 2375, etc.) are PERMANENTLY blocked.
//   - Public hosts (allowPrivateIP=false):
//     - IMAP: 993 (TLS), 143 (STARTTLS)
//     - SMTP: 465 (TLS), 587 (STARTTLS), 994 (TLS)
//   - Private LAN hosts (allowPrivateIP=true): standard ports above OR any non-sensitive port >= 1024.
func ValidateMailTargetPort(proto MailProtocol, port int, allowPrivateIP bool) error {
	if port < 1 || port > 65535 {
		return newBlockedError(MsgBlockedSecurity, fmt.Sprintf("invalid port %d", port))
	}
	if port == 25 {
		return newBlockedError(MsgBlockedSecurity, "smtp port 25 is permanently blocked")
	}

	switch proto {
	case MailProtocolIMAP:
		if port == 993 || port == 143 {
			return nil
		}
	case MailProtocolSMTP:
		if port == 465 || port == 587 || port == 994 {
			return nil
		}
	default:
		return newBlockedError(MsgBlockedSecurity, fmt.Sprintf("unsupported mail protocol %q", proto))
	}

	if _, blocked := sensitiveBlockedPorts[port]; blocked {
		return newBlockedError(MsgBlockedSecurity, fmt.Sprintf("port %d is blocked", port))
	}

	if allowPrivateIP && port >= 1024 {
		return nil
	}
	return newBlockedError(MsgBlockedSecurity, fmt.Sprintf("mail %s port %d is not permitted", proto, port))
}

// IsMailBlockedIP enforces mail-specific SSRF IP rules:
//   - Unmaps IPv4-mapped IPv6 addresses (e.g. ::ffff:127.0.0.1 -> 127.0.0.1).
//   - PERMANENTLY blocks loopback (127.0.0.0/8, ::1), unspecified, link-local, multicast,
//     NAT64/6to4/Teredo, and cloud metadata (169.254.169.254, 100.100.100.200, fd00:ec2::254, fd20:ce::254)
//     EVEN WHEN allowPrivateIP == true.
//   - When allowPrivateIP == true: permits RFC1918 and non-metadata IPv6 ULA.
//   - When allowPrivateIP == false: blocks RFC1918, ULA, CGNAT, and Fake-IP ranges
//     (except DNS-resolved Fake-IP under transparent_proxy mode on non-literal hostnames).
func IsMailBlockedIP(ip netip.Addr, allowPrivateIP bool, policy OutboundPolicy, isLiteralIP bool) error {
	if !ip.IsValid() {
		return newBlockedError(MsgBlockedSecurity, "invalid ip address")
	}
	ip = ip.Unmap()

	// 1. Loopback is ALWAYS blocked for mail connections, even when allowPrivateIP is enabled.
	if ip.IsLoopback() {
		return newBlockedError(MsgBlockedSecurity, "loopback address is permanently blocked for mail")
	}
	// 2. Always-blocked ranges (metadata, link-local, unspecified, multicast, NAT64, etc.).
	if IsAlwaysBlockedIP(ip) {
		return newBlockedError(MsgBlockedSecurity, "permanently blocked ip address")
	}
	for _, pfx := range mailReservedBlockedPrefixes {
		if pfx.Contains(ip) {
			return newBlockedError(MsgBlockedSecurity, "reserved or documentation ip range blocked")
		}
	}

	// 3. RFC1918 / IPv6 ULA check.
	for _, pfx := range mailPrivateAllowedPrefixes {
		if pfx.Contains(ip) {
			if allowPrivateIP {
				return nil
			}
			// Transparent proxy Fake-IP exemption ONLY for non-literal domain names.
			if !isLiteralIP && policy.Mode == protocol.OutboundSSRFModeTransparentProxy && matchesPolicyFakeIP(policy, ip) {
				return nil
			}
			return newBlockedError(MsgBlockedSecurity, "private network address blocked")
		}
	}

	// 4. CGNAT (100.64.0.0/10) check (100.100.100.200 already blocked above).
	if cgnatPrefix.Contains(ip) {
		if !isLiteralIP && policy.Mode == protocol.OutboundSSRFModeTransparentProxy && matchesPolicyFakeIP(policy, ip) {
			return nil
		}
		return newBlockedError(MsgBlockedSecurity, "cgnat address blocked")
	}

	// 5. Fake-IP / benchmark range (198.18.0.0/15 or custom configured Fake-IP CIDRs).
	if fakeIPBenchmarkPrefix.Contains(ip) || matchesPolicyFakeIP(policy, ip) {
		if !isLiteralIP && policy.Mode == protocol.OutboundSSRFModeTransparentProxy && matchesPolicyFakeIP(policy, ip) {
			return nil
		}
		return newBlockedError(MsgBlockedSecurity, "fake-ip or benchmark range blocked")
	}

	return nil
}

func matchesPolicyFakeIP(policy OutboundPolicy, ip netip.Addr) bool {
	for _, pfx := range policy.FakeIPPrefixes {
		if pfx.Contains(ip) {
			return true
		}
	}
	return false
}

func normalizeMailHost(host string) (string, error) {
	h := strings.TrimSpace(host)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	h = strings.TrimSuffix(h, ".")
	if h == "" {
		return "", newBlockedError(MsgBlockedSecurity, "empty mail host")
	}
	if strings.ContainsAny(h, " \t\r\n/@:\\") {
		// Allow colons only if h parses cleanly as an IPv6 literal.
		if _, err := netip.ParseAddr(h); err != nil {
			return "", newBlockedError(MsgBlockedSecurity, "invalid characters in mail host")
		}
	}
	lower := strings.ToLower(h)
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") ||
		lower == "localhost.localdomain" || lower == "ip6-localhost" || lower == "ip6-loopback" {
		return "", newBlockedError(MsgBlockedSecurity, "forbidden mail host")
	}
	if err := validateAlwaysBlockedHost(lower); err != nil {
		return "", err
	}
	return lower, nil
}

// DialSafeTCP performs single-shot DNS resolution, validates every resolved IP against mail SSRF rules
// and target port policy, and dials a pinned IP directly (eliminating DNS rebinding TOCTOU).
// It returns the established TCP connection and the canonical original host for TLS SNI verification.
func DialSafeTCP(ctx context.Context, host string, port int, opts TCPDialOptions) (net.Conn, string, error) {
	if err := ValidateMailTargetPort(opts.Protocol, port, opts.AllowPrivateIP); err != nil {
		return nil, "", err
	}
	canonHost, err := normalizeMailHost(host)
	if err != nil {
		return nil, "", err
	}

	policy := GetGlobalPolicy()
	if opts.Policy != nil {
		policy = normalizePolicy(*opts.Policy)
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	var ips []netip.Addr
	isLiteral := false
	if parsedIP, parseErr := netip.ParseAddr(canonHost); parseErr == nil {
		isLiteral = true
		ips = []netip.Addr{parsedIP.Unmap()}
	} else {
		resolveFn := opts.Resolver
		if resolveFn == nil {
			resolveFn = net.DefaultResolver.LookupNetIP
		}
		resolveCtx, cancel := context.WithTimeout(ctx, timeout)
		resolved, rErr := resolveFn(resolveCtx, "ip", canonHost)
		cancel()
		if rErr != nil {
			return nil, "", fmt.Errorf("resolve mail host %s: %w", canonHost, rErr)
		}
		if len(resolved) == 0 {
			return nil, "", fmt.Errorf("mail host %s resolved to zero addresses", canonHost)
		}
		ips = make([]netip.Addr, 0, len(resolved))
		for _, r := range resolved {
			ips = append(ips, r.Unmap())
		}
	}

	// Validate ALL resolved IPs before dialing ANY of them (blocks dual-homed / split-record SSRF bypasses).
	for _, ip := range ips {
		if err := IsMailBlockedIP(ip, opts.AllowPrivateIP, policy, isLiteral); err != nil {
			return nil, "", err
		}
	}

	dialFn := opts.DialContext
	if dialFn == nil {
		d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
		dialFn = d.DialContext
	}

	portStr := strconv.Itoa(port)
	var lastErr error
	for _, ip := range ips {
		target := net.JoinHostPort(ip.String(), portStr)
		dialCtx, cancel := context.WithTimeout(ctx, timeout)
		conn, dErr := dialFn(dialCtx, "tcp", target)
		cancel()
		if dErr == nil {
			return conn, canonHost, nil
		}
		lastErr = dErr
	}
	if lastErr == nil {
		lastErr = errors.New("failed to dial mail host")
	}
	return nil, "", lastErr
}

// BuildMailTLSConfig creates a TLS 1.2+ config pinned to the original canonical hostname for SNI and certificate verification.
func BuildMailTLSConfig(canonHost string, base *tls.Config) *tls.Config {
	var cfg *tls.Config
	if base != nil {
		cfg = base.Clone()
	} else {
		cfg = &tls.Config{}
	}
	cfg.ServerName = canonHost
	if cfg.MinVersion < tls.VersionTLS12 {
		cfg.MinVersion = tls.VersionTLS12
	}
	// Never allow skipping certificate verification on mail transports unless explicitly provided by tests via RootCAs.
	cfg.InsecureSkipVerify = false
	return cfg
}

// DialSafeTLS dials via DialSafeTCP and immediately performs a TLS 1.2+ handshake verifying the original hostname.
func DialSafeTLS(ctx context.Context, host string, port int, opts TCPDialOptions) (*tls.Conn, error) {
	rawConn, canonHost, err := DialSafeTCP(ctx, host, port, opts)
	if err != nil {
		return nil, err
	}
	tlsCfg := BuildMailTLSConfig(canonHost, opts.TLSConfig)
	tlsConn := tls.Client(rawConn, tlsCfg)

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	hsCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := tlsConn.HandshakeContext(hsCtx); err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("tls handshake with %s failed: %w", canonHost, err)
	}
	return tlsConn, nil
}
