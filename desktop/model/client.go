package model

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

const refreshTokenSecretKey = "refresh_token"

// APIError represents a structured error returned by Fairy Server.
type APIError struct {
	StatusCode int
	Code       protocol.ErrorCode
	Message    string
	RawDetails json.RawMessage
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("http %d: %s", e.StatusCode, e.Message)
}

// FormatMemoryActionError converts memory mutation/revert API errors into localized user-facing
// messages without technical error codes such as "ERR_CONFLICT:".
func FormatMemoryActionError(err error) string {
	return FormatMemoryActionErrorLang(ActiveLang(), err)
}

// FormatMemoryActionErrorLang formats a memory mutation/revert error for lang ("zh-Hans" or "en").
func FormatMemoryActionErrorLang(lang string, err error) string {
	if err == nil {
		return ""
	}
	norm := NormalizeResolvedLang(lang)
	mapKnown := func(msg string, isConflict bool) string {
		clean := stripErrCodePrefix(msg)
		low := strings.ToLower(clean)
		switch {
		case strings.Contains(low, "already been reverted") || strings.Contains(low, "already reverted"):
			return TrLang(norm, "mem.already_reverted")
		case strings.Contains(low, "cannot revert") || strings.Contains(low, "not revertible") || strings.Contains(low, "cannot be reverted"):
			return TrLang(norm, "mem.not_revertible")
		case strings.Contains(low, "soft buffer") || strings.Contains(low, "memory_budget_exceeded") || strings.Contains(low, "hot memory full") || strings.Contains(low, "token limit"):
			return TrLang(norm, "mem.full")
		case isConflict && clean == "":
			return TrLang(norm, "mem.state_changed")
		case isConflict && (strings.Contains(low, "conflict") || strings.Contains(low, "version") || strings.Contains(low, "modified")):
			return TrLang(norm, "mem.updated_elsewhere")
		default:
			if messageMatchesLanguage(norm, clean) {
				return clean
			}
			return ""
		}
	}

	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		lower := strings.ToLower(apiErr.Message + " " + string(apiErr.Code))
		if apiErr.Code == protocol.ErrMemoryBudgetExceeded ||
			(apiErr.StatusCode == http.StatusUnprocessableEntity &&
				(strings.Contains(lower, "budget") || strings.Contains(lower, "buffer") || strings.Contains(lower, "token") || strings.Contains(lower, "full") || strings.Contains(lower, "limit"))) {
			return TrLang(norm, "mem.full")
		}
		isConflict := apiErr.StatusCode == http.StatusConflict || apiErr.Code == protocol.ErrConflict
		if mapped := mapKnown(apiErr.Message, isConflict); mapped != "" {
			return mapped
		}
		if isConflict {
			return TrLang(norm, "mem.state_changed")
		}
		return LocalizeAPIError(norm, apiErr.Code, apiErr.StatusCode, apiErr.Message)
	}
	if mapped := mapKnown(err.Error(), false); mapped != "" {
		return mapped
	}
	return LocalizeError(norm, err)
}

func containsCJK(s string) bool {
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			return true
		}
	}
	return false
}

// MemoryConflictError carries the server's latest memory snapshot on 409 ERR_CONFLICT
// so the UI preserves the user's draft and offers side-by-side resolution.
type MemoryConflictError struct {
	ExpectedVersion int
	Latest          protocol.MemoryDTO
	Message         string
}

func (e *MemoryConflictError) Error() string {
	return fmt.Sprintf("memory conflict (expected v%d, latest v%d): %s", e.ExpectedVersion, e.Latest.Version, e.Message)
}

// CreateMemoryResponse matches POST /v1/memories {"data": {...}} envelope.
type CreateMemoryResponse struct {
	Memory          protocol.MemoryDTO         `json:"memory"`
	Revision        protocol.MemoryRevisionDTO `json:"revision"`
	RedactedSecrets bool                       `json:"redacted_secrets"`
	SoftLengthWarn  bool                       `json:"soft_length_warn"`
}

// AdminEmbeddingConfigDTO matches GET/PUT /v1/admin/embedding-config {"data": {...}}.
type AdminEmbeddingConfigDTO struct {
	Provider         string `json:"provider"`
	BaseURL          string `json:"base_url"`
	ProviderModelID  string `json:"provider_model_id"`
	DisplayName      string `json:"display_name"`
	APIKeyMasked     string `json:"api_key_masked"`
	HasAPIKey        bool   `json:"has_api_key"`
	Dimensions       int    `json:"dimensions"`
	PriceInputMicros int64  `json:"price_input_micros"`
	Enabled          bool   `json:"enabled"`
}

// UpdateAdminEmbeddingConfigRequest is the PUT /v1/admin/embedding-config body.
type UpdateAdminEmbeddingConfigRequest struct {
	Provider         string `json:"provider"`
	BaseURL          string `json:"base_url"`
	ProviderModelID  string `json:"provider_model_id"`
	DisplayName      string `json:"display_name"`
	APIKey           string `json:"api_key"`
	Dimensions       int    `json:"dimensions"`
	PriceInputMicros int64  `json:"price_input_micros"`
	Enabled          bool   `json:"enabled"`
}

// RunSSEEvent is a parsed event from GET /v1/runs/{run_id}/stream.
type RunSSEEvent struct {
	ID      string
	Event   protocol.SSEEventType
	RawData json.RawMessage
}

// Client handles all Fairy V1 REST + SSE network calls with automatic JWT refresh & rotation.
type Client struct {
	httpClient   *http.Client
	uploadClient *http.Client
	streamClient *http.Client
	secrets      SecretStore
	deviceID     string

	mu                     sync.RWMutex
	baseURL                string
	timezone               string
	acceptLanguage         string
	acceptLanguageProvider func() string
	clientInstanceID       string
	accessToken      string
	accessExpires    time.Time
	tokenGen         uint64
	onAuthRevoked    func(code protocol.ErrorCode, message string)

	tokenOpMu sync.Mutex
	refreshMu sync.Mutex
}

func NewClient(baseURL, deviceID string, secrets SecretStore, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	// Stream client must not enforce a short overall request timeout on long-lived SSE connections.
	streamClient := &http.Client{
		Transport: httpClient.Transport,
	}
	uploadTimeout := 90 * time.Second
	if httpClient.Timeout > uploadTimeout {
		uploadTimeout = httpClient.Timeout
	}
	uploadClient := &http.Client{
		Transport: httpClient.Transport,
		Timeout:   uploadTimeout,
	}
	if secrets == nil {
		secrets = NewMemorySecretStore()
	}
	return &Client{
		httpClient:   httpClient,
		uploadClient: uploadClient,
		streamClient: streamClient,
		secrets:      secrets,
		deviceID:     deviceID,
		baseURL:      strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		timezone:     DetectLocalTimezone(),
	}
}

func (c *Client) SetAcceptLanguage(lang string) {
	c.mu.Lock()
	if strings.TrimSpace(lang) == "" {
		c.acceptLanguage = ""
	} else {
		c.acceptLanguage = AcceptLanguageHeader(lang)
	}
	c.mu.Unlock()
}

func (c *Client) SetAcceptLanguageProvider(fn func() string) {
	c.mu.Lock()
	c.acceptLanguageProvider = fn
	c.mu.Unlock()
}

func (c *Client) AcceptLanguage() string {
	c.mu.RLock()
	fn := c.acceptLanguageProvider
	explicit := c.acceptLanguage
	c.mu.RUnlock()
	if explicit != "" {
		return explicit
	}
	if fn != nil {
		if v := strings.TrimSpace(fn()); v != "" {
			return AcceptLanguageHeader(v)
		}
	}
	return AcceptLanguageHeader(ActiveLang())
}

func (c *Client) applyAcceptLanguage(req *http.Request) {
	if req == nil {
		return
	}
	if lang := c.AcceptLanguage(); lang != "" {
		req.Header.Set(protocol.HeaderAcceptLanguage, lang)
	}
}

func (c *Client) SetTimezone(tz string) {
	norm, ok := NormalizeIANATimezone(tz)
	if !ok {
		return
	}
	c.mu.Lock()
	c.timezone = norm
	c.mu.Unlock()
}

func (c *Client) Timezone() string {
	c.mu.RLock()
	tz := c.timezone
	c.mu.RUnlock()
	if tz == "" {
		return DetectLocalTimezone()
	}
	return tz
}

func (c *Client) SetBaseURL(raw string) {
	c.mu.Lock()
	c.baseURL = strings.TrimRight(strings.TrimSpace(raw), "/")
	c.mu.Unlock()
}

func (c *Client) BaseURL() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.baseURL
}

func (c *Client) SetClientInstanceID(id string) {
	c.mu.Lock()
	c.clientInstanceID = strings.TrimSpace(id)
	c.mu.Unlock()
}

func (c *Client) ClientInstanceID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.clientInstanceID
}

func (c *Client) HTTPClient() *http.Client {
	return c.httpClient
}

func (c *Client) AccessToken(ctx context.Context) (string, error) {
	return c.getAccessToken(ctx)
}

func (c *Client) ForceRefreshAccessToken(ctx context.Context) (string, error) {
	res, err := c.Refresh(ctx)
	if err != nil {
		return "", err
	}
	return res.AccessToken, nil
}

func (c *Client) SetOnAuthRevoked(fn func(code protocol.ErrorCode, message string)) {
	c.mu.Lock()
	c.onAuthRevoked = fn
	c.mu.Unlock()
}

func (c *Client) currentTokenGen() uint64 {
	c.mu.RLock()
	gen := c.tokenGen
	c.mu.RUnlock()
	return gen
}

func (c *Client) SetTokens(accessToken string, accessExpires time.Time, refreshToken string) error {
	c.tokenOpMu.Lock()
	defer c.tokenOpMu.Unlock()
	if refreshToken != "" {
		if err := c.secrets.Set(refreshTokenSecretKey, refreshToken); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.accessToken = accessToken
	c.accessExpires = accessExpires
	c.tokenGen++
	c.mu.Unlock()
	return nil
}

func (c *Client) ClearTokens() {
	c.tokenOpMu.Lock()
	defer c.tokenOpMu.Unlock()
	c.mu.Lock()
	c.accessToken = ""
	c.accessExpires = time.Time{}
	c.tokenGen++
	c.mu.Unlock()
	_ = c.secrets.Delete(refreshTokenSecretKey)
}

// BumpTokenGen invalidates any in-flight Refresh or authenticated request belonging to a prior
// auth session generation without erasing persisted secrets.
func (c *Client) BumpTokenGen() uint64 {
	c.tokenOpMu.Lock()
	defer c.tokenOpMu.Unlock()
	c.mu.Lock()
	c.tokenGen++
	gen := c.tokenGen
	c.mu.Unlock()
	return gen
}

func (c *Client) HasRefreshToken() bool {
	c.tokenOpMu.Lock()
	tok, err := c.secrets.Get(refreshTokenSecretKey)
	c.tokenOpMu.Unlock()
	return err == nil && strings.TrimSpace(tok) != ""
}

func (c *Client) currentPlatform() protocol.DevicePlatform {
	switch runtime.GOOS {
	case "darwin":
		return protocol.PlatformMacOS
	case "windows":
		return protocol.PlatformWindows
	case "linux":
		return protocol.PlatformLinux
	default:
		return protocol.PlatformUnknown
	}
}

func (c *Client) getAccessToken(ctx context.Context) (string, error) {
	c.mu.RLock()
	tok := c.accessToken
	exp := c.accessExpires
	c.mu.RUnlock()

	if tok != "" && (exp.IsZero() || time.Now().UTC().Add(30*time.Second).Before(exp)) {
		return tok, nil
	}
	if !c.HasRefreshToken() {
		return tok, nil
	}
	refreshed, err := c.Refresh(ctx)
	if err != nil {
		return "", err
	}
	return refreshed.AccessToken, nil
}

// notifyRevokedForGen clears tokens and invokes onAuthRevoked ONLY if tokenGen has not changed
// since the failing request started, preventing a stale in-flight 401/revocation from evicting
// a newly logged-in session.
func (c *Client) notifyRevokedForGen(expectedGen uint64, expectedRefreshTok string, code protocol.ErrorCode, message string) bool {
	c.tokenOpMu.Lock()
	if c.currentTokenGen() != expectedGen {
		c.tokenOpMu.Unlock()
		return false
	}
	if expectedRefreshTok != "" {
		curRefresh, _ := c.secrets.Get(refreshTokenSecretKey)
		if curRefresh != expectedRefreshTok {
			c.tokenOpMu.Unlock()
			return false
		}
	}
	c.mu.Lock()
	c.accessToken = ""
	c.accessExpires = time.Time{}
	c.tokenGen++
	cb := c.onAuthRevoked
	c.mu.Unlock()
	_ = c.secrets.Delete(refreshTokenSecretKey)
	c.tokenOpMu.Unlock()
	if cb != nil {
		cb(code, message)
	}
	return true
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, authRequired bool, out any) error {
	var bodyBytes []byte
	if body != nil {
		var err error
		bodyBytes, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
	}

	var reqTokenGen uint64
	attempt := func(forceRefresh bool) (*http.Response, []byte, error) {
		var tok string
		if authRequired {
			var err error
			if forceRefresh {
				res, rErr := c.Refresh(ctx)
				if rErr != nil {
					return nil, nil, rErr
				}
				tok = res.AccessToken
			} else {
				tok, err = c.getAccessToken(ctx)
				if err != nil {
					return nil, nil, err
				}
			}
			reqTokenGen = c.currentTokenGen()
		}

		var reader io.Reader
		if len(bodyBytes) > 0 {
			reader = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.BaseURL()+path, reader)
		if err != nil {
			return nil, nil, err
		}
		if len(bodyBytes) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if tz := c.Timezone(); tz != "" {
			req.Header.Set(protocol.HeaderFairyTimezone, tz)
		}
		if instID := c.ClientInstanceID(); instID != "" {
			req.Header.Set(protocol.HeaderFairyClientInstanceID, instID)
		}
		c.applyAcceptLanguage(req)
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return resp, nil, err
		}
		return resp, raw, nil
	}

	resp, raw, err := attempt(false)
	if err != nil {
		return err
	}

	// Retry once on 401 by rotating refresh token.
	if resp.StatusCode == http.StatusUnauthorized && authRequired && c.HasRefreshToken() {
		resp2, raw2, err2 := attempt(true)
		if err2 == nil {
			resp, raw = resp2, raw2
		} else {
			return err2
		}
	}

	if resp.StatusCode >= 400 {
		apiErr := parseAPIError(resp.StatusCode, raw)
		if authRequired && (apiErr.Code == protocol.ErrAccountDisabled || apiErr.Code == protocol.ErrAccountRejected) {
			c.notifyRevokedForGen(reqTokenGen, "", apiErr.Code, apiErr.Message)
		} else if authRequired && resp.StatusCode == http.StatusUnauthorized {
			c.notifyRevokedForGen(reqTokenGen, "", protocol.ErrUnauthorized, apiErr.Message)
		}
		return apiErr
	}

	if out == nil || len(raw) == 0 {
		return nil
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("decode api envelope: %w", err)
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("decode response data: %w", err)
	}
	return nil
}

func parseAPIError(status int, raw []byte) *APIError {
	var env struct {
		Error *struct {
			Code    protocol.ErrorCode `json:"code"`
			Message string             `json:"message"`
			Details json.RawMessage    `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Error != nil {
		return &APIError{
			StatusCode: status,
			Code:       env.Error.Code,
			Message:    env.Error.Message,
			RawDetails: env.Error.Details,
		}
	}
	return &APIError{
		StatusCode: status,
		Code:       protocol.ErrInternal,
		Message:    strings.TrimSpace(string(raw)),
	}
}

// --- Auth ---

func (c *Client) Register(ctx context.Context, req protocol.RegisterRequest) (protocol.RegisterResponse, error) {
	var out protocol.RegisterResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/auth/register", req, false, &out)
	return out, err
}

func (c *Client) Login(ctx context.Context, email, password string) (protocol.AuthTokenResponse, error) {
	var out protocol.AuthTokenResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/auth/login", protocol.LoginRequest{
		Email:    email,
		Password: password,
		DeviceID: c.deviceID,
		Platform: c.currentPlatform(),
	}, false, &out)
	if err != nil {
		return out, err
	}
	if err := c.SetTokens(out.AccessToken, out.AccessExpiresAt, out.RefreshToken); err != nil {
		return out, err
	}
	return out, nil
}

func (c *Client) Refresh(ctx context.Context) (protocol.AuthTokenResponse, error) {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()

	c.tokenOpMu.Lock()
	startGen := c.currentTokenGen()
	refreshTok, err := c.secrets.Get(refreshTokenSecretKey)
	c.tokenOpMu.Unlock()
	if err != nil || strings.TrimSpace(refreshTok) == "" {
		return protocol.AuthTokenResponse{}, &APIError{
			StatusCode: http.StatusUnauthorized,
			Code:       protocol.ErrUnauthorized,
			Message:    "missing refresh token",
		}
	}

	var out protocol.AuthTokenResponse
	err = c.doJSON(ctx, http.MethodPost, "/v1/auth/refresh", protocol.RefreshRequest{
		RefreshToken: refreshTok,
		DeviceID:     c.deviceID,
		Platform:     c.currentPlatform(),
	}, false, &out)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return protocol.AuthTokenResponse{}, ctx.Err()
		}
		// Verify tokens were NOT superseded by a concurrent Login/SetTokens/Logout before revoking.
		var apiErr *APIError
		if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusUnauthorized || apiErr.Code == protocol.ErrAccountDisabled || apiErr.Code == protocol.ErrAccountRejected) {
			if !c.notifyRevokedForGen(startGen, refreshTok, apiErr.Code, apiErr.Message) {
				return protocol.AuthTokenResponse{}, context.Canceled
			}
		}
		return out, err
	}

	// Atomically commit rotated tokens ONLY if tokenGen & refreshTok still match the pre-request snapshot.
	c.tokenOpMu.Lock()
	curRefresh, _ := c.secrets.Get(refreshTokenSecretKey)
	if c.currentTokenGen() != startGen || curRefresh != refreshTok {
		c.tokenOpMu.Unlock()
		return protocol.AuthTokenResponse{}, context.Canceled
	}
	if out.RefreshToken != "" {
		if setErr := c.secrets.Set(refreshTokenSecretKey, out.RefreshToken); setErr != nil {
			c.tokenOpMu.Unlock()
			return out, setErr
		}
	}
	c.mu.Lock()
	c.accessToken = out.AccessToken
	c.accessExpires = out.AccessExpiresAt
	c.tokenGen++
	c.mu.Unlock()
	c.tokenOpMu.Unlock()
	return out, nil
}

func (c *Client) Logout(ctx context.Context, allDevices bool) error {
	var err error
	if allDevices {
		err = c.doJSON(ctx, http.MethodPost, "/v1/auth/logout-all", nil, true, nil)
	} else {
		refreshTok, _ := c.secrets.Get(refreshTokenSecretKey)
		err = c.doJSON(ctx, http.MethodPost, "/v1/auth/logout", protocol.LogoutRequest{
			RefreshToken: refreshTok,
			AllDevices:   false,
		}, true, nil)
	}
	c.ClearTokens()
	return err
}

func (c *Client) ChangePassword(ctx context.Context, req protocol.ChangePasswordRequest) (protocol.ChangePasswordResponse, error) {
	var out protocol.ChangePasswordResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/auth/change-password", req, true, &out)
	return out, err
}

func (c *Client) ResetPassword(ctx context.Context, req protocol.ResetPasswordRequest) error {
	return c.doJSON(ctx, http.MethodPost, "/v1/auth/reset-password", req, false, nil)
}

func (c *Client) MeFull(ctx context.Context) (protocol.MeResponse, error) {
	var out protocol.MeResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/auth/me", nil, true, &out)
	return out, err
}

func (c *Client) Me(ctx context.Context) (protocol.UserDTO, error) {
	out, err := c.MeFull(ctx)
	return out.User, err
}

// --- Attachments (V2.1 Multimodal) ---

func (c *Client) UploadAttachment(ctx context.Context, botID, filename string, data []byte) (protocol.AttachmentDTO, error) {
	if strings.TrimSpace(filename) == "" {
		filename = "attachment"
	}
	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return protocol.AttachmentDTO{}, fmt.Errorf("create multipart file part: %w", err)
	}
	if _, err := fw.Write(data); err != nil {
		return protocol.AttachmentDTO{}, fmt.Errorf("write multipart file part: %w", err)
	}
	if err := mw.Close(); err != nil {
		return protocol.AttachmentDTO{}, fmt.Errorf("close multipart writer: %w", err)
	}
	payload := bodyBuf.Bytes()
	contentType := mw.FormDataContentType()
	uploadURL := c.BaseURL() + "/v1/bots/" + url.PathEscape(botID) + "/attachments"

	var reqTokenGen uint64
	attempt := func(forceRefresh bool) (*http.Response, []byte, error) {
		var tok string
		var tErr error
		if forceRefresh {
			res, rErr := c.Refresh(ctx)
			if rErr != nil {
				return nil, nil, rErr
			}
			tok = res.AccessToken
		} else {
			tok, tErr = c.getAccessToken(ctx)
			if tErr != nil {
				return nil, nil, tErr
			}
		}
		reqTokenGen = c.currentTokenGen()
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, bytes.NewReader(payload))
		if reqErr != nil {
			return nil, nil, reqErr
		}
		req.Header.Set("Content-Type", contentType)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		c.applyAcceptLanguage(req)
		resp, doErr := c.uploadClient.Do(req)
		if doErr != nil {
			return nil, nil, doErr
		}
		defer resp.Body.Close()
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp, raw, rErr
	}

	resp, raw, err := attempt(false)
	if err != nil {
		return protocol.AttachmentDTO{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.HasRefreshToken() {
		resp2, raw2, err2 := attempt(true)
		if err2 != nil {
			return protocol.AttachmentDTO{}, err2
		}
		resp, raw = resp2, raw2
	}
	if resp.StatusCode >= 400 {
		apiErr := parseAPIError(resp.StatusCode, raw)
		if apiErr.Code == protocol.ErrAccountDisabled || apiErr.Code == protocol.ErrAccountRejected {
			c.notifyRevokedForGen(reqTokenGen, "", apiErr.Code, apiErr.Message)
		} else if resp.StatusCode == http.StatusUnauthorized {
			c.notifyRevokedForGen(reqTokenGen, "", protocol.ErrUnauthorized, apiErr.Message)
		}
		return protocol.AttachmentDTO{}, apiErr
	}
	var env struct {
		Data protocol.AttachmentDTO `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return protocol.AttachmentDTO{}, fmt.Errorf("decode upload attachment response: %w", err)
	}
	return env.Data, nil
}

func (c *Client) DeleteAttachment(ctx context.Context, attachmentID string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/attachments/"+url.PathEscape(attachmentID), nil, true, nil)
}

func (c *Client) fetchAttachmentBinary(ctx context.Context, path, ifNoneMatch string, maxBytes int64) (data []byte, contentType string, etag string, notModified bool, err error) {
	var reqTokenGen uint64
	attempt := func(forceRefresh bool) (*http.Response, []byte, error) {
		var tok string
		var tErr error
		if forceRefresh {
			res, rErr := c.Refresh(ctx)
			if rErr != nil {
				return nil, nil, rErr
			}
			tok = res.AccessToken
		} else {
			tok, tErr = c.getAccessToken(ctx)
			if tErr != nil {
				return nil, nil, tErr
			}
		}
		reqTokenGen = c.currentTokenGen()
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL()+path, nil)
		if reqErr != nil {
			return nil, nil, reqErr
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if strings.TrimSpace(ifNoneMatch) != "" {
			req.Header.Set("If-None-Match", strings.TrimSpace(ifNoneMatch))
		}
		c.applyAcceptLanguage(req)
		resp, doErr := c.uploadClient.Do(req)
		if doErr != nil {
			return nil, nil, doErr
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotModified {
			return resp, nil, nil
		}
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
		return resp, raw, rErr
	}

	resp, raw, err := attempt(false)
	if err != nil {
		return nil, "", "", false, err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.HasRefreshToken() {
		resp2, raw2, err2 := attempt(true)
		if err2 != nil {
			return nil, "", "", false, err2
		}
		resp, raw = resp2, raw2
	}
	if resp.StatusCode == http.StatusNotModified {
		return nil, resp.Header.Get("Content-Type"), resp.Header.Get("ETag"), true, nil
	}
	if resp.StatusCode >= 400 {
		apiErr := parseAPIError(resp.StatusCode, raw)
		if apiErr.Code == protocol.ErrAccountDisabled || apiErr.Code == protocol.ErrAccountRejected {
			c.notifyRevokedForGen(reqTokenGen, "", apiErr.Code, apiErr.Message)
		} else if resp.StatusCode == http.StatusUnauthorized {
			c.notifyRevokedForGen(reqTokenGen, "", protocol.ErrUnauthorized, apiErr.Message)
		}
		return nil, "", "", false, apiErr
	}
	if int64(len(raw)) > maxBytes {
		return nil, "", "", false, &APIError{
			StatusCode: http.StatusRequestEntityTooLarge,
			Code:       protocol.ErrValidation,
			Message:    T("att.size_limit_exceeded"),
		}
	}
	return raw, resp.Header.Get("Content-Type"), resp.Header.Get("ETag"), false, nil
}

func (c *Client) GetAttachmentContent(ctx context.Context, attachmentID, ifNoneMatch string) (data []byte, contentType string, etag string, notModified bool, err error) {
	return c.fetchAttachmentBinary(ctx, "/v1/attachments/"+url.PathEscape(attachmentID), ifNoneMatch, int64(protocol.MaxDocumentAttachmentBytes))
}

func (c *Client) GetAttachmentThumbnail(ctx context.Context, attachmentID, ifNoneMatch string) (data []byte, contentType string, etag string, notModified bool, err error) {
	return c.fetchAttachmentBinary(ctx, "/v1/attachments/"+url.PathEscape(attachmentID)+"/thumbnail", ifNoneMatch, int64(protocol.MaxAttachmentThumbBytes)*2)
}

// --- Personal Avatar (PRD v1.8 / V4.7) ---

func (c *Client) UploadMyAvatar(ctx context.Context, data []byte) (protocol.UserDTO, error) {
	contentType := http.DetectContentType(data)
	var reqTokenGen uint64
	attempt := func(forceRefresh bool) (*http.Response, []byte, error) {
		var tok string
		var err error
		if forceRefresh {
			res, rErr := c.Refresh(ctx)
			if rErr != nil {
				return nil, nil, rErr
			}
			tok = res.AccessToken
		} else {
			tok, err = c.getAccessToken(ctx)
			if err != nil {
				return nil, nil, err
			}
		}
		reqTokenGen = c.currentTokenGen()
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.BaseURL()+"/v1/me/avatar", bytes.NewReader(data))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Content-Type", contentType)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		c.applyAcceptLanguage(req)
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp, raw, err
	}

	resp, raw, err := attempt(false)
	if err != nil {
		return protocol.UserDTO{}, err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.HasRefreshToken() {
		resp2, raw2, err2 := attempt(true)
		if err2 != nil {
			return protocol.UserDTO{}, err2
		}
		resp, raw = resp2, raw2
	}
	if resp.StatusCode >= 400 {
		apiErr := parseAPIError(resp.StatusCode, raw)
		if apiErr.Code == protocol.ErrAccountDisabled || apiErr.Code == protocol.ErrAccountRejected {
			c.notifyRevokedForGen(reqTokenGen, "", apiErr.Code, apiErr.Message)
		} else if resp.StatusCode == http.StatusUnauthorized {
			c.notifyRevokedForGen(reqTokenGen, "", protocol.ErrUnauthorized, apiErr.Message)
		}
		return protocol.UserDTO{}, apiErr
	}
	var env struct {
		Data protocol.UserDTO `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return protocol.UserDTO{}, fmt.Errorf("decode upload avatar response: %w", err)
	}
	return env.Data, nil
}

func (c *Client) GetMyAvatar(ctx context.Context, ifNoneMatch string) (data []byte, contentType string, etag string, notModified bool, err error) {
	var reqTokenGen uint64
	attempt := func(forceRefresh bool) (*http.Response, []byte, error) {
		var tok string
		var tErr error
		if forceRefresh {
			res, rErr := c.Refresh(ctx)
			if rErr != nil {
				return nil, nil, rErr
			}
			tok = res.AccessToken
		} else {
			tok, tErr = c.getAccessToken(ctx)
			if tErr != nil {
				return nil, nil, tErr
			}
		}
		reqTokenGen = c.currentTokenGen()
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL()+"/v1/me/avatar", nil)
		if reqErr != nil {
			return nil, nil, reqErr
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if strings.TrimSpace(ifNoneMatch) != "" {
			req.Header.Set("If-None-Match", strings.TrimSpace(ifNoneMatch))
		}
		c.applyAcceptLanguage(req)
		resp, doErr := c.httpClient.Do(req)
		if doErr != nil {
			return nil, nil, doErr
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotModified {
			return resp, nil, nil
		}
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, int64(protocol.MaxUserAvatarBytes)+1))
		return resp, raw, rErr
	}

	resp, raw, err := attempt(false)
	if err != nil {
		return nil, "", "", false, err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.HasRefreshToken() {
		resp2, raw2, err2 := attempt(true)
		if err2 != nil {
			return nil, "", "", false, err2
		}
		resp, raw = resp2, raw2
	}
	if resp.StatusCode == http.StatusNotModified {
		return nil, resp.Header.Get("Content-Type"), resp.Header.Get("ETag"), true, nil
	}
	if resp.StatusCode >= 400 {
		apiErr := parseAPIError(resp.StatusCode, raw)
		if apiErr.Code == protocol.ErrAccountDisabled || apiErr.Code == protocol.ErrAccountRejected {
			c.notifyRevokedForGen(reqTokenGen, "", apiErr.Code, apiErr.Message)
		} else if resp.StatusCode == http.StatusUnauthorized {
			c.notifyRevokedForGen(reqTokenGen, "", protocol.ErrUnauthorized, apiErr.Message)
		}
		return nil, "", "", false, apiErr
	}
	if len(raw) > protocol.MaxUserAvatarBytes {
		return nil, "", "", false, &APIError{
			StatusCode: http.StatusRequestEntityTooLarge,
			Code:       protocol.ErrValidation,
			Message:    T("avatar.too_large"),
		}
	}
	return raw, resp.Header.Get("Content-Type"), resp.Header.Get("ETag"), false, nil
}

func (c *Client) DeleteMyAvatar(ctx context.Context) (protocol.UserDTO, error) {
	var out protocol.UserDTO
	err := c.doJSON(ctx, http.MethodDelete, "/v1/me/avatar", nil, true, &out)
	return out, err
}

// --- Bots & Models ---

func (c *Client) ListModels(ctx context.Context) ([]protocol.ModelDTO, error) {
	var out protocol.ListModelsResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/models", nil, true, &out)
	return out.Models, err
}

func (c *Client) ListBots(ctx context.Context, query string) ([]protocol.BotDTO, error) {
	path := "/v1/bots"
	if strings.TrimSpace(query) != "" {
		path += "?q=" + url.QueryEscape(strings.TrimSpace(query))
	}
	var out protocol.ListBotsResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, true, &out)
	return out.Bots, err
}

func (c *Client) CreateBot(ctx context.Context, req protocol.CreateBotRequest) (protocol.BotDTO, error) {
	var out protocol.BotDTO
	err := c.doJSON(ctx, http.MethodPost, "/v1/bots", req, true, &out)
	return out, err
}

func (c *Client) UpdateBot(ctx context.Context, botID string, req protocol.UpdateBotRequest) (protocol.BotDTO, error) {
	var out protocol.BotDTO
	err := c.doJSON(ctx, http.MethodPatch, "/v1/bots/"+url.PathEscape(botID), req, true, &out)
	return out, err
}

func (c *Client) DeleteBot(ctx context.Context, botID string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/bots/"+url.PathEscape(botID), nil, true, nil)
}

func (c *Client) MarkBotRead(ctx context.Context, botID string, lastReadSeq int64) (protocol.BotDTO, error) {
	var out protocol.BotDTO
	err := c.doJSON(ctx, http.MethodPost, "/v1/bots/"+url.PathEscape(botID)+"/read", protocol.MarkBotReadRequest{
		LastReadSeq: lastReadSeq,
	}, true, &out)
	return out, err
}

func (c *Client) OrganizeBot(ctx context.Context, botID string, req protocol.OrganizeBotRequest) (protocol.OrganizeBotResponse, error) {
	var out protocol.OrganizeBotResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/bots/"+url.PathEscape(botID)+"/organize", req, true, &out)
	return out, err
}

// --- Bot Sections (PRD v1.6 / V4.5) ---

func (c *Client) ListBotSections(ctx context.Context) ([]protocol.BotSectionDTO, error) {
	var out protocol.ListBotSectionsResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/bot-sections", nil, true, &out)
	return out.Sections, err
}

func (c *Client) CreateBotSection(ctx context.Context, req protocol.CreateBotSectionRequest) (protocol.BotSectionDTO, error) {
	var out protocol.BotSectionDTO
	err := c.doJSON(ctx, http.MethodPost, "/v1/bot-sections", req, true, &out)
	return out, err
}

func (c *Client) UpdateBotSection(ctx context.Context, sectionID string, req protocol.UpdateBotSectionRequest) (protocol.BotSectionDTO, error) {
	var out protocol.BotSectionDTO
	err := c.doJSON(ctx, http.MethodPatch, "/v1/bot-sections/"+url.PathEscape(sectionID), req, true, &out)
	return out, err
}

func (c *Client) DeleteBotSection(ctx context.Context, sectionID string) (protocol.DeleteBotSectionResponse, error) {
	var out protocol.DeleteBotSectionResponse
	err := c.doJSON(ctx, http.MethodDelete, "/v1/bot-sections/"+url.PathEscape(sectionID), nil, true, &out)
	return out, err
}

func (c *Client) ReorderBotSections(ctx context.Context, sectionIDs []string) ([]protocol.BotSectionDTO, error) {
	var out protocol.ListBotSectionsResponse
	err := c.doJSON(ctx, http.MethodPut, "/v1/bot-sections/reorder", protocol.ReorderBotSectionsRequest{
		SectionIDs: sectionIDs,
	}, true, &out)
	return out.Sections, err
}

// --- Chat & Streaming ---

func (c *Client) SendMessage(ctx context.Context, botID string, req protocol.SendMessageRequest) (protocol.SendMessageResponse, error) {
	var out protocol.SendMessageResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/bots/"+url.PathEscape(botID)+"/messages", req, true, &out)
	return out, err
}

func (c *Client) StopRun(ctx context.Context, runID string) (protocol.StopRunResponse, error) {
	var out protocol.StopRunResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/runs/"+url.PathEscape(runID)+"/stop", nil, true, &out)
	return out, err
}

func (c *Client) RetryMessage(ctx context.Context, botID, msgID string) (protocol.SendMessageResponse, error) {
	var out protocol.SendMessageResponse
	path := fmt.Sprintf("/v1/bots/%s/messages/%s/retry", url.PathEscape(botID), url.PathEscape(msgID))
	err := c.doJSON(ctx, http.MethodPost, path, struct{}{}, true, &out)
	return out, err
}

type ListMessagesOptions struct {
	BeforeSeq *int64
	AfterSeq  *int64
	AroundSeq *int64
	Limit     int
}

func (c *Client) ListMessages(ctx context.Context, botID string, opts ListMessagesOptions) (protocol.ListMessagesResponse, error) {
	q := url.Values{}
	if opts.BeforeSeq != nil {
		q.Set("before_seq", strconv.FormatInt(*opts.BeforeSeq, 10))
	}
	if opts.AfterSeq != nil {
		q.Set("after_seq", strconv.FormatInt(*opts.AfterSeq, 10))
	}
	if opts.AroundSeq != nil {
		q.Set("around_seq", strconv.FormatInt(*opts.AroundSeq, 10))
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	path := "/v1/bots/" + url.PathEscape(botID) + "/messages"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out protocol.ListMessagesResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, true, &out)
	return out, err
}

func (c *Client) SearchMessages(ctx context.Context, query string, botID *string, limit int) (protocol.SearchMessagesResponse, error) {
	q := url.Values{}
	q.Set("q", query)
	if botID != nil && strings.TrimSpace(*botID) != "" {
		q.Set("bot_id", strings.TrimSpace(*botID))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out protocol.SearchMessagesResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/search/messages?"+q.Encode(), nil, true, &out)
	return out, err
}

// StreamRun consumes SSE events from GET /v1/runs/{run_id}/stream with Last-Event-ID resume support.
func (c *Client) StreamRun(ctx context.Context, runID, lastEventID string, onEvent func(RunSSEEvent)) error {
	tok, err := c.getAccessToken(ctx)
	if err != nil {
		return err
	}
	reqTokenGen := c.currentTokenGen()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL()+"/v1/runs/"+url.PathEscape(runID)+"/stream", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "text/event-stream")
	if strings.TrimSpace(lastEventID) != "" {
		req.Header.Set("Last-Event-ID", strings.TrimSpace(lastEventID))
	}
	c.applyAcceptLanguage(req)

	resp, err := c.streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		apiErr := parseAPIError(resp.StatusCode, raw)
		if apiErr.Code == protocol.ErrAccountDisabled || apiErr.Code == protocol.ErrAccountRejected {
			c.notifyRevokedForGen(reqTokenGen, "", apiErr.Code, apiErr.Message)
		}
		return apiErr
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var curID, curEvent string
	var dataBuf strings.Builder
	flush := func() {
		if curEvent == "" && dataBuf.Len() == 0 {
			return
		}
		var env struct {
			ID    string                `json:"id"`
			Event protocol.SSEEventType `json:"event"`
			Data  json.RawMessage       `json:"data"`
		}
		rawStr := dataBuf.String()
		if json.Unmarshal([]byte(rawStr), &env) == nil {
			evType := env.Event
			if evType == "" {
				evType = protocol.SSEEventType(curEvent)
			}
			evID := curID
			if evID == "" {
				evID = env.ID
			}
			if onEvent != nil {
				onEvent(RunSSEEvent{
					ID:      evID,
					Event:   evType,
					RawData: env.Data,
				})
			}
		}
		curID = ""
		curEvent = ""
		dataBuf.Reset()
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "id:") {
			curID = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		} else if strings.HasPrefix(line, "event:") {
			curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	flush()
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// --- Memories ---

func (c *Client) ListMemories(ctx context.Context, scope protocol.MemoryScope, botID *string, tier *protocol.MemoryTier) (protocol.ListMemoriesResponse, error) {
	resp, _, err := c.ListMemoriesV25(ctx, scope, botID, tier)
	return resp, err
}

func (c *Client) ListMemoriesV25(ctx context.Context, scope protocol.MemoryScope, botID *string, tier *protocol.MemoryTier) (protocol.ListMemoriesResponse, map[string]MemoryV25Meta, error) {
	q := url.Values{}
	q.Set("scope", string(scope))
	if botID != nil && *botID != "" {
		q.Set("bot_id", *botID)
	}
	if tier != nil && *tier != "" {
		q.Set("tier", string(*tier))
	}
	var raw json.RawMessage
	err := c.doJSON(ctx, http.MethodGet, "/v1/memories?"+q.Encode(), nil, true, &raw)
	if err != nil {
		return protocol.ListMemoriesResponse{}, nil, err
	}
	var out protocol.ListMemoriesResponse
	if len(raw) > 0 {
		if uErr := json.Unmarshal(raw, &out); uErr != nil {
			return protocol.ListMemoriesResponse{}, nil, fmt.Errorf("decode list memories: %w", uErr)
		}
	}
	meta := make(map[string]MemoryV25Meta, len(out.Memories))
	var rawList struct {
		Memories []json.RawMessage `json:"memories"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &rawList) == nil {
		for _, item := range rawList.Memories {
			var header struct {
				ID string `json:"id"`
			}
			var m MemoryV25Meta
			if json.Unmarshal(item, &header) == nil && header.ID != "" && json.Unmarshal(item, &m) == nil {
				if m.ArchivedReason != "" || m.MergedIntoID != nil || m.SleepRunID != nil {
					meta[header.ID] = m
				}
			}
		}
	}
	return out, meta, nil
}

func (c *Client) CreateMemory(ctx context.Context, req protocol.CreateMemoryRequest) (CreateMemoryResponse, error) {
	var out CreateMemoryResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/memories", req, true, &out)
	return out, err
}

func (c *Client) UpdateMemory(ctx context.Context, memoryID string, req protocol.UpdateMemoryRequest) (protocol.MemoryDTO, error) {
	var out protocol.MemoryDTO
	err := c.doJSON(ctx, http.MethodPatch, "/v1/memories/"+url.PathEscape(memoryID), req, true, &out)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict && apiErr.Code == protocol.ErrConflict {
			var details protocol.MemoryConflictDetails
			if json.Unmarshal(apiErr.RawDetails, &details) == nil && details.Latest.ID != "" {
				return out, &MemoryConflictError{
					ExpectedVersion: details.ExpectedVersion,
					Latest:          details.Latest,
					Message:         apiErr.Message,
				}
			}
		}
		return out, err
	}
	return out, nil
}

func (c *Client) DeleteMemory(ctx context.Context, memoryID string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/memories/"+url.PathEscape(memoryID), nil, true, nil)
}

func (c *Client) ListMemoryRevisions(ctx context.Context, scope protocol.MemoryScope, botID *string, limit int) ([]protocol.MemoryRevisionDTO, error) {
	revs, _, err := c.ListMemoryRevisionsV25(ctx, scope, botID, limit)
	return revs, err
}

func (c *Client) ListMemoryRevisionsV25(ctx context.Context, scope protocol.MemoryScope, botID *string, limit int) ([]protocol.MemoryRevisionDTO, map[string]MemoryRevisionV25Meta, error) {
	q := url.Values{}
	if scope != "" {
		q.Set("scope", string(scope))
	}
	if botID != nil && *botID != "" {
		q.Set("bot_id", *botID)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/v1/memories/revisions"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var raw json.RawMessage
	err := c.doJSON(ctx, http.MethodGet, path, nil, true, &raw)
	if err != nil {
		return nil, nil, err
	}
	var out protocol.ListMemoryRevisionsResponse
	if len(raw) > 0 {
		if uErr := json.Unmarshal(raw, &out); uErr != nil {
			return nil, nil, fmt.Errorf("decode memory revisions: %w", uErr)
		}
	}
	meta := make(map[string]MemoryRevisionV25Meta, len(out.Revisions))
	var rawWrap struct {
		Revisions []json.RawMessage `json:"revisions"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &rawWrap) == nil {
		for _, item := range rawWrap.Revisions {
			var header struct {
				ID string `json:"id"`
			}
			var m MemoryRevisionV25Meta
			if json.Unmarshal(item, &header) == nil && header.ID != "" && json.Unmarshal(item, &m) == nil {
				if m.BatchID != nil && strings.TrimSpace(*m.BatchID) != "" {
					meta[header.ID] = m
				}
			}
		}
	}
	return out.Revisions, meta, nil
}

func (c *Client) ListMemorySleepRuns(ctx context.Context, limit int) (ListMemorySleepRunsResponse, error) {
	path := "/v1/memories/sleep/runs"
	if limit > 0 {
		path += "?limit=" + strconv.Itoa(limit)
	}
	var out ListMemorySleepRunsResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, true, &out)
	return out, err
}

func (c *Client) TriggerMemorySleepRun(ctx context.Context) (MemorySleepRunDTO, error) {
	var out MemorySleepRunDTO
	err := c.doJSON(ctx, http.MethodPost, "/v1/memories/sleep/run", nil, true, &out)
	return out, err
}

func (c *Client) RevertMemoryRevision(ctx context.Context, revisionID string) (protocol.RevertMemoryRevisionResponse, error) {
	var out protocol.RevertMemoryRevisionResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/memories/revisions/"+url.PathEscape(revisionID)+"/revert", nil, true, &out)
	return out, err
}

func (c *Client) ListMemoryBlocklist(ctx context.Context, scope protocol.MemoryScope, botID *string) ([]protocol.MemoryBlocklistDTO, error) {
	q := url.Values{}
	if scope != "" {
		q.Set("scope", string(scope))
	}
	if botID != nil && *botID != "" {
		q.Set("bot_id", *botID)
	}
	path := "/v1/memories/blocklist"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out protocol.ListMemoryBlocklistResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, true, &out)
	return out.Items, err
}

func (c *Client) DeleteMemoryBlocklistItem(ctx context.Context, itemID string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/memories/blocklist/"+url.PathEscape(itemID), nil, true, nil)
}

// --- Sync ---

func (c *Client) SyncBootstrap(ctx context.Context) (protocol.SyncBootstrapResponse, error) {
	out, _, err := c.SyncBootstrapV25(ctx)
	return out, err
}

func (c *Client) SyncBootstrapV25(ctx context.Context) (protocol.SyncBootstrapResponse, []ScheduledSendDTO, error) {
	var raw json.RawMessage
	err := c.doJSON(ctx, http.MethodGet, "/v1/sync/bootstrap", nil, true, &raw)
	if err != nil {
		return protocol.SyncBootstrapResponse{}, nil, err
	}
	var out protocol.SyncBootstrapResponse
	if len(raw) > 0 {
		if uErr := json.Unmarshal(raw, &out); uErr != nil {
			return protocol.SyncBootstrapResponse{}, nil, fmt.Errorf("decode sync bootstrap: %w", uErr)
		}
	}
	var extra struct {
		ScheduledSends []ScheduledSendDTO `json:"scheduled_sends"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &extra)
	}
	return out, extra.ScheduledSends, nil
}

func (c *Client) SyncChanges(ctx context.Context, sinceSeq int64, limit int) (protocol.SyncChangesResponse, error) {
	q := url.Values{}
	q.Set("since_seq", strconv.FormatInt(sinceSeq, 10))
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out protocol.SyncChangesResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/sync/changes?"+q.Encode(), nil, true, &out)
	return out, err
}

// StreamUserEvents listens to GET /v1/sync/events for real-time cross-device updates and account revocation.
func (c *Client) StreamUserEvents(ctx context.Context, onEvent func(protocol.UserEventEnvelope, json.RawMessage)) error {
	tok, err := c.getAccessToken(ctx)
	if err != nil {
		return err
	}
	reqTokenGen := c.currentTokenGen()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL()+"/v1/sync/events", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "text/event-stream")
	c.applyAcceptLanguage(req)

	resp, err := c.streamClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		apiErr := parseAPIError(resp.StatusCode, raw)
		if apiErr.Code == protocol.ErrAccountDisabled || apiErr.Code == protocol.ErrAccountRejected || resp.StatusCode == http.StatusUnauthorized {
			c.notifyRevokedForGen(reqTokenGen, "", apiErr.Code, apiErr.Message)
		}
		return apiErr
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var dataBuf strings.Builder
	flush := func() {
		if dataBuf.Len() == 0 {
			return
		}
		rawBytes := []byte(dataBuf.String())
		var rawEnv struct {
			Event     protocol.UserEventType `json:"event"`
			UserID    string                 `json:"user_id"`
			ChangeSeq int64                  `json:"change_seq"`
			Timestamp time.Time              `json:"timestamp"`
			Data      json.RawMessage        `json:"data"`
		}
		if json.Unmarshal(rawBytes, &rawEnv) == nil && rawEnv.Event != "" {
			env := protocol.UserEventEnvelope{
				Event:     rawEnv.Event,
				UserID:    rawEnv.UserID,
				ChangeSeq: rawEnv.ChangeSeq,
				Timestamp: rawEnv.Timestamp,
			}
			if onEvent != nil {
				onEvent(env, rawEnv.Data)
			}
		}
		dataBuf.Reset()
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "data:") {
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	flush()
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// --- Usage ---

func (c *Client) GetMyUsage(ctx context.Context) (protocol.UserUsageResponse, error) {
	var out protocol.UserUsageResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/usage/me", nil, true, &out)
	return out, err
}

// --- Admin ---

func (c *Client) AdminListUsers(ctx context.Context, statusFilter string) ([]protocol.UserDTO, error) {
	path := "/v1/admin/users"
	if strings.TrimSpace(statusFilter) != "" {
		path += "?status=" + url.QueryEscape(strings.TrimSpace(statusFilter))
	}
	var out protocol.AdminListUsersResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, true, &out)
	return out.Users, err
}

func (c *Client) AdminApproveUser(ctx context.Context, userID string) (protocol.AdminApproveUserResponse, error) {
	var out protocol.AdminApproveUserResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/users/"+url.PathEscape(userID)+"/approve", nil, true, &out)
	return out, err
}

func (c *Client) AdminRejectUser(ctx context.Context, userID string) (protocol.UserDTO, error) {
	var out protocol.UserDTO
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/users/"+url.PathEscape(userID)+"/reject", nil, true, &out)
	return out, err
}

func (c *Client) AdminDisableUser(ctx context.Context, userID string) (protocol.UserDTO, error) {
	var out protocol.UserDTO
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/users/"+url.PathEscape(userID)+"/disable", nil, true, &out)
	return out, err
}

func (c *Client) AdminRestoreUser(ctx context.Context, userID string) (protocol.UserDTO, error) {
	var out protocol.UserDTO
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/users/"+url.PathEscape(userID)+"/restore", nil, true, &out)
	return out, err
}

func (c *Client) AdminGenerateResetCode(ctx context.Context, userID string) (protocol.AdminGenerateResetCodeResponse, error) {
	var out protocol.AdminGenerateResetCodeResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/users/"+url.PathEscape(userID)+"/reset-code", nil, true, &out)
	return out, err
}

func (c *Client) AdminListModels(ctx context.Context) ([]protocol.AdminModelDTO, error) {
	var out protocol.AdminListModelsResponse
	err := c.doJSON(ctx, http.MethodGet, "/v1/admin/models", nil, true, &out)
	return out.Models, err
}

func (c *Client) AdminCreateModel(ctx context.Context, req protocol.CreateModelRequest) (protocol.AdminModelDTO, error) {
	var out protocol.AdminModelDTO
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/models", req, true, &out)
	return out, err
}

func (c *Client) AdminUpdateModel(ctx context.Context, modelID string, req protocol.UpdateModelRequest) (protocol.AdminModelDTO, error) {
	var out protocol.AdminModelDTO
	err := c.doJSON(ctx, http.MethodPatch, "/v1/admin/models/"+url.PathEscape(modelID), req, true, &out)
	return out, err
}

func (c *Client) AdminDeleteModel(ctx context.Context, modelID string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/admin/models/"+url.PathEscape(modelID), nil, true, nil)
}

func (c *Client) DiscoverAdminModels(ctx context.Context, req protocol.DiscoverModelsRequest) (protocol.DiscoverModelsResponse, error) {
	var out protocol.DiscoverModelsResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/models/discover", req, true, &out)
	return out, err
}

func (c *Client) LookupAdminModelCatalog(ctx context.Context, req protocol.LookupModelMetadataRequest) (protocol.LookupModelMetadataResponse, error) {
	var out protocol.LookupModelMetadataResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/models/lookup", req, true, &out)
	return out, err
}

func (c *Client) ActivateAdminModel(ctx context.Context, modelID string) (protocol.ActivateModelResponse, error) {
	var out protocol.ActivateModelResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/models/"+url.PathEscape(modelID)+"/activate", nil, true, &out)
	return out, err
}

func (c *Client) AdminGetEmbeddingConfig(ctx context.Context) (AdminEmbeddingConfigDTO, error) {
	var out AdminEmbeddingConfigDTO
	err := c.doJSON(ctx, http.MethodGet, "/v1/admin/embedding-config", nil, true, &out)
	return out, err
}

func (c *Client) AdminUpdateEmbeddingConfig(ctx context.Context, req UpdateAdminEmbeddingConfigRequest) (AdminEmbeddingConfigDTO, error) {
	var out AdminEmbeddingConfigDTO
	err := c.doJSON(ctx, http.MethodPut, "/v1/admin/embedding-config", req, true, &out)
	return out, err
}

func (c *Client) AdminTestEmbeddingConfig(ctx context.Context, req protocol.TestEmbeddingConfigRequest) (protocol.TestEmbeddingConfigResponse, error) {
	var out protocol.TestEmbeddingConfigResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/embedding-config/test", req, true, &out)
	return out, err
}

func (c *Client) AdminGetSettings(ctx context.Context) (protocol.SystemSettingsDTO, error) {
	out, _, err := c.AdminGetSettingsV25(ctx)
	return out, err
}

func (c *Client) AdminGetSettingsV25(ctx context.Context) (protocol.SystemSettingsDTO, SystemSettingsV25Meta, error) {
	var raw json.RawMessage
	err := c.doJSON(ctx, http.MethodGet, "/v1/admin/settings", nil, true, &raw)
	if err != nil {
		return protocol.SystemSettingsDTO{}, SystemSettingsV25Meta{}, err
	}
	var out protocol.SystemSettingsDTO
	var meta SystemSettingsV25Meta
	if len(raw) > 0 {
		if uErr := json.Unmarshal(raw, &out); uErr != nil {
			return protocol.SystemSettingsDTO{}, SystemSettingsV25Meta{}, fmt.Errorf("decode admin settings: %w", uErr)
		}
		_ = json.Unmarshal(raw, &meta)
	}
	return out, meta, nil
}

func (c *Client) AdminUpdateSettings(ctx context.Context, req protocol.UpdateSystemSettingsRequest) (protocol.SystemSettingsDTO, error) {
	out, _, err := c.AdminUpdateSettingsV25(ctx, req, nil)
	return out, err
}

func (c *Client) AdminUpdateSettingsV25(ctx context.Context, req protocol.UpdateSystemSettingsRequest, memorySleep *MemorySleepPolicyConfig) (protocol.SystemSettingsDTO, SystemSettingsV25Meta, error) {
	var payload any = req
	if memorySleep != nil {
		merged, mErr := mergeJSONFields(req, map[string]any{
			"memory_sleep": memorySleep,
		})
		if mErr != nil {
			return protocol.SystemSettingsDTO{}, SystemSettingsV25Meta{}, mErr
		}
		payload = merged
	}
	var raw json.RawMessage
	err := c.doJSON(ctx, http.MethodPatch, "/v1/admin/settings", payload, true, &raw)
	if err != nil {
		return protocol.SystemSettingsDTO{}, SystemSettingsV25Meta{}, err
	}
	var out protocol.SystemSettingsDTO
	var meta SystemSettingsV25Meta
	if len(raw) > 0 {
		if uErr := json.Unmarshal(raw, &out); uErr != nil {
			return protocol.SystemSettingsDTO{}, SystemSettingsV25Meta{}, fmt.Errorf("decode admin settings update: %w", uErr)
		}
		_ = json.Unmarshal(raw, &meta)
	}
	return out, meta, nil
}

func (c *Client) AdminGetWebSearchConfig(ctx context.Context) (protocol.WebSearchConfigDTO, error) {
	var out protocol.WebSearchConfigDTO
	err := c.doJSON(ctx, http.MethodGet, "/v1/admin/settings/web-search", nil, true, &out)
	return out, err
}

func (c *Client) AdminUpdateWebSearchConfig(ctx context.Context, req protocol.UpdateWebSearchConfigRequest) (protocol.WebSearchConfigDTO, error) {
	var out protocol.WebSearchConfigDTO
	err := c.doJSON(ctx, http.MethodPut, "/v1/admin/settings/web-search", req, true, &out)
	return out, err
}

func (c *Client) AdminTestWebSearch(ctx context.Context, req protocol.TestWebSearchRequest) (protocol.TestWebSearchResponse, error) {
	var out protocol.TestWebSearchResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/settings/web-search/test", req, true, &out)
	return out, err
}

func (c *Client) AdminGetUsage(ctx context.Context, from, to *time.Time) (protocol.AdminUsageResponse, error) {
	q := url.Values{}
	if from != nil {
		q.Set("from", from.UTC().Format(time.RFC3339))
	}
	if to != nil {
		q.Set("to", to.UTC().Format(time.RFC3339))
	}
	path := "/v1/admin/usage"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out protocol.AdminUsageResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, true, &out)
	return out, err
}
