package ssrfguard

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

const (
	DefaultRequestTimeout        = 20 * time.Second
	DefaultDialTimeout           = 5 * time.Second
	DefaultTLSHandshakeTimeout   = 5 * time.Second
	DefaultResponseHeaderTimeout = 15 * time.Second
	DefaultMaxResponseBytes      = 2 << 20 // 2 MiB

	ModeStrict           = protocol.OutboundSSRFModeStrict
	ModeTransparentProxy = protocol.OutboundSSRFModeTransparentProxy
	ModeBasic            = protocol.OutboundSSRFModeBasic

	DefaultFakeIPCIDRs = protocol.DefaultOutboundSSRFFakeIPCIDRs
	MaxFakeIPCIDRCount = 16

	MsgBlockedSecurity      = "出于安全限制，不允许访问该地址或端口"
	MsgPrivateNotAllowed    = "未勾选「允许访问本地或内网地址」时，仅支持公网 https:// 地址"
	MsgPublicMustHTTPS      = "公网地址请使用 https://"
	MsgInvalidURL           = "连接地址格式无效，请检查后重试"
	MsgRedirectDisallowed   = "出于安全限制，不允许跟随地址重定向"
	MsgBlockedSecurityEn    = "Access to this address or port is blocked for security reasons"
	MsgPrivateNotAllowedEn  = "Only public https:// addresses are allowed unless local/private network access is enabled"
	MsgPublicMustHTTPSEn    = "Public addresses must use https://"
	MsgInvalidURLEn         = "Invalid URL format; please check and try again"
	MsgRedirectDisallowedEn = "Following URL redirects is disallowed for security reasons"
)

var (
	ErrSSRFBlocked        = errors.New("outbound request blocked by SSRF protection")
	ErrResponseTooLarge   = errors.New("remote response exceeded size limit")
	ErrRedirectDisallowed = errors.New("redirects are disallowed")
)

// OutboundPolicy is an immutable snapshot of the runtime outbound SSRF protection tier and Fake-IP CIDRs.
type OutboundPolicy struct {
	Mode           protocol.OutboundSSRFMode
	FakeIPCIDRsRaw string
	FakeIPPrefixes []netip.Prefix
}

func (p OutboundPolicy) clone() OutboundPolicy {
	cp := p
	if len(p.FakeIPPrefixes) > 0 {
		cp.FakeIPPrefixes = append([]netip.Prefix(nil), p.FakeIPPrefixes...)
	}
	return cp
}

var (
	defaultFakeIPPrefixes = mustParsePrefixes("198.18.0.0/15", "fc00::/18")
	globalPolicy          atomic.Pointer[OutboundPolicy]
	globalPolicyGen       atomic.Uint64
)

// DefaultOutboundPolicy returns the default strict outbound SSRF policy with standard Fake-IP CIDRs.
func DefaultOutboundPolicy() OutboundPolicy {
	return OutboundPolicy{
		Mode:           ModeStrict,
		FakeIPCIDRsRaw: DefaultFakeIPCIDRs,
		FakeIPPrefixes: append([]netip.Prefix(nil), defaultFakeIPPrefixes...),
	}
}

// GetGlobalPolicy atomically reads the active runtime outbound SSRF policy snapshot.
func GetGlobalPolicy() OutboundPolicy {
	if p := globalPolicy.Load(); p != nil {
		return p.clone()
	}
	return DefaultOutboundPolicy()
}

// SetGlobalPolicy atomically replaces the runtime outbound SSRF policy snapshot for all outbound paths
// and increments the policy generation counter so long-lived HTTP clients rotate idle connection pools.
func SetGlobalPolicy(p OutboundPolicy) {
	norm := normalizePolicy(p)
	globalPolicy.Store(&norm)
	globalPolicyGen.Add(1)
}

// NewOutboundPolicy validates mode and rawCIDRs and builds a canonical immutable OutboundPolicy.
func NewOutboundPolicy(mode protocol.OutboundSSRFMode, rawCIDRs string) (OutboundPolicy, error) {
	m := protocol.OutboundSSRFMode(strings.ToLower(strings.TrimSpace(string(mode))))
	if m == "" {
		m = ModeStrict
	}
	if !m.IsValid() {
		return OutboundPolicy{}, errors.New("无效的出站安全策略，仅支持 strict、transparent_proxy 或 basic")
	}
	cidrInput := strings.TrimSpace(rawCIDRs)
	if cidrInput == "" {
		cidrInput = DefaultFakeIPCIDRs
	}
	prefixes, canonical, err := ParseAndValidateFakeIPCIDRs(cidrInput)
	if err != nil {
		return OutboundPolicy{}, err
	}
	return OutboundPolicy{
		Mode:           m,
		FakeIPCIDRsRaw: canonical,
		FakeIPPrefixes: prefixes,
	}, nil
}

func normalizePolicy(p OutboundPolicy) OutboundPolicy {
	m := protocol.OutboundSSRFMode(strings.ToLower(strings.TrimSpace(string(p.Mode))))
	if !m.IsValid() {
		m = ModeStrict
	}
	prefixes := p.FakeIPPrefixes
	raw := strings.TrimSpace(p.FakeIPCIDRsRaw)
	if len(prefixes) == 0 {
		if raw != "" {
			if parsed, canonical, err := ParseAndValidateFakeIPCIDRs(raw); err == nil && len(parsed) > 0 {
				prefixes = parsed
				raw = canonical
			}
		}
		if len(prefixes) == 0 {
			prefixes = append([]netip.Prefix(nil), defaultFakeIPPrefixes...)
			raw = DefaultFakeIPCIDRs
		}
	} else {
		prefixes = append([]netip.Prefix(nil), prefixes...)
		if raw == "" {
			parts := make([]string, 0, len(prefixes))
			for _, pf := range prefixes {
				parts = append(parts, pf.Masked().String())
			}
			raw = strings.Join(parts, ", ")
		}
	}
	return OutboundPolicy{
		Mode:           m,
		FakeIPCIDRsRaw: raw,
		FakeIPPrefixes: prefixes,
	}
}

func effectivePolicy(opts Options) OutboundPolicy {
	if opts.Policy != nil {
		return normalizePolicy(*opts.Policy)
	}
	return GetGlobalPolicy()
}

type forbiddenOverlapRule struct {
	prefix netip.Prefix
	label  string
}

// forbiddenFakeIPOverlapPrefixes lists permanently dangerous ranges that a custom Fake-IP CIDR
// MUST NEVER intersect with (checked via prefix.Overlaps). Note: 0.0.0.0/0 and ::/0 are explicitly
// rejected by prefix bit-length validation (Bits() < 8) before overlap checks.
var forbiddenFakeIPOverlapPrefixes = []forbiddenOverlapRule{
	{netip.MustParsePrefix("0.0.0.0/8"), "未指定网段 0.0.0.0/8"},
	{netip.MustParsePrefix("127.0.0.0/8"), "本机回环网段 127.0.0.0/8"},
	{netip.MustParsePrefix("::1/128"), "IPv6 本机回环地址 ::1/128"},
	{netip.MustParsePrefix("::/96"), "IPv4 兼容 IPv6 网段 ::/96"},
	{netip.MustParsePrefix("::ffff:0:0/96"), "IPv4 映射 IPv6 网段 ::ffff:0:0/96"},
	{netip.MustParsePrefix("169.254.0.0/16"), "云元数据与链路本地网段 169.254.0.0/16"},
	{netip.MustParsePrefix("100.100.100.200/32"), "阿里云元数据地址 100.100.100.200/32"},
	{netip.MustParsePrefix("fd00:ec2::254/128"), "AWS IPv6 元数据地址 fd00:ec2::254/128"},
	{netip.MustParsePrefix("fd20:ce::254/128"), "GCP IPv6 元数据地址 fd20:ce::254/128"},
	{netip.MustParsePrefix("fe80::/10"), "IPv6 链路本地网段 fe80::/10"},
	{netip.MustParsePrefix("64:ff9b::/96"), "IPv6 NAT64 过渡网段 64:ff9b::/96"},
	{netip.MustParsePrefix("64:ff9b:1::/48"), "IPv6 本地 NAT64 过渡网段 64:ff9b:1::/48"},
	{netip.MustParsePrefix("2002::/16"), "IPv6 6to4 过渡网段 2002::/16"},
	{netip.MustParsePrefix("2001::/32"), "IPv6 Teredo 过渡网段 2001::/32"},
	{netip.MustParsePrefix("100::/64"), "IPv6 丢弃网段 100::/64"},
	{netip.MustParsePrefix("224.0.0.0/4"), "IPv4 组播网段 224.0.0.0/4"},
	{netip.MustParsePrefix("ff00::/8"), "IPv6 组播网段 ff00::/8"},
	{netip.MustParsePrefix("240.0.0.0/4"), "IPv4 保留网段 240.0.0.0/4"},
	{netip.MustParsePrefix("255.255.255.255/32"), "IPv4 广播地址 255.255.255.255/32"},
}

// ParseAndValidateFakeIPCIDRs parses a comma- or newline-separated CIDR list and enforces strict
// security boundaries: non-empty, max 16 entries, valid canonical CIDRs, no wildcard/overly-broad
// masks (< /8), and zero overlap with loopback, link-local, cloud metadata, multicast, or transition ranges.
func ParseAndValidateFakeIPCIDRs(raw string) ([]netip.Prefix, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, "", errors.New("代理 Fake-IP 网段不能为空")
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\r", "\n")
	var tokens []string
	for _, line := range strings.Split(normalized, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		for _, part := range strings.Split(line, ",") {
			tok := strings.TrimSpace(part)
			if tok == "" {
				return nil, "", errors.New("代理 Fake-IP 网段包含空项，请使用英文逗号分隔有效 CIDR")
			}
			tokens = append(tokens, tok)
		}
	}
	if len(tokens) == 0 {
		return nil, "", errors.New("代理 Fake-IP 网段不能为空")
	}
	if len(tokens) > MaxFakeIPCIDRCount {
		return nil, "", fmt.Errorf("最多支持配置 %d 个代理 Fake-IP 网段", MaxFakeIPCIDRCount)
	}

	prefixes := make([]netip.Prefix, 0, len(tokens))
	canonical := make([]string, 0, len(tokens))
	seen := make(map[string]struct{}, len(tokens))
	for _, tok := range tokens {
		p, err := netip.ParsePrefix(tok)
		if err != nil {
			return nil, "", fmt.Errorf("无效的 CIDR 网段 %q，请填写标准格式（例如 198.18.0.0/15 或 fc00::/18）", tok)
		}
		if p.Addr().Is4In6() {
			return nil, "", fmt.Errorf("不支持 IPv4 映射 IPv6 网段 %q，请直接填写标准 IPv4 CIDR", tok)
		}
		p = p.Masked()
		if p.Bits() == 0 {
			return nil, "", fmt.Errorf("不允许配置全网通配网段 %q（0.0.0.0/0 或 ::/0）", tok)
		}
		if p.Bits() < 8 {
			return nil, "", fmt.Errorf("网段 %q 掩码过宽（最小允许 /8），存在安全风险", tok)
		}
		for _, rule := range forbiddenFakeIPOverlapPrefixes {
			if p.Overlaps(rule.prefix) {
				return nil, "", fmt.Errorf("网段 %q 与禁止放行的危险网段存在交集（%s）", tok, rule.label)
			}
		}
		key := p.String()
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		prefixes = append(prefixes, p)
		canonical = append(canonical, key)
	}
	return prefixes, strings.Join(canonical, ", "), nil
}

type blockedError struct {
	userMsg    string
	adminMsg   string
	adminMsgEn string
	detail     string
}

func (e *blockedError) Error() string {
	if e.detail != "" {
		return fmt.Sprintf("%s: %s (%s)", ErrSSRFBlocked.Error(), e.userMsg, e.detail)
	}
	return fmt.Sprintf("%s: %s", ErrSSRFBlocked.Error(), e.userMsg)
}

func (e *blockedError) Unwrap() error {
	return ErrSSRFBlocked
}

func newBlockedError(userMsg, detail string) error {
	return &blockedError{userMsg: userMsg, detail: detail}
}

func fakeIPStrictAdminMessage(ip netip.Addr) string {
	addrHint := "198.18.x.x"
	if ip.Unmap().Is6() {
		addrHint = "fc00::/18"
	}
	return fmt.Sprintf("目标域名解析到了代理保留地址（%s）。如部署了透明代理（Fake-IP，如 sing-box / Clash / Mihomo），可前往「管理后台 → 系统 → 出站网络防护」切换为「兼容透明代理（Fake-IP）」", addrHint)
}

func fakeIPStrictAdminMessageEn(ip netip.Addr) string {
	addrHint := "198.18.x.x"
	if ip.Unmap().Is6() {
		addrHint = "fc00::/18"
	}
	return fmt.Sprintf("The target domain resolved to a proxy reserved address (%s). If you are running a transparent proxy (Fake-IP such as sing-box / Clash / Mihomo), switch to \"Transparent Proxy (Fake-IP)\" under Admin -> System -> Outbound Network Protection.", addrHint)
}

func translateUserMsgEn(zh string) string {
	switch zh {
	case MsgBlockedSecurity:
		return MsgBlockedSecurityEn
	case MsgPrivateNotAllowed:
		return MsgPrivateNotAllowedEn
	case MsgPublicMustHTTPS:
		return MsgPublicMustHTTPSEn
	case MsgInvalidURL:
		return MsgInvalidURLEn
	case MsgRedirectDisallowed:
		return MsgRedirectDisallowedEn
	default:
		return MsgBlockedSecurityEn
	}
}

// UserMessage returns a sanitized, user-facing Chinese message for an SSRF block error
// without exposing internal IPs, ports, or technical jargon such as "SSRF"/"RFC1918"/"169.254".
func UserMessage(err error) string {
	return UserMessageForLocale(err, protocol.DefaultLocale)
}

// UserMessageForLocale returns a sanitized, user-facing SSRF block message localized for locale ("zh-CN" or "en").
func UserMessageForLocale(err error, locale string) string {
	if err == nil {
		return ""
	}
	isEn := protocol.IsEnglishLocale(locale)
	var be *blockedError
	if errors.As(err, &be) && strings.TrimSpace(be.userMsg) != "" {
		if isEn {
			return translateUserMsgEn(be.userMsg)
		}
		return be.userMsg
	}
	if errors.Is(err, ErrRedirectDisallowed) {
		if isEn {
			return MsgRedirectDisallowedEn
		}
		return MsgRedirectDisallowed
	}
	if errors.Is(err, ErrSSRFBlocked) {
		if isEn {
			return MsgBlockedSecurityEn
		}
		return MsgBlockedSecurity
	}
	return ""
}

// AdminMessage returns an admin-facing diagnostic Chinese message for an SSRF block error.
// When a strict-mode DNS lookup hits a transparent proxy Fake-IP range, this includes explicit
// guidance to switch to transparent_proxy mode; for all other blocks it falls back to UserMessage.
func AdminMessage(err error) string {
	return AdminMessageForLocale(err, protocol.DefaultLocale)
}

// AdminMessageForLocale returns an admin-facing diagnostic SSRF block message localized for locale ("zh-CN" or "en").
func AdminMessageForLocale(err error, locale string) string {
	if err == nil {
		return ""
	}
	var be *blockedError
	if errors.As(err, &be) {
		if protocol.IsEnglishLocale(locale) && strings.TrimSpace(be.adminMsgEn) != "" {
			return be.adminMsgEn
		}
		if !protocol.IsEnglishLocale(locale) && strings.TrimSpace(be.adminMsg) != "" {
			return be.adminMsg
		}
	}
	return UserMessageForLocale(err, locale)
}

type LookupNetIPFunc func(ctx context.Context, network, host string) ([]netip.Addr, error)

// Options controls outbound SSRF enforcement.
type Options struct {
	// AllowPrivate permits accessing allowed private/local IP ranges (loopback, RFC1918, ULA, CGNAT).
	// Even when true, IsAlwaysBlockedIP (cloud metadata, link-local, unspecified, multicast, reserved)
	// and all 22 sensitive infrastructure ports remain permanently blocked.
	AllowPrivate bool

	// AllowHTTPForPrivate permits plaintext http:// ONLY when AllowPrivate is also true AND
	// 100% of resolved IPs (len > 0) belong to IsAllowedPrivateIP. Public IPs under http://
	// are rejected with MsgPublicMustHTTPS.
	AllowHTTPForPrivate bool

	// AllowInsecureHTTP permits plaintext http:// for any allowed target (including public hosts).
	// Reserved for web_fetch (public web pages); web_search (Exa), MCP, and OAuth MUST keep this false.
	AllowInsecureHTTP bool

	// AllowFakeIPBenchmarkNet (OPS-3) allows DNS-resolved 198.18.0.0/15 Fake-IP gateway addresses
	// while STILL strictly rejecting literal 198.18.x.x hostnames and all RFC1918/loopback/CGNAT/metadata IPs.
	AllowFakeIPBenchmarkNet bool

	// DisableProxy ignores HTTP_PROXY/HTTPS_PROXY and forces direct dialing through DialContext DNS Pinning.
	DisableProxy bool

	// Policy optionally overrides the process-wide global OutboundPolicy (primarily for isolated tests).
	// When nil, every validation and dial dynamically reads GetGlobalPolicy() without locking.
	Policy *OutboundPolicy

	Timeout               time.Duration
	DialTimeout           time.Duration
	TLSHandshakeTimeout   time.Duration
	ResponseHeaderTimeout time.Duration
	Resolver              LookupNetIPFunc
	ProxyFunc             func(*http.Request) (*url.URL, error)
	TLSClientConfig       *tls.Config
}

// RedirectSafeOptions configures NewRedirectSafeHTTPClient (used by web_fetch).
type RedirectSafeOptions struct {
	Options
	MaxRedirects int // defaults to 5
}

var fakeIPBenchmarkPrefix = netip.MustParsePrefix("198.18.0.0/15")

// cloudMetadataPrefixes are cloud instance metadata and link-local ranges permanently blocked.
var cloudMetadataPrefixes = mustParsePrefixes(
	"169.254.0.0/16",      // IPv4 link-local & AWS/GCP/Azure IMDS
	"100.100.100.200/32",  // Alibaba Cloud ECS IMDS (lies inside CGNAT 100.64.0.0/10)
	"fe80::/10",           // IPv6 link-local
	"fd00:ec2::254/128",   // AWS IPv6 IMDS
	"fd20:ce::254/128",    // GCP IPv6 IMDS
)

var (
	ipv4CompatiblePrefix = netip.MustParsePrefix("::/96")
	ipv6LoopbackAddr     = netip.MustParseAddr("::1")
)

// alwaysBlockedPrefixes are permanently blocked regardless of AllowPrivate or OutboundSSRFMode.
var alwaysBlockedPrefixes = mustParsePrefixes(
	"169.254.0.0/16",      // IPv4 link-local & cloud metadata
	"100.100.100.200/32",  // Alibaba Cloud IMDS
	"fe80::/10",           // IPv6 link-local
	"fd00:ec2::254/128",   // AWS IPv6 IMDS
	"fd20:ce::254/128",    // GCP IPv6 IMDS
	"0.0.0.0/8",           // IPv4 unspecified / this-network
	"::/128",              // IPv6 unspecified
	"::/96",               // IPv4-compatible IPv6 (explicitly excludes ::1 loopback in IsAlwaysBlockedIP)
	"64:ff9b::/96",        // NAT64 well-known prefix (RFC 6052)
	"64:ff9b:1::/48",      // Local-Use NAT64 prefix (RFC 8215)
	"2002::/16",           // 6to4 transition prefix
	"2001::/32",           // Teredo transition prefix
	"100::/64",            // Discard-Only prefix (RFC 6666)
	"224.0.0.0/4",         // IPv4 multicast
	"ff00::/8",            // IPv6 multicast
	"240.0.0.0/4",         // IPv4 reserved
	"255.255.255.255/32",  // IPv4 broadcast
)

// allowedPrivatePrefixes are private/local ranges permitted ONLY when AllowPrivate == true
// (after IsAlwaysBlockedIP has already excluded 100.100.100.200/32 and fd00:ec2::254/128).
var allowedPrivatePrefixes = mustParsePrefixes(
	"127.0.0.0/8",   // IPv4 loopback
	"::1/128",       // IPv6 loopback
	"10.0.0.0/8",    // RFC 1918
	"172.16.0.0/12", // RFC 1918
	"192.168.0.0/16", // RFC 1918
	"fc00::/7",      // IPv6 ULA (fd00:ec2::254 excluded by IsAlwaysBlockedIP)
	"100.64.0.0/10", // CGNAT / Tailscale (100.100.100.200 excluded by IsAlwaysBlockedIP)
)

// IsCloudMetadataIP reports whether ip targets a cloud instance metadata or link-local endpoint
// (IPv4 link-local 169.254.0.0/16, Alibaba Cloud IMDS 100.100.100.200/32, IPv6 link-local fe80::/10,
// or AWS IPv6 IMDS fd00:ec2::254), which MUST remain blocked even when AllowPrivate is enabled.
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

// IsAlwaysBlockedIP reports whether ip is permanently blocked regardless of AllowPrivate.
// This covers invalid/zoned IPs, cloud metadata (including Alibaba Cloud 100.100.100.200/32),
// link-local, unspecified, multicast, reserved, and broadcast ranges (including IPv4-mapped IPv6).
func IsAlwaysBlockedIP(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return true
	}
	ip = ip.Unmap()
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, p := range alwaysBlockedPrefixes {
		if p == ipv4CompatiblePrefix && ip == ipv6LoopbackAddr {
			continue
		}
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// IsAllowedPrivateIP reports whether ip falls into the explicitly allowed private/local ranges
// when AllowPrivate is enabled, strictly excluding all permanently blocked ranges.
func IsAllowedPrivateIP(ip netip.Addr) bool {
	if IsAlwaysBlockedIP(ip) {
		return false
	}
	ip = ip.Unmap()
	for _, p := range allowedPrivatePrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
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

// sensitiveBlockedPorts are 22 high-risk infrastructure ports permanently blocked
// regardless of AllowPrivate (21 V2.2 ports + 2379 etcd).
var sensitiveBlockedPorts = map[int]struct{}{
	22: {}, 23: {}, 25: {}, 53: {}, 110: {}, 135: {}, 139: {}, 143: {}, 445: {},
	1433: {}, 1521: {}, 2375: {}, 2376: {}, 2379: {}, 3306: {}, 3389: {}, 5432: {}, 6379: {},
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
	if IsAlwaysBlockedIP(ip) {
		return true
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() {
		return true
	}
	for _, p := range blockedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func matchesAnyPrefix(ip netip.Addr, prefixes []netip.Prefix) bool {
	if !ip.IsValid() {
		return false
	}
	u := ip.Unmap()
	for _, p := range prefixes {
		if p.Contains(u) {
			return true
		}
	}
	return false
}

func validateAlwaysBlockedHost(host string) error {
	lower := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if lower == "metadata.google.internal" || strings.HasSuffix(lower, ".metadata.google.internal") ||
		lower == "metadata.goog" || strings.HasSuffix(lower, ".metadata.goog") ||
		lower == "metadata.aws.internal" || lower == "instance-data" || lower == "instance-data.ec2.internal" {
		slog.Warn("ssrfguard blocked metadata hostname", "host", host)
		return newBlockedError(MsgBlockedSecurity, "metadata host blocked")
	}
	if isNonCanonicalIPv4Host(lower) {
		slog.Warn("ssrfguard blocked non-canonical IPv4 host", "host", host)
		return newBlockedError(MsgBlockedSecurity, "non-canonical IPv4 host blocked")
	}
	if ip, err := netip.ParseAddr(lower); err == nil {
		if IsAlwaysBlockedIP(ip) {
			slog.Warn("ssrfguard blocked permanent-deny IP", "ip", ip.String())
			return newBlockedError(MsgBlockedSecurity, "permanently blocked ip")
		}
	}
	return nil
}

// ValidateURL performs static validation of scheme, userinfo, hostname, literal IP, and port
// under the active OutboundPolicy (strict | transparent_proxy | basic) and per-request opts.
func ValidateURL(rawURL string, opts Options) (*url.URL, error) {
	policy := effectivePolicy(opts)
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil, newBlockedError(MsgInvalidURL, "empty url")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, newBlockedError(MsgInvalidURL, "invalid url")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	switch scheme {
	case "https":
		// always allowed
	case "http":
		if policy.Mode != ModeBasic && !opts.AllowInsecureHTTP && !(opts.AllowPrivate && opts.AllowHTTPForPrivate) {
			return nil, newBlockedError(MsgPrivateNotAllowed, "only https:// endpoints are permitted")
		}
	default:
		return nil, newBlockedError(MsgInvalidURL, fmt.Sprintf("unsupported scheme %q", u.Scheme))
	}
	if u.User != nil {
		return nil, newBlockedError(MsgBlockedSecurity, "embedded URL credentials are forbidden")
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil, newBlockedError(MsgInvalidURL, "missing hostname")
	}

	if err := validatePort(u, scheme, opts, policy); err != nil {
		return nil, err
	}
	if err := validateAlwaysBlockedHost(host); err != nil {
		return nil, err
	}

	if policy.Mode != ModeBasic {
		if !opts.AllowPrivate {
			if err := validatePublicHost(host); err != nil {
				return nil, err
			}
		} else if scheme == "http" && !opts.AllowInsecureHTTP {
			// When AllowPrivate && AllowHTTPForPrivate, reject literal non-private (public) IPs statically.
			lower := strings.TrimSuffix(strings.ToLower(host), ".")
			if ip, parseErr := netip.ParseAddr(lower); parseErr == nil {
				if !IsAllowedPrivateIP(ip) {
					return nil, newBlockedError(MsgPublicMustHTTPS, "public ip over http")
				}
			}
		}
	}
	return u, nil
}

func validatePort(u *url.URL, scheme string, opts Options, policy OutboundPolicy) error {
	rawPort := strings.TrimSpace(u.Port())
	if rawPort == "" {
		return nil
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 {
		return newBlockedError(MsgInvalidURL, fmt.Sprintf("invalid port %q", rawPort))
	}
	// Permanently block all 22 high-risk infrastructure ports regardless of AllowPrivate or OutboundSSRFMode.
	if _, blocked := sensitiveBlockedPorts[port]; blocked {
		slog.Warn("ssrfguard blocked high-risk infrastructure port", "port", port, "mode", policy.Mode)
		return newBlockedError(MsgBlockedSecurity, fmt.Sprintf("port %d is blocked", port))
	}
	if port == 443 {
		return nil
	}
	if port == 80 && (opts.AllowPrivate || policy.Mode == ModeBasic || (scheme == "http" && opts.AllowInsecureHTTP)) {
		return nil
	}
	if port < 1024 {
		slog.Warn("ssrfguard blocked privileged port", "port", port, "mode", policy.Mode)
		return newBlockedError(MsgBlockedSecurity, fmt.Sprintf("privileged port %d is blocked", port))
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
		strings.HasSuffix(lower, ".localhost") ||
		strings.HasSuffix(lower, ".local") ||
		strings.HasSuffix(lower, ".internal") {
		return newBlockedError(MsgPrivateNotAllowed, fmt.Sprintf("host %q is not allowed", host))
	}
	if ip, err := netip.ParseAddr(lower); err == nil {
		if IsAlwaysBlockedIP(ip) {
			slog.Warn("ssrfguard blocked permanent-deny IP", "ip", ip.String())
			return newBlockedError(MsgBlockedSecurity, "permanently blocked ip")
		}
		if IsBlockedIP(ip) {
			return newBlockedError(MsgPrivateNotAllowed, "private ip blocked")
		}
	}
	return nil
}

func checkResolvedIP(rawIP netip.Addr, host, scheme string, isLiteral bool, opts Options, policy OutboundPolicy) (netip.Addr, error) {
	if IsAlwaysBlockedIP(rawIP) {
		slog.Warn("ssrfguard blocked permanently denied resolved IP", "host", host, "ip", rawIP.String(), "mode", policy.Mode)
		return netip.Addr{}, newBlockedError(MsgBlockedSecurity, "permanently blocked ip")
	}
	ip := rawIP.Unmap()
	if policy.Mode == ModeBasic {
		return ip, nil
	}
	if !opts.AllowPrivate && IsBlockedIP(ip) {
		allowedByFakeIP := false
		if !isLiteral {
			if policy.Mode == ModeTransparentProxy && matchesAnyPrefix(ip, policy.FakeIPPrefixes) {
				allowedByFakeIP = true
			} else if opts.AllowFakeIPBenchmarkNet && fakeIPBenchmarkPrefix.Contains(ip) {
				allowedByFakeIP = true
			}
		}
		if !allowedByFakeIP {
			if !isLiteral && policy.Mode == ModeStrict && (matchesAnyPrefix(ip, defaultFakeIPPrefixes) || matchesAnyPrefix(ip, policy.FakeIPPrefixes)) {
				slog.Warn("ssrfguard blocked DNS-resolved Fake-IP in strict mode; if transparent proxy (sing-box/Clash/Mihomo) is enabled, switch to transparent_proxy in Admin -> System -> Outbound Network Protection",
					"host", host, "ip", ip.String(), "mode", policy.Mode)
				return netip.Addr{}, &blockedError{
					userMsg:    MsgPrivateNotAllowed,
					adminMsg:   fakeIPStrictAdminMessage(ip),
					adminMsgEn: fakeIPStrictAdminMessageEn(ip),
					detail:     "fake-ip blocked in strict mode",
				}
			}
			return netip.Addr{}, newBlockedError(MsgPrivateNotAllowed, "private ip blocked")
		}
	}
	if strings.EqualFold(scheme, "http") && !opts.AllowInsecureHTTP {
		if !opts.AllowPrivate || !opts.AllowHTTPForPrivate {
			return netip.Addr{}, newBlockedError(MsgPrivateNotAllowed, "http not allowed")
		}
		if !IsAllowedPrivateIP(ip) {
			return netip.Addr{}, newBlockedError(MsgPublicMustHTTPS, "http only allowed for private ip")
		}
	}
	return ip, nil
}

// ResolveAndCheckHost resolves all IPs for host and verifies none violate opts (assuming https scheme).
func ResolveAndCheckHost(ctx context.Context, host string, opts Options) ([]netip.Addr, error) {
	return ResolveAndCheckHostForScheme(ctx, host, "https", opts)
}

// ResolveAndCheckHostForScheme resolves all IPs for host and verifies every resolved IP against
// opts, scheme, and the active OutboundPolicy (strict | transparent_proxy | basic).
func ResolveAndCheckHostForScheme(ctx context.Context, host, scheme string, opts Options) ([]netip.Addr, error) {
	policy := effectivePolicy(opts)
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, newBlockedError(MsgInvalidURL, "empty host")
	}
	if err := validateAlwaysBlockedHost(host); err != nil {
		return nil, err
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		checked, checkErr := checkResolvedIP(ip, host, scheme, true, opts, policy)
		if checkErr != nil {
			return nil, checkErr
		}
		return []netip.Addr{checked}, nil
	}
	if !opts.AllowPrivate && policy.Mode != ModeBasic {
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
		return nil, newBlockedError(MsgInvalidURL, "resolved to no IP addresses")
	}
	verified := make([]netip.Addr, 0, len(ips))
	for _, rawIP := range ips {
		checked, checkErr := checkResolvedIP(rawIP, host, scheme, false, opts, policy)
		if checkErr != nil {
			return nil, checkErr
		}
		verified = append(verified, checked)
	}
	return verified, nil
}

type proxyCtxKey struct{}
type schemeCtxKey struct{}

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

	newTransport := func() *http.Transport {
		var tlsCfg *tls.Config
		if opts.TLSClientConfig != nil {
			tlsCfg = opts.TLSClientConfig.Clone()
		}
		return &http.Transport{
			Proxy:                 proxyFn,
			TLSHandshakeTimeout:   opts.TLSHandshakeTimeout,
			ResponseHeaderTimeout: opts.ResponseHeaderTimeout,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          32,
			IdleConnTimeout:       60 * time.Second,
			TLSClientConfig:       tlsCfg,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				// When dialing a configured Homelab proxy, the target URL has already been
				// validated & DNS-checked in safeRoundTripper before delegating to Transport.
				if allowedProxyAddr, ok := ctx.Value(proxyCtxKey{}).(string); ok && allowedProxyAddr != "" && addr == allowedProxyAddr {
					return dialer.DialContext(ctx, network, addr)
				}

				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, newBlockedError(MsgInvalidURL, fmt.Sprintf("invalid dial address %q", addr))
				}
				scheme, _ := ctx.Value(schemeCtxKey{}).(string)
				if scheme == "" {
					scheme = "https"
				}
				// Single-resolution DNS Pinning: resolve once, validate 100% of IPs against scheme & opts,
				// and dial the verified IP literal directly (zero TOCTOU window).
				ips, err := ResolveAndCheckHostForScheme(ctx, host, scheme, opts)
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
					lastErr = newBlockedError(MsgBlockedSecurity, "no reachable verified IP")
				}
				return nil, lastErr
			},
		}
	}

	rt := &safeRoundTripper{
		opts:         opts,
		proxyFn:      proxyFn,
		newTransport: newTransport,
		transport:    newTransport(),
		policyGen:    globalPolicyGen.Load(),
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
// MaxRedirects (default 5) redirects while re-running ValidateURL + ResolveAndCheckHostForScheme on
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
			if _, err := ResolveAndCheckHostForScheme(req.Context(), req.URL.Hostname(), req.URL.Scheme, opts.Options); err != nil {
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
	if rt == nil {
		return
	}
	rt.mu.RLock()
	tr := rt.transport
	rt.mu.RUnlock()
	if tr != nil {
		tr.CloseIdleConnections()
	}
}

type safeRoundTripper struct {
	opts         Options
	proxyFn      func(*http.Request) (*url.URL, error)
	newTransport func() *http.Transport

	mu        sync.RWMutex
	transport *http.Transport
	policyGen uint64
}

func (rt *safeRoundTripper) currentTransport() *http.Transport {
	if rt.opts.Policy != nil {
		rt.mu.RLock()
		tr := rt.transport
		rt.mu.RUnlock()
		return tr
	}
	curGen := globalPolicyGen.Load()
	rt.mu.RLock()
	if rt.policyGen == curGen && rt.transport != nil {
		tr := rt.transport
		rt.mu.RUnlock()
		return tr
	}
	rt.mu.RUnlock()

	rt.mu.Lock()
	curGen = globalPolicyGen.Load()
	if rt.policyGen == curGen && rt.transport != nil {
		tr := rt.transport
		rt.mu.Unlock()
		return tr
	}
	old := rt.transport
	fresh := rt.newTransport()
	rt.transport = fresh
	rt.policyGen = curGen
	rt.mu.Unlock()

	if old != nil {
		old.CloseIdleConnections()
	}
	return fresh
}

func (rt *safeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, newBlockedError(MsgInvalidURL, "nil request")
	}
	if _, err := ValidateURL(req.URL.String(), rt.opts); err != nil {
		return nil, err
	}

	ctx := context.WithValue(req.Context(), schemeCtxKey{}, strings.ToLower(req.URL.Scheme))

	// Determine if the request will route through a configured outbound proxy.
	var proxyURL *url.URL
	if rt.proxyFn != nil {
		var err error
		proxyURL, err = rt.proxyFn(req)
		if err != nil {
			return nil, err
		}
	}

	if proxyURL != nil {
		// When using a proxy, DialContext dials the proxy rather than the target host directly;
		// pre-flight DNS verification runs here BEFORE contacting the proxy.
		if _, err := ResolveAndCheckHostForScheme(ctx, req.URL.Hostname(), req.URL.Scheme, rt.opts); err != nil {
			return nil, err
		}
		proxyHostPort := proxyURL.Host
		if _, _, splitErr := net.SplitHostPort(proxyHostPort); splitErr != nil {
			defaultPort := "80"
			if strings.EqualFold(proxyURL.Scheme, "https") {
				defaultPort = "443"
			}
			proxyHostPort = net.JoinHostPort(proxyURL.Hostname(), defaultPort)
		}
		ctx = context.WithValue(ctx, proxyCtxKey{}, proxyHostPort)
	}
	// When not using a proxy, DNS resolution happens exactly once inside DialContext
	// (single-resolution DNS Pinning with zero TOCTOU window).

	return rt.currentTransport().RoundTrip(req.Clone(ctx))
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
