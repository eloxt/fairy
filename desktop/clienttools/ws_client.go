package clienttools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/egoist/mygo/netproxy"

	"github.com/eloxt/fairy/shared/protocol"
)

const (
	DefaultReadLimitBytes    = 4 << 20 // 4 MiB
	DefaultHeartbeatInterval = 45 * time.Second
	DefaultDialTimeout       = 15 * time.Second
	DefaultWriteTimeout      = 10 * time.Second
	DefaultDedupeTTL         = 5 * time.Minute
	MaxReconnectDelay        = 30 * time.Second
)

// ToolInvokeHandler executes a single server-dispatched client tool call.
type ToolInvokeHandler func(ctx context.Context, req protocol.WSToolInvokePayload, onProgress func(protocol.WSToolProgressPayload)) protocol.WSToolResultPayload

// WSClientOptions configures the persistent cloud-client WebSocket channel.
type WSClientOptions struct {
	BaseURL           string
	InstanceID        string
	HTTPClient        *http.Client // optional; defaults to netproxy.Transport()
	GetAccessToken    func(ctx context.Context) (string, error)
	RefreshToken      func(ctx context.Context) (string, error)
	GetCapabilities   func() protocol.ClientCapabilitiesDTO
	GetAcceptLanguage func() string
	OnInvoke          ToolInvokeHandler
	OnToolCancel      func(protocol.WSToolCancelPayload)
	OnDisconnect      func()
	OnConnectedChange func(connected bool)
	HeartbeatInterval time.Duration
	DialTimeout       time.Duration
	InitialBackoff    time.Duration
	MaxBackoff        time.Duration
	JitterFunc        func() float64 // returns [0, 1); defaults to rand.Float64
}

// WSClient maintains a zero-CGO persistent WebSocket connection to GET /v1/client-tools/ws
// with header-only authentication, Ping/Pong + 45s application heartbeat, >=60s exponential
// backoff reconnection, real-time capability sync, and bidirectional tool cancellation.
type WSClient struct {
	opts WSClientOptions

	mu          sync.Mutex
	ctx         context.Context
	cancel      context.CancelFunc
	started     bool
	connected   bool
	activeConn  *websocket.Conn
	sendCh      chan []byte
	inFlight    map[string]context.CancelFunc
	recentCalls map[string]time.Time
	doneCh      chan struct{}
	kickCh      chan struct{}
}

func NewWSClient(opts WSClientOptions) *WSClient {
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = DefaultDialTimeout
	}
	if opts.InitialBackoff <= 0 {
		opts.InitialBackoff = 1 * time.Second
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = MaxReconnectDelay
	}
	if opts.JitterFunc == nil {
		opts.JitterFunc = rand.Float64
	}
	return &WSClient{
		opts:        opts,
		inFlight:    make(map[string]context.CancelFunc),
		recentCalls: make(map[string]time.Time),
		kickCh:      make(chan struct{}, 1),
	}
}

// Kick wakes the reconnect backoff timer immediately when the WS client is disconnected
// (for example, when the desktop window regains focus after system sleep/wake).
func (c *WSClient) Kick() {
	if c == nil || c.kickCh == nil {
		return
	}
	if c.IsConnected() {
		return
	}
	select {
	case c.kickCh <- struct{}{}:
	default:
	}
}

// BuildWSURL converts an http(s) Fairy server base URL into the exact /v1/client-tools/ws endpoint
// with zero query parameters (credentials are strictly carried in HTTP headers).
func BuildWSURL(baseURL string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmed == "" {
		return "", errors.New("empty server base url")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid server base url: %q", baseURL)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "ws":
		u.Scheme = "ws"
	case "https", "wss":
		u.Scheme = "wss"
	default:
		return "", fmt.Errorf("unsupported url scheme: %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/client-tools/ws"
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// ReconnectDelay computes exponential backoff (1s -> 2s -> 4s -> 8s -> 16s -> 30s max)
// with +/-20% jitter so retries reliably span well beyond the 60s OPS-1 deployment window.
func ReconnectDelay(attempt int, initial, maxDelay time.Duration, jitter func() float64) time.Duration {
	if initial <= 0 {
		initial = 1 * time.Second
	}
	if maxDelay <= 0 {
		maxDelay = MaxReconnectDelay
	}
	if attempt < 0 {
		attempt = 0
	}
	delay := initial
	for i := 0; i < attempt && delay < maxDelay; i++ {
		if delay > maxDelay/2 {
			delay = maxDelay
			break
		}
		delay *= 2
	}
	if delay > maxDelay {
		delay = maxDelay
	}
	if jitter != nil {
		f := jitter()
		if f < 0 {
			f = 0
		} else if f > 1 {
			f = 1
		}
		// Scale by [0.8, 1.2]
		factor := 0.8 + 0.4*f
		delay = time.Duration(float64(delay) * factor)
		if delay <= 0 {
			delay = time.Millisecond
		}
	}
	return delay
}

// Start launches the background connection & reconnect loop (idempotent).
// If a previous runLoop is still shutting down, Start waits for it to exit
// before launching a new loop so two runLoops never overlap or race on doneCh.
func (c *WSClient) Start(parent context.Context) {
	if parent == nil {
		parent = context.Background()
	}
	for {
		c.mu.Lock()
		if c.started {
			c.mu.Unlock()
			return
		}
		if c.doneCh != nil {
			prevDone := c.doneCh
			c.mu.Unlock()
			<-prevDone
			continue
		}
		ctx, cancel := context.WithCancel(parent)
		doneCh := make(chan struct{})
		c.ctx = ctx
		c.cancel = cancel
		c.started = true
		c.doneCh = doneCh
		c.mu.Unlock()

		go c.runLoop(ctx, doneCh)
		return
	}
}

// Close immediately disconnects the WebSocket, cancels all in-flight local tool executions,
// and waits for the background loop to terminate cleanly (zero goroutine/timer leaks).
func (c *WSClient) Close() {
	c.mu.Lock()
	cancel := c.cancel
	conn := c.activeConn
	doneCh := c.doneCh
	if !c.started && doneCh == nil {
		c.mu.Unlock()
		return
	}
	c.started = false
	c.cancel = nil
	c.activeConn = nil
	c.sendCh = nil
	c.connected = false
	inFlight := make([]context.CancelFunc, 0, len(c.inFlight))
	for k, fn := range c.inFlight {
		inFlight = append(inFlight, fn)
		delete(c.inFlight, k)
	}
	c.mu.Unlock()

	for _, fn := range inFlight {
		fn()
	}
	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "client closing")
	}
	if cancel != nil {
		cancel()
	}
	if doneCh != nil {
		<-doneCh
	}
	if c.opts.OnDisconnect != nil {
		c.opts.OnDisconnect()
	}
}

// IsConnected reports whether the WebSocket currently has an established session.
func (c *WSClient) IsConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

// UpdateCapabilities pushes an immediate capabilities_update frame over the active WS connection.
// Safe to call when disconnected (the next hello handshake will report the latest capabilities).
func (c *WSClient) UpdateCapabilities(caps protocol.ClientCapabilitiesDTO) error {
	raw, err := marshalWSEnvelope(protocol.WSMsgCapabilitiesUpdate, "", caps)
	if err != nil {
		return err
	}
	return c.enqueueRaw(raw)
}

func (c *WSClient) enqueueRaw(raw []byte) error {
	c.mu.Lock()
	ch := c.sendCh
	c.mu.Unlock()
	if ch == nil {
		return errors.New("ws client not connected")
	}
	select {
	case ch <- raw:
		return nil
	default:
		return errors.New("ws outbound queue full")
	}
}

func (c *WSClient) httpClientForDial() *http.Client {
	if c.opts.HTTPClient != nil {
		return c.opts.HTTPClient
	}
	return &http.Client{
		Transport: netproxy.Transport(),
	}
}

func (c *WSClient) setConnected(v bool) {
	c.mu.Lock()
	changed := c.connected != v
	c.connected = v
	cb := c.opts.OnConnectedChange
	c.mu.Unlock()
	if changed && cb != nil {
		cb(v)
	}
}

func (c *WSClient) runLoop(ctx context.Context, doneCh chan struct{}) {
	defer func() {
		c.setConnected(false)
		c.cancelAllInFlight()
		c.mu.Lock()
		if c.doneCh == doneCh {
			c.started = false
			c.doneCh = nil
		}
		c.mu.Unlock()
		close(doneCh)
	}()

	attempt := 0
	forceRefresh := false

	for ctx.Err() == nil {
		wsURL, err := BuildWSURL(c.opts.BaseURL)
		if err != nil || strings.TrimSpace(c.opts.InstanceID) == "" {
			// Invalid config; wait until canceled or retried later.
			delay := ReconnectDelay(attempt, c.opts.InitialBackoff, c.opts.MaxBackoff, c.opts.JitterFunc)
			attempt++
			kicked, ok := sleepOrKick(ctx, delay, c.kickCh)
			if !ok {
				return
			}
			if kicked {
				attempt = 0
			}
			continue
		}

		token, tokErr := c.resolveToken(ctx, forceRefresh)
		forceRefresh = false
		if tokErr != nil || strings.TrimSpace(token) == "" {
			delay := ReconnectDelay(attempt, c.opts.InitialBackoff, c.opts.MaxBackoff, c.opts.JitterFunc)
			attempt++
			kicked, ok := sleepOrKick(ctx, delay, c.kickCh)
			if !ok {
				return
			}
			if kicked {
				attempt = 0
			}
			continue
		}

		headers := http.Header{}
		headers.Set("Authorization", "Bearer "+token)
		headers.Set(protocol.HeaderFairyClientInstanceID, strings.TrimSpace(c.opts.InstanceID))
		if c.opts.GetAcceptLanguage != nil {
			if acceptLang := strings.TrimSpace(c.opts.GetAcceptLanguage()); acceptLang != "" {
				headers.Set(protocol.HeaderAcceptLanguage, acceptLang)
			}
		}

		dialCtx, dialCancel := context.WithTimeout(ctx, c.opts.DialTimeout)
		conn, resp, dialErr := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
			HTTPClient: c.httpClientForDial(),
			HTTPHeader: headers,
		})
		dialCancel()

		if dialErr != nil {
			if resp != nil && resp.StatusCode == http.StatusUnauthorized && c.opts.RefreshToken != nil {
				forceRefresh = true
			}
			delay := ReconnectDelay(attempt, c.opts.InitialBackoff, c.opts.MaxBackoff, c.opts.JitterFunc)
			attempt++
			kicked, ok := sleepOrKick(ctx, delay, c.kickCh)
			if !ok {
				return
			}
			if kicked {
				attempt = 0
			}
			continue
		}

		// Connected: reset backoff attempt counter and run session until disconnect.
		attempt = 0
		c.runSession(ctx, conn)
		c.setConnected(false)
		c.cancelAllInFlight()
		if c.opts.OnDisconnect != nil {
			c.opts.OnDisconnect()
		}

		if ctx.Err() != nil {
			return
		}

		delay := ReconnectDelay(attempt, c.opts.InitialBackoff, c.opts.MaxBackoff, c.opts.JitterFunc)
		attempt++
		kicked, ok := sleepOrKick(ctx, delay, c.kickCh)
		if !ok {
			return
		}
		if kicked {
			attempt = 0
		}
	}
}

func (c *WSClient) resolveToken(ctx context.Context, forceRefresh bool) (string, error) {
	if forceRefresh && c.opts.RefreshToken != nil {
		if tok, err := c.opts.RefreshToken(ctx); err == nil && strings.TrimSpace(tok) != "" {
			return strings.TrimSpace(tok), nil
		}
	}
	if c.opts.GetAccessToken != nil {
		tok, err := c.opts.GetAccessToken(ctx)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(tok), nil
	}
	return "", errors.New("no token provider configured")
}

func (c *WSClient) currentCapabilities() protocol.ClientCapabilitiesDTO {
	if c.opts.GetCapabilities != nil {
		caps := c.opts.GetCapabilities()
		caps.InstanceID = c.opts.InstanceID
		return caps
	}
	return protocol.ClientCapabilitiesDTO{
		InstanceID:     c.opts.InstanceID,
		PermissionMode: protocol.ClientPermissionTiered,
	}
}

func (c *WSClient) runSession(parent context.Context, conn *websocket.Conn) {
	conn.SetReadLimit(DefaultReadLimitBytes)

	sessCtx, sessCancel := context.WithCancel(parent)
	sendCh := make(chan []byte, 64)

	c.mu.Lock()
	c.activeConn = conn
	c.sendCh = sendCh
	c.mu.Unlock()

	defer func() {
		sessCancel()
		c.mu.Lock()
		if c.activeConn == conn {
			c.activeConn = nil
			c.sendCh = nil
		}
		c.mu.Unlock()
		_ = conn.CloseNow()
	}()

	var wg sync.WaitGroup

	// Writer goroutine
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-sessCtx.Done():
				return
			case msg := <-sendCh:
				wCtx, wCancel := context.WithTimeout(sessCtx, DefaultWriteTimeout)
				err := conn.Write(wCtx, websocket.MessageText, msg)
				wCancel()
				if err != nil {
					sessCancel()
					return
				}
			}
		}
	}()

	// Send immediate zero-privacy hello handshake frame.
	helloRaw, err := marshalWSEnvelope(protocol.WSMsgHello, "", protocol.WSHelloPayload{
		Capabilities: c.currentCapabilities(),
	})
	if err != nil || c.enqueueRaw(helloRaw) != nil {
		sessCancel()
		wg.Wait()
		return
	}
	c.setConnected(true)

	// Application-level 45s heartbeat goroutine (supplements protocol-level Ping/Pong).
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(c.opts.HeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-sessCtx.Done():
				return
			case <-ticker.C:
				caps := c.currentCapabilities()
				hbRaw, mErr := marshalWSEnvelope(protocol.WSMsgHeartbeat, "", protocol.WSHeartbeatPayload{
					Capabilities: &caps,
				})
				if mErr != nil {
					continue
				}
				if c.enqueueRaw(hbRaw) != nil {
					sessCancel()
					return
				}
			}
		}
	}()

	// Blocking read loop (coder/websocket automatically responds to server Ping frames here).
	for {
		msgType, data, readErr := conn.Read(sessCtx)
		if readErr != nil {
			break
		}
		if msgType != websocket.MessageText && msgType != websocket.MessageBinary {
			continue
		}
		c.handleServerFrame(sessCtx, data)
	}

	sessCancel()
	wg.Wait()
}

func (c *WSClient) handleServerFrame(sessCtx context.Context, raw []byte) {
	var env protocol.WSClientEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return
	}
	switch env.Type {
	case protocol.WSMsgHelloAck, protocol.WSMsgHeartbeatAck:
		return
	case protocol.WSMsgToolCancel:
		var cancelReq protocol.WSToolCancelPayload
		if len(env.Payload) > 0 {
			_ = json.Unmarshal(env.Payload, &cancelReq)
		}
		if strings.TrimSpace(cancelReq.CallID) == "" {
			cancelReq.CallID = strings.TrimSpace(env.CallID)
		}
		if cancelReq.CallID != "" {
			c.cancelInFlight(cancelReq.CallID)
		}
		if c.opts.OnToolCancel != nil {
			go c.opts.OnToolCancel(cancelReq)
		}
	case protocol.WSMsgToolInvoke:
		var req protocol.WSToolInvokePayload
		if err := json.Unmarshal(env.Payload, &req); err != nil {
			return
		}
		if req.CallID == "" {
			req.CallID = env.CallID
		}
		if strings.TrimSpace(req.CallID) == "" {
			return
		}
		if !c.markCallIfFresh(req.CallID) {
			return
		}
		go c.dispatchToolInvoke(sessCtx, req)
	}
}

func (c *WSClient) markCallIfFresh(callID string) bool {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, ts := range c.recentCalls {
		if now.Sub(ts) > DefaultDedupeTTL {
			delete(c.recentCalls, id)
		}
	}
	if _, seen := c.recentCalls[callID]; seen {
		return false
	}
	c.recentCalls[callID] = now
	return true
}

func (c *WSClient) dispatchToolInvoke(sessCtx context.Context, req protocol.WSToolInvokePayload) {
	timeout := 30 * time.Second
	if req.TimeoutMs > 0 {
		timeout = time.Duration(req.TimeoutMs) * time.Millisecond
	}
	callCtx, callCancel := context.WithTimeout(sessCtx, timeout)
	c.mu.Lock()
	c.inFlight[req.CallID] = callCancel
	c.mu.Unlock()

	defer func() {
		callCancel()
		c.mu.Lock()
		delete(c.inFlight, req.CallID)
		c.mu.Unlock()
	}()

	start := time.Now()
	var res protocol.WSToolResultPayload
	if c.opts.OnInvoke == nil {
		res = protocol.WSToolResultPayload{
			CallID:       req.CallID,
			ApprovalID:   req.ApprovalID,
			ToolName:     req.ToolName,
			OK:           false,
			ErrorCode:    "executor_unavailable",
			ErrorMessage: ctT("ct.ws.executor_unavailable"),
		}
	} else {
		onProgress := func(prog protocol.WSToolProgressPayload) {
			if prog.CallID == "" {
				prog.CallID = req.CallID
			}
			if prog.ApprovalID == "" {
				prog.ApprovalID = req.ApprovalID
			}
			if prog.ToolName == "" {
				prog.ToolName = req.ToolName
			}
			if raw, err := marshalWSEnvelope(protocol.WSMsgToolProgress, prog.CallID, prog); err == nil {
				_ = c.enqueueRaw(raw)
			}
		}
		res = c.opts.OnInvoke(callCtx, req, onProgress)
	}

	if res.CallID == "" {
		res.CallID = req.CallID
	}
	if res.ApprovalID == "" {
		res.ApprovalID = req.ApprovalID
	}
	if res.ToolName == "" {
		res.ToolName = req.ToolName
	}
	if res.DurationMs <= 0 {
		res.DurationMs = time.Since(start).Milliseconds()
	}

	if raw, err := marshalWSEnvelope(protocol.WSMsgToolResult, res.CallID, res); err == nil {
		_ = c.enqueueRaw(raw)
	}
}

func (c *WSClient) cancelInFlight(callID string) {
	c.mu.Lock()
	fn, ok := c.inFlight[callID]
	if ok {
		delete(c.inFlight, callID)
	}
	c.mu.Unlock()
	if ok && fn != nil {
		fn()
	}
}

func (c *WSClient) cancelAllInFlight() {
	c.mu.Lock()
	fns := make([]context.CancelFunc, 0, len(c.inFlight))
	for k, fn := range c.inFlight {
		fns = append(fns, fn)
		delete(c.inFlight, k)
	}
	c.mu.Unlock()
	for _, fn := range fns {
		if fn != nil {
			fn()
		}
	}
}

func marshalWSEnvelope(msgType protocol.WSMessageType, callID string, payload any) ([]byte, error) {
	var rawPayload json.RawMessage
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		rawPayload = b
	}
	now := time.Now().UTC()
	return json.Marshal(protocol.WSClientEnvelope{
		Type:      msgType,
		CallID:    callID,
		Timestamp: &now,
		Payload:   rawPayload,
	})
}

func sleepOrKick(ctx context.Context, d time.Duration, kickCh <-chan struct{}) (kicked bool, ok bool) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, false
	case <-kickCh:
		return true, true
	case <-timer.C:
		return false, true
	}
}
