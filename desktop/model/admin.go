package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/eloxt/fairy/shared/prompttmpl"
	"github.com/eloxt/fairy/shared/protocol"
)

// CloneAttachmentStorageConfig returns a deep copy of src (or nil when src is nil).
func CloneAttachmentStorageConfig(src *protocol.AttachmentStorageConfigDTO) *protocol.AttachmentStorageConfigDTO {
	if src == nil {
		return nil
	}
	cp := *src
	if src.S3 != nil {
		s3Copy := *src.S3
		cp.S3 = &s3Copy
	}
	if src.UpdatedAt != nil {
		t := *src.UpdatedAt
		cp.UpdatedAt = &t
	}
	return &cp
}

// NormalizeAttachmentStorageDriver coerces empty or unknown drivers to local.
func NormalizeAttachmentStorageDriver(d protocol.AttachmentStorageDriver) protocol.AttachmentStorageDriver {
	if d == protocol.AttachmentStorageDriverS3 {
		return protocol.AttachmentStorageDriverS3
	}
	return protocol.AttachmentStorageDriverLocal
}

// FormatAttachmentStorageSecretPlaceholder formats the Secret Key input placeholder
// without ever echoing plaintext secrets.
func FormatAttachmentStorageSecretPlaceholder(hasSecret bool, masked string) string {
	if !hasSecret {
		return T("admin.storage.secret_placeholder")
	}
	m := strings.TrimSpace(masked)
	if m != "" {
		return Tf("admin.storage.secret_saved_masked", m)
	}
	return T("admin.storage.secret_saved")
}

// AttachmentStorageStatusBadge returns the right-side section header status pill copy
// and semantic tone ("active" or "muted") per V5.5 monochrome palette spec.
func AttachmentStorageStatusBadge(cfg *protocol.AttachmentStorageConfigDTO) (label string, tone string) {
	if cfg != nil && cfg.Source == protocol.AttachmentStorageSourceEnvDefault {
		return T("admin.storage.source_env"), "muted"
	}
	if cfg != nil && cfg.Driver == protocol.AttachmentStorageDriverS3 {
		return T("admin.storage.source_s3"), "active"
	}
	return T("admin.storage.source_local"), "active"
}

// AdminGetAttachmentStorage fetches the effective admin attachment storage configuration.
func (c *Client) AdminGetAttachmentStorage(ctx context.Context) (protocol.AttachmentStorageConfigDTO, error) {
	var out protocol.AttachmentStorageConfigDTO
	err := c.doJSON(ctx, http.MethodGet, "/v1/admin/attachment-storage", nil, true, &out)
	if err != nil {
		return protocol.AttachmentStorageConfigDTO{}, err
	}
	return *CloneAttachmentStorageConfig(&out), nil
}

// AdminUpdateAttachmentStorage saves and hot-reloads the admin attachment storage configuration.
func (c *Client) AdminUpdateAttachmentStorage(ctx context.Context, req protocol.UpdateAttachmentStorageRequest) (protocol.AttachmentStorageConfigDTO, error) {
	var out protocol.AttachmentStorageConfigDTO
	err := c.doJSON(ctx, http.MethodPut, "/v1/admin/attachment-storage", req, true, &out)
	if err != nil {
		return protocol.AttachmentStorageConfigDTO{}, err
	}
	return *CloneAttachmentStorageConfig(&out), nil
}

// AdminTestAttachmentStorage runs a live 10s S3 put/get/delete connectivity probe against draft or saved config.
func (c *Client) AdminTestAttachmentStorage(ctx context.Context, req protocol.TestAttachmentStorageRequest) (protocol.TestAttachmentStorageResponse, error) {
	var out protocol.TestAttachmentStorageResponse
	err := c.doJSON(ctx, http.MethodPost, "/v1/admin/attachment-storage/test", req, true, &out)
	if err != nil {
		return protocol.TestAttachmentStorageResponse{}, err
	}
	return out, nil
}

func (s *AppState) applyAttachmentStorageToSettings(cfg protocol.AttachmentStorageConfigDTO) {
	cloned := CloneAttachmentStorageConfig(&cfg)
	if cur := s.AdminSettings.Peek(); cur != nil {
		next := CloneSystemSettingsDTO(*cur)
		next.AttachmentStorage = cloned
		s.AdminSettings.Set(&next)
		return
	}
	next := protocol.SystemSettingsDTO{
		MemoryBudget: protocol.MemoryBudgetConfig{
			HotMaxTokens:    2500,
			HotMaxCount:     100,
			SoftBufferRatio: 0.2,
		},
		SchedulePolicy:          protocol.DefaultSchedulePolicy(),
		OutboundSSRFMode:        protocol.OutboundSSRFModeStrict,
		OutboundSSRFFakeIPCIDRs: protocol.DefaultOutboundSSRFFakeIPCIDRs,
		AttachmentStorage:       cloned,
	}
	s.AdminSettings.Set(&next)
}

// LoadAdminAttachmentStorage loads GET /v1/admin/attachment-storage and updates AppState.AdminSettings on the UI thread.
func (s *AppState) LoadAdminAttachmentStorage(ctx context.Context) (protocol.AttachmentStorageConfigDTO, error) {
	if s.Client == nil {
		return protocol.AttachmentStorageConfigDTO{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	uid, connGen := s.currentConnGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.AttachmentStorageConfigDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	cfg, err := s.Client.AdminGetAttachmentStorage(reqCtx)
	if err != nil {
		return protocol.AttachmentStorageConfigDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
		return cfg, nil
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
			return
		}
		s.applyAttachmentStorageToSettings(cfg)
	})
	return cfg, nil
}

// UpdateAdminAttachmentStorage saves PUT /v1/admin/attachment-storage and updates AppState.AdminSettings on the UI thread.
func (s *AppState) UpdateAdminAttachmentStorage(ctx context.Context, req protocol.UpdateAttachmentStorageRequest) (protocol.AttachmentStorageConfigDTO, error) {
	if s.Client == nil {
		return protocol.AttachmentStorageConfigDTO{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	uid, connGen := s.currentConnGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.AttachmentStorageConfigDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	updated, err := s.Client.AdminUpdateAttachmentStorage(reqCtx, req)
	if err != nil {
		return protocol.AttachmentStorageConfigDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
		return updated, nil
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
			return
		}
		s.applyAttachmentStorageToSettings(updated)
	})
	return updated, nil
}

// TestAdminAttachmentStorage sends POST /v1/admin/attachment-storage/test with session lifecycle cancellation.
func (s *AppState) TestAdminAttachmentStorage(ctx context.Context, req protocol.TestAttachmentStorageRequest) (protocol.TestAttachmentStorageResponse, error) {
	if s.Client == nil {
		return protocol.TestAttachmentStorageResponse{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.TestAttachmentStorageResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	return s.Client.AdminTestAttachmentStorage(reqCtx, req)
}

// --- V2.11 Admin Editable Global System Prompt ---

// AdminSystemPromptValidationError carries structured blockers & warnings from HTTP 400 ERR_VALIDATION.
type AdminSystemPromptValidationError struct {
	Message  string
	Blockers []prompttmpl.ValidationIssue
	Warnings []prompttmpl.ValidationIssue
}

func (e *AdminSystemPromptValidationError) Error() string {
	if e == nil {
		return ""
	}
	if len(e.Blockers) > 0 && strings.TrimSpace(e.Blockers[0].Message) != "" {
		return strings.TrimSpace(e.Blockers[0].Message)
	}
	if strings.TrimSpace(e.Message) != "" {
		return strings.TrimSpace(e.Message)
	}
	return T("admin.prompt.validation_failed")
}

// AdminSystemPromptConflictError carries optimistic-lock version mismatch details from HTTP 409 ERR_CONFLICT.
type AdminSystemPromptConflictError struct {
	ExpectedVersion int64
	CurrentVersion  int64
	Message         string
}

func (e *AdminSystemPromptConflictError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Message) != "" {
		return strings.TrimSpace(e.Message)
	}
	if e.CurrentVersion > 0 {
		return Tf("admin.prompt.conflict_version", e.CurrentVersion)
	}
	return T("admin.prompt.conflict")
}

// CloneAdminSystemPromptDTO returns a deep copy of src (or nil when src is nil).
func CloneAdminSystemPromptDTO(src *protocol.AdminSystemPromptDTO) *protocol.AdminSystemPromptDTO {
	if src == nil {
		return nil
	}
	cp := *src
	if src.UpdatedAt != nil {
		t := *src.UpdatedAt
		cp.UpdatedAt = &t
	}
	if len(src.Placeholders) > 0 {
		cp.Placeholders = append([]prompttmpl.PlaceholderSpec(nil), src.Placeholders...)
	}
	if len(src.Validation.Blockers) > 0 {
		cp.Validation.Blockers = append([]prompttmpl.ValidationIssue(nil), src.Validation.Blockers...)
	}
	if len(src.Validation.Warnings) > 0 {
		cp.Validation.Warnings = append([]prompttmpl.ValidationIssue(nil), src.Validation.Warnings...)
	}
	if len(src.Validation.UsedPlaceholders) > 0 {
		cp.Validation.UsedPlaceholders = append([]string(nil), src.Validation.UsedPlaceholders...)
	}
	if len(src.Validation.Highlights) > 0 {
		cp.Validation.Highlights = append([]prompttmpl.HighlightSpan(nil), src.Validation.Highlights...)
	}
	return &cp
}

func parseAdminSystemPromptError(err error, expectedVersion *int64) error {
	if err == nil {
		return nil
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr == nil {
		return err
	}
	if apiErr.StatusCode == http.StatusConflict || apiErr.Code == protocol.ErrConflict {
		var details struct {
			CurrentVersion int64 `json:"current_version"`
			Version        int64 `json:"version"`
		}
		if len(apiErr.RawDetails) > 0 {
			_ = json.Unmarshal(apiErr.RawDetails, &details)
		}
		curVer := details.CurrentVersion
		if curVer == 0 {
			curVer = details.Version
		}
		var expVer int64
		if expectedVersion != nil {
			expVer = *expectedVersion
		}
		return &AdminSystemPromptConflictError{
			ExpectedVersion: expVer,
			CurrentVersion:  curVer,
			Message:         apiErr.Message,
		}
	}
	if apiErr.StatusCode == http.StatusBadRequest || apiErr.Code == protocol.ErrValidation {
		var details struct {
			Blockers []prompttmpl.ValidationIssue `json:"blockers"`
			Warnings []prompttmpl.ValidationIssue `json:"warnings"`
		}
		if len(apiErr.RawDetails) > 0 && json.Unmarshal(apiErr.RawDetails, &details) == nil && (len(details.Blockers) > 0 || len(details.Warnings) > 0) {
			return &AdminSystemPromptValidationError{
				Message:  apiErr.Message,
				Blockers: details.Blockers,
				Warnings: details.Warnings,
			}
		}
	}
	return err
}

// AdminGetSystemPrompt fetches GET /v1/admin/system-prompt.
func (c *Client) AdminGetSystemPrompt(ctx context.Context) (protocol.AdminSystemPromptDTO, error) {
	var out protocol.AdminSystemPromptDTO
	if err := c.doJSON(ctx, http.MethodGet, "/v1/admin/system-prompt", nil, true, &out); err != nil {
		return protocol.AdminSystemPromptDTO{}, err
	}
	return *CloneAdminSystemPromptDTO(&out), nil
}

// AdminUpdateSystemPrompt saves PUT /v1/admin/system-prompt, mapping structured 400 validation
// errors and 409 optimistic-lock conflicts to typed errors.
func (c *Client) AdminUpdateSystemPrompt(ctx context.Context, req protocol.UpdateAdminSystemPromptRequest) (protocol.AdminSystemPromptDTO, error) {
	var out protocol.AdminSystemPromptDTO
	if err := c.doJSON(ctx, http.MethodPut, "/v1/admin/system-prompt", req, true, &out); err != nil {
		return protocol.AdminSystemPromptDTO{}, parseAdminSystemPromptError(err, req.ExpectedVersion)
	}
	return *CloneAdminSystemPromptDTO(&out), nil
}

// AdminResetSystemPrompt sends POST /v1/admin/system-prompt/reset.
func (c *Client) AdminResetSystemPrompt(ctx context.Context, req protocol.ResetAdminSystemPromptRequest) (protocol.AdminSystemPromptDTO, error) {
	var out protocol.AdminSystemPromptDTO
	if err := c.doJSON(ctx, http.MethodPost, "/v1/admin/system-prompt/reset", req, true, &out); err != nil {
		return protocol.AdminSystemPromptDTO{}, err
	}
	return *CloneAdminSystemPromptDTO(&out), nil
}

// AdminPreviewSystemPrompt sends POST /v1/admin/system-prompt/preview.
func (c *Client) AdminPreviewSystemPrompt(ctx context.Context, req protocol.PreviewAdminSystemPromptRequest) (protocol.PreviewAdminSystemPromptResponse, error) {
	var out protocol.PreviewAdminSystemPromptResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/admin/system-prompt/preview", req, true, &out); err != nil {
		return protocol.PreviewAdminSystemPromptResponse{}, parseAdminSystemPromptError(err, nil)
	}
	return out, nil
}

// LoadAdminSystemPrompt fetches GET /v1/admin/system-prompt and updates AppState.AdminSystemPrompt on the UI thread.
func (s *AppState) LoadAdminSystemPrompt(ctx context.Context) (protocol.AdminSystemPromptDTO, error) {
	if s.Client == nil {
		return protocol.AdminSystemPromptDTO{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	uid, connGen := s.currentConnGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.AdminSystemPromptDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	dto, err := s.Client.AdminGetSystemPrompt(reqCtx)
	if err != nil {
		return protocol.AdminSystemPromptDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
		return dto, nil
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
			return
		}
		if s.AdminSystemPrompt != nil {
			s.AdminSystemPrompt.Set(CloneAdminSystemPromptDTO(&dto))
		}
	})
	return dto, nil
}

// UpdateAdminSystemPrompt saves PUT /v1/admin/system-prompt and updates AppState.AdminSystemPrompt on the UI thread.
func (s *AppState) UpdateAdminSystemPrompt(ctx context.Context, req protocol.UpdateAdminSystemPromptRequest) (protocol.AdminSystemPromptDTO, error) {
	if s.Client == nil {
		return protocol.AdminSystemPromptDTO{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	uid, connGen := s.currentConnGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.AdminSystemPromptDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	updated, err := s.Client.AdminUpdateSystemPrompt(reqCtx, req)
	if err != nil {
		return protocol.AdminSystemPromptDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
		return updated, nil
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
			return
		}
		if s.AdminSystemPrompt != nil {
			s.AdminSystemPrompt.Set(CloneAdminSystemPromptDTO(&updated))
		}
	})
	return updated, nil
}

// ResetAdminSystemPrompt calls POST /v1/admin/system-prompt/reset and updates AppState.AdminSystemPrompt on the UI thread.
func (s *AppState) ResetAdminSystemPrompt(ctx context.Context, req protocol.ResetAdminSystemPromptRequest) (protocol.AdminSystemPromptDTO, error) {
	if s.Client == nil {
		return protocol.AdminSystemPromptDTO{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	uid, connGen := s.currentConnGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.AdminSystemPromptDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	resetDTO, err := s.Client.AdminResetSystemPrompt(reqCtx, req)
	if err != nil {
		return protocol.AdminSystemPromptDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
		return resetDTO, nil
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
			return
		}
		if s.AdminSystemPrompt != nil {
			s.AdminSystemPrompt.Set(CloneAdminSystemPromptDTO(&resetDTO))
		}
	})
	return resetDTO, nil
}

// PreviewAdminSystemPrompt calls POST /v1/admin/system-prompt/preview with session lifecycle cancellation.
func (s *AppState) PreviewAdminSystemPrompt(ctx context.Context, req protocol.PreviewAdminSystemPromptRequest) (protocol.PreviewAdminSystemPromptResponse, error) {
	if s.Client == nil {
		return protocol.PreviewAdminSystemPromptResponse{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.PreviewAdminSystemPromptResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	return s.Client.AdminPreviewSystemPrompt(reqCtx, req)
}

// --- V2.15: Dedicated Decision API Configuration ---

// CloneDecisionConfigDTO returns a deep copy of src (or nil when src is nil).
func CloneDecisionConfigDTO(src *protocol.DecisionConfigDTO) *protocol.DecisionConfigDTO {
	if src == nil {
		return nil
	}
	cp := *src
	if src.UpdatedAt != nil {
		t := *src.UpdatedAt
		cp.UpdatedAt = &t
	}
	return &cp
}

// AdminGetDecisionConfig fetches GET /v1/admin/decision-config.
func (c *Client) AdminGetDecisionConfig(ctx context.Context) (protocol.DecisionConfigDTO, error) {
	var out protocol.DecisionConfigDTO
	if err := c.doJSON(ctx, http.MethodGet, "/v1/admin/decision-config", nil, true, &out); err != nil {
		return protocol.DecisionConfigDTO{}, err
	}
	return *CloneDecisionConfigDTO(&out), nil
}

// AdminUpdateDecisionConfig saves PUT /v1/admin/decision-config.
func (c *Client) AdminUpdateDecisionConfig(ctx context.Context, req protocol.UpdateDecisionConfigRequest) (protocol.DecisionConfigDTO, error) {
	var out protocol.DecisionConfigDTO
	if err := c.doJSON(ctx, http.MethodPut, "/v1/admin/decision-config", req, true, &out); err != nil {
		return protocol.DecisionConfigDTO{}, err
	}
	return *CloneDecisionConfigDTO(&out), nil
}

// AdminTestDecisionConfig sends POST /v1/admin/decision-config/test (does not persist or bill).
func (c *Client) AdminTestDecisionConfig(ctx context.Context, req protocol.TestDecisionConfigRequest) (protocol.TestDecisionConfigResponse, error) {
	var out protocol.TestDecisionConfigResponse
	if err := c.doJSON(ctx, http.MethodPost, "/v1/admin/decision-config/test", req, true, &out); err != nil {
		return protocol.TestDecisionConfigResponse{}, err
	}
	return out, nil
}

// LoadAdminDecisionConfig fetches GET /v1/admin/decision-config and updates AppState.AdminDecisionConfig on the UI thread.
func (s *AppState) LoadAdminDecisionConfig(ctx context.Context) (protocol.DecisionConfigDTO, error) {
	if s.Client == nil {
		return protocol.DecisionConfigDTO{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	uid, connGen := s.currentConnGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.DecisionConfigDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	dto, err := s.Client.AdminGetDecisionConfig(reqCtx)
	if err != nil {
		return protocol.DecisionConfigDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
		return dto, nil
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
			return
		}
		if s.AdminDecisionConfig != nil {
			s.AdminDecisionConfig.Set(CloneDecisionConfigDTO(&dto))
		}
	})
	return dto, nil
}

// SaveAdminDecisionConfig saves PUT /v1/admin/decision-config and updates AppState.AdminDecisionConfig on the UI thread.
func (s *AppState) SaveAdminDecisionConfig(ctx context.Context, req protocol.UpdateDecisionConfigRequest) (protocol.DecisionConfigDTO, error) {
	if s.Client == nil {
		return protocol.DecisionConfigDTO{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	uid, connGen := s.currentConnGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.DecisionConfigDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	updated, err := s.Client.AdminUpdateDecisionConfig(reqCtx, req)
	if err != nil {
		return protocol.DecisionConfigDTO{}, err
	}
	if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
		return updated, nil
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) || !s.isConnGenCurrent(uid, connGen) {
			return
		}
		if s.AdminDecisionConfig != nil {
			s.AdminDecisionConfig.Set(CloneDecisionConfigDTO(&updated))
		}
	})
	return updated, nil
}

// TestAdminDecisionConfig sends POST /v1/admin/decision-config/test without mutating AppState.AdminDecisionConfig.
func (s *AppState) TestAdminDecisionConfig(ctx context.Context, req protocol.TestDecisionConfigRequest) (protocol.TestDecisionConfigResponse, error) {
	if s.Client == nil {
		return protocol.TestDecisionConfigResponse{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.TestDecisionConfigResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	return s.Client.AdminTestDecisionConfig(reqCtx, req)
}

// TestAdminEmbeddingConfig sends POST /v1/admin/embedding-config/test without mutating AppState.AdminEmbeddingConfig.
func (s *AppState) TestAdminEmbeddingConfig(ctx context.Context, req protocol.TestEmbeddingConfigRequest) (protocol.TestEmbeddingConfigResponse, error) {
	if s.Client == nil {
		return protocol.TestEmbeddingConfigResponse{}, errors.New(T("err.not_connected"))
	}
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.TestEmbeddingConfigResponse{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	return s.Client.AdminTestEmbeddingConfig(reqCtx, req)
}
