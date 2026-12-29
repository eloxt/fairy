package admin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/prompttmpl"
	"github.com/eloxt/fairy/shared/protocol"
)

// SystemPromptCacheInvalidator is implemented by *context.CachedAdminSystemPromptProvider
// so saving or resetting the global system prompt immediately evicts the local replica cache.
type SystemPromptCacheInvalidator interface {
	Invalidate()
}

// SetSystemPromptInvalidator wires a local AdminSystemPromptProvider cache invalidator.
func (s *Service) SetSystemPromptInvalidator(inv SystemPromptCacheInvalidator) {
	s.systemPromptMu.Lock()
	s.systemPromptInvalidator = inv
	s.systemPromptMu.Unlock()
}

func (s *Service) invalidateLocalSystemPromptCache() {
	s.systemPromptMu.Lock()
	inv := s.systemPromptInvalidator
	s.systemPromptMu.Unlock()
	if inv != nil {
		inv.Invalidate()
	}
}

func (s *Service) resolveActorDisplayName(ctx context.Context, actorUserID, actorName string) string {
	if trimmed := strings.TrimSpace(actorName); trimmed != "" {
		return trimmed
	}
	uid := strings.TrimSpace(actorUserID)
	if uid == "" || s.store == nil {
		return ""
	}
	u, err := s.store.GetUserByID(ctx, uid)
	if err != nil {
		return ""
	}
	if nick := strings.TrimSpace(u.Nickname); nick != "" {
		return nick
	}
	return strings.TrimSpace(u.Email)
}

func buildAdminSystemPromptDTO(cfg *store.AdminSystemPromptConfig) *protocol.AdminSystemPromptDTO {
	defTmpl := prompttmpl.NormalizeTemplate(prompttmpl.DefaultSystemPromptTemplate)
	if cfg == nil || strings.TrimSpace(cfg.Template) == "" {
		val := prompttmpl.ValidateTemplate(defTmpl)
		var ver, forceVer int64
		if cfg != nil {
			ver = cfg.Version
			forceVer = cfg.ForceEffectiveVersion
		}
		return &protocol.AdminSystemPromptDTO{
			Template:              defTmpl,
			DefaultTemplate:       defTmpl,
			IsDefault:             true,
			Version:               ver,
			ForceEffectiveVersion: forceVer,
			SHA256Prefix:          val.SHA256Prefix,
			Placeholders:          prompttmpl.SupportedPlaceholders(),
			Validation:            val,
		}
	}

	normalized := prompttmpl.NormalizeTemplate(cfg.Template)
	val := prompttmpl.ValidateTemplate(normalized)
	sha := strings.TrimSpace(cfg.SHA256Prefix)
	if sha == "" {
		sha = val.SHA256Prefix
	}
	dto := &protocol.AdminSystemPromptDTO{
		Template:              normalized,
		DefaultTemplate:       defTmpl,
		IsDefault:             cfg.IsDefault,
		Version:               cfg.Version,
		ForceEffectiveVersion: cfg.ForceEffectiveVersion,
		UpdatedBy:             cfg.UpdatedBy,
		UpdatedByName:         cfg.UpdatedByName,
		SHA256Prefix:          sha,
		Placeholders:          prompttmpl.SupportedPlaceholders(),
		Validation:            val,
	}
	if cfg.UpdatedAt != nil {
		t := cfg.UpdatedAt.UTC()
		dto.UpdatedAt = &t
	}
	return dto
}

// GetSystemPrompt returns the current global admin system prompt configuration,
// falling back to the built-in V2.11 default template (Version=0, IsDefault=true) when unset.
func (s *Service) GetSystemPrompt(ctx context.Context) (*protocol.AdminSystemPromptDTO, error) {
	cfg, err := s.store.GetAdminSystemPromptConfig(ctx)
	if err != nil {
		return nil, err
	}
	return buildAdminSystemPromptDTO(cfg), nil
}

// UpdateSystemPrompt validates, persists, invalidates caches, broadcasts across replicas,
// and writes a zero-plaintext audit log for an admin system prompt template change.
// Blocker validation failures return 400 ERR_VALIDATION with blockers/warnings details;
// soft protocol warnings are permitted and returned in Validation.Warnings.
func (s *Service) UpdateSystemPrompt(
	ctx context.Context,
	actorUserID, actorName string,
	req protocol.UpdateAdminSystemPromptRequest,
) (*protocol.AdminSystemPromptDTO, error) {
	normalized := prompttmpl.NormalizeTemplate(req.Template)
	validation := prompttmpl.ValidateTemplate(normalized)
	if !validation.Valid {
		msg := "系统提示词校验未通过"
		if len(validation.Blockers) > 0 && strings.TrimSpace(validation.Blockers[0].Message) != "" {
			msg = validation.Blockers[0].Message
		}
		return nil, httpx.NewErrorWithDetails(
			http.StatusBadRequest,
			protocol.ErrValidation,
			msg,
			map[string]any{
				"blockers": validation.Blockers,
				"warnings": validation.Warnings,
			},
		)
	}

	resolvedActorName := s.resolveActorDisplayName(ctx, actorUserID, actorName)
	defTmpl := prompttmpl.NormalizeTemplate(prompttmpl.DefaultSystemPromptTemplate)
	saved, err := s.store.SaveAdminSystemPromptConfig(ctx, store.AdminSystemPromptUpdate{
		Template:         normalized,
		IsDefault:        normalized == defTmpl,
		ApplyImmediately: req.ApplyImmediately,
		ExpectedVersion:  req.ExpectedVersion,
		UpdatedBy:        strings.TrimSpace(actorUserID),
		UpdatedByName:    resolvedActorName,
		SHA256Prefix:     validation.SHA256Prefix,
		Now:              s.now().UTC(),
	})
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			var details map[string]any
			if cur, gErr := s.store.GetAdminSystemPromptConfig(ctx); gErr == nil && cur != nil {
				details = map[string]any{
					"current_version": cur.Version,
				}
			}
			if len(details) > 0 {
				return nil, httpx.NewErrorWithDetails(
					http.StatusConflict,
					protocol.ErrConflict,
					"系统提示词已被其他管理员更新，请刷新后重试",
					details,
				)
			}
			return nil, httpx.NewError(
				http.StatusConflict,
				protocol.ErrConflict,
				"系统提示词已被其他管理员更新，请刷新后重试",
			)
		}
		return nil, err
	}

	s.invalidateLocalSystemPromptCache()
	if pubErr := realtime.PublishAdminSystemPromptUpdated(ctx, s.bus, realtime.AdminSystemPromptUpdatedEvent{
		Version:               saved.Version,
		ForceEffectiveVersion: saved.ForceEffectiveVersion,
		IsDefault:             saved.IsDefault,
		SHA256Prefix:          saved.SHA256Prefix,
		UpdatedAt:             s.now().UTC(),
	}); pubErr != nil {
		slog.Warn("failed to publish admin system prompt update event",
			"channel", realtime.ChannelAdminSystemPromptUpdated,
			"version", saved.Version,
			"sha256_prefix", saved.SHA256Prefix,
			"error", pubErr,
		)
	}

	// PM-083: Zero-plaintext audit log — NEVER log template text.
	slog.Info("admin updated system prompt",
		"actor_user_id", saved.UpdatedBy,
		"version", saved.Version,
		"force_effective_version", saved.ForceEffectiveVersion,
		"is_default", saved.IsDefault,
		"apply_immediately", req.ApplyImmediately,
		"rune_count", validation.RuneCount,
		"sha256_prefix", saved.SHA256Prefix,
		"warning_count", len(validation.Warnings),
	)

	return buildAdminSystemPromptDTO(saved), nil
}

// ResetSystemPrompt resets the global system prompt back to the built-in V2.11 default template,
// atomically bumping Version by +1, broadcasting replica invalidation, and emitting a zero-plaintext audit log.
func (s *Service) ResetSystemPrompt(
	ctx context.Context,
	actorUserID, actorName string,
	req protocol.ResetAdminSystemPromptRequest,
) (*protocol.AdminSystemPromptDTO, error) {
	defTmpl := prompttmpl.NormalizeTemplate(prompttmpl.DefaultSystemPromptTemplate)
	validation := prompttmpl.ValidateTemplate(defTmpl)
	resolvedActorName := s.resolveActorDisplayName(ctx, actorUserID, actorName)

	saved, err := s.store.SaveAdminSystemPromptConfig(ctx, store.AdminSystemPromptUpdate{
		Template:         defTmpl,
		IsDefault:        true,
		ApplyImmediately: req.ApplyImmediately,
		UpdatedBy:        strings.TrimSpace(actorUserID),
		UpdatedByName:    resolvedActorName,
		SHA256Prefix:     validation.SHA256Prefix,
		Now:              s.now().UTC(),
	})
	if err != nil {
		return nil, err
	}

	s.invalidateLocalSystemPromptCache()
	if pubErr := realtime.PublishAdminSystemPromptUpdated(ctx, s.bus, realtime.AdminSystemPromptUpdatedEvent{
		Version:               saved.Version,
		ForceEffectiveVersion: saved.ForceEffectiveVersion,
		IsDefault:             saved.IsDefault,
		SHA256Prefix:          saved.SHA256Prefix,
		UpdatedAt:             s.now().UTC(),
	}); pubErr != nil {
		slog.Warn("failed to publish admin system prompt reset event",
			"channel", realtime.ChannelAdminSystemPromptUpdated,
			"version", saved.Version,
			"sha256_prefix", saved.SHA256Prefix,
			"error", pubErr,
		)
	}

	// PM-083: Zero-plaintext audit log — NEVER log template text.
	slog.Info("admin reset system prompt",
		"actor_user_id", saved.UpdatedBy,
		"version", saved.Version,
		"force_effective_version", saved.ForceEffectiveVersion,
		"is_default", saved.IsDefault,
		"apply_immediately", req.ApplyImmediately,
		"rune_count", validation.RuneCount,
		"sha256_prefix", saved.SHA256Prefix,
		"warning_count", len(validation.Warnings),
	)

	return buildAdminSystemPromptDTO(saved), nil
}

// PreviewSystemPrompt validates and renders a draft system prompt template against sample variables.
// Soft warnings still render cleanly; blocker syntax errors return Validation.Blockers with an empty
// Rendered preview (never HTTP 500). Zero plaintext is logged.
func (s *Service) PreviewSystemPrompt(
	_ context.Context,
	req protocol.PreviewAdminSystemPromptRequest,
) (*protocol.PreviewAdminSystemPromptResponse, error) {
	normalized := prompttmpl.NormalizeTemplate(req.Template)
	validation := prompttmpl.ValidateTemplate(normalized)
	sampleVars := prompttmpl.DefaultPreviewVars(s.now().UTC(), req.BotName, req.Timezone, req.EmptyProcedural)

	if !validation.Valid {
		return &protocol.PreviewAdminSystemPromptResponse{
			Rendered:   "",
			RuneCount:  0,
			EstTokens:  0,
			SampleVars: sampleVars,
			Validation: validation,
		}, nil
	}

	rendered, err := prompttmpl.RenderTemplate(normalized, sampleVars)
	if err != nil {
		rendered = ""
	}
	runeCount := utf8.RuneCountInString(rendered)
	estTokens := prompttmpl.EstimateTokens(rendered)

	return &protocol.PreviewAdminSystemPromptResponse{
		Rendered:   rendered,
		RuneCount:  runeCount,
		EstTokens:  estTokens,
		SampleVars: sampleVars,
		Validation: validation,
	}, nil
}
