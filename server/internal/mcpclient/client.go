package mcpclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	MaxDiscoveredTools    = 64
	maxDiscoveryScanTools = 512
	MaxToolOutputBytes    = 512 * 1024 // Transport OOM guard; normal outputs flow to agent 30/70 + OverflowStore
	DefaultCallTimeout    = 20 * time.Second
	MCPProtocolVersion    = "2025-03-26"
)

var forbiddenHeaderNames = map[string]struct{}{
	"host":                {},
	"content-length":      {},
	"transfer-encoding":   {},
	"connection":          {},
	"proxy-authorization": {},
	"te":                  {},
	"trailer":             {},
	"upgrade":             {},
}

// AuthRequiredError is returned when a remote Streamable HTTP MCP server responds with HTTP 401.
// It exposes structured WWW-Authenticate Bearer challenge attributes (RFC 9728 / OAuth 2.1).
type AuthRequiredError struct {
	StatusCode          int
	WWWAuthenticate     string
	ResourceMetadataURL string
	Scope               string
	AuthError           string
	ErrorDescription    string
	BodySummary         string
}

func (e *AuthRequiredError) Error() string {
	if e.ErrorDescription != "" {
		return fmt.Sprintf("mcp HTTP %d: %s", e.StatusCode, e.ErrorDescription)
	}
	if e.AuthError != "" {
		return fmt.Sprintf("mcp HTTP %d: %s", e.StatusCode, e.AuthError)
	}
	if e.BodySummary != "" {
		return fmt.Sprintf("mcp HTTP %d: %s", e.StatusCode, e.BodySummary)
	}
	return fmt.Sprintf("mcp HTTP %d: unauthorized", e.StatusCode)
}

var wwwAuthParamRe = regexp.MustCompile(`(?i)\b([a-z0-9_-]+)\s*=\s*(?:"([^"]*)"|([^\s,]+))`)

// ParseWWWAuthenticate extracts OAuth 2.1 / RFC 9728 Bearer challenge attributes from WWW-Authenticate headers.
func ParseWWWAuthenticate(headers []string) (resourceMetadataURL, scope, authError, errorDescription string) {
	for _, h := range headers {
		trimmed := strings.TrimSpace(h)
		if trimmed == "" {
			continue
		}
		matches := wwwAuthParamRe.FindAllStringSubmatch(trimmed, -1)
		for _, m := range matches {
			if len(m) < 4 {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(m[1]))
			val := m[2]
			if val == "" {
				val = m[3]
			}
			val = strings.TrimSpace(val)
			switch key {
			case "resource_metadata":
				if resourceMetadataURL == "" && val != "" {
					resourceMetadataURL = val
				}
			case "scope":
				if scope == "" && val != "" {
					scope = val
				}
			case "error":
				if authError == "" && val != "" {
					authError = val
				}
			case "error_description":
				if errorDescription == "" && val != "" {
					errorDescription = val
				}
			}
		}
	}
	return resourceMetadataURL, scope, authError, errorDescription
}

type AuthConfig struct {
	Type          protocol.MCPAuthType
	HeaderName    string
	Secret        string
	CustomHeaders map[string]string
}

type Config struct {
	EndpointURL string
	Transport   protocol.MCPTransport
	Auth        AuthConfig
	SSRFOptions ssrfguard.Options
	HTTPClient  *http.Client
}

type Client struct {
	cfg    Config
	http   *http.Client
	reqSeq atomic.Int64
}

func New(cfg Config) (*Client, error) {
	if strings.TrimSpace(string(cfg.Transport)) == "" {
		cfg.Transport = protocol.MCPTransportStreamableHTTP
	}
	if strings.EqualFold(strings.TrimSpace(string(cfg.Transport)), "sse") {
		return nil, errors.New("已不再支持 SSE 连接方式，请使用 Streamable HTTP 地址")
	}
	if !cfg.Transport.IsValid() {
		return nil, fmt.Errorf("unsupported mcp transport %q", cfg.Transport)
	}
	if _, err := ssrfguard.ValidateURL(cfg.EndpointURL, cfg.SSRFOptions); err != nil {
		return nil, err
	}
	if err := ValidateCustomHeaders(cfg.Auth.CustomHeaders); err != nil {
		return nil, err
	}
	if cfg.Auth.Type == protocol.MCPAuthAPIKey && strings.TrimSpace(cfg.Auth.HeaderName) != "" {
		if err := ValidateCustomHeaders(map[string]string{cfg.Auth.HeaderName: "placeholder"}); err != nil {
			return nil, err
		}
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		opts := cfg.SSRFOptions
		if opts.Timeout <= 0 {
			opts.Timeout = DefaultCallTimeout
		}
		httpClient = ssrfguard.NewSafeHTTPClient(opts)
	}
	return &Client{
		cfg:  cfg,
		http: httpClient,
	}, nil
}

// isValidHTTPHeaderName checks RFC 7230 token (tchar) grammar for HTTP header field names.
func isValidHTTPHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func hasInvalidHeaderValueChar(v string) bool {
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c < 0x20 && c != '\t') || c == 0x7f {
			return true
		}
	}
	return false
}

// ValidateCustomHeaders rejects header injection, invalid RFC 7230 header names, and hop-by-hop/host overrides.
func ValidateCustomHeaders(headers map[string]string) error {
	for k, v := range headers {
		trimmed := strings.TrimSpace(k)
		if trimmed == "" {
			return errors.New("custom header name cannot be empty")
		}
		if !isValidHTTPHeaderName(trimmed) || hasInvalidHeaderValueChar(v) {
			return fmt.Errorf("invalid characters in custom header %q", trimmed)
		}
		if _, forbidden := forbiddenHeaderNames[strings.ToLower(trimmed)]; forbidden {
			return fmt.Errorf("header %q cannot be overridden", trimmed)
		}
	}
	return nil
}

// ClassifyMCPToolWriteFlags enforces the conservative write-approval boundary shared by
// global MCP servers and admin dynamic OAuth connector apps (personal MCP passes allowForceReadOnly=false):
//   1. Explicit destructiveHint=true ALWAYS requires confirmation even when forceReadOnly=true.
//   2. When allowForceReadOnly && forceReadOnly, non-destructive tools are treated as read-only.
//   3. Otherwise, only tools with explicit readOnlyHint=true are silent; unannotated or readOnlyHint=false tools require approval.
func ClassifyMCPToolWriteFlags(allowForceReadOnly, forceReadOnly bool, tool protocol.MCPToolMeta) (requiresApproval bool, isDestructive bool) {
	if tool.Annotations != nil && tool.Annotations.DestructiveHint != nil && *tool.Annotations.DestructiveHint {
		return true, true
	}
	if allowForceReadOnly && forceReadOnly {
		return false, false
	}
	if tool.Annotations != nil && tool.Annotations.ReadOnlyHint != nil && *tool.Annotations.ReadOnlyHint {
		return false, false
	}
	return true, false
}

// ClassifyMCPToolWrite classifies a tool belonging to a configured MCPServer.
func ClassifyMCPToolWrite(server store.MCPServer, tool protocol.MCPToolMeta) (requiresApproval bool, isDestructive bool) {
	return ClassifyMCPToolWriteFlags(server.Scope == protocol.MCPScopeGlobal, server.ForceReadOnly, tool)
}

const maxUpstreamErrorRunes = 256

// sanitizeUpstreamError strips control characters, collapses whitespace, and caps length to maxRunes.
func sanitizeUpstreamError(raw []byte, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = maxUpstreamErrorRunes
	}
	s := strings.ToValidUTF8(string(raw), " ")
	var sb strings.Builder
	sb.Grow(len(s))
	lastSpace := true
	runes := 0
	truncated := false
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '\u00a0' {
			if !lastSpace {
				if runes >= maxRunes {
					truncated = true
					break
				}
				sb.WriteByte(' ')
				runes++
				lastSpace = true
			}
			continue
		}
		if r == ' ' {
			if !lastSpace {
				if runes >= maxRunes {
					truncated = true
					break
				}
				sb.WriteByte(' ')
				runes++
				lastSpace = true
			}
			continue
		}
		if runes >= maxRunes {
			truncated = true
			break
		}
		sb.WriteRune(r)
		runes++
		lastSpace = false
	}
	out := strings.TrimSpace(sb.String())
	if truncated && out != "" {
		if utf8.RuneCountInString(out) >= maxRunes {
			rs := []rune(out)
			out = strings.TrimSpace(string(rs[:maxRunes-1]))
		}
		out += "…"
	}
	return out
}

// SafeToolName maps an MCP server ID + raw tool name into a deterministic LLM-safe identifier
// matching ^[a-zA-Z0-9_-]{1,64}$ (compatible with Anthropic, OpenAI, and Gemini).
func SafeToolName(serverID, rawToolName string) string {
	return safePrefixedToolName("mcp", serverID, rawToolName)
}

// SafeOAuthToolName maps a dynamic OAuth connector app ID + raw tool name into a deterministic
// LLM-safe identifier matching ^[a-zA-Z0-9_-]{1,64}$ disjoint from MCP server tool names.
func SafeOAuthToolName(appID, rawToolName string) string {
	return safePrefixedToolName("oauth", appID, rawToolName)
}

func safePrefixedToolName(kind, id, rawToolName string) string {
	short := sanitizeIdent(strings.ReplaceAll(id, "-", ""))
	if len(short) > 8 {
		short = short[:8]
	}
	if short == "" {
		short = "srv"
	}
	cleanName := sanitizeIdent(rawToolName)
	if cleanName == "" {
		cleanName = "tool"
	}
	prefix := kind + "_" + short + "_"
	maxNameLen := 64 - len(prefix)
	if len(cleanName) <= maxNameLen && cleanName == rawToolName {
		return prefix + cleanName
	}
	sum := sha256.Sum256([]byte(kind + ":" + id + ":" + rawToolName))
	suffix := "_" + hex.EncodeToString(sum[:3]) // 7 chars
	avail := maxNameLen - len(suffix)
	if avail < 1 {
		avail = 1
	}
	if len(cleanName) > avail {
		cleanName = cleanName[:avail]
	}
	return prefix + cleanName + suffix
}

func sanitizeIdent(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevUnderscore := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
			prevUnderscore = false
		} else {
			if !prevUnderscore {
				b.WriteByte('_')
				prevUnderscore = true
			}
		}
	}
	return strings.Trim(b.String(), "_")
}

type jsonRPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

func (c *Client) openAndInitializeSession(ctx context.Context) (*streamableHTTPSession, error) {
	sess := &streamableHTTPSession{
		client:          c,
		protocolVersion: MCPProtocolVersion,
	}
	params := map[string]any{
		"protocolVersion": MCPProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "fairy-server",
			"version": "2.6.0",
		},
	}
	rawInit, err := sess.Call(ctx, "initialize", params)
	if err != nil {
		return nil, fmt.Errorf("mcp initialize: %w", err)
	}
	var initResult struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(rawInit, &initResult); err == nil {
		if pv := strings.TrimSpace(initResult.ProtocolVersion); pv != "" {
			sess.mu.Lock()
			sess.protocolVersion = pv
			sess.mu.Unlock()
		}
	}
	_ = sess.Notify(ctx, "notifications/initialized", map[string]any{})
	return sess, nil
}

// DiscoverTools initializes the remote Streamable HTTP MCP server and returns up to 64 deterministically sorted tools.
func (c *Client) DiscoverTools(ctx context.Context) ([]protocol.MCPToolMeta, error) {
	tools, _, err := c.DiscoverToolsWithMeta(ctx)
	return tools, err
}

// DiscoverToolsWithMeta initializes the remote Streamable HTTP MCP server, returns up to 64 deterministically
// sorted tools, and reports truncated=true when the upstream server exposed more than 64 tools.
func (c *Client) DiscoverToolsWithMeta(ctx context.Context) ([]protocol.MCPToolMeta, bool, error) {
	callCtx, cancel := context.WithTimeout(ctx, DefaultCallTimeout)
	defer cancel()

	sess, err := c.openAndInitializeSession(callCtx)
	if err != nil {
		return nil, false, err
	}
	defer sess.Close()

	var (
		all     []protocol.MCPToolMeta
		cursor  string
		hasMore bool
	)
	for page := 0; page < 8; page++ {
		var params any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		} else {
			params = map[string]any{}
		}
		rawResult, err := sess.Call(callCtx, "tools/list", params)
		if err != nil {
			return nil, false, fmt.Errorf("mcp tools/list: %w", err)
		}
		var parsed struct {
			Tools      []protocol.MCPToolMeta `json:"tools"`
			NextCursor string                 `json:"nextCursor"`
		}
		if err := json.Unmarshal(rawResult, &parsed); err != nil {
			return nil, false, fmt.Errorf("decode mcp tools/list: %w", err)
		}
		for _, t := range parsed.Tools {
			if strings.TrimSpace(t.Name) == "" {
				continue
			}
			if t.InputSchema == nil {
				t.InputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			all = append(all, t)
		}
		if parsed.NextCursor == "" {
			break
		}
		if len(all) >= maxDiscoveryScanTools || page == 7 {
			hasMore = true
			break
		}
		cursor = parsed.NextCursor
	}

	sort.Slice(all, func(i, j int) bool {
		return all[i].Name < all[j].Name
	})
	truncated := hasMore
	if len(all) > MaxDiscoveredTools {
		all = all[:MaxDiscoveredTools]
		truncated = true
	}
	return all, truncated, nil
}

// CallTool invokes a single remote MCP tool and returns its text output (capped at 512 KiB) and isError flag.
func (c *Client) CallTool(ctx context.Context, toolName string, arguments json.RawMessage) (string, bool, error) {
	callCtx, cancel := context.WithTimeout(ctx, DefaultCallTimeout)
	defer cancel()

	sess, err := c.openAndInitializeSession(callCtx)
	if err != nil {
		return "", true, err
	}
	defer sess.Close()

	var argsObj any = map[string]any{}
	if len(bytes.TrimSpace(arguments)) > 0 {
		if err := json.Unmarshal(arguments, &argsObj); err != nil {
			return "", true, fmt.Errorf("invalid tool arguments: %w", err)
		}
		if argsObj == nil {
			argsObj = map[string]any{}
		}
	}

	rawResult, err := sess.Call(callCtx, "tools/call", map[string]any{
		"name":      toolName,
		"arguments": argsObj,
	})
	if err != nil {
		return "", true, fmt.Errorf("mcp tools/call: %w", err)
	}

	var parsed struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Data string `json:"data"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(rawResult, &parsed); err != nil {
		return TruncateToolOutput(string(rawResult)), false, nil
	}
	var parts []string
	for _, block := range parsed.Content {
		if strings.TrimSpace(block.Text) != "" {
			parts = append(parts, block.Text)
		} else if strings.TrimSpace(block.Data) != "" {
			parts = append(parts, block.Data)
		}
	}
	out := strings.Join(parts, "\n")
	if out == "" {
		out = string(rawResult)
	}
	return TruncateToolOutput(out), parsed.IsError, nil
}

// TruncateToolOutput caps raw MCP transport payloads to MaxToolOutputBytes (512 KiB)
// as an OOM guard on a clean UTF-8 rune boundary; normal large outputs (30K..512K) are handled
// downstream by agent 30/70 truncation and OverflowStore.
func TruncateToolOutput(s string) string {
	if len(s) <= MaxToolOutputBytes {
		return s
	}
	const notice = "\n... [MCP 响应超过 512 KiB 传输安全上限，已截断]"
	limit := MaxToolOutputBytes - len(notice)
	if limit < 64 {
		limit = 64
	}
	cut := trimUTF8TailBoundary(s, limit)
	return s[:cut] + notice
}

// trimUTF8TailBoundary backs up by at most utf8.UTFMax bytes from limit so a valid
// multi-byte UTF-8 rune at the cut boundary is never split in half, in O(1) time
// regardless of invalid bytes earlier in s.
func trimUTF8TailBoundary(s string, limit int) int {
	if limit >= len(s) {
		return len(s)
	}
	if limit <= 0 {
		return 0
	}
	start := limit
	for i := 0; i < utf8.UTFMax && start > 0 && (s[start-1]&0xC0) == 0x80; i++ {
		start--
	}
	if start > 0 && (s[start-1]&0xC0) == 0xC0 {
		starter := start - 1
		tail := s[starter:limit]
		if !utf8.FullRuneInString(tail) {
			return starter
		}
	}
	return limit
}

func (c *Client) applyAuthHeaders(req *http.Request) {
	switch c.cfg.Auth.Type {
	case protocol.MCPAuthBearer, protocol.MCPAuthOAuth:
		if s := strings.TrimSpace(c.cfg.Auth.Secret); s != "" {
			req.Header.Set("Authorization", "Bearer "+s)
		}
	case protocol.MCPAuthAPIKey:
		if s := strings.TrimSpace(c.cfg.Auth.Secret); s != "" {
			name := strings.TrimSpace(c.cfg.Auth.HeaderName)
			if name == "" {
				name = "X-API-Key"
			}
			req.Header.Set(name, s)
		}
	case protocol.MCPAuthCustomHeaders:
		for k, v := range c.cfg.Auth.CustomHeaders {
			if _, forbidden := forbiddenHeaderNames[strings.ToLower(strings.TrimSpace(k))]; forbidden {
				continue
			}
			req.Header.Set(k, v)
		}
	}
}

// --- Streamable HTTP transport (MCP 2025-03+) ---

type streamableHTTPSession struct {
	client          *Client
	mu              sync.Mutex
	sessionID       string
	protocolVersion string
}

func (s *streamableHTTPSession) Close() {}

func (s *streamableHTTPSession) applySessionHeaders(req *http.Request) {
	s.mu.Lock()
	sid := s.sessionID
	pv := s.protocolVersion
	s.mu.Unlock()
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	if pv != "" {
		req.Header.Set("MCP-Protocol-Version", pv)
	}
}

func (s *streamableHTTPSession) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := s.client.reqSeq.Add(1)
	payload, err := json.Marshal(jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.client.cfg.EndpointURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	s.client.applyAuthHeaders(req)
	s.applySessionHeaders(req)

	resp, err := s.client.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("%w: status %d", ssrfguard.ErrRedirectDisallowed, resp.StatusCode)
	}
	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
		s.mu.Lock()
		s.sessionID = sid
		s.mu.Unlock()
	}

	if resp.StatusCode == http.StatusUnauthorized {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		wwwHeaders := resp.Header.Values("WWW-Authenticate")
		prmURL, scope, authErr, errDesc := ParseWWWAuthenticate(wwwHeaders)
		return nil, &AuthRequiredError{
			StatusCode:          resp.StatusCode,
			WWWAuthenticate:     strings.Join(wwwHeaders, ", "),
			ResourceMetadataURL: prmURL,
			Scope:               scope,
			AuthError:           authErr,
			ErrorDescription:    errDesc,
			BodySummary:         sanitizeUpstreamError(errBody, maxUpstreamErrorRunes),
		}
	}

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("mcp HTTP %d: %s", resp.StatusCode, sanitizeUpstreamError(errBody, maxUpstreamErrorRunes))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	var rpcResp jsonRPCResponse
	// Standard Streamable HTTP allows a single POST response to stream JSON-RPC frames over text/event-stream.
	// Stream frame-by-frame without buffering until EOF so long-lived SSE responses return as soon as the matching id arrives.
	if strings.Contains(ct, "text/event-stream") {
		lr := &io.LimitedReader{R: resp.Body, N: ssrfguard.DefaultMaxResponseBytes + 1}
		found, parseErr := extractRPCResponseFromSSE(lr, id)
		if parseErr != nil {
			if lr.N <= 0 {
				return nil, fmt.Errorf("%w: limit %d bytes", ssrfguard.ErrResponseTooLarge, ssrfguard.DefaultMaxResponseBytes)
			}
			return nil, parseErr
		}
		rpcResp = found
	} else {
		body, err := ssrfguard.ReadLimitedBody(resp.Body, ssrfguard.DefaultMaxResponseBytes)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(body, &rpcResp); err != nil {
			return nil, fmt.Errorf("decode mcp json-rpc response: %w", err)
		}
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("mcp error (%d): %s", rpcResp.Error.Code, sanitizeUpstreamError([]byte(rpcResp.Error.Message), maxUpstreamErrorRunes))
	}
	return rpcResp.Result, nil
}

func (s *streamableHTTPSession) Notify(ctx context.Context, method string, params any) error {
	payload, err := json.Marshal(jsonRPCRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.client.cfg.EndpointURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	s.client.applyAuthHeaders(req)
	s.applySessionHeaders(req)

	resp, err := s.client.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

func extractRPCResponseFromSSE(r io.Reader, expectedID int64) (jsonRPCResponse, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 16*1024), ssrfguard.DefaultMaxResponseBytes)
	expectedStr := fmt.Sprintf("%d", expectedID)
	var dataBuf []string
	var lastResp *jsonRPCResponse
	flush := func() (*jsonRPCResponse, bool) {
		if len(dataBuf) == 0 {
			return nil, false
		}
		payload := strings.TrimSpace(strings.Join(dataBuf, "\n"))
		dataBuf = dataBuf[:0]
		if payload == "" || payload == "[DONE]" {
			return nil, false
		}
		var resp jsonRPCResponse
		if err := json.Unmarshal([]byte(payload), &resp); err != nil {
			return nil, false
		}
		idStr := strings.Trim(strings.TrimSpace(string(resp.ID)), `"`)
		if idStr == expectedStr {
			return &resp, true
		}
		if resp.Result != nil || resp.Error != nil {
			cp := resp
			lastResp = &cp
		}
		return nil, false
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if matched, ok := flush(); ok {
				return *matched, nil
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataBuf = append(dataBuf, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if matched, ok := flush(); ok {
		return *matched, nil
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return jsonRPCResponse{}, fmt.Errorf("%w: limit %d bytes", ssrfguard.ErrResponseTooLarge, ssrfguard.DefaultMaxResponseBytes)
		}
		return jsonRPCResponse{}, err
	}
	if lastResp != nil {
		return *lastResp, nil
	}
	return jsonRPCResponse{}, errors.New("no JSON-RPC response found in SSE stream")
}
