package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/memory"
	"github.com/eloxt/fairy/server/internal/modelcatalog"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/server/internal/webtools"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	resetCodeTTL                      = 15 * time.Minute
	SettingKeyOutboundSSRFMode        = "outbound_ssrf_mode"
	SettingKeyOutboundSSRFFakeIPCIDRs = "outbound_ssrf_fakeip_cidrs"
	idleTopicRouterCircuitRedisPrefix = "fairy:idle_topic_router_cb:"
)

type outboundSSRFSyncEvent struct {
	Mode        protocol.OutboundSSRFMode `json:"mode"`
	FakeIPCIDRs string                    `json:"fakeip_cidrs"`
}

type Service struct {
	store                 store.Store
	authSvc               *auth.Service
	usageSvc              *usage.Service
	bus                   realtime.RealtimeBus
	cache                 realtime.StateCache
	extractHealth         *memory.ExtractHealthTracker
	catalogSvc            *modelcatalog.Service
	webToolsSvc           *webtools.Service
	discoveryHTTPClient   *http.Client
	secretKey             string
	outboundSSRFEnvPreset      ssrfguard.OutboundPolicy
	ssrfSyncMu                 sync.Mutex
	attachmentStorageEnv       config.AttachmentStorageEnvConfig
	attachmentStorageMgr       AttachmentStorageManager
	attachmentStorageS3Opts    attachment.S3StorageOptions
	onAttachmentStorageUpdated func(context.Context, config.EffectiveAttachmentStorageConfig)
	attachmentStorageMu        sync.Mutex
	systemPromptInvalidator    SystemPromptCacheInvalidator
	systemPromptMu             sync.Mutex
	onUserDisabled             func(context.Context, string)
	onModelUpdated        func(context.Context, store.Model)
	overflowStatsFn       func(context.Context) (*protocol.ToolOverflowStatsDTO, error)
	nowFn                 func() time.Time
}

func (s *Service) SetSecretKey(secretKey string) {
	s.secretKey = secretKey
}

func (s *Service) SetOnUserDisabled(fn func(context.Context, string)) {
	s.onUserDisabled = fn
}

func (s *Service) SetOnModelUpdated(fn func(context.Context, store.Model)) {
	s.onModelUpdated = fn
}

func (s *Service) SetWebToolsService(svc *webtools.Service) {
	s.webToolsSvc = svc
}

func (s *Service) SetOverflowStatsProvider(fn func(context.Context) (*protocol.ToolOverflowStatsDTO, error)) {
	s.overflowStatsFn = fn
}

func (s *Service) SetModelCatalog(cat *modelcatalog.Service) {
	s.catalogSvc = cat
}

func (s *Service) SetDiscoveryHTTPClient(client *http.Client) {
	s.discoveryHTTPClient = client
}

func (s *Service) SetOutboundSSRFEnvPreset(policy ssrfguard.OutboundPolicy) {
	s.outboundSSRFEnvPreset = policy
}

// SetStateCache wires the shared StateCache so extraction health resets clear OK-throttle keys across replicas.
func (s *Service) SetStateCache(cache realtime.StateCache) {
	s.cache = cache
}

// SetExtractHealthTracker injects a shared ExtractHealthTracker (e.g. shared with background Worker).
func (s *Service) SetExtractHealthTracker(tracker *memory.ExtractHealthTracker) {
	s.extractHealth = tracker
}

func (s *Service) configuredDecisionModelID(ctx context.Context) string {
	id, _ := store.ReadSlotModelID(ctx, s.store, store.SettingKeyDecisionModelID, "")
	return id
}

func (s *Service) configuredExtractModelID(ctx context.Context) string {
	id, _ := store.ReadSlotModelID(ctx, s.store, store.SettingKeyExtractModelID, store.SettingKeyLegacyExtractModel)
	return id
}

func (s *Service) modelCircuitKeysForID(ctx context.Context, modelID string) []string {
	id := strings.TrimSpace(modelID)
	if id == "" {
		return nil
	}
	keys := []string{id}
	if s.store != nil {
		if mod, err := s.store.GetModelByID(ctx, id); err == nil {
			if provKey := strings.TrimSpace(string(mod.Provider)) + ":" + strings.TrimSpace(mod.ProviderModelID); provKey != ":" {
				keys = append(keys, provKey)
			}
		}
	}
	return keys
}

func (s *Service) resetExtractHealth(ctx context.Context) {
	if s.extractHealth != nil {
		_, _ = s.extractHealth.Reset(ctx)
		return
	}
	_ = memory.ResetMemoryExtractHealth(ctx, s.store, s.cache)
}

func idleTopicRouterCircuitKey(modelKey string) string {
	clean := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == ':' || r == '.' {
			return r
		}
		return '_'
	}, strings.TrimSpace(modelKey))
	if clean == "" {
		clean = "default"
	}
	return idleTopicRouterCircuitRedisPrefix + clean
}

// clearDecisionCircuits immediately removes both L2 idle topic router and memory query-rewrite
// circuit-breaker keys from the shared StateCache across replicas (local mirrors auto-clear on read).
func (s *Service) clearDecisionCircuits(ctx context.Context, modelKeys ...string) {
	if s.cache == nil {
		return
	}
	seen := make(map[string]struct{}, len(modelKeys))
	for _, k := range modelKeys {
		trimmed := strings.TrimSpace(k)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		_ = s.cache.DeleteKV(ctx, idleTopicRouterCircuitKey(trimmed))
		_ = s.cache.DeleteKV(ctx, memory.RewriteCircuitKey(trimmed))
	}
}

func NewService(st store.Store, authSvc *auth.Service, usageSvc *usage.Service, bus realtime.RealtimeBus) *Service {
	return &Service{
		store:                 st,
		authSvc:               authSvc,
		usageSvc:              usageSvc,
		bus:                   bus,
		outboundSSRFEnvPreset: ssrfguard.DefaultOutboundPolicy(),
		nowFn:                 time.Now,
	}
}

func (s *Service) resolveOutboundSSRFPolicyFromSettings(all map[string]store.SettingRecord) (ssrfguard.OutboundPolicy, *time.Time) {
	preset := s.outboundSSRFEnvPreset
	if !preset.Mode.IsValid() || len(preset.FakeIPPrefixes) == 0 {
		preset = ssrfguard.DefaultOutboundPolicy()
	}
	mode := preset.Mode
	cidrsRaw := preset.FakeIPCIDRsRaw
	prefixes := append([]netip.Prefix(nil), preset.FakeIPPrefixes...)
	var latest *time.Time
	track := func(t time.Time) {
		if t.IsZero() {
			return
		}
		if latest == nil || t.After(*latest) {
			cp := t
			latest = &cp
		}
	}

	if rec, ok := all[SettingKeyOutboundSSRFMode]; ok {
		var rawMode string
		if json.Unmarshal(rec.ValueJSON, &rawMode) == nil {
			parsed := protocol.OutboundSSRFMode(strings.ToLower(strings.TrimSpace(rawMode)))
			if parsed.IsValid() {
				mode = parsed
			} else {
				slog.Warn("invalid outbound_ssrf_mode stored in system_settings; falling back", "value", rawMode, "fallback", mode)
			}
		}
		track(rec.UpdatedAt)
	}
	if rec, ok := all[SettingKeyOutboundSSRFFakeIPCIDRs]; ok {
		var rawCIDRs string
		if json.Unmarshal(rec.ValueJSON, &rawCIDRs) == nil && strings.TrimSpace(rawCIDRs) != "" {
			if parsedPrefixes, canonical, err := ssrfguard.ParseAndValidateFakeIPCIDRs(rawCIDRs); err == nil {
				prefixes = parsedPrefixes
				cidrsRaw = canonical
			} else {
				slog.Warn("invalid outbound_ssrf_fakeip_cidrs stored in system_settings; falling back", "error", err)
			}
		}
		track(rec.UpdatedAt)
	}
	return ssrfguard.OutboundPolicy{
		Mode:           mode,
		FakeIPCIDRsRaw: cidrsRaw,
		FakeIPPrefixes: prefixes,
	}, latest
}

// LoadEffectiveOutboundSSRFPolicy resolves DB > env preset > default outbound SSRF policy.
func (s *Service) LoadEffectiveOutboundSSRFPolicy(ctx context.Context) ssrfguard.OutboundPolicy {
	all, err := s.store.ListSettings(ctx)
	if err != nil {
		slog.Warn("failed to load system_settings for outbound_ssrf_policy; using preset", "error", err)
		if s.outboundSSRFEnvPreset.Mode.IsValid() && len(s.outboundSSRFEnvPreset.FakeIPPrefixes) > 0 {
			return s.outboundSSRFEnvPreset
		}
		return ssrfguard.DefaultOutboundPolicy()
	}
	pol, _ := s.resolveOutboundSSRFPolicyFromSettings(all)
	return pol
}

// SyncGlobalOutboundSSRFPolicy loads the effective outbound SSRF policy and applies it atomically to ssrfguard.
func (s *Service) SyncGlobalOutboundSSRFPolicy(ctx context.Context) ssrfguard.OutboundPolicy {
	s.ssrfSyncMu.Lock()
	defer s.ssrfSyncMu.Unlock()
	pol := s.LoadEffectiveOutboundSSRFPolicy(ctx)
	ssrfguard.SetGlobalPolicy(pol)
	return pol
}

func (s *Service) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) ListUsers(ctx context.Context, statusFilter string) (protocol.AdminListUsersResponse, error) {
	statusFilter = strings.TrimSpace(statusFilter)
	if statusFilter != "" {
		switch protocol.UserStatus(statusFilter) {
		case protocol.UserStatusPending, protocol.UserStatusActive, protocol.UserStatusRejected, protocol.UserStatusDisabled:
		default:
			return protocol.AdminListUsersResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid status filter")
		}
	}
	users, err := s.store.ListUsers(ctx, statusFilter)
	if err != nil {
		return protocol.AdminListUsersResponse{}, err
	}
	out := make([]protocol.UserDTO, 0, len(users))
	for _, u := range users {
		out = append(out, u.ToDTO())
	}
	return protocol.AdminListUsersResponse{Users: out}, nil
}

// ApproveUser transitions a user to active and idempotently creates their default Fairy assistant bot in the same transaction.
func (s *Service) ApproveUser(ctx context.Context, adminID, targetUserID string) (protocol.AdminApproveUserResponse, error) {
	now := s.now()
	var (
		updated       store.User
		defaultBot    store.Bot
		botCreated    bool
		botChangeSeq  int64
		userChangeSeq int64
	)

	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		target, err := tx.GetUserByID(ctx, targetUserID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "user not found")
			}
			return err
		}
		if target.Status == protocol.UserStatusDisabled {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "disabled users must be restored via restore endpoint")
		}

		updated, err = tx.UpdateUserStatus(ctx, targetUserID, protocol.UserStatusActive, &adminID, &now, false)
		if err != nil {
			return err
		}

		defaultBot, botCreated, err = tx.EnsureDefaultBot(ctx, targetUserID, nil)
		if err != nil {
			return err
		}

		userPayload, _ := json.Marshal(updated.ToDTO())
		userChangeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     targetUserID,
			EntityType: protocol.SyncEntityUserState,
			EntityID:   targetUserID,
			Op:         protocol.SyncOpUpsert,
			Payload:    userPayload,
		})
		if err != nil {
			return err
		}

		if botCreated {
			botPayload, _ := json.Marshal(defaultBot.ToDTO())
			botChangeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     targetUserID,
				EntityType: protocol.SyncEntityBot,
				EntityID:   defaultBot.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    botPayload,
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return protocol.AdminApproveUserResponse{}, err
	}

	_ = userChangeSeq
	_ = s.authSvc.SyncAuthStateCache(ctx, updated)
	botDTO := defaultBot.ToDTO()
	if botCreated {
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventBotUpdated,
			UserID:    targetUserID,
			ChangeSeq: botChangeSeq,
			Data: protocol.BotUpdatedEventData{
				BotID: botDTO.ID,
				Bot:   &botDTO,
			},
		})
	}

	return protocol.AdminApproveUserResponse{
		User:       updated.ToDTO(),
		DefaultBot: &botDTO,
	}, nil
}

// RejectUser marks a pending registration as rejected, bumps token_version, revokes sessions, and broadcasts revocation.
func (s *Service) RejectUser(ctx context.Context, adminID, targetUserID string) (protocol.UserDTO, error) {
	now := s.now()
	var updated store.User
	var changeSeq int64
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		target, err := tx.GetUserByID(ctx, targetUserID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "user not found")
			}
			return err
		}
		if target.Role == protocol.RoleOwner {
			return httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "cannot reject owner account")
		}
		updated, err = tx.UpdateUserStatus(ctx, targetUserID, protocol.UserStatusRejected, &adminID, &now, true)
		if err != nil {
			return err
		}
		if err := tx.RevokeAllUserSessions(ctx, targetUserID); err != nil {
			return err
		}
		payload, _ := json.Marshal(updated.ToDTO())
		changeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     targetUserID,
			EntityType: protocol.SyncEntityUserState,
			EntityID:   targetUserID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return err
	})
	if err != nil {
		return protocol.UserDTO{}, err
	}

	_ = s.authSvc.SyncAuthStateCache(ctx, updated)
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventAccountRevoked,
		UserID:    updated.ID,
		ChangeSeq: changeSeq,
		Data: protocol.AccountRevokedEventData{
			Reason:       "rejected",
			Status:       updated.Status,
			TokenVersion: updated.TokenVersion,
		},
	})
	return updated.ToDTO(), nil
}

// DisableUser atomically disables the account, increments token_version, revokes all sessions,
// updates the hot StateCache, and broadcasts account_revoked for instant session termination.
func (s *Service) DisableUser(ctx context.Context, adminID, targetUserID string) (protocol.UserDTO, error) {
	if adminID == targetUserID {
		return protocol.UserDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "administrators cannot disable their own account")
	}
	now := s.now()
	var updated store.User
	var changeSeq int64
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		target, err := tx.GetUserByID(ctx, targetUserID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "user not found")
			}
			return err
		}
		if target.Role == protocol.RoleOwner {
			return httpx.NewError(http.StatusForbidden, protocol.ErrForbidden, "cannot disable owner account")
		}
		updated, err = tx.UpdateUserStatus(ctx, targetUserID, protocol.UserStatusDisabled, &adminID, &now, true)
		if err != nil {
			return err
		}
		if err := tx.RevokeAllUserSessions(ctx, targetUserID); err != nil {
			return err
		}
		payload, _ := json.Marshal(updated.ToDTO())
		changeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     targetUserID,
			EntityType: protocol.SyncEntityUserState,
			EntityID:   targetUserID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		})
		return err
	})
	if err != nil {
		return protocol.UserDTO{}, err
	}

	_ = s.authSvc.SyncAuthStateCache(ctx, updated)
	if s.onUserDisabled != nil {
		s.onUserDisabled(ctx, updated.ID)
	}
	if s.bus != nil {
		_ = s.bus.Publish(ctx, realtime.UserCancelRunsChannel(updated.ID), []byte(updated.ID))
	}
	_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
		Event:     protocol.UserEventAccountRevoked,
		UserID:    updated.ID,
		ChangeSeq: changeSeq,
		Data: protocol.AccountRevokedEventData{
			Reason:       "disabled",
			Status:       updated.Status,
			TokenVersion: updated.TokenVersion,
		},
	})
	return updated.ToDTO(), nil
}

// RestoreUser reactivates a disabled or rejected user and idempotently provisions their default Fairy bot in the same transaction.
func (s *Service) RestoreUser(ctx context.Context, adminID, targetUserID string) (protocol.UserDTO, error) {
	now := s.now()
	var (
		updated      store.User
		defaultBot   store.Bot
		botCreated   bool
		botChangeSeq int64
	)
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if _, err := tx.GetUserByID(ctx, targetUserID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "user not found")
			}
			return err
		}
		var err error
		updated, err = tx.UpdateUserStatus(ctx, targetUserID, protocol.UserStatusActive, &adminID, &now, false)
		if err != nil {
			return err
		}
		defaultBot, botCreated, err = tx.EnsureDefaultBot(ctx, targetUserID, nil)
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(updated.ToDTO())
		if _, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
			UserID:     targetUserID,
			EntityType: protocol.SyncEntityUserState,
			EntityID:   targetUserID,
			Op:         protocol.SyncOpUpsert,
			Payload:    payload,
		}); err != nil {
			return err
		}
		if botCreated {
			botPayload, _ := json.Marshal(defaultBot.ToDTO())
			botChangeSeq, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
				UserID:     targetUserID,
				EntityType: protocol.SyncEntityBot,
				EntityID:   defaultBot.ID,
				Op:         protocol.SyncOpUpsert,
				Payload:    botPayload,
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return protocol.UserDTO{}, err
	}

	_ = s.authSvc.SyncAuthStateCache(ctx, updated)
	if botCreated {
		botDTO := defaultBot.ToDTO()
		_ = realtime.PublishUserEvent(ctx, s.bus, protocol.UserEventEnvelope{
			Event:     protocol.UserEventBotUpdated,
			UserID:    targetUserID,
			ChangeSeq: botChangeSeq,
			Data: protocol.BotUpdatedEventData{
				BotID: botDTO.ID,
				Bot:   &botDTO,
			},
		})
	}
	return updated.ToDTO(), nil
}

// GenerateResetCode issues a 15-minute one-time password reset code for admin-assisted password recovery.
func (s *Service) GenerateResetCode(ctx context.Context, adminID, targetUserID string) (protocol.AdminGenerateResetCodeResponse, error) {
	if _, err := s.store.GetUserByID(ctx, targetUserID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AdminGenerateResetCodeResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "user not found")
		}
		return protocol.AdminGenerateResetCodeResponse{}, err
	}

	rawCode, err := auth.GenerateResetCode()
	if err != nil {
		return protocol.AdminGenerateResetCodeResponse{}, err
	}
	expiresAt := s.now().Add(resetCodeTTL)
	if _, err := s.store.CreatePasswordResetCode(ctx, store.PasswordResetCode{
		UserID:           targetUserID,
		CodeHash:         auth.HashToken(auth.NormalizeResetCode(rawCode)),
		CreatedByAdminID: adminID,
		ExpiresAt:        expiresAt,
	}); err != nil {
		return protocol.AdminGenerateResetCodeResponse{}, err
	}

	return protocol.AdminGenerateResetCodeResponse{
		UserID:    targetUserID,
		Code:      rawCode,
		ExpiresAt: expiresAt,
	}, nil
}

func normalizeChatProvider(p protocol.ModelProvider) protocol.ModelProvider {
	switch strings.ToLower(strings.TrimSpace(string(p))) {
	case "openai", string(protocol.ProviderOpenAICompat):
		return protocol.ProviderOpenAICompat
	case "anthropic":
		return protocol.ProviderAnthropic
	case "google", "gemini":
		return protocol.ProviderGemini
	default:
		return protocol.ModelProvider(strings.TrimSpace(string(p)))
	}
}

func (s *Service) modelToAdminDTO(m store.Model) protocol.AdminModelDTO {
	dto := m.ToAdminDTO()
	rawRef := strings.TrimSpace(m.APIKeyRef)
	if rawRef == "" {
		dto.HasAPIKey = false
		dto.APIKeyMasked = ""
		dto.APIKeyRef = ""
		return dto
	}
	if strings.HasPrefix(rawRef, "ENV:") {
		dto.HasAPIKey = true
		dto.APIKeyRef = rawRef
		dto.APIKeyMasked = rawRef
		return dto
	}
	dto.HasAPIKey = true
	dto.APIKeyRef = ""
	if plain, err := config.DecryptSecret(s.secretKey, rawRef); err == nil && strings.TrimSpace(plain) != "" {
		dto.APIKeyMasked = config.MaskAPIKey(plain)
	} else {
		dto.APIKeyMasked = "****"
	}
	return dto
}

func (s *Service) encryptModelAPIKey(rawKey, rawKeyRef string) (string, error) {
	if trimmed := strings.TrimSpace(rawKey); trimmed != "" {
		return config.EncryptSecret(s.secretKey, trimmed)
	}
	trimmedRef := strings.TrimSpace(rawKeyRef)
	if trimmedRef == "" {
		return "", nil
	}
	if strings.HasPrefix(trimmedRef, "ENV:") || strings.HasPrefix(trimmedRef, "enc:v1:") {
		return trimmedRef, nil
	}
	return config.EncryptSecret(s.secretKey, trimmedRef)
}

func (s *Service) ListModels(ctx context.Context) (protocol.AdminListModelsResponse, error) {
	models, err := s.store.ListModels(ctx, false)
	if err != nil {
		return protocol.AdminListModelsResponse{}, err
	}
	out := make([]protocol.AdminModelDTO, 0, len(models))
	for _, m := range models {
		if m.Provider == protocol.ProviderEmbedding {
			continue
		}
		out = append(out, s.modelToAdminDTO(m))
	}
	return protocol.AdminListModelsResponse{Models: out}, nil
}

func (s *Service) CreateModel(ctx context.Context, req protocol.CreateModelRequest) (protocol.AdminModelDTO, error) {
	if req.Provider == protocol.ProviderEmbedding {
		return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "embedding models must be configured via /v1/admin/embedding-config")
	}
	provider := normalizeChatProvider(req.Provider)
	if !provider.IsChatProvider() {
		return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid chat model provider")
	}
	if strings.TrimSpace(req.ProviderModelID) == "" || strings.TrimSpace(req.DisplayName) == "" {
		return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "provider_model_id and display_name are required")
	}
	if req.PriceInputMicros < 0 || req.PriceCacheWriteMicros < 0 || req.PriceCacheReadMicros < 0 || req.PriceOutputMicros < 0 {
		return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "model prices must be non-negative")
	}
	ctxWindow := req.ContextWindow
	if ctxWindow <= 0 {
		ctxWindow = 128000
	}
	maxOutput := req.MaxOutputTokens
	if maxOutput <= 0 {
		maxOutput = 8192
	}
	encryptedKeyRef, err := s.encryptModelAPIKey(req.APIKey, req.APIKeyRef)
	if err != nil {
		return protocol.AdminModelDTO{}, err
	}
	var baseURL *string
	if req.BaseURL != nil {
		trimmed := strings.TrimSpace(*req.BaseURL)
		if trimmed != "" {
			baseURL = &trimmed
		}
	}

	apiFormat := protocol.NormalizeModelAPIFormat(req.APIFormat)
	if !apiFormat.IsValid() {
		return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid api_format; expected auto, openai_chat, or openai_responses")
	}
	supportsCaching := modelcatalog.InferDefaultSupportsCaching(provider, req.ProviderModelID)
	if req.SupportsCaching != nil {
		supportsCaching = *req.SupportsCaching
	}

	// Single active chat model invariant:
	// - an enabled chat model becomes the sole active/default model;
	// - if no enabled chat model exists yet, automatically promote the created chat model so the system never remains in a 0-active state.
	var created store.Model
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		isEnabled := req.IsEnabled
		if !isEnabled {
			curDefault, err := tx.GetDefaultModel(ctx)
			if err != nil {
				return err
			}
			if curDefault == nil {
				isEnabled = true
			}
		}
		isDefault := isEnabled

		var createErr error
		created, createErr = tx.CreateModel(ctx, store.Model{
			Provider:              provider,
			ProviderModelID:       strings.TrimSpace(req.ProviderModelID),
			APIFormat:             string(apiFormat),
			BaseURL:               baseURL,
			APIKeyRef:             encryptedKeyRef,
			DisplayName:           strings.TrimSpace(req.DisplayName),
			SupportsTools:         req.SupportsTools,
			SupportsCaching:       supportsCaching,
			SupportsVision:        req.SupportsVision,
			ContextWindow:         ctxWindow,
			MaxOutputTokens:       maxOutput,
			PriceInputMicros:      req.PriceInputMicros,
			PriceCacheWriteMicros: req.PriceCacheWriteMicros,
			PriceCacheReadMicros:  req.PriceCacheReadMicros,
			PriceOutputMicros:     req.PriceOutputMicros,
			IsDefault:             isDefault,
			IsEnabled:             isEnabled,
			SortOrder:             req.SortOrder,
		})
		return createErr
	})
	if err != nil {
		return protocol.AdminModelDTO{}, err
	}
	if s.onModelUpdated != nil {
		s.onModelUpdated(ctx, created)
	}
	if created.IsDefault && s.configuredExtractModelID(ctx) == "" {
		s.resetExtractHealth(ctx)
	}
	return s.modelToAdminDTO(created), nil
}

func (s *Service) UpdateModel(ctx context.Context, modelID string, req protocol.UpdateModelRequest) (protocol.AdminModelDTO, error) {
	var (
		updated             store.Model
		prevProvider        protocol.ModelProvider
		prevProviderModelID string
	)
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		existing, err := tx.GetModelByID(ctx, modelID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "model not found")
			}
			return err
		}
		prevProvider = existing.Provider
		prevProviderModelID = existing.ProviderModelID

		wasActive := existing.Provider.IsChatProvider() && (existing.IsEnabled || existing.IsDefault)

		if req.Provider != nil {
			if *req.Provider == protocol.ProviderEmbedding {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "embedding models must be configured via /v1/admin/embedding-config")
			}
			provider := normalizeChatProvider(*req.Provider)
			if !provider.IsChatProvider() {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid chat model provider")
			}
			existing.Provider = provider
		}
		if req.ProviderModelID != nil {
			if strings.TrimSpace(*req.ProviderModelID) == "" {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "provider_model_id cannot be empty")
			}
			existing.ProviderModelID = strings.TrimSpace(*req.ProviderModelID)
		}
		if req.APIFormat != nil {
			apiFormat := protocol.NormalizeModelAPIFormat(*req.APIFormat)
			if !apiFormat.IsValid() {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid api_format; expected auto, openai_chat, or openai_responses")
			}
			existing.APIFormat = string(apiFormat)
		}
		if req.BaseURL != nil {
			trimmed := strings.TrimSpace(*req.BaseURL)
			if trimmed == "" {
				existing.BaseURL = nil
			} else {
				existing.BaseURL = &trimmed
			}
		}
		if req.APIKey != nil {
			if strings.TrimSpace(*req.APIKey) != "" {
				enc, encErr := s.encryptModelAPIKey(*req.APIKey, "")
				if encErr != nil {
					return encErr
				}
				existing.APIKeyRef = enc
			}
		} else if req.APIKeyRef != nil {
			if strings.TrimSpace(*req.APIKeyRef) != "" {
				enc, encErr := s.encryptModelAPIKey("", *req.APIKeyRef)
				if encErr != nil {
					return encErr
				}
				existing.APIKeyRef = enc
			}
		}
		if req.DisplayName != nil {
			if strings.TrimSpace(*req.DisplayName) == "" {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "display_name cannot be empty")
			}
			existing.DisplayName = strings.TrimSpace(*req.DisplayName)
		}
		if req.SupportsTools != nil {
			existing.SupportsTools = *req.SupportsTools
		}
		if req.SupportsCaching != nil {
			existing.SupportsCaching = *req.SupportsCaching
		}
		if req.SupportsVision != nil {
			existing.SupportsVision = *req.SupportsVision
		}
		if req.ContextWindow != nil {
			if *req.ContextWindow <= 0 {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "context_window must be positive")
			}
			existing.ContextWindow = *req.ContextWindow
		}
		if req.MaxOutputTokens != nil {
			if *req.MaxOutputTokens <= 0 {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "max_output_tokens must be positive")
			}
			existing.MaxOutputTokens = *req.MaxOutputTokens
		}
		if req.PriceInputMicros != nil {
			if *req.PriceInputMicros < 0 {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "price_input_micros must be non-negative")
			}
			existing.PriceInputMicros = *req.PriceInputMicros
		}
		if req.PriceCacheWriteMicros != nil {
			if *req.PriceCacheWriteMicros < 0 {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "price_cache_write_micros must be non-negative")
			}
			existing.PriceCacheWriteMicros = *req.PriceCacheWriteMicros
		}
		if req.PriceCacheReadMicros != nil {
			if *req.PriceCacheReadMicros < 0 {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "price_cache_read_micros must be non-negative")
			}
			existing.PriceCacheReadMicros = *req.PriceCacheReadMicros
		}
		if req.PriceOutputMicros != nil {
			if *req.PriceOutputMicros < 0 {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "price_output_micros must be non-negative")
			}
			existing.PriceOutputMicros = *req.PriceOutputMicros
		}

		// Guard against directly disabling or un-defaulting the sole active chat model.
		if wasActive {
			if req.IsEnabled != nil && !*req.IsEnabled {
				return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "请先启用其他对话模型后再切换，系统需始终保留 1 个启用中的主对话模型")
			}
			if req.IsDefault != nil && !*req.IsDefault && (req.IsEnabled == nil || *req.IsEnabled) {
				return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "请先启用其他对话模型后再切换，系统需始终保留 1 个启用中的主对话模型")
			}
		}

		if (req.IsEnabled != nil && *req.IsEnabled) || (req.IsDefault != nil && *req.IsDefault && (req.IsEnabled == nil || *req.IsEnabled)) {
			existing.IsEnabled = true
			existing.IsDefault = true
		}

		if req.SortOrder != nil {
			existing.SortOrder = *req.SortOrder
		}

		var upErr error
		updated, upErr = tx.UpdateModel(ctx, existing)
		return upErr
	})
	if err != nil {
		return protocol.AdminModelDTO{}, err
	}
	if s.onModelUpdated != nil {
		s.onModelUpdated(ctx, updated)
	}
	if req.Provider != nil || req.ProviderModelID != nil || req.APIFormat != nil ||
		req.BaseURL != nil || req.APIKey != nil || req.APIKeyRef != nil ||
		req.IsEnabled != nil || req.IsDefault != nil {
		decID := s.configuredDecisionModelID(ctx)
		extID := s.configuredExtractModelID(ctx)
		if updated.ID == extID || (extID == "" && updated.IsDefault) {
			s.resetExtractHealth(ctx)
		}
		if (decID != "" && updated.ID == decID) || (extID != "" && updated.ID == extID) {
			s.clearDecisionCircuits(ctx,
				updated.ID,
				string(prevProvider)+":"+prevProviderModelID,
				string(updated.Provider)+":"+updated.ProviderModelID,
			)
		}
	}
	return s.modelToAdminDTO(updated), nil
}

// ActivateModel atomically switches the sole active main chat model and syncs default_chat_model_id.
func (s *Service) ActivateModel(ctx context.Context, modelID string) (protocol.ActivateModelResponse, error) {
	var (
		activated store.Model
		allModels []store.Model
	)
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		existing, err := tx.GetModelByID(ctx, modelID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "model not found")
			}
			return err
		}
		if !existing.Provider.IsChatProvider() {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "only chat models can be activated as the main chat model")
		}
		activated, err = tx.ActivateModel(ctx, modelID)
		if err != nil {
			return err
		}
		allModels, err = tx.ListModels(ctx, false)
		return err
	})
	if err != nil {
		return protocol.ActivateModelResponse{}, err
	}
	if s.onModelUpdated != nil {
		s.onModelUpdated(ctx, activated)
	}
	if s.configuredExtractModelID(ctx) == "" {
		s.resetExtractHealth(ctx)
	}

	dtos := make([]protocol.AdminModelDTO, 0, len(allModels))
	for _, m := range allModels {
		if m.Provider == protocol.ProviderEmbedding {
			continue
		}
		dtos = append(dtos, s.modelToAdminDTO(m))
	}
	return protocol.ActivateModelResponse{
		Model:  s.modelToAdminDTO(activated),
		Models: dtos,
	}, nil
}

func (s *Service) DeleteModel(ctx context.Context, modelID string) error {
	return s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		existing, err := tx.GetModelByID(ctx, modelID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "model not found")
			}
			return err
		}
		if existing.Provider.IsChatProvider() && (existing.IsEnabled || existing.IsDefault) {
			return httpx.NewError(http.StatusConflict, protocol.ErrConflict, "无法删除当前正在使用的主对话模型，请先启用其他模型后再删除")
		}

		settings, err := tx.ListSettings(ctx)
		if err != nil {
			return err
		}
		type auxSlotCheck struct {
			label        string
			canonicalKey string
			legacyKey    string
		}
		auxSlots := []auxSlotCheck{
			{label: "决策模型", canonicalKey: store.SettingKeyDecisionModelID},
			{label: "记忆提取模型", canonicalKey: store.SettingKeyExtractModelID, legacyKey: store.SettingKeyLegacyExtractModel},
			{label: "上下文压缩模型", canonicalKey: store.SettingKeyCompactModelID, legacyKey: store.SettingKeyLegacyCompactModel},
		}
		var hitSlots []string
		for _, slot := range auxSlots {
			if refID, _, _ := store.ReadSlotModelIDFromMap(settings, slot.canonicalKey, slot.legacyKey); refID == modelID {
				hitSlots = append(hitSlots, slot.label)
			}
		}
		if len(hitSlots) > 0 {
			return httpx.NewError(
				http.StatusConflict,
				protocol.ErrConflict,
				fmt.Sprintf("该模型正被辅助模型（%s）引用，请先在模型页调整后再删除", strings.Join(hitSlots, "、")),
			)
		}

		if err := tx.DeleteModel(ctx, modelID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "model not found")
			}
			return err
		}
		return nil
	})
}

func (s *Service) LookupModelMetadata(ctx context.Context, req protocol.LookupModelMetadataRequest) (protocol.LookupModelMetadataResponse, error) {
	var provider protocol.ModelProvider
	if strings.TrimSpace(string(req.Provider)) != "" {
		provider = normalizeChatProvider(req.Provider)
		if !provider.IsChatProvider() {
			return protocol.LookupModelMetadataResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid chat model provider")
		}
	}
	if s.catalogSvc == nil {
		return protocol.LookupModelMetadataResponse{
			Found:   false,
			Source:  "unavailable",
			Message: "元数据查询服务未初始化，请手动填写模型参数",
		}, nil
	}
	return s.catalogSvc.Lookup(ctx, provider, req.ModelID), nil
}

// UpdateSystemSettingsRequestV25 extends protocol.UpdateSystemSettingsRequest with V2.5-A memory sleep policy.
type UpdateSystemSettingsRequestV25 struct {
	protocol.UpdateSystemSettingsRequest
	MemorySleep *store.MemorySleepPolicyConfig `json:"memory_sleep,omitempty"`
}

func (s *Service) GetSystemSettingsV25(ctx context.Context) (store.SystemSettingsDTOV25, error) {
	base, err := s.GetSystemSettings(ctx)
	if err != nil {
		return store.SystemSettingsDTOV25{}, err
	}
	pol := memory.LoadSleepPolicy(ctx, s.store)
	var statusPtr *store.MemorySleepOverviewDTO
	if ov, ovErr := s.store.GetMemorySleepOverview(ctx, time.Now().UTC().Add(-24*time.Hour)); ovErr == nil {
		statusPtr = &ov
	}
	return store.SystemSettingsDTOV25{
		SystemSettingsDTO: base,
		MemorySleep:       pol,
		MemorySleepStatus: statusPtr,
	}, nil
}

func (s *Service) UpdateSystemSettingsV25(ctx context.Context, req UpdateSystemSettingsRequestV25) (store.SystemSettingsDTOV25, error) {
	var mergedSleep *store.MemorySleepPolicyConfig
	if req.MemorySleep != nil {
		cur := memory.LoadSleepPolicy(ctx, s.store)
		validated, err := memory.ValidateAndMergeSleepPolicy(*req.MemorySleep, cur)
		if err != nil {
			return store.SystemSettingsDTOV25{}, err
		}
		mergedSleep = &validated
	}
	if _, err := s.UpdateSystemSettings(ctx, req.UpdateSystemSettingsRequest); err != nil {
		return store.SystemSettingsDTOV25{}, err
	}
	if mergedSleep != nil {
		raw, _ := json.Marshal(mergedSleep)
		if _, err := s.store.SetSetting(ctx, "memory_sleep_policy", raw); err != nil {
			return store.SystemSettingsDTOV25{}, err
		}
		slog.Info("admin updated memory_sleep_policy",
			"enabled", mergedSleep.Enabled,
			"daily_time", mergedSleep.DailyTime,
			"temporary_grace_days", mergedSleep.TemporaryGraceDays,
			"similarity_merge_threshold", mergedSleep.SimilarityMergeThreshold,
			"llm_merge_low", mergedSleep.LLMMergeLow,
			"llm_batch_size", mergedSleep.LLMBatchSize,
			"max_cluster_size", mergedSleep.MaxClusterSize,
			"max_llm_calls_per_user_run", mergedSleep.MaxLLMCallsPerUserRun,
			"max_users_per_tick", mergedSleep.MaxUsersPerTick,
			"consecutive_fail_backoff", mergedSleep.ConsecutiveFailBackoff,
		)
	}
	return s.GetSystemSettingsV25(ctx)
}

func (s *Service) GetSystemSettings(ctx context.Context) (protocol.SystemSettingsDTO, error) {
	all, err := s.store.ListSettings(ctx)
	if err != nil {
		return protocol.SystemSettingsDTO{}, err
	}
	dto := protocol.SystemSettingsDTO{
		MemoryBudget: protocol.MemoryBudgetConfig{
			HotMaxTokens:    2500,
			HotMaxCount:     100,
			SoftBufferRatio: 0.2,
		},
		SchedulePolicy: protocol.DefaultSchedulePolicy(),
	}
	var latestUpdated *time.Time
	trackTime := func(t time.Time) {
		if t.IsZero() {
			return
		}
		if latestUpdated == nil || t.After(*latestUpdated) {
			cp := t
			latestUpdated = &cp
		}
	}

	if def, err := s.store.GetDefaultModel(ctx); err == nil && def != nil && def.ID != "" {
		id := def.ID
		dto.DefaultChatModelID = &id
	} else if rec, ok := all["default_chat_model_id"]; ok {
		var mid string
		if json.Unmarshal(rec.ValueJSON, &mid) == nil && strings.TrimSpace(mid) != "" {
			dto.DefaultChatModelID = &mid
		}
		trackTime(rec.UpdatedAt)
	}
	if mid, updatedAt, present := store.ReadSlotModelIDFromMap(all, store.SettingKeyDecisionModelID, ""); present {
		if mid != "" {
			v := mid
			dto.DecisionModelID = &v
		}
		trackTime(updatedAt)
	}
	if mid, updatedAt, present := store.ReadSlotModelIDFromMap(all, store.SettingKeyExtractModelID, store.SettingKeyLegacyExtractModel); present {
		if mid != "" {
			v := mid
			dto.ExtractModelID = &v
		}
		trackTime(updatedAt)
	}
	if mid, updatedAt, present := store.ReadSlotModelIDFromMap(all, store.SettingKeyCompactModelID, store.SettingKeyLegacyCompactModel); present {
		if mid != "" {
			v := mid
			dto.ContextCompactModelID = &v
		}
		trackTime(updatedAt)
	}
	if rec, ok := all["embedding_model"]; ok {
		var emb protocol.EmbeddingModelConfig
		if json.Unmarshal(rec.ValueJSON, &emb) == nil {
			dto.EmbeddingModel = &emb
		}
		trackTime(rec.UpdatedAt)
	}
	if rec, ok := all["memory_budget"]; ok {
		var mb protocol.MemoryBudgetConfig
		if json.Unmarshal(rec.ValueJSON, &mb) == nil && mb.HotMaxTokens > 0 && mb.HotMaxCount > 0 {
			dto.MemoryBudget = mb
		}
		trackTime(rec.UpdatedAt)
	}
	if rec, ok := all["schedule_policy"]; ok {
		var sp protocol.SchedulePolicyConfig
		if json.Unmarshal(rec.ValueJSON, &sp) == nil {
			if sp.MaxActivePerUser >= protocol.MinSchedulePolicyMaxActive && sp.MaxActivePerUser <= protocol.MaxSchedulePolicyMaxActive {
				dto.SchedulePolicy.MaxActivePerUser = sp.MaxActivePerUser
			}
			if sp.CatchupWindowMinutes > 0 {
				dto.SchedulePolicy.CatchupWindowMinutes = sp.CatchupWindowMinutes
			}
			if sp.OnceLateNoticeMaxHours > 0 {
				dto.SchedulePolicy.OnceLateNoticeMaxHours = sp.OnceLateNoticeMaxHours
			}
			if sp.MaxConsecutiveFailures > 0 {
				dto.SchedulePolicy.MaxConsecutiveFailures = sp.MaxConsecutiveFailures
			}
		}
		trackTime(rec.UpdatedAt)
	}
	if s.webToolsSvc != nil {
		if wsCfg, wsErr := s.webToolsSvc.GetConfig(ctx); wsErr == nil {
			dto.WebSearch = &wsCfg
		}
	}
	if s.overflowStatsFn != nil {
		if stats, stErr := s.overflowStatsFn(ctx); stErr == nil && stats != nil {
			dto.ToolOverflowStats = stats
		}
	}
	var extractHealthDTO protocol.MemoryExtractHealthDTO
	if s.extractHealth != nil {
		if hDTO, hErr := s.extractHealth.GetDTO(ctx); hErr == nil {
			extractHealthDTO = hDTO
		}
	} else if hDTO, hErr := memory.LoadExtractHealthDTO(ctx, s.store); hErr == nil {
		extractHealthDTO = hDTO
	}
	dto.MemoryExtractHealth = &extractHealthDTO
	if rec, ok := all[memory.SettingKeyMemoryExtractHealth]; ok {
		trackTime(rec.UpdatedAt)
	}
	ssrfPol, ssrfUpdatedAt := s.resolveOutboundSSRFPolicyFromSettings(all)
	dto.OutboundSSRFMode = ssrfPol.Mode
	dto.OutboundSSRFFakeIPCIDRs = ssrfPol.FakeIPCIDRsRaw
	if ssrfUpdatedAt != nil {
		trackTime(*ssrfUpdatedAt)
	}
	if attCfg, attUpdatedAt, attErr := s.resolveAttachmentStorageFromSettings(all); attErr == nil {
		attDTO := attCfg.ToAdminDTO(attUpdatedAt)
		dto.AttachmentStorage = &attDTO
		if attUpdatedAt != nil {
			trackTime(*attUpdatedAt)
		}
	} else {
		slog.Warn("failed to resolve attachment_storage_config for system settings", "error", attErr)
	}
	dto.UpdatedAt = latestUpdated
	return dto, nil
}

func (s *Service) UpdateSystemSettings(ctx context.Context, req protocol.UpdateSystemSettingsRequest) (protocol.SystemSettingsDTO, error) {
	var (
		normalizedSSRFMode  *protocol.OutboundSSRFMode
		canonicalSSRFCodecs *string
	)
	if req.OutboundSSRFMode != nil {
		m := protocol.OutboundSSRFMode(strings.ToLower(strings.TrimSpace(string(*req.OutboundSSRFMode))))
		if !m.IsValid() {
			return protocol.SystemSettingsDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "无效的出站安全策略，仅支持 strict、transparent_proxy 或 basic")
		}
		normalizedSSRFMode = &m
	}
	if req.OutboundSSRFFakeIPCIDRs != nil {
		_, canonical, err := ssrfguard.ParseAndValidateFakeIPCIDRs(*req.OutboundSSRFFakeIPCIDRs)
		if err != nil {
			return protocol.SystemSettingsDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, err.Error())
		}
		canonicalSSRFCodecs = &canonical
	}
	if req.MemoryBudget != nil {
		if req.MemoryBudget.HotMaxTokens <= 0 || req.MemoryBudget.HotMaxCount <= 0 || req.MemoryBudget.SoftBufferRatio < 0 {
			return protocol.SystemSettingsDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid memory_budget configuration")
		}
	}
	if req.SchedulePolicy != nil {
		sp := req.SchedulePolicy
		if sp.MaxActivePerUser < protocol.MinSchedulePolicyMaxActive || sp.MaxActivePerUser > protocol.MaxSchedulePolicyMaxActive {
			return protocol.SystemSettingsDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "schedule_policy.max_active_per_user must be between 1 and 200")
		}
		if sp.CatchupWindowMinutes < 0 || sp.CatchupWindowMinutes > 1440 {
			return protocol.SystemSettingsDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "schedule_policy.catchup_window_minutes must be between 1 and 1440")
		}
		if sp.OnceLateNoticeMaxHours < 0 || sp.OnceLateNoticeMaxHours > 168 {
			return protocol.SystemSettingsDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "schedule_policy.once_late_notice_max_hours must be between 1 and 168")
		}
		if sp.MaxConsecutiveFailures < 0 || sp.MaxConsecutiveFailures > 20 {
			return protocol.SystemSettingsDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "schedule_policy.max_consecutive_failures must be between 1 and 20")
		}
	}

	prevDecID := s.configuredDecisionModelID(ctx)
	prevDecKeys := s.modelCircuitKeysForID(ctx, prevDecID)
	prevExtID := s.configuredExtractModelID(ctx)
	prevExtKeys := s.modelCircuitKeysForID(ctx, prevExtID)
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if req.DecisionModelID != nil && strings.TrimSpace(*req.DecisionModelID) != "" {
			m, err := tx.GetModelByID(ctx, strings.TrimSpace(*req.DecisionModelID))
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return httpx.NewError(http.StatusBadRequest, protocol.ErrNotFound, "decision_model_id not found")
				}
				return err
			}
			if !m.Provider.IsChatProvider() {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "decision_model_id must be a chat model")
			}
		}
		if req.ExtractModelID != nil && strings.TrimSpace(*req.ExtractModelID) != "" {
			m, err := tx.GetModelByID(ctx, strings.TrimSpace(*req.ExtractModelID))
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return httpx.NewError(http.StatusBadRequest, protocol.ErrNotFound, "extract_model_id not found")
				}
				return err
			}
			if !m.Provider.IsChatProvider() {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "extract_model_id must be a chat model")
			}
		}
		if req.ContextCompactModelID != nil && strings.TrimSpace(*req.ContextCompactModelID) != "" {
			m, err := tx.GetModelByID(ctx, strings.TrimSpace(*req.ContextCompactModelID))
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return httpx.NewError(http.StatusBadRequest, protocol.ErrNotFound, "context_compact_model_id not found")
				}
				return err
			}
			if !m.Provider.IsChatProvider() {
				return httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "context_compact_model_id must be a chat model")
			}
		}

		if req.DecisionModelID != nil {
			raw, _ := json.Marshal(strings.TrimSpace(*req.DecisionModelID))
			if _, err := tx.SetSetting(ctx, store.SettingKeyDecisionModelID, raw); err != nil {
				return err
			}
		}
		if req.ExtractModelID != nil {
			raw, _ := json.Marshal(strings.TrimSpace(*req.ExtractModelID))
			if _, err := tx.SetSetting(ctx, store.SettingKeyExtractModelID, raw); err != nil {
				return err
			}
			if _, legacyExists, lErr := tx.GetSetting(ctx, store.SettingKeyLegacyExtractModel); lErr == nil && legacyExists {
				emptyRaw, _ := json.Marshal("")
				if _, err := tx.SetSetting(ctx, store.SettingKeyLegacyExtractModel, emptyRaw); err != nil {
					return err
				}
			}
		}
		if req.ContextCompactModelID != nil {
			raw, _ := json.Marshal(strings.TrimSpace(*req.ContextCompactModelID))
			if _, err := tx.SetSetting(ctx, store.SettingKeyCompactModelID, raw); err != nil {
				return err
			}
			if _, legacyExists, lErr := tx.GetSetting(ctx, store.SettingKeyLegacyCompactModel); lErr == nil && legacyExists {
				emptyRaw, _ := json.Marshal("")
				if _, err := tx.SetSetting(ctx, store.SettingKeyLegacyCompactModel, emptyRaw); err != nil {
					return err
				}
			}
		}
		if req.EmbeddingModel != nil {
			raw, _ := json.Marshal(req.EmbeddingModel)
			if _, err := tx.SetSetting(ctx, "embedding_model", raw); err != nil {
				return err
			}
		}
		if req.MemoryBudget != nil {
			raw, _ := json.Marshal(req.MemoryBudget)
			if _, err := tx.SetSetting(ctx, "memory_budget", raw); err != nil {
				return err
			}
		}
		if req.SchedulePolicy != nil {
			merged := protocol.DefaultSchedulePolicy()
			if existingRec, ok, gErr := tx.GetSetting(ctx, "schedule_policy"); gErr == nil && ok {
				var cur protocol.SchedulePolicyConfig
				if json.Unmarshal(existingRec.ValueJSON, &cur) == nil {
					if cur.MaxActivePerUser >= protocol.MinSchedulePolicyMaxActive && cur.MaxActivePerUser <= protocol.MaxSchedulePolicyMaxActive {
						merged.MaxActivePerUser = cur.MaxActivePerUser
					}
					if cur.CatchupWindowMinutes > 0 {
						merged.CatchupWindowMinutes = cur.CatchupWindowMinutes
					}
					if cur.OnceLateNoticeMaxHours > 0 {
						merged.OnceLateNoticeMaxHours = cur.OnceLateNoticeMaxHours
					}
					if cur.MaxConsecutiveFailures > 0 {
						merged.MaxConsecutiveFailures = cur.MaxConsecutiveFailures
					}
				}
			}
			merged.MaxActivePerUser = req.SchedulePolicy.MaxActivePerUser
			if req.SchedulePolicy.CatchupWindowMinutes > 0 {
				merged.CatchupWindowMinutes = req.SchedulePolicy.CatchupWindowMinutes
			}
			if req.SchedulePolicy.OnceLateNoticeMaxHours > 0 {
				merged.OnceLateNoticeMaxHours = req.SchedulePolicy.OnceLateNoticeMaxHours
			}
			if req.SchedulePolicy.MaxConsecutiveFailures > 0 {
				merged.MaxConsecutiveFailures = req.SchedulePolicy.MaxConsecutiveFailures
			}
			raw, _ := json.Marshal(merged)
			if _, err := tx.SetSetting(ctx, "schedule_policy", raw); err != nil {
				return err
			}
		}
		if normalizedSSRFMode != nil {
			raw, _ := json.Marshal(string(*normalizedSSRFMode))
			if _, err := tx.SetSetting(ctx, SettingKeyOutboundSSRFMode, raw); err != nil {
				return err
			}
		}
		if canonicalSSRFCodecs != nil {
			raw, _ := json.Marshal(*canonicalSSRFCodecs)
			if _, err := tx.SetSetting(ctx, SettingKeyOutboundSSRFFakeIPCIDRs, raw); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return protocol.SystemSettingsDTO{}, err
	}
	decChanged := req.DecisionModelID != nil && strings.TrimSpace(*req.DecisionModelID) != prevDecID
	extChanged := req.ExtractModelID != nil && strings.TrimSpace(*req.ExtractModelID) != prevExtID
	if extChanged {
		s.resetExtractHealth(ctx)
	}
	if decChanged || extChanged {
		var keys []string
		keys = append(keys, prevDecKeys...)
		keys = append(keys, prevExtKeys...)
		if req.DecisionModelID != nil {
			keys = append(keys, s.modelCircuitKeysForID(ctx, *req.DecisionModelID)...)
		}
		if req.ExtractModelID != nil {
			keys = append(keys, s.modelCircuitKeysForID(ctx, *req.ExtractModelID)...)
		}
		s.clearDecisionCircuits(ctx, keys...)
	}
	if normalizedSSRFMode != nil || canonicalSSRFCodecs != nil {
		prev := ssrfguard.GetGlobalPolicy()
		updated := s.SyncGlobalOutboundSSRFPolicy(ctx)
		if s.bus != nil {
			payload, _ := json.Marshal(outboundSSRFSyncEvent{
				Mode:        updated.Mode,
				FakeIPCIDRs: updated.FakeIPCIDRsRaw,
			})
			if pubErr := s.bus.Publish(ctx, realtime.OutboundSSRFUpdatedChannel(), payload); pubErr != nil {
				slog.Warn("failed to publish outbound SSRF policy update",
					"channel", realtime.OutboundSSRFUpdatedChannel(),
					"mode", updated.Mode,
					"error", pubErr,
				)
			}
		}
		actorID := ""
		if p, ok := auth.PrincipalFromContext(ctx); ok {
			actorID = p.UserID
		}
		slog.Info("admin updated outbound_ssrf_policy",
			"actor_user_id", actorID,
			"prev_mode", prev.Mode,
			"mode", updated.Mode,
			"fakeip_cidrs", updated.FakeIPCIDRsRaw,
		)
	}
	return s.GetSystemSettings(ctx)
}

func (s *Service) GetEmbeddingConfig(ctx context.Context) (protocol.EmbeddingConfigDTO, error) {
	dto := protocol.EmbeddingConfigDTO{
		Provider:   protocol.ProviderOpenAICompat,
		Dimensions: 1536,
		Enabled:    false,
	}
	rec, ok, err := s.store.GetSetting(ctx, "embedding_config")
	if err != nil {
		return protocol.EmbeddingConfigDTO{}, err
	}
	if !ok {
		return dto, nil
	}
	var stored config.StoredEmbeddingConfig
	if err := json.Unmarshal(rec.ValueJSON, &stored); err != nil {
		return dto, nil
	}
	if strings.TrimSpace(stored.Provider) != "" {
		dto.Provider = protocol.ModelProvider(strings.TrimSpace(stored.Provider))
	}
	dto.BaseURL = strings.TrimSpace(stored.BaseURL)
	dto.ProviderModelID = strings.TrimSpace(stored.ProviderModelID)
	dto.DisplayName = strings.TrimSpace(stored.DisplayName)
	if stored.Dimensions > 0 {
		dto.Dimensions = stored.Dimensions
	}
	dto.PriceInputMicros = stored.PriceInputMicros
	dto.Enabled = stored.Enabled
	if stored.APIKeyCiphertext != "" {
		plain, decErr := config.DecryptSecret(s.secretKey, stored.APIKeyCiphertext)
		if decErr == nil && strings.TrimSpace(plain) != "" {
			dto.HasAPIKey = true
			dto.APIKeyMasked = config.MaskAPIKey(plain)
		}
	}
	return dto, nil
}

func (s *Service) UpdateEmbeddingConfig(ctx context.Context, req protocol.UpdateEmbeddingConfigRequest) (protocol.EmbeddingConfigDTO, error) {
	if !req.Provider.IsEmbeddingProvider() {
		return protocol.EmbeddingConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "embedding provider must be openai_compat or gemini")
	}
	if req.PriceInputMicros < 0 {
		return protocol.EmbeddingConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "price_input_micros must be non-negative")
	}
	dims := req.Dimensions
	if dims <= 0 {
		dims = 1536
	}
	if dims > 4096 {
		return protocol.EmbeddingConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "dimensions must be between 1 and 4096")
	}
	modelID := strings.TrimSpace(req.ProviderModelID)
	if req.Enabled && modelID == "" {
		return protocol.EmbeddingConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "provider_model_id is required when embedding is enabled")
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = modelID
	}

	// Preserve existing ciphertext when api_key is omitted or empty.
	var existingCipher string
	if rec, ok, err := s.store.GetSetting(ctx, "embedding_config"); err == nil && ok {
		var prev config.StoredEmbeddingConfig
		if json.Unmarshal(rec.ValueJSON, &prev) == nil {
			existingCipher = prev.APIKeyCiphertext
		}
	}

	cipherText := existingCipher
	if strings.TrimSpace(req.APIKey) != "" {
		enc, err := config.EncryptSecret(s.secretKey, strings.TrimSpace(req.APIKey))
		if err != nil {
			return protocol.EmbeddingConfigDTO{}, err
		}
		cipherText = enc
	}

	stored := config.StoredEmbeddingConfig{
		Provider:         string(req.Provider),
		BaseURL:          strings.TrimSpace(req.BaseURL),
		ProviderModelID:  modelID,
		DisplayName:      displayName,
		APIKeyCiphertext: cipherText,
		Dimensions:       dims,
		PriceInputMicros: req.PriceInputMicros,
		Enabled:          req.Enabled,
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return protocol.EmbeddingConfigDTO{}, err
	}
	if _, err := s.store.SetSetting(ctx, "embedding_config", raw); err != nil {
		return protocol.EmbeddingConfigDTO{}, err
	}
	return s.GetEmbeddingConfig(ctx)
}

func (s *Service) GetGlobalUsage(ctx context.Context, q usage.AdminQuery) (protocol.AdminUsageResponse, error) {
	return s.usageSvc.GetAdminUsage(ctx, q)
}

func (s *Service) GetWebSearchConfig(ctx context.Context) (protocol.WebSearchConfigDTO, error) {
	if s.webToolsSvc == nil {
		return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusServiceUnavailable, protocol.ErrInternal, "web search service not configured")
	}
	return s.webToolsSvc.GetConfig(ctx)
}

func (s *Service) UpdateWebSearchConfig(ctx context.Context, req protocol.UpdateWebSearchConfigRequest) (protocol.WebSearchConfigDTO, error) {
	if s.webToolsSvc == nil {
		return protocol.WebSearchConfigDTO{}, httpx.NewError(http.StatusServiceUnavailable, protocol.ErrInternal, "web search service not configured")
	}
	return s.webToolsSvc.UpdateConfig(ctx, req)
}

func (s *Service) TestWebSearch(ctx context.Context, req protocol.TestWebSearchRequest) (protocol.TestWebSearchResponse, error) {
	if s.webToolsSvc == nil {
		return protocol.TestWebSearchResponse{}, httpx.NewError(http.StatusServiceUnavailable, protocol.ErrInternal, "web search service not configured")
	}
	return s.webToolsSvc.TestSearch(ctx, req)
}
