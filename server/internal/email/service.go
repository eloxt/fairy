package email

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// AttachmentBridge decouples email from the concrete attachment.Service package.
type AttachmentBridge interface {
	SaveInternalAttached(ctx context.Context, userID, botID, filename, declaredContentType string, data []byte) (protocol.AttachmentDTO, error)
	OpenContentForAttachment(ctx context.Context, att store.Attachment) (io.ReadCloser, error)
}

type ServiceConfig struct {
	SecretKey     string
	DialerHooks   DialerHooks
	AttachmentSvc AttachmentBridge
}

type EmailPolicy struct {
	MaxAccountsPerUser          int     `json:"max_accounts_per_user"`
	MaxActiveAutomationsPerUser int     `json:"max_active_automations_per_user"`
	SpendGuardUnreadLimit       int     `json:"spend_guard_unread_limit"`
	MaxConsecutiveFailures      int     `json:"max_consecutive_failures"`
	PollActiveSeconds           int     `json:"poll_active_seconds"`
	PollNormalSeconds           int     `json:"poll_normal_seconds"`
	PollIdleSeconds             int     `json:"poll_idle_seconds"`
	PollMaxBackoffSeconds       int     `json:"poll_max_backoff_seconds"`
	GateConfidenceThreshold     float64 `json:"gate_confidence_threshold"`
	RunRetentionDays            int     `json:"run_retention_days"`
}

func defaultEmailPolicy() EmailPolicy {
	return EmailPolicy{
		MaxAccountsPerUser:          10,
		MaxActiveAutomationsPerUser: 20,
		SpendGuardUnreadLimit:       3,
		MaxConsecutiveFailures:      5,
		PollActiveSeconds:           15,
		PollNormalSeconds:           60,
		PollIdleSeconds:             300,
		PollMaxBackoffSeconds:       900,
		GateConfidenceThreshold:     0.65,
		RunRetentionDays:            30,
	}
}

// SystemEventPoster inserts centered system_event messages into a bot timeline without disturbing unread counts.
type SystemEventPoster interface {
	PostScheduleSystemEvent(ctx context.Context, userID, botID string, evt protocol.SystemEventDTO) (protocol.MessageDTO, error)
}

type Service struct {
	store              store.Store
	bus                realtime.RealtimeBus
	secretKey          string
	client             *MailClient
	attSvc             AttachmentBridge
	sysEventPoster     SystemEventPoster
	onApprovalCanceled func(ctx context.Context, row store.ToolApproval)
	nowFn              func() time.Time
}

func NewService(st store.Store, bus realtime.RealtimeBus, cfg ServiceConfig) *Service {
	return &Service{
		store:     st,
		bus:       bus,
		secretKey: cfg.SecretKey,
		client:    NewMailClient(cfg.DialerHooks),
		attSvc:    cfg.AttachmentSvc,
		nowFn:     func() time.Time { return time.Now().UTC() },
	}
}

func (s *Service) SetOnApprovalCanceled(fn func(ctx context.Context, row store.ToolApproval)) {
	s.onApprovalCanceled = fn
}

func (s *Service) SetSystemEventPoster(p SystemEventPoster) {
	s.sysEventPoster = p
}

func (s *Service) SetNowFunc(fn func() time.Time) {
	if fn != nil {
		s.nowFn = fn
	}
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) getPolicy(ctx context.Context) EmailPolicy {
	pol := defaultEmailPolicy()
	rec, ok, err := s.store.GetSetting(ctx, store.SettingKeyEmailPolicy)
	if err == nil && ok && len(rec.ValueJSON) > 0 {
		var parsed EmailPolicy
		if json.Unmarshal(rec.ValueJSON, &parsed) == nil {
			if parsed.MaxAccountsPerUser > 0 {
				pol.MaxAccountsPerUser = parsed.MaxAccountsPerUser
			}
			if parsed.MaxActiveAutomationsPerUser > 0 {
				pol.MaxActiveAutomationsPerUser = parsed.MaxActiveAutomationsPerUser
			}
			if parsed.SpendGuardUnreadLimit > 0 {
				pol.SpendGuardUnreadLimit = parsed.SpendGuardUnreadLimit
			}
			if parsed.MaxConsecutiveFailures > 0 {
				pol.MaxConsecutiveFailures = parsed.MaxConsecutiveFailures
			}
			if parsed.PollActiveSeconds >= 15 {
				pol.PollActiveSeconds = parsed.PollActiveSeconds
			}
			if parsed.PollNormalSeconds >= 15 {
				pol.PollNormalSeconds = parsed.PollNormalSeconds
			}
			if parsed.PollIdleSeconds >= 15 {
				pol.PollIdleSeconds = parsed.PollIdleSeconds
			}
			if parsed.PollMaxBackoffSeconds >= 60 {
				pol.PollMaxBackoffSeconds = parsed.PollMaxBackoffSeconds
			}
			if parsed.GateConfidenceThreshold > 0 && parsed.GateConfidenceThreshold <= 1 {
				pol.GateConfidenceThreshold = parsed.GateConfidenceThreshold
			}
			if parsed.RunRetentionDays > 0 {
				pol.RunRetentionDays = parsed.RunRetentionDays
			}
		}
	}
	return pol
}

func (s *Service) ListPresets() protocol.ListEmailPresetsResponse {
	return protocol.ListEmailPresetsResponse{Presets: ListPresets()}
}

func (s *Service) ListAccountDTOs(ctx context.Context, userID string) ([]protocol.EmailAccountDTO, error) {
	rows, err := s.store.ListEmailAccounts(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.EmailAccountDTO, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ToDTO())
	}
	return out, nil
}

func (s *Service) ListAccounts(ctx context.Context, userID string) (protocol.ListEmailAccountsResponse, error) {
	dtos, err := s.ListAccountDTOs(ctx, userID)
	if err != nil {
		return protocol.ListEmailAccountsResponse{}, err
	}
	return protocol.ListEmailAccountsResponse{
		EmailAccounts: dtos,
		MaxPerUser:    s.getPolicy(ctx).MaxAccountsPerUser,
	}, nil
}

func (s *Service) normalizeAndValidateAccountFields(
	ctx context.Context,
	presetID, displayName, emailAddr, username, imapHost string,
	imapPort int, imapTLS protocol.EmailTLSMode,
	sendEnabled bool,
	smtpHost string, smtpPort int, smtpTLS protocol.EmailTLSMode,
	smtpUsername string,
	allowPrivateIP bool,
) (MailCredentials, string, error) {
	addrStr := strings.TrimSpace(emailAddr)
	if addrStr == "" {
		return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "email_address is required")
	}
	if err := ValidateHeaderValue("email_address", addrStr); err != nil {
		return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid email_address")
	}
	parsedAddr, err := mail.ParseAddress(addrStr)
	if err != nil || parsedAddr == nil || !strings.Contains(parsedAddr.Address, "@") {
		return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid email_address format")
	}
	cleanEmail := strings.ToLower(strings.TrimSpace(parsedAddr.Address))

	presetKey := strings.ToLower(strings.TrimSpace(presetID))
	if presetKey == "" {
		presetKey = InferPresetByEmail(cleanEmail).PresetID
	}
	if !IsValidPresetID(presetKey) {
		return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "unsupported provider_preset")
	}
	preset, _ := PresetByID(presetKey)

	if strings.TrimSpace(imapHost) == "" {
		imapHost = preset.IMAPHost
	}
	if imapPort == 0 {
		imapPort = preset.IMAPPort
	}
	if imapTLS == "" {
		imapTLS = preset.IMAPTLSMode
	}
	if sendEnabled {
		if strings.TrimSpace(smtpHost) == "" {
			smtpHost = preset.SMTPHost
		}
		if smtpPort == 0 {
			smtpPort = preset.SMTPPort
		}
	}
	if smtpTLS == "" {
		if preset.SMTPTLSMode != "" {
			smtpTLS = preset.SMTPTLSMode
		} else {
			smtpTLS = protocol.EmailTLSModeTLS
		}
	}

	imapHost = strings.TrimSpace(imapHost)
	smtpHost = strings.TrimSpace(smtpHost)
	if imapHost == "" {
		return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "imap_host is required")
	}
	if sendEnabled && smtpHost == "" {
		return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "smtp_host is required when send_enabled is true")
	}
	if imapTLS != protocol.EmailTLSModeTLS && imapTLS != protocol.EmailTLSModeStartTLS {
		return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "imap_tls_mode must be tls or starttls")
	}
	if smtpTLS != protocol.EmailTLSModeTLS && smtpTLS != protocol.EmailTLSModeStartTLS {
		return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "smtp_tls_mode must be tls or starttls")
	}

	// Enforce SSRF port policy eagerly (rejects port 25 and sensitive ports before persisting).
	if err := ssrfguard.ValidateMailTargetPort(ssrfguard.MailProtocolIMAP, imapPort, allowPrivateIP); err != nil {
		return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, ssrfguard.UserMessageForLocale(err, httpx.LocaleFromContext(ctx)))
	}
	if sendEnabled || smtpHost != "" || smtpPort != 0 {
		if err := ssrfguard.ValidateMailTargetPort(ssrfguard.MailProtocolSMTP, smtpPort, allowPrivateIP); err != nil {
			return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, ssrfguard.UserMessageForLocale(err, httpx.LocaleFromContext(ctx)))
		}
	}

	user := strings.TrimSpace(username)
	if user == "" {
		user = cleanEmail
	}
	if err := ValidateHeaderValue("username", user); err != nil {
		return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid username")
	}
	cleanSMTPUser := strings.TrimSpace(smtpUsername)
	if cleanSMTPUser != "" {
		if err := ValidateHeaderValue("smtp_username", cleanSMTPUser); err != nil {
			return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid smtp_username")
		}
	}

	disp := strings.TrimSpace(displayName)
	if disp == "" {
		disp = cleanEmail
	}
	if utf8.RuneCountInString(disp) > 80 {
		runes := []rune(disp)
		disp = string(runes[:80])
	}
	if err := ValidateHeaderValue("display_name", disp); err != nil {
		return MailCredentials{}, "", httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid display_name")
	}

	return MailCredentials{
		ProviderPreset: presetKey,
		EmailAddress:   cleanEmail,
		Username:       user,
		IMAPHost:       imapHost,
		IMAPPort:       imapPort,
		IMAPTLSMode:    imapTLS,
		SendEnabled:    sendEnabled,
		SMTPHost:       smtpHost,
		SMTPPort:       smtpPort,
		SMTPTLSMode:    smtpTLS,
		SMTPUsername:   cleanSMTPUser,
		AllowPrivateIP: allowPrivateIP,
	}, disp, nil
}

func sameIMAPEndpoint(existing store.UserEmailAccount, creds MailCredentials) bool {
	return strings.EqualFold(strings.TrimSpace(existing.IMAPHost), strings.TrimSpace(creds.IMAPHost)) &&
		existing.IMAPPort == creds.IMAPPort &&
		existing.IMAPTLSMode == creds.IMAPTLSMode
}

func sameMailEndpoints(existing store.UserEmailAccount, creds MailCredentials) bool {
	if !sameIMAPEndpoint(existing, creds) {
		return false
	}
	if !creds.SendEnabled {
		return true
	}
	return sameSMTPEndpoint(existing, creds)
}

func sameSMTPEndpoint(existing store.UserEmailAccount, creds MailCredentials) bool {
	return strings.EqualFold(strings.TrimSpace(existing.SMTPHost), strings.TrimSpace(creds.SMTPHost)) &&
		existing.SMTPPort == creds.SMTPPort &&
		existing.SMTPTLSMode == creds.SMTPTLSMode
}

// sanitizeMailError maps raw IMAP/SMTP/TCP/SSRF errors into safe, credential-free and internal-IP-free error codes & messages.
func sanitizeMailError(ctx context.Context, err error) (code string, msg string) {
	if err == nil {
		return "", ""
	}
	isEn := httpx.IsEnglish(ctx)
	if errors.Is(err, ssrfguard.ErrSSRFBlocked) {
		return "ssrf_blocked", ssrfguard.UserMessageForLocale(err, httpx.LocaleFromContext(ctx))
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "authenticationfailed") ||
		strings.Contains(lower, "auth failed") ||
		strings.Contains(lower, "login failed") ||
		strings.Contains(lower, "invalid credentials") ||
		strings.Contains(lower, "535") ||
		strings.Contains(lower, "unsafe login"):
		if isEn {
			return "auth_failed", "Authentication failed. Please check your username and app password / authorization code."
		}
		return "auth_failed", "认证失败，请检查账号以及应用专用密码 / 授权码是否正确。"
	case strings.Contains(lower, "tls") || strings.Contains(lower, "x509") || strings.Contains(lower, "certificate") || strings.Contains(lower, "starttls"):
		if isEn {
			return "tls_failed", "Secure TLS/STARTTLS handshake failed. Check the server hostname, port, and TLS mode."
		}
		return "tls_failed", "TLS/STARTTLS 安全握手失败，请核对服务器主机名、端口及加密模式。"
	case errors.Is(err, context.DeadlineExceeded) || isNetTimeout(err):
		if isEn {
			return "timeout", "Connection to mail server timed out."
		}
		return "timeout", "连接邮件服务器超时，请检查主机地址与端口配置。"
	default:
		if isEn {
			return "host_unreachable", "Unable to reach the mail server. Verify host, port, and network access."
		}
		return "host_unreachable", "无法连接到邮件服务器，请检查主机、端口或网络连通性。"
	}
}

func isNetTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (s *Service) runConnectivityTest(ctx context.Context, creds MailCredentials) protocol.TestEmailAccountResponse {
	folderCount, imapMs, imapErr := s.client.TestIMAP(ctx, creds)
	if imapErr != nil {
		code, msg := sanitizeMailError(ctx, imapErr)
		return protocol.TestEmailAccountResponse{
			OK:            false,
			IMAPOK:        false,
			SMTPOK:        false,
			IMAPLatencyMs: imapMs,
			ErrorCode:     code,
			Message:       "IMAP: " + msg,
		}
	}
	if !creds.SendEnabled {
		return protocol.TestEmailAccountResponse{
			OK:            true,
			IMAPOK:        true,
			SMTPOK:        true,
			SMTPSkipped:   true,
			IMAPLatencyMs: imapMs,
			FolderCount:   folderCount,
		}
	}
	smtpMs, smtpErr := s.client.TestSMTP(ctx, creds)
	if smtpErr != nil {
		code, msg := sanitizeMailError(ctx, smtpErr)
		return protocol.TestEmailAccountResponse{
			OK:            false,
			IMAPOK:        true,
			SMTPOK:        false,
			IMAPLatencyMs: imapMs,
			SMTPLatencyMs: smtpMs,
			FolderCount:   folderCount,
			ErrorCode:     code,
			Message:       "SMTP: " + msg,
		}
	}
	return protocol.TestEmailAccountResponse{
		OK:            true,
		IMAPOK:        true,
		SMTPOK:        true,
		IMAPLatencyMs: imapMs,
		SMTPLatencyMs: smtpMs,
		FolderCount:   folderCount,
	}
}

func (s *Service) TestAccountConfig(ctx context.Context, userID string, req protocol.TestEmailAccountRequest) (protocol.TestEmailAccountResponse, error) {
	var existing *store.UserEmailAccount
	if strings.TrimSpace(req.AccountID) != "" {
		acct, err := s.store.GetEmailAccountByID(ctx, userID, strings.TrimSpace(req.AccountID))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.TestEmailAccountResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "email account not found")
			}
			return protocol.TestEmailAccountResponse{}, err
		}
		existing = &acct
	}

	sendEnabled := true
	if req.SendEnabled != nil {
		sendEnabled = *req.SendEnabled
	} else if existing != nil {
		sendEnabled = existing.SendEnabled
	}

	creds, _, err := s.normalizeAndValidateAccountFields(
		ctx,
		req.ProviderPreset, "", req.EmailAddress, req.Username,
		req.IMAPHost, req.IMAPPort, req.IMAPTLSMode,
		sendEnabled,
		req.SMTPHost, req.SMTPPort, req.SMTPTLSMode,
		req.SMTPUsername,
		req.AllowPrivateIP,
	)
	if err != nil {
		return protocol.TestEmailAccountResponse{}, err
	}

	password := req.Password
	if password == "" && existing != nil {
		// P0-1 SSRF / credential-exfiltration guard: never send stored credentials to changed hosts/ports/TLS/identity
		// or when elevating allow_private_ip from false to true.
		identityChanged := !strings.EqualFold(strings.TrimSpace(existing.EmailAddress), creds.EmailAddress) ||
			!strings.EqualFold(strings.TrimSpace(existing.Username), creds.Username)
		smtpUserChangedForPrimary := creds.SendEnabled && existing.SMTPPasswordEnc == "" &&
			!strings.EqualFold(strings.TrimSpace(existing.SMTPUsername), creds.SMTPUsername)
		if !sameMailEndpoints(*existing, creds) || identityChanged || smtpUserChangedForPrimary {
			return protocol.TestEmailAccountResponse{}, httpx.NewError(
				http.StatusBadRequest,
				protocol.ErrValidation,
				httpx.LocaleText(ctx, "修改邮箱、用户名、服务器地址、端口或加密模式后请重新输入密码，禁止将已保存凭据发送至新主机或新身份", "Please re-enter your password after changing email address, username, server host, port, or TLS mode; saved credentials cannot be reused across hosts or identities"),
			)
		}
		if !existing.AllowPrivateIP && creds.AllowPrivateIP {
			return protocol.TestEmailAccountResponse{}, httpx.NewError(
				http.StatusBadRequest,
				protocol.ErrValidation,
				httpx.LocaleText(ctx, "开启允许内网访问后请重新输入密码，禁止将已保存凭据直接复用至内网地址", "Please re-enter your password after enabling private network access; saved credentials cannot be reused for private endpoints"),
			)
		}
		plain, decErr := config.DecryptSecret(s.secretKey, existing.PasswordEnc)
		if decErr != nil {
			return protocol.TestEmailAccountResponse{}, httpx.NewError(http.StatusInternalServerError, protocol.ErrInternal, "failed to load stored email credential")
		}
		password = plain
	}
	if strings.TrimSpace(password) == "" {
		return protocol.TestEmailAccountResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "password is required")
	}

	smtpPassword := req.SMTPPassword
	if sendEnabled && smtpPassword == "" && existing != nil && existing.SMTPPasswordEnc != "" {
		if !sameSMTPEndpoint(*existing, creds) ||
			!strings.EqualFold(strings.TrimSpace(existing.SMTPUsername), creds.SMTPUsername) ||
			(!existing.AllowPrivateIP && creds.AllowPrivateIP) {
			return protocol.TestEmailAccountResponse{}, httpx.NewError(
				http.StatusBadRequest,
				protocol.ErrValidation,
				httpx.LocaleText(ctx, "修改 SMTP 配置、SMTP 用户名或内网访问策略后请重新输入 SMTP 密码", "Please re-enter the SMTP password after changing SMTP server settings, SMTP username, or private network access"),
			)
		}
		plainSMTP, decErr := config.DecryptSecret(s.secretKey, existing.SMTPPasswordEnc)
		if decErr != nil {
			return protocol.TestEmailAccountResponse{}, httpx.NewError(http.StatusInternalServerError, protocol.ErrInternal, "failed to load stored smtp credential")
		}
		smtpPassword = plainSMTP
	}

	creds.Password = password
	creds.SMTPPassword = smtpPassword
	return s.runConnectivityTest(ctx, creds), nil
}

func (s *Service) TestAccountByID(ctx context.Context, userID, accountID string) (protocol.TestEmailAccountResponse, error) {
	acct, err := s.store.GetEmailAccountByID(ctx, userID, strings.TrimSpace(accountID))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.TestEmailAccountResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "email account not found")
		}
		return protocol.TestEmailAccountResponse{}, err
	}
	creds, err := s.accountCredentials(acct)
	if err != nil {
		return protocol.TestEmailAccountResponse{}, err
	}
	res := s.runConnectivityTest(ctx, creds)
	now := s.now()
	nextStatus := protocol.EmailAccountStatusConnected
	nextErr := ""
	nextFailures := 0
	if !res.OK {
		nextFailures = acct.ConsecutiveFailures + 1
		nextErr = res.Message
		if res.ErrorCode == "auth_failed" {
			nextStatus = protocol.EmailAccountStatusNeedsReauth
		} else {
			nextStatus = protocol.EmailAccountStatusError
		}
	}
	if nextStatus == protocol.EmailAccountStatusNeedsReauth {
		s.markAccountNeedsReauthAndPauseAutomations(ctx, userID, acct.ID, nextErr, nextFailures, &now)
	} else {
		_ = s.store.UpdateEmailAccountStatus(ctx, userID, acct.ID, nextStatus, nextErr, nextFailures, &now)
		s.broadcastEmailConnectionUpdated(ctx, userID, acct.ID, protocol.SyncOpUpsert, string(nextStatus))
	}
	return res, nil
}

func (s *Service) CreateAccount(ctx context.Context, userID string, req protocol.CreateEmailAccountRequest) (protocol.EmailAccountDTO, error) {
	if strings.TrimSpace(req.Password) == "" {
		return protocol.EmailAccountDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "password is required")
	}
	existing, err := s.store.ListEmailAccounts(ctx, userID)
	if err != nil {
		return protocol.EmailAccountDTO{}, err
	}
	maxAccounts := s.getPolicy(ctx).MaxAccountsPerUser
	if len(existing) >= maxAccounts {
		return protocol.EmailAccountDTO{}, httpx.NewError(http.StatusConflict, protocol.ErrConflict,
			fmt.Sprintf(httpx.LocaleText(ctx, "最多可绑定 %d 个邮箱账号", "You can connect up to %d email accounts"), maxAccounts))
	}

	sendEnabled := true
	if req.SendEnabled != nil {
		sendEnabled = *req.SendEnabled
	}

	creds, displayName, err := s.normalizeAndValidateAccountFields(
		ctx,
		req.ProviderPreset, req.DisplayName, req.EmailAddress, req.Username,
		req.IMAPHost, req.IMAPPort, req.IMAPTLSMode,
		sendEnabled,
		req.SMTPHost, req.SMTPPort, req.SMTPTLSMode,
		req.SMTPUsername,
		req.AllowPrivateIP,
	)
	if err != nil {
		return protocol.EmailAccountDTO{}, err
	}
	creds.Password = req.Password
	creds.SMTPPassword = req.SMTPPassword

	var testedAt *time.Time
	if !req.SkipTest {
		res := s.runConnectivityTest(ctx, creds)
		if !res.OK {
			return protocol.EmailAccountDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, res.Message)
		}
		t := s.now()
		testedAt = &t
	}

	encPass, err := config.EncryptSecret(s.secretKey, req.Password)
	if err != nil {
		return protocol.EmailAccountDTO{}, fmt.Errorf("encrypt email credential: %w", err)
	}
	var encSMTPPass string
	if strings.TrimSpace(req.SMTPPassword) != "" {
		encSMTPPass, err = config.EncryptSecret(s.secretKey, req.SMTPPassword)
		if err != nil {
			return protocol.EmailAccountDTO{}, fmt.Errorf("encrypt smtp credential: %w", err)
		}
	}

	isDefault := req.IsDefault || len(existing) == 0
	var created store.UserEmailAccount
	err = s.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		var cErr error
		created, cErr = tx.CreateEmailAccount(txCtx, store.UserEmailAccount{
			ID:              uuid.NewString(),
			UserID:          userID,
			ProviderPreset:  creds.ProviderPreset,
			DisplayName:     displayName,
			EmailAddress:    creds.EmailAddress,
			Username:        creds.Username,
			PasswordEnc:     encPass,
			IMAPHost:        creds.IMAPHost,
			IMAPPort:        creds.IMAPPort,
			IMAPTLSMode:     creds.IMAPTLSMode,
			SendEnabled:     creds.SendEnabled,
			SMTPHost:        creds.SMTPHost,
			SMTPPort:        creds.SMTPPort,
			SMTPTLSMode:     creds.SMTPTLSMode,
			SMTPUsername:    creds.SMTPUsername,
			SMTPPasswordEnc: encSMTPPass,
			AllowPrivateIP:  creds.AllowPrivateIP,
			IsDefault:       isDefault,
			Status:          protocol.EmailAccountStatusConnected,
			LastTestedAt:    testedAt,
		})
		return cErr
	})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return protocol.EmailAccountDTO{}, httpx.NewError(http.StatusConflict, protocol.ErrConflict,
				httpx.LocaleText(ctx, "该邮箱地址已存在", "This email address is already connected"))
		}
		return protocol.EmailAccountDTO{}, err
	}

	s.broadcastEmailConnectionUpdated(ctx, userID, created.ID, protocol.SyncOpUpsert, string(created.Status))
	return created.ToDTO(), nil
}

func (s *Service) UpdateAccount(ctx context.Context, userID, accountID string, req protocol.UpdateEmailAccountRequest) (protocol.EmailAccountDTO, error) {
	acctID := strings.TrimSpace(accountID)
	cur, err := s.store.GetEmailAccountByID(ctx, userID, acctID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.EmailAccountDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "email account not found")
		}
		return protocol.EmailAccountDTO{}, err
	}

	presetID := cur.ProviderPreset
	if req.ProviderPreset != nil {
		presetID = *req.ProviderPreset
	}
	displayName := cur.DisplayName
	if req.DisplayName != nil {
		displayName = *req.DisplayName
	}
	emailAddr := cur.EmailAddress
	if req.EmailAddress != nil {
		emailAddr = *req.EmailAddress
	}
	username := cur.Username
	if req.Username != nil {
		username = *req.Username
	}
	imapHost := cur.IMAPHost
	if req.IMAPHost != nil {
		imapHost = *req.IMAPHost
	}
	imapPort := cur.IMAPPort
	if req.IMAPPort != nil {
		imapPort = *req.IMAPPort
	}
	imapTLS := cur.IMAPTLSMode
	if req.IMAPTLSMode != nil {
		imapTLS = *req.IMAPTLSMode
	}
	sendEnabled := cur.SendEnabled
	if req.SendEnabled != nil {
		sendEnabled = *req.SendEnabled
	}
	passwordChanged := req.Password != nil && strings.TrimSpace(*req.Password) != ""
	smtpPasswordChanged := req.SMTPPassword != nil && strings.TrimSpace(*req.SMTPPassword) != ""
	clearSMTPPassword := req.ClearSMTPPassword != nil && *req.ClearSMTPPassword

	smtpHost := cur.SMTPHost
	if req.SMTPHost != nil {
		if sendEnabled || strings.TrimSpace(*req.SMTPHost) != "" {
			smtpHost = *req.SMTPHost
		}
	}
	smtpPort := cur.SMTPPort
	if req.SMTPPort != nil {
		if sendEnabled || *req.SMTPPort != 0 {
			smtpPort = *req.SMTPPort
		}
	}
	smtpTLS := cur.SMTPTLSMode
	if req.SMTPTLSMode != nil {
		if sendEnabled || *req.SMTPTLSMode != "" {
			smtpTLS = *req.SMTPTLSMode
		}
	}
	smtpUsername := cur.SMTPUsername
	if req.SMTPUsername != nil {
		if sendEnabled || strings.TrimSpace(*req.SMTPUsername) != "" || clearSMTPPassword || smtpPasswordChanged {
			smtpUsername = *req.SMTPUsername
		}
	}
	allowPrivate := cur.AllowPrivateIP
	if req.AllowPrivateIP != nil {
		allowPrivate = *req.AllowPrivateIP
	}

	creds, cleanDisplayName, err := s.normalizeAndValidateAccountFields(
		ctx,
		presetID, displayName, emailAddr, username,
		imapHost, imapPort, imapTLS,
		sendEnabled,
		smtpHost, smtpPort, smtpTLS,
		smtpUsername,
		allowPrivate,
	)
	if err != nil {
		return protocol.EmailAccountDTO{}, err
	}

	imapOrIdentityChanged := !strings.EqualFold(strings.TrimSpace(cur.EmailAddress), creds.EmailAddress) ||
		!strings.EqualFold(strings.TrimSpace(cur.Username), creds.Username) ||
		!sameIMAPEndpoint(cur, creds)
	smtpEndpointChanged := !sameSMTPEndpoint(cur, creds)
	smtpUsernameChanged := !strings.EqualFold(strings.TrimSpace(cur.SMTPUsername), creds.SMTPUsername)
	privateIPElevated := !cur.AllowPrivateIP && creds.AllowPrivateIP

	// P0-1 guard: forbid reusing stored primary password when identity, endpoints (IMAP or explicit SMTP), or private-IP scope change.
	primaryCredReuseBlocked := imapOrIdentityChanged || smtpEndpointChanged || privateIPElevated ||
		(smtpUsernameChanged && !(clearSMTPPassword && creds.SMTPUsername == ""))
	if !passwordChanged && primaryCredReuseBlocked {
		return protocol.EmailAccountDTO{}, httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrValidation,
			httpx.LocaleText(ctx, "修改邮箱、用户名、服务器配置或允许内网访问后请重新输入密码", "Please re-enter your password after changing email address, username, server endpoints, or private network access"),
		)
	}
	// Guard independent SMTP credential reuse regardless of send_enabled to prevent 2-step host/policy tampering while send_enabled=false.
	if cur.SMTPPasswordEnc != "" && !smtpPasswordChanged && !clearSMTPPassword {
		if smtpEndpointChanged || smtpUsernameChanged || privateIPElevated {
			return protocol.EmailAccountDTO{}, httpx.NewError(
				http.StatusBadRequest,
				protocol.ErrValidation,
				httpx.LocaleText(ctx, "修改 SMTP 配置或允许内网访问后请重新输入 SMTP 密码", "Please re-enter the SMTP password after changing SMTP settings or private network access"),
			)
		}
	}

	passwordEnc := cur.PasswordEnc
	plainPassword := ""
	if passwordChanged {
		plainPassword = *req.Password
		enc, encErr := config.EncryptSecret(s.secretKey, plainPassword)
		if encErr != nil {
			return protocol.EmailAccountDTO{}, fmt.Errorf("encrypt email credential: %w", encErr)
		}
		passwordEnc = enc
	}
	smtpPasswordEnc := cur.SMTPPasswordEnc
	plainSMTPPassword := ""
	if clearSMTPPassword && !smtpPasswordChanged {
		smtpPasswordEnc = ""
	}
	if smtpPasswordChanged {
		plainSMTPPassword = *req.SMTPPassword
		enc, encErr := config.EncryptSecret(s.secretKey, plainSMTPPassword)
		if encErr != nil {
			return protocol.EmailAccountDTO{}, fmt.Errorf("encrypt smtp credential: %w", encErr)
		}
		smtpPasswordEnc = enc
	}

	isDefault := cur.IsDefault
	if req.IsDefault != nil {
		isDefault = *req.IsDefault
	}
	status := cur.Status
	lastErr := cur.LastError
	failures := cur.ConsecutiveFailures
	lastTestedAt := cur.LastTestedAt

	if req.Status != nil {
		switch *req.Status {
		case protocol.EmailAccountStatusConnected, protocol.EmailAccountStatusDisabled:
			status = *req.Status
			if status == protocol.EmailAccountStatusConnected {
				lastErr = ""
				failures = 0
			}
		default:
			return protocol.EmailAccountDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid status")
		}
	}

	// P2-4 & R2-P1-2: Verify connectivity before persisting credential/endpoint changes, re-enabling send,
	// or recovering an error/needs_reauth/disabled account back to connected.
	recoveringUnhealthy := cur.Status == protocol.EmailAccountStatusError || cur.Status == protocol.EmailAccountStatusNeedsReauth
	reenablingDisabled := cur.Status == protocol.EmailAccountStatusDisabled && status == protocol.EmailAccountStatusConnected
	needsConnectivityCheck := status != protocol.EmailAccountStatusDisabled &&
		(passwordChanged || smtpPasswordChanged || clearSMTPPassword ||
			imapOrIdentityChanged || smtpEndpointChanged || smtpUsernameChanged ||
			privateIPElevated || (sendEnabled && !cur.SendEnabled) ||
			recoveringUnhealthy || reenablingDisabled)
	if needsConnectivityCheck {
		if plainPassword == "" {
			dec, decErr := config.DecryptSecret(s.secretKey, passwordEnc)
			if decErr != nil {
				return protocol.EmailAccountDTO{}, httpx.NewError(http.StatusInternalServerError, protocol.ErrInternal, "failed to load stored email credential")
			}
			plainPassword = dec
		}
		if plainSMTPPassword == "" && smtpPasswordEnc != "" {
			dec, decErr := config.DecryptSecret(s.secretKey, smtpPasswordEnc)
			if decErr != nil {
				return protocol.EmailAccountDTO{}, httpx.NewError(http.StatusInternalServerError, protocol.ErrInternal, "failed to load stored smtp credential")
			}
			plainSMTPPassword = dec
		}
		creds.Password = plainPassword
		creds.SMTPPassword = plainSMTPPassword
		res := s.runConnectivityTest(ctx, creds)
		if !res.OK {
			return protocol.EmailAccountDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, res.Message)
		}
		t := s.now()
		lastTestedAt = &t
		status = protocol.EmailAccountStatusConnected
		lastErr = ""
		failures = 0
	}

	disabling := status == protocol.EmailAccountStatusDisabled && cur.Status != protocol.EmailAccountStatusDisabled
	disablingSend := cur.SendEnabled && !creds.SendEnabled
	var (
		updated           store.UserEmailAccount
		canceledApprovals []store.ToolApproval
		pausedAutomations []store.EmailAutomation
	)
	err = s.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		if disabling || disablingSend {
			uid := userID
			rows, cErr := tx.CancelPendingToolApprovalsBySourceKey(txCtx, &uid, "email:"+acctID, s.now())
			if cErr != nil {
				return cErr
			}
			canceledApprovals = rows
		}
		if disabling {
			pausedRows, pErr := tx.PauseActiveEmailAutomationsByAccount(txCtx, userID, acctID, protocol.EmailAutomationPauseAccountError)
			if pErr != nil {
				return pErr
			}
			pausedAutomations = pausedRows
		}
		var uErr error
		updated, uErr = tx.UpdateEmailAccount(txCtx, store.UserEmailAccount{
			ID:                  cur.ID,
			UserID:              userID,
			ProviderPreset:      creds.ProviderPreset,
			DisplayName:         cleanDisplayName,
			EmailAddress:        creds.EmailAddress,
			Username:            creds.Username,
			PasswordEnc:         passwordEnc,
			IMAPHost:            creds.IMAPHost,
			IMAPPort:            creds.IMAPPort,
			IMAPTLSMode:         creds.IMAPTLSMode,
			SendEnabled:         creds.SendEnabled,
			SMTPHost:            creds.SMTPHost,
			SMTPPort:            creds.SMTPPort,
			SMTPTLSMode:         creds.SMTPTLSMode,
			SMTPUsername:        creds.SMTPUsername,
			SMTPPasswordEnc:     smtpPasswordEnc,
			AllowPrivateIP:      creds.AllowPrivateIP,
			IsDefault:           isDefault,
			Status:              status,
			LastError:           lastErr,
			ConsecutiveFailures: failures,
			LastTestedAt:        lastTestedAt,
		})
		if uErr != nil {
			return uErr
		}
		if cur.IsDefault && !isDefault {
			return tx.EnsureDefaultEmailAccount(txCtx, userID, "")
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return protocol.EmailAccountDTO{}, httpx.NewError(http.StatusConflict, protocol.ErrConflict,
				httpx.LocaleText(ctx, "该邮箱地址已存在", "This email address is already connected"))
		}
		return protocol.EmailAccountDTO{}, err
	}

	s.notifyCanceledApprovals(ctx, canceledApprovals)
	for _, pausedRule := range pausedAutomations {
		dto := pausedRule.ToDTO()
		s.broadcastEmailAutomationUpdated(ctx, userID, pausedRule.BotID, pausedRule.ID, false, &dto)
		s.postEmailAutomationSystemEvent(ctx, userID, pausedRule.BotID, protocol.ScheduleEventPaused, pausedRule.ID, pausedRule.Title, string(protocol.EmailAutomationPauseAccountError))
	}
	s.broadcastEmailConnectionUpdated(ctx, userID, updated.ID, protocol.SyncOpUpsert, string(updated.Status))
	return updated.ToDTO(), nil
}

func (s *Service) DeleteAccount(ctx context.Context, userID, accountID string) error {
	acctID := strings.TrimSpace(accountID)
	var (
		canceledApprovals []store.ToolApproval
		deletedAutomations []store.EmailAutomation
	)
	err := s.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		acctIDCopy := acctID
		existingAutos, aErr := tx.ListEmailAutomations(txCtx, store.EmailAutomationFilter{
			UserID:        userID,
			AccountID:     &acctIDCopy,
			IncludePaused: true,
		})
		if aErr != nil {
			return aErr
		}
		deletedAutomations = existingAutos
		uid := userID
		rows, cErr := tx.CancelPendingToolApprovalsBySourceKey(txCtx, &uid, "email:"+acctID, s.now())
		if cErr != nil {
			return cErr
		}
		canceledApprovals = rows
		if dErr := tx.DeleteEmailAccount(txCtx, userID, acctID); dErr != nil {
			return dErr
		}
		return tx.EnsureDefaultEmailAccount(txCtx, userID, "")
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "email account not found")
		}
		return err
	}

	s.notifyCanceledApprovals(ctx, canceledApprovals)
	for _, deletedRule := range deletedAutomations {
		s.broadcastEmailAutomationUpdated(ctx, userID, deletedRule.BotID, deletedRule.ID, true, nil)
	}
	s.broadcastEmailConnectionUpdated(ctx, userID, acctID, protocol.SyncOpDelete, "deleted")
	return nil
}

func (s *Service) notifyCanceledApprovals(ctx context.Context, rows []store.ToolApproval) {
	for _, row := range rows {
		dto := row.ToDTO()
		raw, _ := json.Marshal(dto)
		seq, _ := s.store.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     row.UserID,
			EntityType: protocol.SyncEntityApproval,
			EntityID:   row.ID,
			Op:         protocol.SyncOpUpsert,
			Payload:    raw,
		})
		if s.bus != nil {
			_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
				Event:     protocol.UserEventApprovalUpdated,
				UserID:    row.UserID,
				ChangeSeq: seq,
				Data: protocol.ApprovalUpdatedEventData{
					BotID:     row.BotID,
					MessageID: row.MessageID,
					Approval:  dto,
				},
			})
		}
		if s.onApprovalCanceled != nil {
			s.onApprovalCanceled(ctx, row)
		}
	}
}

func (s *Service) markAccountNeedsReauthAndPauseAutomations(
	ctx context.Context,
	userID, accountID, safeMsg string,
	consecutiveFailures int,
	testedAt *time.Time,
) {
	if s == nil || s.store == nil {
		return
	}
	var pausedAutomations []store.EmailAutomation
	err := s.store.InTx(ctx, func(txCtx context.Context, tx store.Store) error {
		if uErr := tx.UpdateEmailAccountStatus(txCtx, userID, accountID, protocol.EmailAccountStatusNeedsReauth, safeMsg, consecutiveFailures, testedAt); uErr != nil {
			return uErr
		}
		paused, pErr := tx.PauseActiveEmailAutomationsByAccount(txCtx, userID, accountID, protocol.EmailAutomationPauseAccountError)
		if pErr != nil {
			return pErr
		}
		pausedAutomations = paused
		return nil
	})
	if err != nil {
		slog.Warn("email_mark_needs_reauth_failed", "user_id", userID, "account_id", accountID, "error", err)
		return
	}
	s.broadcastEmailConnectionUpdated(ctx, userID, accountID, protocol.SyncOpUpsert, string(protocol.EmailAccountStatusNeedsReauth))
	for _, pausedRule := range pausedAutomations {
		dto := pausedRule.ToDTO()
		s.broadcastEmailAutomationUpdated(ctx, userID, pausedRule.BotID, pausedRule.ID, false, &dto)
		s.postEmailAutomationSystemEvent(
			ctx,
			userID,
			pausedRule.BotID,
			protocol.ScheduleEventPaused,
			pausedRule.ID,
			pausedRule.Title,
			string(protocol.EmailAutomationPauseAccountError),
		)
	}
}

func (s *Service) broadcastEmailConnectionUpdated(ctx context.Context, userID, accountID string, op protocol.SyncOp, status string) {
	sourceKey := "email:" + accountID
	data := protocol.ConnectionUpdatedEventData{
		Kind:           "email",
		SourceKey:      sourceKey,
		EmailAccountID: accountID,
		Status:         status,
	}
	raw, _ := json.Marshal(data)
	seq, _ := s.store.AppendSyncEvent(ctx, store.SyncEvent{
		UserID:     userID,
		EntityType: protocol.SyncEntityConnection,
		EntityID:   sourceKey,
		Op:         op,
		Payload:    raw,
	})
	if s.bus != nil {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventConnectionUpdated,
			UserID:    userID,
			ChangeSeq: seq,
			Data:      data,
		})
	}
}

func (s *Service) accountCredentials(acct store.UserEmailAccount) (MailCredentials, error) {
	plain, err := config.DecryptSecret(s.secretKey, acct.PasswordEnc)
	if err != nil {
		return MailCredentials{}, fmt.Errorf("decrypt email credential: %w", err)
	}
	var smtpPlain string
	if acct.SMTPPasswordEnc != "" {
		smtpPlain, err = config.DecryptSecret(s.secretKey, acct.SMTPPasswordEnc)
		if err != nil {
			return MailCredentials{}, fmt.Errorf("decrypt smtp credential: %w", err)
		}
	}
	return MailCredentials{
		ProviderPreset: acct.ProviderPreset,
		EmailAddress:   acct.EmailAddress,
		Username:       acct.Username,
		Password:       plain,
		IMAPHost:       acct.IMAPHost,
		IMAPPort:       acct.IMAPPort,
		IMAPTLSMode:    acct.IMAPTLSMode,
		SendEnabled:    acct.SendEnabled,
		SMTPHost:       acct.SMTPHost,
		SMTPPort:       acct.SMTPPort,
		SMTPTLSMode:    acct.SMTPTLSMode,
		SMTPUsername:   acct.SMTPUsername,
		SMTPPassword:   smtpPlain,
		AllowPrivateIP: acct.AllowPrivateIP,
	}, nil
}

func (s *Service) finishReceiptDurable(ctx context.Context, operationID string, status store.EmailSendReceiptStatus, errMsg string) {
	rCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.FinishEmailSendReceipt(rCtx, operationID, status, errMsg); err != nil {
		slog.Warn("finish_email_send_receipt_failed", "operation_id", operationID, "status", status, "error", err)
	}
}

// resolveActiveAccount resolves either an explicit accountID or the user's default enabled email account.
func (s *Service) resolveActiveAccount(ctx context.Context, userID, accountID string) (store.UserEmailAccount, error) {
	if id := strings.TrimSpace(accountID); id != "" {
		acct, err := s.store.GetEmailAccountByID(ctx, userID, id)
		if err != nil {
			return store.UserEmailAccount{}, err
		}
		if acct.Status == protocol.EmailAccountStatusDisabled {
			return store.UserEmailAccount{}, errors.New("email account is disabled")
		}
		return acct, nil
	}
	all, err := s.store.ListEmailAccounts(ctx, userID)
	if err != nil {
		return store.UserEmailAccount{}, err
	}
	for _, a := range all {
		if a.Status != protocol.EmailAccountStatusDisabled && a.IsDefault {
			return a, nil
		}
	}
	for _, a := range all {
		if a.Status != protocol.EmailAccountStatusDisabled {
			return a, nil
		}
	}
	return store.UserEmailAccount{}, store.ErrNotFound
}

// ExecuteApprovedTool executes an explicitly user-approved email_send action with strict operation_id idempotency.
func (s *Service) ExecuteApprovedTool(
	ctx context.Context,
	userID, botID, sourceKey, toolName string,
	argsJSON json.RawMessage,
	operationID string,
) (llmOutput string, summary string, isError bool, err error) {
	if toolName != "email_send" {
		msg := fmt.Sprintf("unsupported approved email tool %q", toolName)
		return msg, msg, true, errors.New(msg)
	}
	acctID := strings.TrimPrefix(strings.TrimSpace(sourceKey), "email:")
	if acctID == "" || acctID == strings.TrimSpace(sourceKey) {
		msg := "invalid email source key"
		return msg, msg, true, errors.New(msg)
	}

	var args emailSendArgs
	if uErr := json.Unmarshal(argsJSON, &args); uErr != nil {
		msg := httpx.LocaleText(ctx, "发信参数无效，已取消发送。", "Invalid email send arguments.")
		return msg, msg, true, errors.New(msg)
	}

	acct, err := s.store.GetEmailAccountByID(ctx, userID, acctID)
	if err != nil {
		msg := httpx.LocaleText(ctx, "关联邮箱账号已不存在，发信已取消。", "Associated email account no longer exists; send canceled.")
		return msg, msg, true, errors.New(msg)
	}
	if acct.Status == protocol.EmailAccountStatusDisabled {
		msg := httpx.LocaleText(ctx, "关联邮箱账号已停用，发信已取消。", "Associated email account is disabled; send canceled.")
		return msg, msg, true, errors.New(msg)
	}
	if !acct.SendEnabled {
		msg := httpx.LocaleText(ctx, "该邮箱账号已设为仅接收（只读），无法发送邮件。", "This email account is configured as receive-only and cannot send emails.")
		return msg, msg, true, errors.New(msg)
	}

	toAddrs, ccAddrs, bccAddrs, err := validateSendArgs(args)
	if err != nil {
		msg := httpx.LocaleText(ctx, "发信参数校验失败，请检查收件人、主题与正文。", "Invalid email parameters; check recipients, subject, and body.")
		return msg, msg, true, errors.New(msg)
	}

	recipientSummary := buildRecipientSummary(toAddrs)
	subjectPreview := truncateRunes(strings.TrimSpace(args.Subject), 120)
	smtpMessageID := fmt.Sprintf("<op-%s@fairy.local>", strings.TrimSpace(operationID))

	// Atomic idempotency guard: prevent duplicate SMTP DATA even across retries or process crash recovery.
	acctIDCopy := acct.ID
	existing, acquired, err := s.store.TryBeginEmailSendReceipt(ctx, store.EmailSendReceipt{
		OperationID:      operationID,
		UserID:           userID,
		AccountID:        &acctIDCopy,
		SMTPMessageID:    smtpMessageID,
		RecipientSummary: recipientSummary,
		SubjectPreview:   subjectPreview,
		Status:           store.EmailSendReceiptSending,
	})
	if err != nil {
		msg := httpx.LocaleText(ctx, "发信幂等记录初始化失败，请稍后重试。", "Failed to initialize send receipt; please retry.")
		return msg, msg, true, errors.New(msg)
	}
	if !acquired {
		switch existing.Status {
		case store.EmailSendReceiptSent:
			doneSummary := fmt.Sprintf(
				httpx.LocaleText(ctx, "已发送邮件给 %s", "Email sent to %s"),
				recipientSummary,
			)
			raw, _ := json.Marshal(map[string]any{
				"ok":         true,
				"idempotent": true,
				"message_id": existing.SMTPMessageID,
				"to":         recipientSummary,
				"subject":    subjectPreview,
			})
			return string(raw), doneSummary, false, nil
		case store.EmailSendReceiptUnknown:
			msg := httpx.LocaleText(
				ctx,
				"该邮件在传输阶段出现网络中断，投递结果不确定；为防重复发信已阻止重放，请先检查发件箱。",
				"The previous send was interrupted during transmission and delivery is uncertain; replay is blocked to prevent duplicates. Check your Sent folder first.",
			)
			return msg, msg, true, errors.New(msg)
		default:
			// Status is 'sending' (interrupted mid-flight) or 'failed' (terminal): NEVER auto-replay SMTP.
			msg := httpx.LocaleText(
				ctx,
				"该发信请求已尝试执行，为防止重复发送已阻止重放。请检查发件箱后重新发起。",
				"This send operation was already attempted and replay is blocked to prevent duplicate delivery. Check your Sent folder before composing a new send.",
			)
			return msg, msg, true, errors.New(msg)
		}
	}

	// Load any user-owned attachments scoped strictly to (userID, botID).
	var attachments []OutboundAttachment
	if len(args.AttachmentIDs) > 0 {
		if s.attSvc == nil {
			s.finishReceiptDurable(ctx, operationID, store.EmailSendReceiptFailed, "attachment storage unavailable")
			msg := httpx.LocaleText(ctx, "附件服务暂不可用，发信已取消。", "Attachment service unavailable; send canceled.")
			return msg, msg, true, errors.New(msg)
		}
		for _, attID := range args.AttachmentIDs {
			att, aErr := s.store.GetAttachmentByID(ctx, userID, strings.TrimSpace(attID))
			if aErr != nil || att.BotID != botID {
				s.finishReceiptDurable(ctx, operationID, store.EmailSendReceiptFailed, "attachment not found or not owned")
				msg := httpx.LocaleText(ctx, "未找到指定的对话附件，发信已取消。", "Requested attachment was not found in this conversation.")
				return msg, msg, true, errors.New(msg)
			}
			rc, oErr := s.attSvc.OpenContentForAttachment(ctx, att)
			if oErr != nil {
				s.finishReceiptDurable(ctx, operationID, store.EmailSendReceiptFailed, "attachment open failed")
				msg := httpx.LocaleText(ctx, "无法读取邮件附件内容，发信已取消。", "Unable to read attachment content; send canceled.")
				return msg, msg, true, errors.New(msg)
			}
			data, rErr := io.ReadAll(io.LimitReader(rc, MaxAttachmentBytes+1))
			_ = rc.Close()
			if rErr != nil || len(data) > MaxAttachmentBytes {
				s.finishReceiptDurable(ctx, operationID, store.EmailSendReceiptFailed, "attachment read failed or exceeded 20 MiB")
				msg := httpx.LocaleText(ctx, "附件读取失败或超过 20 MB 大小限制。", "Attachment could not be read or exceeded the 20 MB size limit.")
				return msg, msg, true, errors.New(msg)
			}
			attachments = append(attachments, OutboundAttachment{
				Filename: att.Filename,
				MIMEType: att.MIMEType,
				Data:     data,
			})
		}
	}

	creds, err := s.accountCredentials(acct)
	if err != nil {
		s.finishReceiptDurable(ctx, operationID, store.EmailSendReceiptFailed, "credential decrypt error")
		msg := httpx.LocaleText(ctx, "无法读取已保存的邮箱凭据，请重新配置账号。", "Unable to load saved email credentials; please reconfigure your account.")
		return msg, msg, true, errors.New(msg)
	}

	inReplyTo, references := resolveThreadingHeaders(args)
	sendErr := s.client.SendEmail(ctx, creds, OutboundEmailMessage{
		FromName:    acct.DisplayName,
		FromAddress: acct.EmailAddress,
		To:          toAddrs,
		Cc:          ccAddrs,
		Bcc:         bccAddrs,
		Subject:     strings.TrimSpace(args.Subject),
		BodyText:    args.Body,
		InReplyTo:   inReplyTo,
		References:  references,
		MessageID:   smtpMessageID,
		Date:        s.now(),
		Attachments: attachments,
	})
	if sendErr != nil {
		code, safeMsg := sanitizeMailError(ctx, sendErr)
		receiptStatus := store.EmailSendReceiptFailed
		if errors.Is(sendErr, ErrUncertainSendDelivery) {
			receiptStatus = store.EmailSendReceiptUnknown
			safeMsg = httpx.LocaleText(
				ctx,
				"邮件数据传输阶段连接中断，无法确认对方服务器是否已接收，请先检查发件箱后再决定是否重发。",
				"Connection dropped while transmitting message data; delivery is uncertain. Check your Sent folder before resending.",
			)
		}
		slog.Warn("email_send_failed", "user_id", userID, "account_id", acct.ID, "operation_id", operationID, "error_code", code, "receipt_status", receiptStatus)
		s.finishReceiptDurable(ctx, operationID, receiptStatus, safeMsg)
		if code == "auth_failed" {
			uCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			s.markAccountNeedsReauthAndPauseAutomations(uCtx, userID, acct.ID, safeMsg, acct.ConsecutiveFailures+1, nil)
			cancel()
		}
		return safeMsg, safeMsg, true, errors.New(safeMsg)
	}

	s.finishReceiptDurable(ctx, operationID, store.EmailSendReceiptSent, "")
	doneSummary := fmt.Sprintf(
		httpx.LocaleText(ctx, "已发送邮件给 %s", "Email sent to %s"),
		recipientSummary,
	)
	raw, _ := json.Marshal(map[string]any{
		"ok":         true,
		"message_id": smtpMessageID,
		"from":       acct.EmailAddress,
		"to":         recipientSummary,
		"subject":    subjectPreview,
	})
	return string(raw), doneSummary, false, nil
}

func buildRecipientSummary(to []mail.Address) string {
	if len(to) == 0 {
		return ""
	}
	if len(to) == 1 {
		return to[0].Address
	}
	return fmt.Sprintf("%s (+%d)", to[0].Address, len(to)-1)
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	return string(r[:maxRunes-1]) + "…"
}
