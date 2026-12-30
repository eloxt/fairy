package model

import (
	"net/netip"
	"net/url"
	"strings"

	"github.com/eloxt/fairy/shared/protocol"
)

// LegacySSEMigrationDefaultNotice is the canonical V2.6 / V5.3 recovery guidance shown
// when an existing SSE MCP server was automatically disabled during migration.
const LegacySSEMigrationDefaultNotice = "已移除 SSE 连接方式，请确认服务端支持 Streamable HTTP 后重新测试并启用"

// LegacySSEMigrationDefaultNoticeText returns the localized recovery guidance for migrated SSE MCP servers.
func LegacySSEMigrationDefaultNoticeText() string {
	return T("conn.legacy_sse_notice")
}

// DefaultOAuthCallbackURL builds the unified fixed OAuth callback URL when server metadata is not yet loaded.
func DefaultOAuthCallbackURL(serverBaseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(serverBaseURL), "/")
	if base == "" {
		return "/v1/oauth/callback"
	}
	return base + "/v1/oauth/callback"
}

// IsLegacySSEMigrationNotice reports whether a disabled MCP server's LastError indicates
// automatic deactivation during V2.6 legacy SSE removal migration.
func IsLegacySSEMigrationNotice(lastError string) bool {
	trimmed := strings.TrimSpace(lastError)
	if trimmed == "" {
		return false
	}
	low := strings.ToLower(trimmed)
	return strings.Contains(low, "sse") || strings.Contains(low, "streamable http")
}

// FormatUserOAuthStatusMeta formats the inline status label next to a user OAuth connector's name
// per the final locked V5.3 user copy rules (consistently using "能力" instead of "工具"):
//   - Connected + account_label + truncated  -> "<account_label> · 已加载前 64 项能力"
//   - Connected + account_label              -> "<account_label>"
//   - Connected + no label + truncated       -> "已连接 · 已加载前 64 项能力"
//   - Connected + no label                   -> "已连接 · N 项能力"
//   - NeedsReauth / Error + account_label    -> "<account_label>"
//   - Not connected                          -> ""
func FormatUserOAuthStatusMeta(conn protocol.UserOAuthConnectorItemDTO) string {
	label := strings.TrimSpace(conn.AccountLabel)
	switch conn.Status {
	case protocol.OAuthStatusConnected:
		if label != "" {
			if conn.ToolsTruncated {
				return Tf("conn.cap_first_64_suffix", label)
			}
			return label
		}
		if conn.ToolsTruncated {
			return T("conn.cap_connected_64")
		}
		count := conn.ToolCount
		if count < 0 {
			count = 0
		}
		return TCount(count, "conn.cap_connected_count_one", "conn.cap_connected_count", count)
	case protocol.OAuthStatusNeedsReauth, protocol.OAuthStatusError:
		return label
	default:
		return ""
	}
}

// ParseScopesInput splits space-, comma-, or newline-separated OAuth scopes into a deduplicated slice.
func ParseScopesInput(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ','
	})
	if len(fields) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(fields))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		s := strings.TrimSpace(f)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

// FormatScopesInput joins OAuth scopes with single spaces for form editing.
func FormatScopesInput(scopes []string) string {
	if len(scopes) == 0 {
		return ""
	}
	return strings.Join(scopes, " ")
}

// ValidateMCPEndpointInput performs polite, consumer-friendly pre-validation of an MCP or OAuth URL
// aligned with V5.3 §4.3 (never leaking SSRF/RFC1918/169.254 jargon) and server ssrfguard boundaries.
func ValidateMCPEndpointInput(rawURL string, allowPrivateIP bool) string {
	raw, sErr := sanitizeRawURLInput(rawURL)
	if sErr != nil {
		return sErr.Error()
	}
	if raw == "" {
		if allowPrivateIP {
			return T("conn.mcp_url_empty")
		}
		return T("conn.mcp_url_empty_https")
	}
	u, err := url.Parse(raw)
	if err != nil || strings.TrimSpace(u.Hostname()) == "" {
		if allowPrivateIP {
			return T("conn.mcp_url_invalid_private")
		}
		return T("conn.mcp_url_invalid_https")
	}
	if u.User != nil {
		return T("conn.url_blocked")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := normalizeURLHost(u.Hostname())
	if scheme != "https" && scheme != "http" {
		if allowPrivateIP {
			return T("conn.mcp_url_invalid_private")
		}
		return T("conn.mcp_url_invalid_https")
	}
	if portErr := validateURLPort(u, allowPrivateIP, false); portErr != nil {
		return portErr.Error()
	}
	if isAlwaysBlockedHostname(host) {
		return T("conn.url_blocked")
	}
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		if addr.Zone() != "" || isAlwaysBlockedAddr(addr.Unmap()) {
			return T("conn.url_blocked")
		}
		unmapped := addr.Unmap()
		if !allowPrivateIP && isAllowedPrivateAddr(unmapped) {
			return T("conn.mcp_url_private_unchecked")
		}
		if scheme == "http" {
			if !allowPrivateIP {
				return T("conn.mcp_url_private_unchecked")
			}
			if !isAllowedPrivateAddr(unmapped) {
				return T("conn.url_https_public")
			}
		}
		return ""
	}

	// Hostname (non-IP literal)
	if !allowPrivateIP {
		if scheme == "http" || isAllowedPrivateHostname(host) {
			return T("conn.mcp_url_private_unchecked")
		}
		return ""
	}
	if scheme == "http" && !isAllowedPrivateHostname(host) {
		return T("conn.url_https_public")
	}
	return ""
}
