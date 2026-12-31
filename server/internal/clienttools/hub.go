package clienttools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	DefaultPingInterval      = 30 * time.Second
	DefaultPingTimeout       = 10 * time.Second
	DefaultHeartbeatInterval = 45 * time.Second
	DefaultPresenceTTL       = 90 * time.Second
	DefaultCallResultTTL     = 90 * time.Second // 60-120s finite TTL per OPS-2 / arch §5.4
	DefaultBrowserEpochTTL   = 24 * time.Hour   // Finite TTL for cross-replica browser session_epoch tracking (Valkey noeviction safe)
	DefaultProgressThrottle  = 250 * time.Millisecond
	DefaultWSReadLimitBytes  = 4 << 20 // 4 MiB
	DefaultOutboundQueueSize = 64
)

var (
	ErrClientOffline      = errors.New("client_offline")
	ErrClientDisconnected = errors.New("client_disconnected")
	ErrClientBusy         = errors.New("client_outbound_queue_full")
	ErrClientTimeout      = errors.New("client_tool_timeout")
	ErrClientCanceled     = errors.New("client_tool_canceled")
)

var (
	validInstanceIDRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	validSHA256HexRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidateInstanceID reports whether id conforms to the allowed client instance identifier syntax.
func ValidateInstanceID(id string) bool {
	return validInstanceIDRe.MatchString(strings.TrimSpace(id))
}

// PresenceRecord is stored in Redis/Memory StateCache under fairy:client:presence:<userID>:<instanceID>
// with a strictly finite TTL (DefaultPresenceTTL = 90s).
type PresenceRecord struct {
	NodeID       string                         `json:"node_id"`
	ConnID       string                         `json:"conn_id"`
	UserID       string                         `json:"user_id"`
	InstanceID   string                         `json:"instance_id"`
	ConnectedAt  time.Time                      `json:"connected_at"`
	LastSeenAt   time.Time                      `json:"last_seen_at"`
	Capabilities protocol.ClientCapabilitiesDTO `json:"capabilities"`
}

// EffectiveDeviceName returns the sanitized human-readable device name or a platform fallback (zh-CN default).
func (r PresenceRecord) EffectiveDeviceName() string {
	return r.EffectiveDeviceNameForLocale(protocol.DefaultLocale)
}

// EffectiveDeviceNameForLocale returns the sanitized human-readable device name or a localized platform fallback.
func (r PresenceRecord) EffectiveDeviceNameForLocale(locale string) string {
	if name := sanitizeDeviceNameRaw(r.Capabilities.DeviceName); name != "" {
		return name
	}
	return FallbackDeviceNameForLocale(r.Capabilities.Platform, locale)
}

// FallbackDeviceName returns a Chinese platform display name when a desktop client omits device_name.
func FallbackDeviceName(platform string) string {
	return FallbackDeviceNameForLocale(platform, protocol.DefaultLocale)
}

// FallbackDeviceNameForLocale returns a localized platform display name ("zh-CN" or "en") when a desktop client omits device_name.
func FallbackDeviceNameForLocale(platform string, locale string) string {
	isEn := protocol.IsEnglishLocale(locale)
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "macos", "darwin":
		if isEn {
			return "macOS Desktop"
		}
		return "macOS 电脑"
	case "windows", "win32":
		if isEn {
			return "Windows Desktop"
		}
		return "Windows 电脑"
	case "linux":
		if isEn {
			return "Linux Desktop"
		}
		return "Linux 电脑"
	default:
		if isEn {
			return "Desktop"
		}
		return "桌面电脑"
	}
}

// HubOptions configures timing and lifecycle parameters for Hub (mostly for deterministic tests).
type HubOptions struct {
	NodeID            string
	PingInterval      time.Duration
	PingTimeout       time.Duration
	HeartbeatInterval time.Duration
	PresenceTTL       time.Duration
	CallResultTTL     time.Duration
	ProgressThrottle  time.Duration
	ShutdownCtx       context.Context
}

type brokerCancelBrowserPayload struct {
	Reason string `json:"reason,omitempty"`
}

type brokerCommand struct {
	Kind          string                             `json:"kind"` // "invoke" | "cancel" | "cancel_browser" | "browser_qr"
	Invoke        *protocol.WSToolInvokePayload      `json:"invoke,omitempty"`
	Cancel        *protocol.WSToolCancelPayload      `json:"cancel,omitempty"`
	CancelBrowser *brokerCancelBrowserPayload        `json:"cancel_browser,omitempty"`
	BrowserQR     *protocol.WSBrowserQRRequestPayload `json:"browser_qr,omitempty"`
}

type brokerCallEvent struct {
	Kind     string                          `json:"kind"` // "progress" | "result"
	Progress *protocol.WSToolProgressPayload `json:"progress,omitempty"`
	Result   *protocol.WSToolResultPayload   `json:"result,omitempty"`
}

type localQRWaiter struct {
	ch chan protocol.WSBrowserQRResponsePayload
}

// BrowserSessionEventHandler receives real-time desktop browser handoff bar / epoch events.
type BrowserSessionEventHandler func(ctx context.Context, userID, instanceID string, evt protocol.WSBrowserSessionEventPayload)

type localWaiter struct {
	ch               chan protocol.WSToolResultPayload
	onProgress       func(protocol.WSToolProgressPayload)
	lastProgressSent time.Time
	mu               sync.Mutex
}

type clientConn struct {
	id         string
	userID     string
	instanceID string
	locale     string
	ws         *websocket.Conn
	cancel     context.CancelFunc
	sendCh     chan []byte
	doneCh     chan struct{}
	closeOnce  sync.Once

	mu              sync.RWMutex
	connectedAt     time.Time
	lastSeenAt      time.Time
	capabilities    protocol.ClientCapabilitiesDTO
	remoteCalls     map[string]struct{} // callIDs dispatched via local or cross-replica RPC
	remoteCallTools map[string]string   // callID -> toolName for targeted browser cancellation
	remoteQRCalls   map[string]struct{} // ephemeral QR request IDs dispatched via local or cross-replica RPC
	presenceMu      sync.Mutex
	lastPresenceRaw []byte
}

func (c *clientConn) enqueue(raw []byte) error {
	select {
	case <-c.doneCh:
		return ErrClientDisconnected
	default:
	}
	select {
	case c.sendCh <- raw:
		return nil
	case <-c.doneCh:
		return ErrClientDisconnected
	default:
		return ErrClientBusy
	}
}

func (c *clientConn) snapshot(nodeID string) PresenceRecord {
	c.mu.RLock()
	defer c.mu.RUnlock()
	caps := c.capabilities
	if len(caps.AuthorizedDirAliases) > 0 {
		caps.AuthorizedDirAliases = append([]string(nil), caps.AuthorizedDirAliases...)
	}
	return PresenceRecord{
		NodeID:       nodeID,
		ConnID:       c.id,
		UserID:       c.userID,
		InstanceID:   c.instanceID,
		ConnectedAt:  c.connectedAt,
		LastSeenAt:   c.lastSeenAt,
		Capabilities: caps,
	}
}

// Hub manages persistent cloud-client WebSocket connections and cross-replica RPC routing.
type Hub struct {
	nodeID            string
	authSvc           *auth.Service
	bus               realtime.RealtimeBus
	cache             realtime.StateCache
	pingInterval      time.Duration
	pingTimeout       time.Duration
	heartbeatInterval time.Duration
	presenceTTL       time.Duration
	callResultTTL     time.Duration
	progressThrottle  time.Duration

	mu                    sync.RWMutex
	conns                 map[string]*clientConn // key: userID + ":" + instanceID
	waiters               map[string]*localWaiter
	qrWaiters             map[string]*localQRWaiter
	browserEpochs         map[string]int // key: userID + ":" + instanceID -> latest monotonic session_epoch
	onBrowserSessionEvent BrowserSessionEventHandler
	closed                bool
	shutdownCtx           context.Context
	shutdownFn            context.CancelFunc
}

func NewHub(authSvc *auth.Service, bus realtime.RealtimeBus, cache realtime.StateCache, opts HubOptions) *Hub {
	nodeID := strings.TrimSpace(opts.NodeID)
	if nodeID == "" {
		nodeID = "node_" + uuid.NewString()[:8]
	}
	pingInterval := opts.PingInterval
	if pingInterval <= 0 {
		pingInterval = DefaultPingInterval
	}
	pingTimeout := opts.PingTimeout
	if pingTimeout <= 0 {
		pingTimeout = DefaultPingTimeout
	}
	hbInterval := opts.HeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = DefaultHeartbeatInterval
	}
	presenceTTL := opts.PresenceTTL
	if presenceTTL <= 0 {
		presenceTTL = DefaultPresenceTTL
	}
	callResultTTL := opts.CallResultTTL
	if callResultTTL <= 0 {
		callResultTTL = DefaultCallResultTTL
	}
	progressThrottle := opts.ProgressThrottle
	if progressThrottle <= 0 {
		progressThrottle = DefaultProgressThrottle
	}

	baseCtx := opts.ShutdownCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	sCtx, sCancel := context.WithCancel(baseCtx)
	h := &Hub{
		nodeID:            nodeID,
		authSvc:           authSvc,
		bus:               bus,
		cache:             cache,
		pingInterval:      pingInterval,
		pingTimeout:       pingTimeout,
		heartbeatInterval: hbInterval,
		presenceTTL:       presenceTTL,
		callResultTTL:     callResultTTL,
		progressThrottle:  progressThrottle,
		conns:             make(map[string]*clientConn),
		waiters:           make(map[string]*localWaiter),
		qrWaiters:         make(map[string]*localQRWaiter),
		browserEpochs:     make(map[string]int),
		shutdownCtx:       sCtx,
		shutdownFn:        sCancel,
	}

	if opts.ShutdownCtx != nil {
		go func() {
			<-opts.ShutdownCtx.Done()
			h.Shutdown(context.Background())
		}()
	}
	return h
}

func connMapKey(userID, instanceID string) string {
	return userID + ":" + instanceID
}

// PresenceCacheKey returns the Redis/StateCache presence key for (userID, instanceID).
func PresenceCacheKey(userID, instanceID string) string {
	return fmt.Sprintf("fairy:client:presence:%s:%s", userID, instanceID)
}

// UserPresenceIndexKey returns the finite-TTL set key indexing online desktop instance IDs for userID.
func UserPresenceIndexKey(userID string) string {
	return "fairy:client:presence_user:" + userID
}

// CallResultCacheKey returns the Redis/StateCache finite-TTL result key for callID.
func CallResultCacheKey(callID string) string {
	return fmt.Sprintf("fairy:client:call:%s:res", callID)
}

// BrowserEpochCacheKey returns the finite-TTL StateCache key tracking monotonic browser session_epoch.
func BrowserEpochCacheKey(userID, instanceID string) string {
	return fmt.Sprintf("fairy:client:browser_epoch:%s:%s", userID, instanceID)
}

func scopedCallKey(userID, instanceID, callID string) string {
	return userID + ":" + instanceID + ":" + callID
}

func scopedCallResultCacheKey(userID, instanceID, callID string) string {
	return fmt.Sprintf("fairy:client:call:%s:%s:%s:res", userID, instanceID, callID)
}

func instanceCmdChannel(userID, instanceID string) string {
	return fmt.Sprintf("fairy:client:%s:%s:cmd", userID, instanceID)
}

func callEventsChannel(userID, instanceID, callID string) string {
	return fmt.Sprintf("fairy:client:call:%s:%s:%s:events", userID, instanceID, callID)
}

func qrEventsChannel(userID, instanceID, requestID string) string {
	return fmt.Sprintf("fairy:client:qr:%s:%s:%s:res", userID, instanceID, requestID)
}

// GetBrowserSessionEpoch returns the latest tracked monotonic browser session epoch for (userID, clientInstanceID),
// checking both local memory and the cross-replica finite-TTL StateCache.
func (h *Hub) GetBrowserSessionEpoch(userID, clientInstanceID string) int {
	if h == nil || strings.TrimSpace(userID) == "" || strings.TrimSpace(clientInstanceID) == "" {
		return 0
	}
	uid := strings.TrimSpace(userID)
	iid := strings.TrimSpace(clientInstanceID)
	key := connMapKey(uid, iid)
	h.mu.RLock()
	ep := h.browserEpochs[key]
	h.mu.RUnlock()

	if h.cache != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		raw, ok, err := h.cache.GetKV(ctx, BrowserEpochCacheKey(uid, iid))
		cancel()
		if err == nil && ok {
			if cached, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); convErr == nil && cached > ep {
				ep = cached
			}
		}
	}
	return ep
}

// UpdateBrowserSessionEpoch monotonically advances the tracked browser session epoch for (userID, clientInstanceID)
// in local memory and in the cross-replica finite-TTL StateCache.
func (h *Hub) UpdateBrowserSessionEpoch(userID, clientInstanceID string, epoch int) int {
	if h == nil || strings.TrimSpace(userID) == "" || strings.TrimSpace(clientInstanceID) == "" {
		return 0
	}
	if epoch <= 0 {
		return h.GetBrowserSessionEpoch(userID, clientInstanceID)
	}
	uid := strings.TrimSpace(userID)
	iid := strings.TrimSpace(clientInstanceID)
	key := connMapKey(uid, iid)
	h.mu.Lock()
	cur := h.browserEpochs[key]
	if epoch > cur {
		h.browserEpochs[key] = epoch
		cur = epoch
	}
	h.mu.Unlock()

	if h.cache != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		cached := 0
		if raw, ok, err := h.cache.GetKV(ctx, BrowserEpochCacheKey(uid, iid)); err == nil && ok {
			if parsed, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); convErr == nil {
				cached = parsed
			}
		}
		if cur > cached {
			_ = h.cache.SetKV(ctx, BrowserEpochCacheKey(uid, iid), []byte(strconv.Itoa(cur)), DefaultBrowserEpochTTL)
		} else if cached > cur {
			cur = cached
			h.mu.Lock()
			if cached > h.browserEpochs[key] {
				h.browserEpochs[key] = cached
			}
			h.mu.Unlock()
		}
		cancel()
	}
	return cur
}

// CancelInFlightBrowserTools cancels every in-flight browser_* tool call on (userID, clientInstanceID),
// sending tool_cancel over WS and unblocking any waiting InvokeTool with EPOCH_STALE.
func (h *Hub) CancelInFlightBrowserTools(ctx context.Context, userID, clientInstanceID, reason string) int {
	if h == nil || strings.TrimSpace(userID) == "" || strings.TrimSpace(clientInstanceID) == "" {
		return 0
	}
	userID = strings.TrimSpace(userID)
	clientInstanceID = strings.TrimSpace(clientInstanceID)
	if strings.TrimSpace(reason) == "" {
		reason = "human_takeover"
	}

	h.mu.RLock()
	localCC := h.conns[connMapKey(userID, clientInstanceID)]
	h.mu.RUnlock()
	if localCC != nil {
		return h.cancelLocalBrowserCalls(ctx, localCC, reason)
	}
	if h.bus != nil {
		if raw, err := json.Marshal(brokerCommand{
			Kind:          "cancel_browser",
			CancelBrowser: &brokerCancelBrowserPayload{Reason: reason},
		}); err == nil {
			_ = h.bus.Publish(ctx, instanceCmdChannel(userID, clientInstanceID), raw)
		}
	}
	return 0
}

func (h *Hub) cancelLocalBrowserCalls(ctx context.Context, cc *clientConn, reason string) int {
	if cc == nil {
		return 0
	}
	if strings.TrimSpace(reason) == "" {
		reason = "human_takeover"
	}
	type targetCall struct {
		callID   string
		toolName string
	}
	cc.mu.Lock()
	targets := make([]targetCall, 0)
	for callID, toolName := range cc.remoteCallTools {
		if IsBrowserTool(toolName) {
			targets = append(targets, targetCall{callID: callID, toolName: toolName})
			delete(cc.remoteCallTools, callID)
			delete(cc.remoteCalls, callID)
		}
	}
	cc.mu.Unlock()

	for _, t := range targets {
		_ = h.sendEnvelope(cc, protocol.WSMsgToolCancel, t.callID, protocol.WSToolCancelPayload{
			CallID: t.callID,
			Reason: reason,
		})
		h.deliverToolResult(ctx, cc.userID, cc.instanceID, protocol.WSToolResultPayload{
			CallID:       t.callID,
			ToolName:     t.toolName,
			OK:           false,
			ErrorCode:    "EPOCH_STALE",
			ErrorMessage: "Browser session epoch changed due to human takeover; in-flight action canceled.",
		})
	}
	return len(targets)
}

func extractSessionEpochFromArgs(raw json.RawMessage) *int {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil
	}
	v, ok := obj["session_epoch"]
	if !ok || v == nil {
		return nil
	}
	switch n := v.(type) {
	case float64:
		ep := int(n)
		return &ep
	case int:
		ep := n
		return &ep
	}
	return nil
}

func injectSessionEpochIntoArgs(raw json.RawMessage, epoch int) json.RawMessage {
	if epoch <= 0 {
		return raw
	}
	var obj map[string]any
	if len(strings.TrimSpace(string(raw))) == 0 {
		obj = make(map[string]any, 1)
	} else if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return raw
	}
	obj["session_epoch"] = epoch
	b, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return b
}

// SetBrowserSessionEventHandler registers a callback invoked when a connected desktop
// emits a browser_session_event (epoch_bumped, human_resumed, human_cancelled).
func (h *Hub) SetBrowserSessionEventHandler(fn BrowserSessionEventHandler) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.onBrowserSessionEvent = fn
	h.mu.Unlock()
}

// RegisterRoutes mounts GET /v1/client-tools/ws, GET /v1/client-tools/devices,
// and GET /v1/client-tools/browser-runtime-config on mux.
func (h *Hub) RegisterRoutes(mux *http.ServeMux) {
	// Wrap query-token rejection BEFORE Authenticate so query tokens are always refused explicitly.
	wsHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		for _, forbidden := range []string{"token", "access_token", "auth", "authorization", "jwt"} {
			if strings.TrimSpace(q.Get(forbidden)) != "" {
				httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "authentication token must be passed via Authorization header, never URL query parameters"))
				return
			}
		}
		h.authSvc.Authenticate(false, http.HandlerFunc(h.handleWS)).ServeHTTP(w, r)
	})
	mux.Handle("GET /v1/client-tools/ws", wsHandler)
	mux.Handle("GET /v1/client-tools/devices", h.authSvc.Authenticate(false, http.HandlerFunc(h.handleListDevices)))
	mux.Handle("GET /v1/client-tools/browser-runtime-config", h.authSvc.Authenticate(false, http.HandlerFunc(h.handleBrowserRuntimeConfig)))
}

const (
	defaultBrowserRuntimeVersion     = "135.0.7049.84"
	defaultBrowserRuntimeMirrorBase  = "https://storage.googleapis.com/chrome-for-testing-public"
	defaultBrowserRuntimeManifestURL = "https://googlechromelabs.github.io/chrome-for-testing/last-known-good-versions-with-downloads.json"
)

func sanitizeHTTPSRuntimeURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u == nil {
		return ""
	}
	if !strings.EqualFold(strings.TrimSpace(u.Scheme), "https") || strings.TrimSpace(u.Host) == "" || u.User != nil {
		return ""
	}
	return u.String()
}

func sanitizeLowerSHA256Hex(raw string) string {
	s := strings.TrimSpace(raw)
	if !validSHA256HexRe.MatchString(s) {
		return ""
	}
	return s
}

func (h *Hub) handleBrowserRuntimeConfig(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || strings.TrimSpace(p.UserID) == "" {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "unauthorized"))
		return
	}
	mirrorBase := strings.TrimRight(sanitizeHTTPSRuntimeURL(os.Getenv("FAIRY_BROWSER_RUNTIME_MIRROR_BASE_URL")), "/")
	version := strings.TrimSpace(os.Getenv("FAIRY_BROWSER_RUNTIME_VERSION"))
	if version == "" {
		version = defaultBrowserRuntimeVersion
	}
	manifestURL := sanitizeHTTPSRuntimeURL(os.Getenv("FAIRY_BROWSER_RUNTIME_MANIFEST_URL"))
	if manifestURL == "" {
		manifestURL = defaultBrowserRuntimeManifestURL
	}
	shaMacArm64 := sanitizeLowerSHA256Hex(os.Getenv("FAIRY_CFT_SHA256_MAC_ARM64"))
	shaMacX64 := sanitizeLowerSHA256Hex(os.Getenv("FAIRY_CFT_SHA256_MAC_X64"))
	httpx.WriteOK(w, http.StatusOK, protocol.BrowserRuntimeConfigDTO{
		Version:         version,
		MirrorBaseURL:   mirrorBase,
		OfficialBaseURL: defaultBrowserRuntimeMirrorBase,
		ManifestURL:     manifestURL,
		SHA256MacArm64:  shaMacArm64,
		SHA256MacX64:    shaMacX64,
	})
}

func (h *Hub) handleListDevices(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || strings.TrimSpace(p.UserID) == "" {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "unauthorized"))
		return
	}
	ctx := httpx.RequestContextWithLocale(r)
	devices, err := h.ListUserDevices(ctx, p.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteOK(w, http.StatusOK, protocol.ListClientDevicesResponse{
		Devices: devices,
	})
}

// SanitizeCapabilities enforces the zero-privacy contract:
//   - Never accepts or stores absolute paths, drive letters, or traversal segments.
//   - Normalizes platform and permission mode.
//   - Caps authorized_dir_aliases count and rune length.
func SanitizeCapabilities(in protocol.ClientCapabilitiesDTO, instanceID string) protocol.ClientCapabilitiesDTO {
	out := in
	out.InstanceID = instanceID
	out.DeviceName = sanitizeDeviceNameRaw(in.DeviceName)
	out.PermissionMode = in.PermissionMode.Normalize()
	out.AppVersion = truncateRunes(strings.TrimSpace(in.AppVersion), 32)
	out.BrowserEngine = protocol.SanitizeBrowserEngine(in.BrowserEngine)
	out.BrowserMode = protocol.SanitizeBrowserMode(in.BrowserMode)
	switch strings.ToLower(strings.TrimSpace(in.Platform)) {
	case "macos", "darwin":
		out.Platform = "macos"
	case "windows", "win32":
		out.Platform = "windows"
	case "linux":
		out.Platform = "linux"
	default:
		out.Platform = "unknown"
	}
	if out.AuthorizedDirCount < 0 {
		out.AuthorizedDirCount = 0
	}
	if len(in.AuthorizedDirAliases) > 0 {
		clean := make([]string, 0, min(len(in.AuthorizedDirAliases), 32))
		seen := make(map[string]struct{}, 32)
		for _, raw := range in.AuthorizedDirAliases {
			alias := sanitizeDirAlias(raw)
			if alias == "" {
				continue
			}
			if _, dup := seen[alias]; dup {
				continue
			}
			seen[alias] = struct{}{}
			clean = append(clean, alias)
			if len(clean) >= 32 {
				break
			}
		}
		out.AuthorizedDirAliases = clean
	} else {
		out.AuthorizedDirAliases = nil
	}
	return out
}

func sanitizeDirAlias(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Reject any path separators, drive prefixes, home-dir prefixes, or traversal tokens.
	if strings.ContainsAny(s, `/\:`) || strings.Contains(s, "..") || strings.HasPrefix(s, "~") {
		return ""
	}
	// Strip control characters.
	var b strings.Builder
	for _, r := range s {
		if r < 32 || r == 127 {
			continue
		}
		b.WriteRune(r)
	}
	return truncateRunes(strings.TrimSpace(b.String()), 64)
}

func sanitizeDeviceNameRaw(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.ContainsAny(s, `/\<>`) || strings.Contains(s, "..") || strings.HasPrefix(s, "~") {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if r < 32 || r == 127 || r == '\u2028' || r == '\u2029' {
			continue
		}
		b.WriteRune(r)
	}
	return truncateRunes(strings.TrimSpace(b.String()), 64)
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func (h *Hub) handleWS(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || strings.TrimSpace(p.UserID) == "" {
		httpx.WriteError(w, httpx.NewError(http.StatusUnauthorized, protocol.ErrUnauthorized, "unauthorized"))
		return
	}
	instanceID := strings.TrimSpace(r.Header.Get(protocol.HeaderFairyClientInstanceID))
	if !validInstanceIDRe.MatchString(instanceID) {
		httpx.WriteError(w, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "missing or invalid X-Fairy-Client-Instance-ID header"))
		return
	}

	h.mu.RLock()
	closed := h.closed
	h.mu.RUnlock()
	if closed {
		httpx.WriteError(w, httpx.NewError(http.StatusServiceUnavailable, protocol.ErrInternal, "server is shutting down"))
		return
	}

	// P2-6: CSWSH defense — native desktop clients omit Origin; reject any cross-origin browser upgrade.
	if rawOrigin := strings.TrimSpace(r.Header.Get("Origin")); rawOrigin != "" {
		originURL, parseErr := url.Parse(rawOrigin)
		scheme := ""
		if originURL != nil {
			scheme = strings.ToLower(strings.TrimSpace(originURL.Scheme))
		}
		if parseErr != nil || (scheme != "http" && scheme != "https") || !strings.EqualFold(originURL.Host, r.Host) {
			httpx.WriteError(w, httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "cross-origin websocket upgrade is not allowed"))
			return
		}
	}

	wsConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Origin explicitly verified above; header-authenticated native desktop WS
	})
	if err != nil {
		return
	}
	wsConn.SetReadLimit(DefaultWSReadLimitBytes)

	now := time.Now().UTC()
	wsLocale := httpx.LocaleFromContext(httpx.RequestContextWithLocale(r))
	connCtx, connCancel := context.WithCancel(httpx.WithLocale(h.shutdownCtx, wsLocale))
	cc := &clientConn{
		id:          uuid.NewString(),
		userID:      p.UserID,
		instanceID:  instanceID,
		locale:      wsLocale,
		ws:          wsConn,
		cancel:      connCancel,
		sendCh:      make(chan []byte, DefaultOutboundQueueSize),
		doneCh:      make(chan struct{}),
		connectedAt: now,
		lastSeenAt:  now,
		capabilities: SanitizeCapabilities(protocol.ClientCapabilitiesDTO{
			InstanceID:           instanceID,
			PermissionMode:       protocol.ClientPermissionTiered,
			ConfirmHighRiskShell: true,
		}, instanceID),
		remoteCalls:     make(map[string]struct{}),
		remoteCallTools: make(map[string]string),
		remoteQRCalls:   make(map[string]struct{}),
	}

	h.registerConn(cc)
	h.persistPresence(context.Background(), cc)

	defer func() {
		connCancel()
		h.unregisterConn(cc)
		go func() {
			_ = wsConn.CloseNow()
		}()
	}()

	// Subscribe to cross-replica command channel for this (userID, instanceID).
	var (
		cmdCh <-chan []byte
		cmdSub realtime.Subscription
	)
	if h.bus != nil {
		sub, subErr := h.bus.Subscribe(connCtx, instanceCmdChannel(p.UserID, instanceID))
		if subErr == nil && sub != nil {
			cmdSub = sub
			cmdCh = sub.Messages()
			defer cmdSub.Close()
		}
	}

	var wg sync.WaitGroup

	// Writer goroutine
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-cc.doneCh:
				return
			case msg := <-cc.sendCh:
				wCtx, wCancel := context.WithTimeout(connCtx, 10*time.Second)
				err := wsConn.Write(wCtx, websocket.MessageText, msg)
				wCancel()
				if err != nil {
					connCancel()
					return
				}
			}
		}
	}()

	// 30s WebSocket Ping keepalive goroutine
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(h.pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-cc.doneCh:
				return
			case <-ticker.C:
				pCtx, pCancel := context.WithTimeout(connCtx, h.pingTimeout)
				err := wsConn.Ping(pCtx)
				pCancel()
				if err != nil {
					connCancel()
					return
				}
				cc.mu.Lock()
				cc.lastSeenAt = time.Now().UTC()
				cc.mu.Unlock()
				h.persistPresence(connCtx, cc)
			}
		}
	}()

	// Cross-replica command consumer goroutine
	if cmdCh != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-connCtx.Done():
					return
				case <-cc.doneCh:
					return
				case raw, ok := <-cmdCh:
					if !ok {
						return
					}
					h.handleBrokerCommand(connCtx, cc, raw)
				}
			}
		}()
	}

	// Read loop (blocking on handler goroutine)
	for {
		msgType, data, readErr := wsConn.Read(connCtx)
		if readErr != nil {
			break
		}
		if msgType != websocket.MessageText && msgType != websocket.MessageBinary {
			continue
		}
		h.handleClientFrame(connCtx, cc, data)
	}

	connCancel()
	cc.closeOnce.Do(func() { close(cc.doneCh) })
	wg.Wait()
}

const defaultAsyncCloseTimeout = 500 * time.Millisecond

func closeWSBounded(cc *clientConn, code websocket.StatusCode, reason string, timeout time.Duration) {
	if cc == nil || cc.ws == nil {
		return
	}
	if timeout <= 0 {
		timeout = defaultAsyncCloseTimeout
	}
	done := make(chan struct{})
	go func() {
		_ = cc.ws.Close(code, reason)
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		if cc.cancel != nil {
			cc.cancel()
		}
		go func() {
			_ = cc.ws.CloseNow()
		}()
	}
}

func (h *Hub) registerConn(cc *clientConn) {
	key := connMapKey(cc.userID, cc.instanceID)
	h.mu.Lock()
	prev := h.conns[key]
	h.conns[key] = cc
	// Fresh desktop connection resets its local browser session_epoch to 1; clear stale server-tracked epoch.
	delete(h.browserEpochs, key)
	h.mu.Unlock()
	if h.cache != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = h.cache.DeleteKV(ctx, BrowserEpochCacheKey(cc.userID, cc.instanceID))
		cancel()
	}
	if prev != nil && prev.id != cc.id {
		prev.closeOnce.Do(func() { close(prev.doneCh) })
		// P2-7: close replaced connection asynchronously with short timeout so half-open TCP
		// sockets never cause 5s head-of-line blocking for the new connection's hello_ack.
		go closeWSBounded(prev, websocket.StatusNormalClosure, "replaced by newer connection", defaultAsyncCloseTimeout)
	}
}

func (h *Hub) unregisterConn(cc *clientConn) {
	key := connMapKey(cc.userID, cc.instanceID)
	cc.closeOnce.Do(func() { close(cc.doneCh) })

	var isCurrent bool
	h.mu.Lock()
	if cur, ok := h.conns[key]; ok && cur.id == cc.id {
		delete(h.conns, key)
		delete(h.browserEpochs, key)
		isCurrent = true
	}
	// Collect any active remote calls on this connection to fail immediately.
	cc.mu.Lock()
	remoteCallIDs := make([]string, 0, len(cc.remoteCalls))
	for callID := range cc.remoteCalls {
		remoteCallIDs = append(remoteCallIDs, callID)
	}
	cc.remoteCalls = make(map[string]struct{})
	cc.remoteCallTools = make(map[string]string)
	remoteQRIDs := make([]string, 0, len(cc.remoteQRCalls))
	for reqID := range cc.remoteQRCalls {
		remoteQRIDs = append(remoteQRIDs, reqID)
	}
	cc.remoteQRCalls = make(map[string]struct{})
	cc.mu.Unlock()
	h.mu.Unlock()

	if isCurrent && h.cache != nil {
		// P2-1: Atomic CompareAndDeleteKV ensures a delayed disconnect on Replica A never
		// deletes a newer reconnect's PresenceRecord written by Replica B.
		cc.presenceMu.Lock()
		expectedRaw := append([]byte(nil), cc.lastPresenceRaw...)
		cc.presenceMu.Unlock()
		if len(expectedRaw) > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			deleted, delErr := h.cache.CompareAndDeleteKV(ctx, PresenceCacheKey(cc.userID, cc.instanceID), expectedRaw)
			if delErr == nil && deleted {
				_ = h.cache.RemoveSetMember(ctx, UserPresenceIndexKey(cc.userID), cc.instanceID)
				_ = h.cache.DeleteKV(ctx, BrowserEpochCacheKey(cc.userID, cc.instanceID))
			}
			cancel()
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = h.cache.DeleteKV(ctx, BrowserEpochCacheKey(cc.userID, cc.instanceID))
			cancel()
		}
	}
	if isCurrent {
		h.publishDesktopDevicesChanged(cc.userID, cc.locale)
	}

	// Millisecond convergence: fail every in-flight call on this disconnected client immediately.
	disconnectMsg := "桌面客户端连接已断开，工具执行已中断。"
	if protocol.IsEnglishLocale(cc.locale) {
		disconnectMsg = "Desktop client disconnected; tool execution was interrupted."
	}
	for _, callID := range remoteCallIDs {
		h.deliverToolResult(context.Background(), cc.userID, cc.instanceID, protocol.WSToolResultPayload{
			CallID:       callID,
			OK:           false,
			ErrorCode:    "client_disconnected",
			ErrorMessage: disconnectMsg,
		})
	}
	for _, reqID := range remoteQRIDs {
		h.deliverBrowserQRResponse(context.Background(), cc.userID, cc.instanceID, protocol.WSBrowserQRResponsePayload{
			RequestID:    reqID,
			OK:           false,
			ErrorCode:    "client_disconnected",
			ErrorMessage: disconnectMsg,
		})
	}
}

func (h *Hub) persistPresence(ctx context.Context, cc *clientConn) {
	if h.cache == nil {
		return
	}
	cc.presenceMu.Lock()
	defer cc.presenceMu.Unlock()
	snap := cc.snapshot(h.nodeID)
	raw, err := json.Marshal(snap)
	if err != nil {
		return
	}
	wCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := h.cache.SetKV(wCtx, PresenceCacheKey(cc.userID, cc.instanceID), raw, h.presenceTTL); err == nil {
		cc.lastPresenceRaw = raw
		_ = h.cache.AddSetMemberWithTTL(wCtx, UserPresenceIndexKey(cc.userID), cc.instanceID, 2*h.presenceTTL)
	}
}

func (h *Hub) publishDesktopDevicesChanged(userID string, locale string) {
	if h.bus == nil || strings.TrimSpace(userID) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(httpx.WithLocale(context.Background(), locale), 2*time.Second)
	defer cancel()
	devices, err := h.ListUserDevices(ctx, userID)
	if err != nil {
		return
	}
	_ = realtime.PublishUserEvent(ctx, h.bus, protocol.UserEventEnvelope{
		Event:  protocol.UserEventDesktopDevicesChanged,
		UserID: userID,
		Data: protocol.DesktopDevicesChangedEventData{
			Devices: devices,
		},
	})
}

func (h *Hub) handleClientFrame(ctx context.Context, cc *clientConn, raw []byte) {
	var env protocol.WSClientEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return
	}
	now := time.Now().UTC()
	cc.mu.Lock()
	cc.lastSeenAt = now
	cc.mu.Unlock()

	switch env.Type {
	case protocol.WSMsgHello:
		var payload protocol.WSHelloPayload
		if len(env.Payload) > 0 {
			_ = json.Unmarshal(env.Payload, &payload)
		}
		caps := SanitizeCapabilities(payload.Capabilities, cc.instanceID)
		cc.mu.Lock()
		cc.capabilities = caps
		cc.mu.Unlock()
		h.persistPresence(ctx, cc)
		_ = h.sendEnvelope(cc, protocol.WSMsgHelloAck, "", protocol.WSHelloAckPayload{
			InstanceID:        cc.instanceID,
			ServerTime:        now,
			HeartbeatInterval: int(h.heartbeatInterval.Seconds()),
			PresenceTTL:       int(h.presenceTTL.Seconds()),
		})
		h.publishDesktopDevicesChanged(cc.userID, cc.locale)

	case protocol.WSMsgCapabilitiesUpdate:
		if len(env.Payload) > 0 {
			// P2-5: Determine wrapper vs flat payload by inspecting top-level "capabilities" key
			// so a flat object with all toggles turned off is never misread as an empty wrapper.
			rawCaps := env.Payload
			var top map[string]json.RawMessage
			if json.Unmarshal(env.Payload, &top) == nil {
				if inner, hasKey := top["capabilities"]; hasKey && len(inner) > 0 {
					rawCaps = inner
				}
			}
			var caps protocol.ClientCapabilitiesDTO
			if err := json.Unmarshal(rawCaps, &caps); err == nil {
				cc.mu.Lock()
				cc.capabilities = SanitizeCapabilities(caps, cc.instanceID)
				cc.mu.Unlock()
				h.persistPresence(ctx, cc)
				h.publishDesktopDevicesChanged(cc.userID, cc.locale)
			}
		}

	case protocol.WSMsgHeartbeat:
		if len(env.Payload) > 0 {
			var hb protocol.WSHeartbeatPayload
			if json.Unmarshal(env.Payload, &hb) == nil && hb.Capabilities != nil {
				cc.mu.Lock()
				cc.capabilities = SanitizeCapabilities(*hb.Capabilities, cc.instanceID)
				cc.mu.Unlock()
			}
		}
		h.persistPresence(ctx, cc)
		_ = h.sendEnvelope(cc, protocol.WSMsgHeartbeatAck, "", map[string]any{"server_time": now})

	case protocol.WSMsgToolProgress:
		var prog protocol.WSToolProgressPayload
		if err := json.Unmarshal(env.Payload, &prog); err != nil {
			return
		}
		if prog.CallID == "" {
			prog.CallID = env.CallID
		}
		if prog.CallID == "" {
			return
		}
		cc.mu.RLock()
		_, owned := cc.remoteCalls[prog.CallID]
		cc.mu.RUnlock()
		if !owned {
			return
		}
		h.deliverToolProgress(ctx, cc.userID, cc.instanceID, prog)

	case protocol.WSMsgToolResult:
		var res protocol.WSToolResultPayload
		if err := json.Unmarshal(env.Payload, &res); err != nil {
			return
		}
		if res.CallID == "" {
			res.CallID = env.CallID
		}
		if res.CallID == "" {
			return
		}
		cc.mu.Lock()
		_, owned := cc.remoteCalls[res.CallID]
		if owned {
			delete(cc.remoteCalls, res.CallID)
			delete(cc.remoteCallTools, res.CallID)
		}
		cc.mu.Unlock()
		if !owned {
			return
		}
		h.deliverToolResult(ctx, cc.userID, cc.instanceID, res)

	case protocol.WSMsgBrowserSessionEvent:
		var evt protocol.WSBrowserSessionEventPayload
		if err := json.Unmarshal(env.Payload, &evt); err != nil {
			return
		}
		if evt.SessionEpoch > 0 {
			h.UpdateBrowserSessionEpoch(cc.userID, cc.instanceID, evt.SessionEpoch)
		}
		if strings.EqualFold(strings.TrimSpace(evt.Action), protocol.BrowserSessionActionEpochBumped) {
			h.cancelLocalBrowserCalls(ctx, cc, "human_takeover")
		}
		h.mu.RLock()
		handler := h.onBrowserSessionEvent
		h.mu.RUnlock()
		if handler != nil {
			go func(userID, instID string, payload protocol.WSBrowserSessionEventPayload) {
				evtCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				handler(evtCtx, userID, instID, payload)
			}(cc.userID, cc.instanceID, evt)
		}

	case protocol.WSMsgBrowserQRResponse:
		var qrRes protocol.WSBrowserQRResponsePayload
		if err := json.Unmarshal(env.Payload, &qrRes); err != nil {
			return
		}
		if qrRes.RequestID == "" {
			qrRes.RequestID = env.CallID
		}
		if qrRes.RequestID == "" {
			return
		}
		cc.mu.Lock()
		_, owned := cc.remoteQRCalls[qrRes.RequestID]
		if owned {
			delete(cc.remoteQRCalls, qrRes.RequestID)
		}
		cc.mu.Unlock()
		if !owned {
			return
		}
		h.deliverBrowserQRResponse(ctx, cc.userID, cc.instanceID, qrRes)
	}
}

func (h *Hub) sendEnvelope(cc *clientConn, msgType protocol.WSMessageType, callID string, payload any) error {
	now := time.Now().UTC()
	var payloadRaw json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		payloadRaw = b
	}
	raw, err := json.Marshal(protocol.WSClientEnvelope{
		Type:      msgType,
		CallID:    callID,
		Timestamp: &now,
		Payload:   payloadRaw,
	})
	if err != nil {
		return err
	}
	return cc.enqueue(raw)
}

func (h *Hub) handleBrokerCommand(ctx context.Context, cc *clientConn, raw []byte) {
	var cmd brokerCommand
	if err := json.Unmarshal(raw, &cmd); err != nil {
		return
	}
	switch cmd.Kind {
	case "invoke":
		if cmd.Invoke == nil || cmd.Invoke.CallID == "" {
			return
		}
		cc.mu.Lock()
		cc.remoteCalls[cmd.Invoke.CallID] = struct{}{}
		cc.remoteCallTools[cmd.Invoke.CallID] = cmd.Invoke.ToolName
		cc.mu.Unlock()
		if err := h.sendEnvelope(cc, protocol.WSMsgToolInvoke, cmd.Invoke.CallID, cmd.Invoke); err != nil {
			cc.mu.Lock()
			delete(cc.remoteCalls, cmd.Invoke.CallID)
			delete(cc.remoteCallTools, cmd.Invoke.CallID)
			cc.mu.Unlock()
			h.deliverToolResult(ctx, cc.userID, cc.instanceID, protocol.WSToolResultPayload{
				CallID:       cmd.Invoke.CallID,
				ApprovalID:   cmd.Invoke.ApprovalID,
				ToolName:     cmd.Invoke.ToolName,
				OK:           false,
				ErrorCode:    err.Error(),
				ErrorMessage: "无法向桌面客户端派发工具调用。",
			})
		}
	case "cancel":
		if cmd.Cancel == nil || cmd.Cancel.CallID == "" {
			return
		}
		cc.mu.Lock()
		delete(cc.remoteCalls, cmd.Cancel.CallID)
		delete(cc.remoteCallTools, cmd.Cancel.CallID)
		cc.mu.Unlock()
		_ = h.sendEnvelope(cc, protocol.WSMsgToolCancel, cmd.Cancel.CallID, cmd.Cancel)
	case "cancel_browser":
		reason := "human_takeover"
		if cmd.CancelBrowser != nil && strings.TrimSpace(cmd.CancelBrowser.Reason) != "" {
			reason = cmd.CancelBrowser.Reason
		}
		h.cancelLocalBrowserCalls(ctx, cc, reason)
	case "browser_qr":
		if cmd.BrowserQR == nil || cmd.BrowserQR.RequestID == "" {
			return
		}
		cc.mu.Lock()
		cc.remoteQRCalls[cmd.BrowserQR.RequestID] = struct{}{}
		cc.mu.Unlock()
		if err := h.sendEnvelope(cc, protocol.WSMsgBrowserQRRequest, cmd.BrowserQR.RequestID, cmd.BrowserQR); err != nil {
			cc.mu.Lock()
			delete(cc.remoteQRCalls, cmd.BrowserQR.RequestID)
			cc.mu.Unlock()
			h.deliverBrowserQRResponse(ctx, cc.userID, cc.instanceID, protocol.WSBrowserQRResponsePayload{
				RequestID:    cmd.BrowserQR.RequestID,
				HandoffID:    cmd.BrowserQR.HandoffID,
				OK:           false,
				ErrorCode:    err.Error(),
				ErrorMessage: "failed to dispatch QR screenshot request to desktop client",
			})
		}
	}
}

// deliverBrowserQRResponse forwards an ephemeral QR screenshot strictly in-memory or over Pub/Sub.
// It NEVER writes QR image bytes into StateCache/Redis or any persistent storage.
func (h *Hub) deliverBrowserQRResponse(ctx context.Context, userID, instanceID string, res protocol.WSBrowserQRResponsePayload) {
	key := scopedCallKey(userID, instanceID, res.RequestID)
	h.mu.RLock()
	w := h.qrWaiters[key]
	h.mu.RUnlock()
	if w != nil {
		select {
		case w.ch <- res:
		default:
		}
		return
	}
	if h.bus != nil && res.RequestID != "" {
		if raw, err := json.Marshal(res); err == nil {
			_ = h.bus.Publish(ctx, qrEventsChannel(userID, instanceID, res.RequestID), raw)
		}
	}
}

// RequestBrowserQR asks the bound desktop client for a fresh ephemeral login QR screenshot.
// Zero-persistence contract: QR bytes are streamed strictly in memory and never cached or stored.
func (h *Hub) RequestBrowserQR(
	ctx context.Context,
	userID, clientInstanceID string,
	req protocol.WSBrowserQRRequestPayload,
	timeout time.Duration,
) (protocol.WSBrowserQRResponsePayload, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(clientInstanceID) == "" {
		return protocol.WSBrowserQRResponsePayload{}, ErrClientOffline
	}
	if strings.TrimSpace(req.RequestID) == "" {
		req.RequestID = "qr_" + uuid.NewString()
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if req.TimeoutMs <= 0 {
		req.TimeoutMs = int(timeout.Milliseconds())
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Local fast path
	h.mu.RLock()
	localCC := h.conns[connMapKey(userID, clientInstanceID)]
	h.mu.RUnlock()

	if localCC != nil {
		waitKey := scopedCallKey(userID, clientInstanceID, req.RequestID)
		w := &localQRWaiter{ch: make(chan protocol.WSBrowserQRResponsePayload, 1)}
		h.mu.Lock()
		h.qrWaiters[waitKey] = w
		h.mu.Unlock()
		defer func() {
			h.mu.Lock()
			delete(h.qrWaiters, waitKey)
			h.mu.Unlock()
		}()

		localCC.mu.Lock()
		localCC.remoteQRCalls[req.RequestID] = struct{}{}
		localCC.mu.Unlock()
		defer func() {
			localCC.mu.Lock()
			delete(localCC.remoteQRCalls, req.RequestID)
			localCC.mu.Unlock()
		}()

		if err := h.sendEnvelope(localCC, protocol.WSMsgBrowserQRRequest, req.RequestID, req); err != nil {
			return protocol.WSBrowserQRResponsePayload{}, err
		}

		select {
		case res := <-w.ch:
			if !res.OK && res.ErrorCode == "client_disconnected" {
				return res, ErrClientDisconnected
			}
			return res, nil
		case <-localCC.doneCh:
			return protocol.WSBrowserQRResponsePayload{
				RequestID:    req.RequestID,
				HandoffID:    req.HandoffID,
				OK:           false,
				ErrorCode:    "client_disconnected",
				ErrorMessage: "desktop client disconnected",
			}, ErrClientDisconnected
		case <-callCtx.Done():
			if ctx.Err() != nil {
				return protocol.WSBrowserQRResponsePayload{}, ErrClientCanceled
			}
			return protocol.WSBrowserQRResponsePayload{}, ErrClientTimeout
		}
	}

	// Cross-replica routing via RealtimeBus Pub/Sub (zero StateCache persistence).
	presence, err := h.GetPresence(callCtx, userID, clientInstanceID)
	if err != nil {
		return protocol.WSBrowserQRResponsePayload{}, err
	}
	if presence == nil || h.bus == nil {
		return protocol.WSBrowserQRResponsePayload{}, ErrClientOffline
	}

	evtSub, err := h.bus.Subscribe(callCtx, qrEventsChannel(userID, clientInstanceID, req.RequestID))
	if err != nil {
		return protocol.WSBrowserQRResponsePayload{}, err
	}
	defer evtSub.Close()
	evtCh := evtSub.Messages()

	cmdRaw, err := json.Marshal(brokerCommand{
		Kind:      "browser_qr",
		BrowserQR: &req,
	})
	if err != nil {
		return protocol.WSBrowserQRResponsePayload{}, err
	}
	if err := h.bus.Publish(callCtx, instanceCmdChannel(userID, clientInstanceID), cmdRaw); err != nil {
		return protocol.WSBrowserQRResponsePayload{}, err
	}

	select {
	case raw, ok := <-evtCh:
		if !ok {
			return protocol.WSBrowserQRResponsePayload{}, ErrClientDisconnected
		}
		var res protocol.WSBrowserQRResponsePayload
		if err := json.Unmarshal(raw, &res); err != nil {
			return protocol.WSBrowserQRResponsePayload{}, err
		}
		if !res.OK && res.ErrorCode == "client_disconnected" {
			return res, ErrClientDisconnected
		}
		return res, nil
	case <-callCtx.Done():
		if ctx.Err() != nil {
			return protocol.WSBrowserQRResponsePayload{}, ErrClientCanceled
		}
		return protocol.WSBrowserQRResponsePayload{}, ErrClientTimeout
	}
}

func (h *Hub) deliverToolProgress(ctx context.Context, userID, instanceID string, prog protocol.WSToolProgressPayload) {
	key := scopedCallKey(userID, instanceID, prog.CallID)
	h.mu.RLock()
	w := h.waiters[key]
	h.mu.RUnlock()
	if w != nil {
		h.emitThrottledProgress(w, prog)
		return
	}
	if h.bus != nil {
		raw, err := json.Marshal(brokerCallEvent{Kind: "progress", Progress: &prog})
		if err == nil {
			_ = h.bus.Publish(ctx, callEventsChannel(userID, instanceID, prog.CallID), raw)
		}
	}
}

func (h *Hub) emitThrottledProgress(w *localWaiter, prog protocol.WSToolProgressPayload) {
	if w == nil || w.onProgress == nil {
		return
	}
	now := time.Now()
	w.mu.Lock()
	shouldSend := w.lastProgressSent.IsZero() || now.Sub(w.lastProgressSent) >= h.progressThrottle || prog.Status == "completed" || prog.Status == "failed" || prog.Status == "stopped"
	if shouldSend {
		w.lastProgressSent = now
	}
	w.mu.Unlock()
	if shouldSend {
		w.onProgress(prog)
	}
}

func (h *Hub) deliverToolResult(ctx context.Context, userID, instanceID string, res protocol.WSToolResultPayload) {
	// Store finite-TTL fallback result in Redis/Memory StateCache (OPS-2), strictly scoped to (userID, instanceID, callID).
	if h.cache != nil && res.CallID != "" {
		if raw, err := json.Marshal(res); err == nil {
			cCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = h.cache.SetKV(cCtx, scopedCallResultCacheKey(userID, instanceID, res.CallID), raw, h.callResultTTL)
			cancel()
		}
	}

	key := scopedCallKey(userID, instanceID, res.CallID)
	h.mu.RLock()
	w := h.waiters[key]
	h.mu.RUnlock()
	if w != nil {
		select {
		case w.ch <- res:
		default:
		}
		return
	}

	if h.bus != nil && res.CallID != "" {
		if raw, err := json.Marshal(brokerCallEvent{Kind: "result", Result: &res}); err == nil {
			_ = h.bus.Publish(ctx, callEventsChannel(userID, instanceID, res.CallID), raw)
		}
	}
}

// GetPresence returns the live presence record for the exact (userID, clientInstanceID).
// Strictly scoped: never falls back to another device of the same user.
func (h *Hub) GetPresence(ctx context.Context, userID, clientInstanceID string) (*PresenceRecord, error) {
	userID = strings.TrimSpace(userID)
	clientInstanceID = strings.TrimSpace(clientInstanceID)
	if userID == "" || clientInstanceID == "" {
		return nil, nil
	}

	h.mu.RLock()
	cc := h.conns[connMapKey(userID, clientInstanceID)]
	h.mu.RUnlock()
	if cc != nil {
		snap := cc.snapshot(h.nodeID)
		return &snap, nil
	}

	if h.cache == nil {
		return nil, nil
	}
	raw, found, err := h.cache.GetKV(ctx, PresenceCacheKey(userID, clientInstanceID))
	if err != nil {
		return nil, err
	}
	if !found || len(raw) == 0 {
		return nil, nil
	}
	var rec PresenceRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, nil
	}
	if rec.UserID != userID || rec.InstanceID != clientInstanceID {
		return nil, nil
	}
	return &rec, nil
}

// ListUserDevices discovers all currently online desktop devices belonging to userID across
// local connections and cross-replica StateCache presence records, stripping all filesystem paths.
func (h *Hub) ListUserDevices(ctx context.Context, userID string) ([]protocol.ClientDeviceDTO, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return []protocol.ClientDeviceDTO{}, nil
	}

	byInst := make(map[string]PresenceRecord)
	h.mu.RLock()
	for _, cc := range h.conns {
		if cc.userID == userID {
			byInst[cc.instanceID] = cc.snapshot(h.nodeID)
		}
	}
	h.mu.RUnlock()

	if h.cache != nil {
		members, err := h.cache.ListSetMembers(ctx, UserPresenceIndexKey(userID))
		if err != nil {
			return nil, err
		}
		for _, instID := range members {
			instID = strings.TrimSpace(instID)
			if instID == "" {
				continue
			}
			if _, ok := byInst[instID]; ok {
				continue
			}
			rec, getErr := h.GetPresence(ctx, userID, instID)
			if getErr != nil {
				continue
			}
			if rec == nil {
				// Lazy self-healing cleanup for expired presence entries.
				_ = h.cache.RemoveSetMember(ctx, UserPresenceIndexKey(userID), instID)
				continue
			}
			byInst[instID] = *rec
		}
	}

	reqLocale := httpx.LocaleFromContext(ctx)
	out := make([]protocol.ClientDeviceDTO, 0, len(byInst))
	for _, rec := range byInst {
		caps := rec.Capabilities
		out = append(out, protocol.ClientDeviceDTO{
			InstanceID:         rec.InstanceID,
			DeviceName:         rec.EffectiveDeviceNameForLocale(reqLocale),
			Platform:           caps.Platform,
			AppVersion:         caps.AppVersion,
			PermissionMode:     caps.PermissionMode.Normalize(),
			ConnectedAt:        rec.ConnectedAt,
			LastSeenAt:         rec.LastSeenAt,
			AuthorizedDirCount: caps.AuthorizedDirCount,
			Capabilities: protocol.ClientDeviceCapabilitiesDTO{
				UIRich:          caps.UIRich,
				AskUserQuestion: caps.AskUserQuestion,
				TodoWrite:       caps.TodoWrite,
				ScreenCapture:   caps.ScreenCapture,
				ClipboardRead:   caps.ClipboardRead,
				ClipboardWrite:  caps.ClipboardWrite,
				OpenResource:    caps.OpenResource,
				FileRead:                caps.FileRead,
				FileWrite:               caps.FileWrite,
				ShellExec:               caps.ShellExec,
				BrowserAutomation:       caps.BrowserAutomation,
				BrowserEngine:           caps.BrowserEngine,
				BrowserMode:             caps.BrowserMode,
				BrowserRuntimeInstalled: caps.BrowserRuntimeInstalled,
			},
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ConnectedAt.Equal(out[j].ConnectedAt) {
			return out[i].ConnectedAt.After(out[j].ConnectedAt)
		}
		return out[i].InstanceID < out[j].InstanceID
	})
	return out, nil
}

// InvokeTool sends a tool_invoke RPC to the target (userID, clientInstanceID) — either locally
// or transparently across replicas via Pub/Sub — and waits for tool_result, disconnect, cancel, or timeout.
func (h *Hub) InvokeTool(
	ctx context.Context,
	userID, clientInstanceID string,
	req protocol.WSToolInvokePayload,
	timeout time.Duration,
	onProgress func(protocol.WSToolProgressPayload),
) (protocol.WSToolResultPayload, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(clientInstanceID) == "" {
		return protocol.WSToolResultPayload{}, ErrClientOffline
	}
	if strings.TrimSpace(req.CallID) == "" {
		req.CallID = "cli_" + uuid.NewString()
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if req.TimeoutMs <= 0 {
		req.TimeoutMs = int(timeout.Milliseconds())
	}
	if IsBrowserTool(req.ToolName) {
		// Only backfill tracked epoch when the caller omitted session_epoch; NEVER overwrite an explicit
		// smaller session_epoch upward so client-side EPOCH_STALE fencing remains intact.
		if req.SessionEpoch == nil && extractSessionEpochFromArgs(req.Arguments) == nil {
			if tracked := h.GetBrowserSessionEpoch(userID, clientInstanceID); tracked > 0 {
				ep := tracked
				req.SessionEpoch = &ep
			}
		}
		if req.SessionEpoch != nil && *req.SessionEpoch > 0 {
			req.Arguments = injectSessionEpochIntoArgs(req.Arguments, *req.SessionEpoch)
		}
	}

	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Check local fast path first.
	h.mu.RLock()
	localCC := h.conns[connMapKey(userID, clientInstanceID)]
	h.mu.RUnlock()

	if localCC != nil {
		waitKey := scopedCallKey(userID, clientInstanceID, req.CallID)
		w := &localWaiter{
			ch:         make(chan protocol.WSToolResultPayload, 1),
			onProgress: onProgress,
		}
		h.mu.Lock()
		h.waiters[waitKey] = w
		h.mu.Unlock()
		defer func() {
			h.mu.Lock()
			delete(h.waiters, waitKey)
			h.mu.Unlock()
		}()

		localCC.mu.Lock()
		localCC.remoteCalls[req.CallID] = struct{}{}
		localCC.remoteCallTools[req.CallID] = req.ToolName
		localCC.mu.Unlock()
		defer func() {
			localCC.mu.Lock()
			delete(localCC.remoteCalls, req.CallID)
			delete(localCC.remoteCallTools, req.CallID)
			localCC.mu.Unlock()
		}()

		if err := h.sendEnvelope(localCC, protocol.WSMsgToolInvoke, req.CallID, req); err != nil {
			return protocol.WSToolResultPayload{}, err
		}

		select {
		case res := <-w.ch:
			if !res.OK && res.ErrorCode == "client_disconnected" {
				return res, ErrClientDisconnected
			}
			return res, nil
		case <-localCC.doneCh:
			return protocol.WSToolResultPayload{
				CallID:       req.CallID,
				OK:           false,
				ErrorCode:    "client_disconnected",
				ErrorMessage: "桌面客户端连接已断开，工具执行已中断。",
			}, ErrClientDisconnected
		case <-callCtx.Done():
			_ = h.sendEnvelope(localCC, protocol.WSMsgToolCancel, req.CallID, protocol.WSToolCancelPayload{
				CallID:     req.CallID,
				ApprovalID: req.ApprovalID,
				Reason:     cancelReasonFromCtx(ctx, callCtx),
			})
			if ctx.Err() != nil {
				return protocol.WSToolResultPayload{}, ErrClientCanceled
			}
			return protocol.WSToolResultPayload{}, ErrClientTimeout
		}
	}

	// Cross-replica routing via presence lookup + RealtimeBus Pub/Sub.
	presence, err := h.GetPresence(callCtx, userID, clientInstanceID)
	if err != nil {
		return protocol.WSToolResultPayload{}, err
	}
	if presence == nil {
		return protocol.WSToolResultPayload{}, ErrClientOffline
	}
	if h.bus == nil {
		return protocol.WSToolResultPayload{}, ErrClientOffline
	}

	// Subscribe to result/progress channel BEFORE publishing command to prevent races.
	evtSub, err := h.bus.Subscribe(callCtx, callEventsChannel(userID, clientInstanceID, req.CallID))
	if err != nil {
		return protocol.WSToolResultPayload{}, err
	}
	defer evtSub.Close()
	evtCh := evtSub.Messages()

	cmdRaw, err := json.Marshal(brokerCommand{
		Kind:   "invoke",
		Invoke: &req,
	})
	if err != nil {
		return protocol.WSToolResultPayload{}, err
	}
	if err := h.bus.Publish(callCtx, instanceCmdChannel(userID, clientInstanceID), cmdRaw); err != nil {
		return protocol.WSToolResultPayload{}, err
	}

	throttleWaiter := &localWaiter{onProgress: onProgress}
	for {
		select {
		case raw, ok := <-evtCh:
			if !ok {
				return protocol.WSToolResultPayload{}, ErrClientDisconnected
			}
			var evt brokerCallEvent
			if json.Unmarshal(raw, &evt) != nil {
				continue
			}
			switch evt.Kind {
			case "progress":
				if evt.Progress != nil {
					h.emitThrottledProgress(throttleWaiter, *evt.Progress)
				}
			case "result":
				if evt.Result != nil {
					if !evt.Result.OK && evt.Result.ErrorCode == "client_disconnected" {
						return *evt.Result, ErrClientDisconnected
					}
					return *evt.Result, nil
				}
			}
		case <-callCtx.Done():
			_ = h.CancelTool(context.Background(), userID, clientInstanceID, req.CallID, req.ApprovalID, cancelReasonFromCtx(ctx, callCtx))
			// Fallback check: maybe the result landed in StateCache just as timeout fired.
			if h.cache != nil {
				if cachedRaw, found, cErr := h.cache.GetKV(context.Background(), scopedCallResultCacheKey(userID, clientInstanceID, req.CallID)); cErr == nil && found {
					var res protocol.WSToolResultPayload
					if json.Unmarshal(cachedRaw, &res) == nil {
						return res, nil
					}
				}
			}
			if ctx.Err() != nil {
				return protocol.WSToolResultPayload{}, ErrClientCanceled
			}
			return protocol.WSToolResultPayload{}, ErrClientTimeout
		}
	}
}

func cancelReasonFromCtx(parentCtx, callCtx context.Context) string {
	if parentCtx.Err() != nil {
		return "user_stopped"
	}
	if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
		return "timeout"
	}
	return "canceled"
}

// CancelTool dispatches a tool_cancel signal to (userID, clientInstanceID) either locally
// or via cross-replica Pub/Sub.
func (h *Hub) CancelTool(ctx context.Context, userID, clientInstanceID, callID, approvalID, reason string) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(clientInstanceID) == "" || strings.TrimSpace(callID) == "" {
		return nil
	}
	payload := protocol.WSToolCancelPayload{
		CallID:     callID,
		ApprovalID: approvalID,
		Reason:     reason,
	}

	h.mu.RLock()
	localCC := h.conns[connMapKey(userID, clientInstanceID)]
	h.mu.RUnlock()
	if localCC != nil {
		return h.sendEnvelope(localCC, protocol.WSMsgToolCancel, callID, payload)
	}
	if h.bus == nil {
		return nil
	}
	raw, err := json.Marshal(brokerCommand{
		Kind:   "cancel",
		Cancel: &payload,
	})
	if err != nil {
		return err
	}
	return h.bus.Publish(ctx, instanceCmdChannel(userID, clientInstanceID), raw)
}

// Shutdown sends CloseGoingAway (1001) concurrently with a short bounded timeout to all active
// WebSocket connections so desktop clients enter exponential backoff reconnect cleanly during
// rolling upgrades without half-open sockets causing head-of-line blocking (P2-7).
func (h *Hub) Shutdown(_ context.Context) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	conns := make([]*clientConn, 0, len(h.conns))
	for _, cc := range h.conns {
		conns = append(conns, cc)
	}
	h.mu.Unlock()

	var wg sync.WaitGroup
	for _, cc := range conns {
		conn := cc
		conn.closeOnce.Do(func() { close(conn.doneCh) })
		wg.Add(1)
		go func() {
			defer wg.Done()
			closeWSBounded(conn, websocket.StatusGoingAway, "server shutting down", defaultAsyncCloseTimeout)
		}()
	}
	wg.Wait()
	h.shutdownFn()
}

// ActiveConnectionCount returns the number of active local WS connections (used in metrics & tests).
func (h *Hub) ActiveConnectionCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.conns)
}
