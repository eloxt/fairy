package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/server/internal/usage"
	"github.com/eloxt/fairy/shared/protocol"
)

const resetCodeTTL = 15 * time.Minute

type Service struct {
	store          store.Store
	authSvc        *auth.Service
	usageSvc       *usage.Service
	bus            realtime.RealtimeBus
	defaultCNYRate float64
	nowFn          func() time.Time
}

func NewService(st store.Store, authSvc *auth.Service, usageSvc *usage.Service, bus realtime.RealtimeBus, defaultCNYRate float64) *Service {
	if defaultCNYRate <= 0 {
		defaultCNYRate = 7.2
	}
	return &Service{
		store:          st,
		authSvc:        authSvc,
		usageSvc:       usageSvc,
		bus:            bus,
		defaultCNYRate: defaultCNYRate,
		nowFn:          time.Now,
	}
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

		var defaultModelID *string
		if dm, mErr := tx.GetDefaultModel(ctx); mErr == nil && dm != nil {
			defaultModelID = &dm.ID
		}

		defaultBot, botCreated, err = tx.EnsureDefaultBot(ctx, targetUserID, defaultModelID)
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

// RestoreUser reactivates a disabled or rejected user and ensures their default Fairy bot exists.
func (s *Service) RestoreUser(ctx context.Context, adminID, targetUserID string) (protocol.UserDTO, error) {
	now := s.now()
	var updated store.User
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
		var defaultModelID *string
		if dm, mErr := tx.GetDefaultModel(ctx); mErr == nil && dm != nil {
			defaultModelID = &dm.ID
		}
		if _, _, err := tx.EnsureDefaultBot(ctx, targetUserID, defaultModelID); err != nil {
			return err
		}
		payload, _ := json.Marshal(updated.ToDTO())
		_, err = tx.AppendSyncEvent(ctx, store.SyncEvent{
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

func (s *Service) ListModels(ctx context.Context) (protocol.AdminListModelsResponse, error) {
	models, err := s.store.ListModels(ctx, false)
	if err != nil {
		return protocol.AdminListModelsResponse{}, err
	}
	out := make([]protocol.AdminModelDTO, 0, len(models))
	for _, m := range models {
		out = append(out, m.ToAdminDTO())
	}
	return protocol.AdminListModelsResponse{Models: out}, nil
}

func (s *Service) CreateModel(ctx context.Context, req protocol.CreateModelRequest) (protocol.AdminModelDTO, error) {
	if !req.Provider.IsValid() {
		return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid provider")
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

	var created store.Model
	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var createErr error
		created, createErr = tx.CreateModel(ctx, store.Model{
			Provider:              req.Provider,
			ProviderModelID:       strings.TrimSpace(req.ProviderModelID),
			BaseURL:               req.BaseURL,
			APIKeyRef:             strings.TrimSpace(req.APIKeyRef),
			DisplayName:           strings.TrimSpace(req.DisplayName),
			SupportsTools:         req.SupportsTools,
			SupportsCaching:       req.SupportsCaching,
			ContextWindow:         ctxWindow,
			MaxOutputTokens:       maxOutput,
			PriceInputMicros:      req.PriceInputMicros,
			PriceCacheWriteMicros: req.PriceCacheWriteMicros,
			PriceCacheReadMicros:  req.PriceCacheReadMicros,
			PriceOutputMicros:     req.PriceOutputMicros,
			IsDefault:             req.IsDefault,
			IsEnabled:             req.IsEnabled,
			SortOrder:             req.SortOrder,
		})
		return createErr
	})
	if err != nil {
		return protocol.AdminModelDTO{}, err
	}
	return created.ToAdminDTO(), nil
}

func (s *Service) UpdateModel(ctx context.Context, modelID string, req protocol.UpdateModelRequest) (protocol.AdminModelDTO, error) {
	existing, err := s.store.GetModelByID(ctx, modelID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return protocol.AdminModelDTO{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "model not found")
		}
		return protocol.AdminModelDTO{}, err
	}

	if req.Provider != nil {
		if !req.Provider.IsValid() {
			return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid provider")
		}
		existing.Provider = *req.Provider
	}
	if req.ProviderModelID != nil {
		if strings.TrimSpace(*req.ProviderModelID) == "" {
			return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "provider_model_id cannot be empty")
		}
		existing.ProviderModelID = strings.TrimSpace(*req.ProviderModelID)
	}
	if req.BaseURL != nil {
		existing.BaseURL = req.BaseURL
	}
	if req.APIKeyRef != nil {
		existing.APIKeyRef = strings.TrimSpace(*req.APIKeyRef)
	}
	if req.DisplayName != nil {
		if strings.TrimSpace(*req.DisplayName) == "" {
			return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "display_name cannot be empty")
		}
		existing.DisplayName = strings.TrimSpace(*req.DisplayName)
	}
	if req.SupportsTools != nil {
		existing.SupportsTools = *req.SupportsTools
	}
	if req.SupportsCaching != nil {
		existing.SupportsCaching = *req.SupportsCaching
	}
	if req.ContextWindow != nil {
		if *req.ContextWindow <= 0 {
			return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "context_window must be positive")
		}
		existing.ContextWindow = *req.ContextWindow
	}
	if req.MaxOutputTokens != nil {
		if *req.MaxOutputTokens <= 0 {
			return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "max_output_tokens must be positive")
		}
		existing.MaxOutputTokens = *req.MaxOutputTokens
	}
	if req.PriceInputMicros != nil {
		if *req.PriceInputMicros < 0 {
			return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "price_input_micros must be non-negative")
		}
		existing.PriceInputMicros = *req.PriceInputMicros
	}
	if req.PriceCacheWriteMicros != nil {
		if *req.PriceCacheWriteMicros < 0 {
			return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "price_cache_write_micros must be non-negative")
		}
		existing.PriceCacheWriteMicros = *req.PriceCacheWriteMicros
	}
	if req.PriceCacheReadMicros != nil {
		if *req.PriceCacheReadMicros < 0 {
			return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "price_cache_read_micros must be non-negative")
		}
		existing.PriceCacheReadMicros = *req.PriceCacheReadMicros
	}
	if req.PriceOutputMicros != nil {
		if *req.PriceOutputMicros < 0 {
			return protocol.AdminModelDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "price_output_micros must be non-negative")
		}
		existing.PriceOutputMicros = *req.PriceOutputMicros
	}
	if req.IsDefault != nil {
		existing.IsDefault = *req.IsDefault
	}
	if req.IsEnabled != nil {
		existing.IsEnabled = *req.IsEnabled
	}
	if req.SortOrder != nil {
		existing.SortOrder = *req.SortOrder
	}

	var updated store.Model
	err = s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		var upErr error
		updated, upErr = tx.UpdateModel(ctx, existing)
		return upErr
	})
	if err != nil {
		return protocol.AdminModelDTO{}, err
	}
	return updated.ToAdminDTO(), nil
}

func (s *Service) DeleteModel(ctx context.Context, modelID string) error {
	if err := s.store.DeleteModel(ctx, modelID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "model not found")
		}
		return err
	}
	return nil
}

func (s *Service) GetSystemSettings(ctx context.Context) (protocol.SystemSettingsDTO, error) {
	all, err := s.store.ListSettings(ctx)
	if err != nil {
		return protocol.SystemSettingsDTO{}, err
	}
	dto := protocol.SystemSettingsDTO{
		USDToCNYRate: s.defaultCNYRate,
		MemoryBudget: protocol.MemoryBudgetConfig{
			HotMaxTokens:    2500,
			HotMaxCount:     100,
			SoftBufferRatio: 0.2,
		},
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

	if rec, ok := all["usd_to_cny_rate"]; ok {
		var rate float64
		if json.Unmarshal(rec.ValueJSON, &rate) == nil && rate > 0 {
			dto.USDToCNYRate = rate
		}
		trackTime(rec.UpdatedAt)
	}
	if rec, ok := all["extract_model_id"]; ok {
		var mid string
		if json.Unmarshal(rec.ValueJSON, &mid) == nil && strings.TrimSpace(mid) != "" {
			dto.ExtractModelID = &mid
		}
		trackTime(rec.UpdatedAt)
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
	dto.UpdatedAt = latestUpdated
	return dto, nil
}

func (s *Service) UpdateSystemSettings(ctx context.Context, req protocol.UpdateSystemSettingsRequest) (protocol.SystemSettingsDTO, error) {
	if req.USDToCNYRate != nil && *req.USDToCNYRate <= 0 {
		return protocol.SystemSettingsDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "usd_to_cny_rate must be positive")
	}
	if req.MemoryBudget != nil {
		if req.MemoryBudget.HotMaxTokens <= 0 || req.MemoryBudget.HotMaxCount <= 0 || req.MemoryBudget.SoftBufferRatio < 0 {
			return protocol.SystemSettingsDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid memory_budget configuration")
		}
	}
	if req.ExtractModelID != nil && strings.TrimSpace(*req.ExtractModelID) != "" {
		if _, err := s.store.GetModelByID(ctx, strings.TrimSpace(*req.ExtractModelID)); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.SystemSettingsDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrNotFound, "extract_model_id not found")
			}
			return protocol.SystemSettingsDTO{}, err
		}
	}

	err := s.store.InTx(ctx, func(ctx context.Context, tx store.Store) error {
		if req.USDToCNYRate != nil {
			raw, _ := json.Marshal(*req.USDToCNYRate)
			if _, err := tx.SetSetting(ctx, "usd_to_cny_rate", raw); err != nil {
				return err
			}
		}
		if req.ExtractModelID != nil {
			raw, _ := json.Marshal(strings.TrimSpace(*req.ExtractModelID))
			if _, err := tx.SetSetting(ctx, "extract_model_id", raw); err != nil {
				return err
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
		return nil
	})
	if err != nil {
		return protocol.SystemSettingsDTO{}, err
	}
	return s.GetSystemSettings(ctx)
}

func (s *Service) GetGlobalUsage(ctx context.Context, q usage.AdminQuery) (protocol.AdminUsageResponse, error) {
	return s.usageSvc.GetAdminUsage(ctx, q)
}
