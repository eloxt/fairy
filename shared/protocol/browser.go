package protocol

import (
	"strings"
	"time"
)

// BrowserEngine constants identify the local desktop browser automation backend.
const (
	BrowserEngineSystemChromiumPipe = "system_chromium_pipe"
	BrowserEngineCfTPipe            = "cft_pipe"
	BrowserEngineWKWebViewReadOnly  = "wkwebview_readonly"
	BrowserEngineWebView2COMCDP     = "webview2_com_cdp"
	BrowserEngineChromiumWSCDP      = "chromium_ws_cdp"
	BrowserEngineMV3Extension       = "mv3_extension"
)

// BrowserMode constants identify the effective desktop browser runtime mode.
const (
	BrowserModeSystemChromium   = "system_chromium"
	BrowserModeManagedCfT       = "managed_cft"
	BrowserModeReadOnlyFallback = "readonly_fallback"
	BrowserModeUserExtension    = "user_extension"
)

// SanitizeBrowserEngine normalizes an advertised browser_engine against the strict allowlist.
func SanitizeBrowserEngine(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case BrowserEngineSystemChromiumPipe:
		return BrowserEngineSystemChromiumPipe
	case BrowserEngineCfTPipe:
		return BrowserEngineCfTPipe
	case BrowserEngineWKWebViewReadOnly:
		return BrowserEngineWKWebViewReadOnly
	case BrowserEngineWebView2COMCDP:
		return BrowserEngineWebView2COMCDP
	case BrowserEngineChromiumWSCDP:
		return BrowserEngineChromiumWSCDP
	case BrowserEngineMV3Extension:
		return BrowserEngineMV3Extension
	default:
		return ""
	}
}

// SanitizeBrowserMode normalizes an advertised browser_mode against the strict allowlist.
func SanitizeBrowserMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case BrowserModeSystemChromium:
		return BrowserModeSystemChromium
	case BrowserModeManagedCfT:
		return BrowserModeManagedCfT
	case BrowserModeReadOnlyFallback:
		return BrowserModeReadOnlyFallback
	case BrowserModeUserExtension:
		return BrowserModeUserExtension
	default:
		return ""
	}
}

// BrowserHandoffKind enumerates the 5 structured human-intervention categories for browser_request_human.
type BrowserHandoffKind string

const (
	BrowserHandoffKindLogin   BrowserHandoffKind = "login"
	BrowserHandoffKindCaptcha BrowserHandoffKind = "captcha"
	BrowserHandoffKindPayment BrowserHandoffKind = "payment"
	BrowserHandoffKindConfirm BrowserHandoffKind = "confirm"
	BrowserHandoffKindOther   BrowserHandoffKind = "other"
)

func (k BrowserHandoffKind) IsValid() bool {
	switch k {
	case BrowserHandoffKindLogin,
		BrowserHandoffKindCaptcha,
		BrowserHandoffKindPayment,
		BrowserHandoffKindConfirm,
		BrowserHandoffKindOther:
		return true
	default:
		return false
	}
}

func ParseBrowserHandoffKind(raw string) (BrowserHandoffKind, bool) {
	k := BrowserHandoffKind(strings.ToLower(strings.TrimSpace(raw)))
	return k, k.IsValid()
}

// BrowserHandoffStatus enumerates the 4 lifecycle states of a browser_handoffs record.
type BrowserHandoffStatus string

const (
	BrowserHandoffWaitingHuman BrowserHandoffStatus = "waiting_human"
	BrowserHandoffResumed      BrowserHandoffStatus = "resumed"
	BrowserHandoffCancelled    BrowserHandoffStatus = "cancelled"
	BrowserHandoffExpired      BrowserHandoffStatus = "expired"
)

func (s BrowserHandoffStatus) IsTerminal() bool {
	switch s {
	case BrowserHandoffResumed, BrowserHandoffCancelled, BrowserHandoffExpired:
		return true
	default:
		return false
	}
}

// BrowserHandoffDTO is the client-facing wire representation of a browser_handoffs card.
// It intentionally omits ContinuationStateEnc and any sensitive browser session secrets.
type BrowserHandoffDTO struct {
	ID               string               `json:"id"`
	BotID            string               `json:"bot_id"`
	MessageID        string               `json:"message_id"`
	RunID            *string              `json:"run_id,omitempty"`
	ResumeRunID      *string              `json:"resume_run_id,omitempty"`
	ToolCallID       string               `json:"tool_call_id"`
	ClientInstanceID string               `json:"client_instance_id,omitempty"`
	DeviceName       string               `json:"device_name,omitempty"`
	Kind             BrowserHandoffKind   `json:"kind"`
	Reason           string               `json:"reason"`
	URLAtPause       string               `json:"url_at_pause,omitempty"`
	TabID            string               `json:"tab_id,omitempty"`
	SessionEpoch     int                  `json:"session_epoch"`
	Status           BrowserHandoffStatus `json:"status"`
	ExpiresAt        time.Time            `json:"expires_at"`
	ResumedAt        *time.Time           `json:"resumed_at,omitempty"`
	CreatedAt        time.Time            `json:"created_at"`
	UpdatedAt        time.Time            `json:"updated_at"`
}

// BrowserHandoffResumeRequest is sent to POST /v1/browser-handoffs/{id}/resume.
type BrowserHandoffResumeRequest struct {
	SessionEpoch     *int   `json:"session_epoch,omitempty"`
	Note             string `json:"note,omitempty"`
	CurrentURL       string `json:"current_url,omitempty"`
	ClientInstanceID string `json:"client_instance_id,omitempty"`
}

// BrowserHandoffDecisionResponse is returned by POST /v1/browser-handoffs/{id}/resume and /cancel.
type BrowserHandoffDecisionResponse struct {
	Handoff BrowserHandoffDTO `json:"handoff"`
	RunID   string            `json:"run_id,omitempty"`
}

// BrowserRuntimeConfigDTO is returned by GET /v1/client-tools/browser-runtime-config
// so desktop clients can fetch managed Chrome for Testing from an operator-configured mirror
// with automatic fallback to official Chrome for Testing endpoints.
type BrowserRuntimeConfigDTO struct {
	Version         string `json:"version"`
	MirrorBaseURL   string `json:"mirror_base_url,omitempty"`
	OfficialBaseURL string `json:"official_base_url"`
	ManifestURL     string `json:"manifest_url"`
	SHA256MacArm64  string `json:"sha256_mac_arm64,omitempty"`
	SHA256MacX64    string `json:"sha256_mac_x64,omitempty"`
}

// BrowserSessionEventAction enumerates actions pushed by desktop 28pt takeover bar via WS.
const (
	BrowserSessionActionEpochBumped    = "epoch_bumped"
	BrowserSessionActionHumanResumed   = "human_resumed"
	BrowserSessionActionHumanCancelled = "human_cancelled"
)

// WSBrowserSessionEventPayload is sent Client -> Server over /v1/client-tools/ws.
type WSBrowserSessionEventPayload struct {
	HandoffID    string `json:"handoff_id,omitempty"`
	SessionEpoch int    `json:"session_epoch"`
	Action       string `json:"action"` // "epoch_bumped" | "human_resumed" | "human_cancelled"
	CurrentURL   string `json:"current_url,omitempty"`
	TabID        string `json:"tab_id,omitempty"`
}

// WSBrowserQRRequestPayload is sent Server -> Client over /v1/client-tools/ws for on-demand
// memory-only login QR preview capture.
type WSBrowserQRRequestPayload struct {
	RequestID string `json:"request_id"`
	HandoffID string `json:"handoff_id"`
	TabID     string `json:"tab_id,omitempty"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

// WSBrowserQRResponsePayload is sent Client -> Server with ephemeral memory-only JPEG/PNG bytes.
type WSBrowserQRResponsePayload struct {
	RequestID    string `json:"request_id"`
	HandoffID    string `json:"handoff_id,omitempty"`
	OK           bool   `json:"ok"`
	ErrorCode    string `json:"error_code,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
	MediaType    string `json:"media_type,omitempty"`
	ImageBase64  string `json:"image_base64,omitempty"`
}
