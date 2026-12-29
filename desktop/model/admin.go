package model

import (
	"context"
	"errors"
	"net/http"
	"strings"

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
		return "输入 Secret Access Key"
	}
	m := strings.TrimSpace(masked)
	if m != "" {
		return "已保存（" + m + "），留空保持不变"
	}
	return "已保存，留空保持不变"
}

// AttachmentStorageStatusBadge returns the right-side section header status pill copy
// and semantic tone ("active" or "muted") per V5.5 monochrome palette spec.
func AttachmentStorageStatusBadge(cfg *protocol.AttachmentStorageConfigDTO) (label string, tone string) {
	if cfg != nil && cfg.Source == protocol.AttachmentStorageSourceEnvDefault {
		return "环境变量默认", "muted"
	}
	if cfg != nil && cfg.Driver == protocol.AttachmentStorageDriverS3 {
		return "使用中 · 对象存储", "active"
	}
	return "使用中 · 本地磁盘", "active"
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
		return protocol.AttachmentStorageConfigDTO{}, errors.New("未连接到服务器")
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
		return protocol.AttachmentStorageConfigDTO{}, errors.New("未连接到服务器")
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
		return protocol.TestAttachmentStorageResponse{}, errors.New("未连接到服务器")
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
