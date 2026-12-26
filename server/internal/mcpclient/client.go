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
	"log/slog"
	"net/http"
	"net/url"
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
	MaxDiscoveredTools = 64
	MaxToolOutputBytes = 512 * 1024 // Transport OOM guard; normal outputs flow to agent 30K 30/70 + OverflowStore
	DefaultCallTimeout = 20 * time.Second
	MCPProtocolVersion = "2025-03-26"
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
	if cfg.Transport == "" {
		cfg.Transport = protocol.MCPTransportStreamableHTTP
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

// ClassifyMCPToolWrite enforces the conservative write-approval boundary from docs/arch/v2.md §4.4:
// any remote MCP tool without explicit readOnlyHint=true (unless global server is marked force_read_only)
// is treated as a write operation requiring user confirmation.
// Defense in depth: an explicit destructiveHint=true ALWAYS requires confirmation even when force_read_only=true.
func ClassifyMCPToolWrite(server store.MCPServer, tool protocol.MCPToolMeta) (requiresApproval bool, isDestructive bool) {
	if tool.Annotations != nil && tool.Annotations.DestructiveHint != nil && *tool.Annotations.DestructiveHint {
		return true, true
	}
	if server.Scope == protocol.MCPScopeGlobal && server.ForceReadOnly {
		return false, false
	}
	if tool.Annotations != nil && tool.Annotations.ReadOnlyHint != nil && *tool.Annotations.ReadOnlyHint {
		return false, false
	}
	return true, false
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
		// Keep total rune count strictly <= maxRunes including ellipsis.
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
	short := sanitizeIdent(strings.ReplaceAll(serverID, "-", ""))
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
	prefix := "mcp_" + short + "_"
	maxNameLen := 64 - len(prefix)
	if len(cleanName) <= maxNameLen && cleanName == rawToolName {
		return prefix + cleanName
	}
	// Append short deterministic hash if truncated or sanitized so distinct raw names never collide.
	sum := sha256.Sum256([]byte(serverID + ":" + rawToolName))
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

const sseFallbackTTL = 15 * time.Minute

var (
	sseFallbackMu    sync.RWMutex
	sseFallbackUntil = make(map[string]time.Time)
)

func shouldPreferSSEFallback(endpoint string) bool {
	sseFallbackMu.RLock()
	exp, ok := sseFallbackUntil[endpoint]
	sseFallbackMu.RUnlock()
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		sseFallbackMu.Lock()
		delete(sseFallbackUntil, endpoint)
		sseFallbackMu.Unlock()
		return false
	}
	return true
}

func markSSEFallback(endpoint string) {
	sseFallbackMu.Lock()
	sseFallbackUntil[endpoint] = time.Now().Add(sseFallbackTTL)
	sseFallbackMu.Unlock()
}

func clearSSEFallback(endpoint string) {
	sseFallbackMu.Lock()
	delete(sseFallbackUntil, endpoint)
	sseFallbackMu.Unlock()
}

func isMCPAuthError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "HTTP 401") || strings.Contains(msg, "HTTP 403")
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

type rpcSession interface {
	Call(ctx context.Context, method string, params any) (json.RawMessage, error)
	Notify(ctx context.Context, method string, params any) error
	Close()
}

func (c *Client) openSession(ctx context.Context) (rpcSession, error) {
	switch c.cfg.Transport {
	case protocol.MCPTransportSSE:
		return c.openSSESession(ctx)
	default:
		return &streamableHTTPSession{client: c}, nil
	}
}

func (c *Client) initialize(ctx context.Context, sess rpcSession) error {
	params := map[string]any{
		"protocolVersion": MCPProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "fairy-server",
			"version": "2.2.0",
		},
	}
	if _, err := sess.Call(ctx, "initialize", params); err != nil {
		return fmt.Errorf("mcp initialize: %w", err)
	}
	_ = sess.Notify(ctx, "notifications/initialized", map[string]any{})
	return nil
}

func (c *Client) openAndInitializeSession(ctx context.Context) (rpcSession, error) {
	if c.cfg.Transport == protocol.MCPTransportSSE {
		sess, err := c.openSSESession(ctx)
		if err != nil {
			return nil, err
		}
		if err := c.initialize(ctx, sess); err != nil {
			sess.Close()
			return nil, err
		}
		return sess, nil
	}

	// Streamable HTTP with cached or automatic SSE fallback on non-auth handshake failure.
	if shouldPreferSSEFallback(c.cfg.EndpointURL) {
		if sess, err := c.openSSESession(ctx); err == nil {
			if initErr := c.initialize(ctx, sess); initErr == nil {
				return sess, nil
			}
			sess.Close()
		}
		clearSSEFallback(c.cfg.EndpointURL)
	}

	streamSess := &streamableHTTPSession{client: c}
	streamErr := c.initialize(ctx, streamSess)
	if streamErr == nil {
		return streamSess, nil
	}
	streamSess.Close()

	// Do not fall back on explicit 401/403 auth failures, SSRF blocks, or context cancellation.
	if ctx.Err() != nil || isMCPAuthError(streamErr) || errors.Is(streamErr, ssrfguard.ErrSSRFBlocked) {
		return nil, streamErr
	}

	slog.Warn("mcp streamable_http initialize failed, falling back to sse",
		"endpoint", c.cfg.EndpointURL,
		"error", streamErr.Error(),
	)
	sseSess, sseErr := c.openSSESession(ctx)
	if sseErr != nil {
		return nil, streamErr
	}
	if initErr := c.initialize(ctx, sseSess); initErr != nil {
		sseSess.Close()
		return nil, streamErr
	}
	markSSEFallback(c.cfg.EndpointURL)
	return sseSess, nil
}

// DiscoverTools initializes the remote MCP server and returns up to 64 deterministically sorted tools.
func (c *Client) DiscoverTools(ctx context.Context) ([]protocol.MCPToolMeta, error) {
	callCtx, cancel := context.WithTimeout(ctx, DefaultCallTimeout)
	defer cancel()

	sess, err := c.openAndInitializeSession(callCtx)
	if err != nil {
		return nil, err
	}
	defer sess.Close()

	var (
		all    []protocol.MCPToolMeta
		cursor string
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
			return nil, fmt.Errorf("mcp tools/list: %w", err)
		}
		var parsed struct {
			Tools      []protocol.MCPToolMeta `json:"tools"`
			NextCursor string                 `json:"nextCursor"`
		}
		if err := json.Unmarshal(rawResult, &parsed); err != nil {
			return nil, fmt.Errorf("decode mcp tools/list: %w", err)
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
		if parsed.NextCursor == "" || len(all) >= MaxDiscoveredTools {
			break
		}
		cursor = parsed.NextCursor
	}

	sort.Slice(all, func(i, j int) bool {
		return all[i].Name < all[j].Name
	})
	if len(all) > MaxDiscoveredTools {
		all = all[:MaxDiscoveredTools]
	}
	return all, nil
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
	client    *Client
	mu        sync.Mutex
	sessionID string
}

func (s *streamableHTTPSession) Close() {}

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
	s.mu.Lock()
	if s.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", s.sessionID)
	}
	s.mu.Unlock()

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

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("mcp HTTP %d: %s", resp.StatusCode, sanitizeUpstreamError(errBody, maxUpstreamErrorRunes))
	}

	body, err := ssrfguard.ReadLimitedBody(resp.Body, ssrfguard.DefaultMaxResponseBytes)
	if err != nil {
		return nil, err
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	var rpcResp jsonRPCResponse
	if strings.Contains(ct, "text/event-stream") {
		found, parseErr := extractRPCResponseFromSSE(body, id)
		if parseErr != nil {
			return nil, parseErr
		}
		rpcResp = found
	} else {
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
	s.mu.Lock()
	if s.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", s.sessionID)
	}
	s.mu.Unlock()

	resp, err := s.client.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

func extractRPCResponseFromSSE(raw []byte, expectedID int64) (jsonRPCResponse, error) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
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
		var r jsonRPCResponse
		if err := json.Unmarshal([]byte(payload), &r); err != nil {
			return nil, false
		}
		idStr := strings.Trim(strings.TrimSpace(string(r.ID)), `"`)
		if idStr == expectedStr {
			return &r, true
		}
		if r.Result != nil || r.Error != nil {
			cp := r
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
	if lastResp != nil {
		return *lastResp, nil
	}
	return jsonRPCResponse{}, errors.New("no JSON-RPC response found in SSE stream")
}

// --- Legacy HTTP + SSE transport (MCP 2024-11) ---

type sseSession struct {
	client     *Client
	cancel     context.CancelFunc
	postURL    string
	respBody   io.ReadCloser
	mu         sync.Mutex
	waiters    map[string]chan jsonRPCResponse
	streamErr  error
	streamDone chan struct{}
	closeOnce  sync.Once
}

func (c *Client) openSSESession(ctx context.Context) (*sseSession, error) {
	sseCtx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, c.cfg.EndpointURL, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	c.applyAuthHeaders(req)

	resp, err := c.http.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_ = resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("%w: status %d", ssrfguard.ErrRedirectDisallowed, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("mcp SSE HTTP %d: %s", resp.StatusCode, sanitizeUpstreamError(body, maxUpstreamErrorRunes))
	}

	baseURL, err := url.Parse(c.cfg.EndpointURL)
	if err != nil {
		_ = resp.Body.Close()
		cancel()
		return nil, err
	}

	sess := &sseSession{
		client:     c,
		cancel:     cancel,
		respBody:   resp.Body,
		waiters:    make(map[string]chan jsonRPCResponse),
		streamDone: make(chan struct{}),
	}

	endpointCh := make(chan string, 1)
	endpointErrCh := make(chan error, 1)

	go sess.readLoop(baseURL, endpointCh, endpointErrCh)

	select {
	case ep := <-endpointCh:
		sess.postURL = ep
		return sess, nil
	case err := <-endpointErrCh:
		sess.Close()
		return nil, err
	case <-ctx.Done():
		sess.Close()
		return nil, ctx.Err()
	}
}

func (s *sseSession) readLoop(baseURL *url.URL, endpointCh chan<- string, endpointErrCh chan<- error) {
	defer close(s.streamDone)
	scanner := bufio.NewScanner(io.LimitReader(s.respBody, ssrfguard.DefaultMaxResponseBytes))
	scanner.Buffer(make([]byte, 0, 16*1024), ssrfguard.DefaultMaxResponseBytes)

	var (
		eventName   string
		dataLines   []string
		gotEndpoint bool
	)

	dispatch := func() {
		if len(dataLines) == 0 {
			eventName = ""
			return
		}
		payload := strings.TrimSpace(strings.Join(dataLines, "\n"))
		ev := strings.TrimSpace(eventName)
		dataLines = dataLines[:0]
		eventName = ""
		if payload == "" {
			return
		}

		if ev == "endpoint" && !gotEndpoint {
			ref, err := url.Parse(payload)
			if err != nil {
				endpointErrCh <- fmt.Errorf("invalid SSE endpoint event: %w", err)
				return
			}
			resolved := baseURL.ResolveReference(ref)
			// Enforce same-origin + SSRF guard on advertised SSE message endpoint!
			if !strings.EqualFold(resolved.Scheme, baseURL.Scheme) || !strings.EqualFold(resolved.Host, baseURL.Host) {
				endpointErrCh <- fmt.Errorf("%w: SSE endpoint %q escaped origin %q", ssrfguard.ErrSSRFBlocked, resolved.String(), baseURL.Host)
				return
			}
			if _, err := ssrfguard.ValidateURL(resolved.String(), s.client.cfg.SSRFOptions); err != nil {
				endpointErrCh <- err
				return
			}
			gotEndpoint = true
			endpointCh <- resolved.String()
			return
		}

		var rpcResp jsonRPCResponse
		if err := json.Unmarshal([]byte(payload), &rpcResp); err != nil {
			return
		}
		idKey := strings.Trim(strings.TrimSpace(string(rpcResp.ID)), `"`)
		if idKey == "" {
			return
		}
		s.mu.Lock()
		ch, ok := s.waiters[idKey]
		if ok {
			delete(s.waiters, idKey)
		}
		s.mu.Unlock()
		if ok {
			ch <- rpcResp
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			dispatch()
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	dispatch()

	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	s.mu.Lock()
	s.streamErr = err
	s.mu.Unlock()
	if !gotEndpoint {
		select {
		case endpointErrCh <- fmt.Errorf("mcp SSE closed before endpoint event: %w", err):
		default:
		}
	}
}

func (s *sseSession) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		_ = s.respBody.Close()
		<-s.streamDone
	})
}

func (s *sseSession) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := s.client.reqSeq.Add(1)
	idKey := fmt.Sprintf("%d", id)
	ch := make(chan jsonRPCResponse, 1)

	s.mu.Lock()
	s.waiters[idKey] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.waiters, idKey)
		s.mu.Unlock()
	}()

	payload, err := json.Marshal(jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.postURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	s.client.applyAuthHeaders(req)

	resp, err := s.client.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("%w: status %d", ssrfguard.ErrRedirectDisallowed, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("mcp SSE post HTTP %d: %s", resp.StatusCode, sanitizeUpstreamError(errBody, maxUpstreamErrorRunes))
	}
	body, err := ssrfguard.ReadLimitedBody(resp.Body, ssrfguard.DefaultMaxResponseBytes)
	if err != nil {
		return nil, err
	}

	// Some SSE servers return the JSON-RPC response inline on 200 OK.
	if resp.StatusCode == http.StatusOK && len(bytes.TrimSpace(body)) > 0 {
		var inline jsonRPCResponse
		if json.Unmarshal(body, &inline) == nil && (inline.Result != nil || inline.Error != nil) {
			if inline.Error != nil {
				return nil, fmt.Errorf("mcp error (%d): %s", inline.Error.Code, sanitizeUpstreamError([]byte(inline.Error.Message), maxUpstreamErrorRunes))
			}
			return inline.Result, nil
		}
	}

	select {
	case rpcResp := <-ch:
		if rpcResp.Error != nil {
			return nil, fmt.Errorf("mcp error (%d): %s", rpcResp.Error.Code, sanitizeUpstreamError([]byte(rpcResp.Error.Message), maxUpstreamErrorRunes))
		}
		return rpcResp.Result, nil
	case <-s.streamDone:
		s.mu.Lock()
		se := s.streamErr
		s.mu.Unlock()
		return nil, fmt.Errorf("mcp SSE stream closed awaiting response: %v", se)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *sseSession) Notify(ctx context.Context, method string, params any) error {
	payload, err := json.Marshal(jsonRPCRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.postURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	s.client.applyAuthHeaders(req)
	resp, err := s.client.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}
