package model

import (
	"context"

	"github.com/eloxt/fairy/shared/protocol"
)

// ModelAPIFormatHelperText is the concise Chinese guidance shown beneath the
// api_format selector in the Admin model modal's advanced tuning section.
const ModelAPIFormatHelperText = "默认自动探测，对支持 Responses API 的模型优先使用并可自动回退"

// ModelAPIFormatOptionValues returns the canonical selectable api_format values
// for OpenAI-compatible chat models in deterministic display order.
func ModelAPIFormatOptionValues() []string {
	return []string{
		string(protocol.ModelAPIFormatAuto),
		string(protocol.ModelAPIFormatOpenAIChat),
		string(protocol.ModelAPIFormatOpenAIResponses),
	}
}

// ModelAPIFormatHelperTextLocalized returns the localized guidance beneath the api_format selector.
func ModelAPIFormatHelperTextLocalized() string {
	return T("admin.model.api_format_helper")
}

// ModelAPIFormatOptionLabel maps a protocol.ModelAPIFormat value to its admin UI label.
func ModelAPIFormatOptionLabel(raw string) string {
	switch protocol.NormalizeModelAPIFormat(raw) {
	case protocol.ModelAPIFormatOpenAIChat:
		return "Chat Completions"
	case protocol.ModelAPIFormatOpenAIResponses:
		return "Responses API"
	default:
		return T("admin.model.api_format_auto")
	}
}

// ResolveModelAPIFormat normalizes raw api_format for the given provider.
// Non-openai_compat providers (Anthropic, Gemini, etc.) always resolve to "auto".
// Empty or unrecognized values also normalize to "auto".
func ResolveModelAPIFormat(provider protocol.ModelProvider, raw string) protocol.ModelAPIFormat {
	if provider != protocol.ProviderOpenAICompat {
		return protocol.ModelAPIFormatAuto
	}
	norm := protocol.NormalizeModelAPIFormat(raw)
	if !norm.IsValid() {
		return protocol.ModelAPIFormatAuto
	}
	return norm
}

// ResolveCreateSupportsCaching produces the optional *bool payload for
// CreateModelRequest.SupportsCaching:
//   - If the value came from a catalog lookup match or an explicit user toggle,
//     it returns a non-nil pointer so the server preserves it verbatim without
//     overwriting it with model-family defaults.
//   - Otherwise it returns nil so the server applies InferDefaultSupportsCaching
//     (matching the UI switch's inferred default).
func ResolveCreateSupportsCaching(switchVal, userTouched, catalogMatched bool) *bool {
	if userTouched || catalogMatched {
		return protocol.BoolPtr(switchVal)
	}
	return nil
}

// CreateAdminModel creates a chat model under the current auth session context
// and normalizes api_format according to provider before sending the request.
func (s *AppState) CreateAdminModel(ctx context.Context, req protocol.CreateModelRequest) (protocol.AdminModelDTO, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.AdminModelDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	req.APIFormat = string(ResolveModelAPIFormat(req.Provider, req.APIFormat))
	return s.Client.AdminCreateModel(reqCtx, req)
}

// UpdateAdminModel updates a chat model under the current auth session context
// and normalizes api_format (when present) according to the model's provider.
func (s *AppState) UpdateAdminModel(ctx context.Context, modelID string, provider protocol.ModelProvider, req protocol.UpdateModelRequest) (protocol.AdminModelDTO, error) {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return protocol.AdminModelDTO{}, context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	if req.APIFormat != nil {
		resolved := string(ResolveModelAPIFormat(provider, *req.APIFormat))
		req.APIFormat = &resolved
	}
	return s.Client.AdminUpdateModel(reqCtx, modelID, req)
}

// DeleteAdminModel deletes a chat model under the current auth session context.
func (s *AppState) DeleteAdminModel(ctx context.Context, modelID string) error {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	return s.Client.AdminDeleteModel(reqCtx, modelID)
}

// RefreshAdminAndUserModels reloads admin state and enabled user chat models under
// the current auth session context, guarding UI signal writes against authGen races.
func (s *AppState) RefreshAdminAndUserModels(ctx context.Context) error {
	authGen := s.currentAuthGen()
	reqCtx, cancelReq, ok := s.deriveSessionRequestContext(ctx, authGen)
	if !ok {
		return context.Canceled
	}
	if cancelReq != nil {
		defer cancelReq()
	}
	_ = s.LoadAdminAll(reqCtx)
	userModels, err := s.Client.ListModels(reqCtx)
	if !s.isCurrentAuthGen(authGen) {
		return nil
	}
	s.dispatch(func() {
		if !s.isCurrentAuthGen(authGen) {
			return
		}
		var enabledFromAdmin []protocol.ModelDTO
		for _, m := range s.AdminModels.Peek() {
			if m.IsEnabled && m.Provider != protocol.ProviderEmbedding {
				enabledFromAdmin = append(enabledFromAdmin, m.ModelDTO)
			}
		}
		nextModels := enabledFromAdmin
		if err == nil && (len(userModels) > 0 || len(enabledFromAdmin) == 0) {
			nextModels = userModels
		}
		s.Models.Set(nextModels)
		s.SyncActiveModelVisionOnUI(nextModels)
	})
	return err
}
