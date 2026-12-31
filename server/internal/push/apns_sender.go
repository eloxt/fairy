package push

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/store"
)

const (
	DefaultAPNsProductionURL = "https://api.push.apple.com"
	DefaultAPNsSandboxURL    = "https://api.sandbox.push.apple.com"
)

// APNsConfig configures direct HTTP/2 Apple Push Notification service delivery.
type APNsConfig struct {
	KeyID             string
	TeamID            string
	BundleID          string
	PrivateKeyP8      string
	PrivateKeyPath    string
	ProductionBaseURL string
	SandboxBaseURL    string
	HTTPClient        *http.Client
	NowFn             func() time.Time
}

// APNsSender sends push notifications directly to Apple APNs over HTTP/2 with zero CGO.
type APNsSender struct {
	tokenProvider     *APNsTokenProvider
	bundleID          string
	productionBaseURL string
	sandboxBaseURL    string
	httpClient        *http.Client
	nowFn             func() time.Time
}

// NewAPNsSender constructs an APNsSender if all required credentials are configured.
// Returns (nil, false, nil) when APNs is intentionally unconfigured.
// Returns an error if a private key was supplied but cannot be read or parsed.
func NewAPNsSender(cfg APNsConfig) (*APNsSender, bool, error) {
	keyID := strings.TrimSpace(cfg.KeyID)
	teamID := strings.TrimSpace(cfg.TeamID)
	bundleID := strings.TrimSpace(cfg.BundleID)
	keyRaw := strings.TrimSpace(cfg.PrivateKeyP8)
	keyPath := strings.TrimSpace(cfg.PrivateKeyPath)

	if keyRaw == "" && keyPath != "" {
		data, err := os.ReadFile(keyPath)
		if err != nil {
			return nil, false, fmt.Errorf("read FAIRY_APNS_PRIVATE_KEY_PATH %q: %w", keyPath, err)
		}
		keyRaw = strings.TrimSpace(string(data))
	}

	if keyID == "" || teamID == "" || bundleID == "" || keyRaw == "" {
		// If a private key was explicitly provided without the other fields, still validate it
		// so operators get immediate feedback on corrupt keys, otherwise gracefully disable.
		if keyRaw != "" {
			if _, err := ParseECDSAP256PrivateKey(keyRaw); err != nil {
				return nil, false, err
			}
		}
		return nil, false, nil
	}

	ecKey, err := ParseECDSAP256PrivateKey(keyRaw)
	if err != nil {
		return nil, false, err
	}
	provider, err := NewAPNsTokenProvider(keyID, teamID, ecKey)
	if err != nil {
		return nil, false, err
	}
	if cfg.NowFn != nil {
		provider.nowFn = cfg.NowFn
	}

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Transport: &http.Transport{
				ForceAttemptHTTP2:   true,
				MaxIdleConns:        16,
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     90 * time.Second,
			},
			Timeout: 5 * time.Second,
		}
	}

	prodURL := strings.TrimRight(strings.TrimSpace(cfg.ProductionBaseURL), "/")
	if prodURL == "" {
		prodURL = DefaultAPNsProductionURL
	}
	sandboxURL := strings.TrimRight(strings.TrimSpace(cfg.SandboxBaseURL), "/")
	if sandboxURL == "" {
		sandboxURL = DefaultAPNsSandboxURL
	}

	return &APNsSender{
		tokenProvider:     provider,
		bundleID:          bundleID,
		productionBaseURL: prodURL,
		sandboxBaseURL:    sandboxURL,
		httpClient:        client,
		nowFn:             cfg.NowFn,
	}, true, nil
}

func (s *APNsSender) Platform() string { return "ios" }

func (s *APNsSender) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

type apnsPayload struct {
	APS   apnsAPS   `json:"aps"`
	Fairy apnsFairy `json:"fairy"`
}

type apnsAPS struct {
	Alert    apnsAlert `json:"alert"`
	Sound    string    `json:"sound"`
	Badge    int       `json:"badge"`
	ThreadID string    `json:"thread-id,omitempty"`
	Category string    `json:"category,omitempty"`
}

type apnsAlert struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

type apnsFairy struct {
	EventType   string `json:"event_type"`
	BotID       string `json:"bot_id"`
	MessageID   string `json:"message_id"`
	ApprovalID  string `json:"approval_id"`
	QuestionID  string `json:"question_id"`
	HandoffID   string `json:"handoff_id,omitempty"`
	HandoffKind string `json:"handoff_kind,omitempty"`
}

type apnsErrorBody struct {
	Reason string `json:"reason"`
}

func (s *APNsSender) Send(ctx context.Context, tok store.UserPushToken, msg Notification, badge int) SendResult {
	jwtToken, err := s.tokenProvider.Token()
	if err != nil {
		return SendResult{Err: fmt.Errorf("apns jwt: %w", err)}
	}

	if badge < 0 {
		badge = 0
	}
	payload := apnsPayload{
		APS: apnsAPS{
			Alert: apnsAlert{
				Title: msg.Title,
				Body:  msg.Body,
			},
			Sound:    "default",
			Badge:    badge,
			ThreadID: msg.BotID,
			Category: msg.Category,
		},
		Fairy: apnsFairy{
			EventType:   msg.EventType,
			BotID:       msg.BotID,
			MessageID:   msg.MessageID,
			ApprovalID:  msg.ApprovalID,
			QuestionID:  msg.QuestionID,
			HandoffID:   msg.HandoffID,
			HandoffKind: msg.HandoffKind,
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return SendResult{Err: fmt.Errorf("marshal apns payload: %w", err)}
	}

	baseURL := s.productionBaseURL
	if strings.EqualFold(strings.TrimSpace(tok.Environment), "sandbox") {
		baseURL = s.sandboxBaseURL
	}
	endpoint := baseURL + "/3/device/" + url.PathEscape(strings.TrimSpace(tok.PushToken))

	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return SendResult{Err: fmt.Errorf("build apns request: %w", err)}
	}
	topic := s.bundleID
	if topic == "" {
		topic = strings.TrimSpace(tok.BundleID)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("authorization", "bearer "+jwtToken)
	req.Header.Set("apns-topic", topic)
	req.Header.Set("apns-push-type", "alert")
	req.Header.Set("apns-priority", "10")
	if collapseID := strings.TrimSpace(msg.CollapseID); collapseID != "" {
		if len(collapseID) > 64 {
			collapseID = collapseID[:64]
		}
		req.Header.Set("apns-collapse-id", collapseID)
	}
	exp := s.now().Add(24 * time.Hour)
	if msg.Expiration != nil && !msg.Expiration.IsZero() {
		exp = msg.Expiration.UTC()
	}
	req.Header.Set("apns-expiration", strconv.FormatInt(exp.Unix(), 10))

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return SendResult{Err: fmt.Errorf("apns request failed: %w", err)}
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusOK {
		return SendResult{StatusCode: resp.StatusCode}
	}

	var errBody apnsErrorBody
	_ = json.Unmarshal(respBody, &errBody)
	reason := strings.TrimSpace(errBody.Reason)
	permInvalid := isAPNsPermanentInvalid(resp.StatusCode, reason)
	return SendResult{
		StatusCode:       resp.StatusCode,
		Reason:           reason,
		PermanentInvalid: permInvalid,
		Err:              fmt.Errorf("apns status %d reason=%q", resp.StatusCode, reason),
	}
}

func isAPNsPermanentInvalid(status int, reason string) bool {
	if status == http.StatusGone {
		return true
	}
	if status == http.StatusBadRequest {
		switch reason {
		case "BadDeviceToken", "DeviceTokenNotForTopic", "Unregistered":
			return true
		}
	}
	return false
}
