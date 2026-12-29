package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/shared/protocol"
)

func (s *Service) effectiveDecisionClient() llm.DecisionClient {
	if s.decisionClient != nil {
		return s.decisionClient
	}
	return llm.NewHTTPDecisionClient()
}

func (s *Service) clearDecisionConfigCircuits(ctx context.Context, modelKeys ...string) {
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
	}
}

// sameSavedDecisionTarget enforces the strict same-origin + path target guard:
// protocol, allow_private_ip, AND normalized base URL (scheme + normalized host/default-port + path)
// must all match exactly before an empty api_key is allowed to reuse the stored ciphertext.
func sameSavedDecisionTarget(saved config.StoredDecisionConfig, draftProto protocol.DecisionProtocol, draftBaseURL string, draftAllowPrivate bool) bool {
	savedProto := protocol.DecisionProtocol(strings.TrimSpace(saved.Protocol))
	if savedProto == "" {
		savedProto = protocol.DecisionProtocolOpenAI
	}
	if savedProto != draftProto || saved.AllowPrivateIP != draftAllowPrivate {
		return false
	}
	_, savedNormBase, err1 := llm.NormalizeDecisionEndpoint(savedProto, saved.BaseURL)
	_, draftNormBase, err2 := llm.NormalizeDecisionEndpoint(draftProto, draftBaseURL)
	if err1 != nil || err2 != nil {
		return false
	}
	return savedNormBase == draftNormBase
}

func (s *Service) loadStoredDecisionConfig(ctx context.Context) (config.StoredDecisionConfig, *time.Time, bool, error) {
	rec, ok, err := s.store.GetSetting(ctx, config.SettingKeyDecisionConfig)
	if err != nil {
		return config.StoredDecisionConfig{}, nil, false, err
	}
	if !ok {
		return config.StoredDecisionConfig{}, nil, false, nil
	}
	var stored config.StoredDecisionConfig
	if err := json.Unmarshal(rec.ValueJSON, &stored); err != nil {
		return config.StoredDecisionConfig{}, nil, false, nil
	}
	var updatedAt *time.Time
	if !rec.UpdatedAt.IsZero() {
		cp := rec.UpdatedAt
		updatedAt = &cp
	}
	return stored, updatedAt, true, nil
}

func (s *Service) GetDecisionConfig(ctx context.Context) (protocol.DecisionConfigDTO, error) {
	dto := protocol.DecisionConfigDTO{
		Enabled:          false,
		Protocol:         protocol.DecisionProtocolOpenAI,
		BaseURL:          "",
		PriceInputMicros: config.DefaultDecisionPriceInputMicros,
		AllowPrivateIP:   false,
	}
	stored, updatedAt, ok, err := s.loadStoredDecisionConfig(ctx)
	if err != nil {
		return protocol.DecisionConfigDTO{}, err
	}
	if !ok {
		return dto, nil
	}
	proto := protocol.DecisionProtocol(strings.TrimSpace(stored.Protocol))
	if proto.IsValid() {
		dto.Protocol = proto
	}
	dto.Enabled = stored.Enabled
	dto.BaseURL = strings.TrimSpace(stored.BaseURL)
	dto.ModelID = strings.TrimSpace(stored.ModelID)
	dto.DisplayName = strings.TrimSpace(stored.DisplayName)
	if dto.DisplayName == "" && dto.ModelID != "" {
		dto.DisplayName = dto.ModelID
	}
	dto.PriceInputMicros = stored.PriceInputMicros
	if dto.PriceInputMicros < 0 {
		dto.PriceInputMicros = 0
	}
	dto.AllowPrivateIP = stored.AllowPrivateIP
	dto.UpdatedAt = updatedAt
	if strings.TrimSpace(stored.APIKeyCiphertext) != "" {
		plain, decErr := config.DecryptSecret(s.secretKey, stored.APIKeyCiphertext)
		if decErr == nil && strings.TrimSpace(plain) != "" {
			dto.HasAPIKey = true
			dto.APIKeyMasked = config.MaskAPIKey(plain)
		} else {
			dto.HasAPIKey = true
			dto.APIKeyMasked = "****"
		}
	}
	return dto, nil
}

func (s *Service) UpdateDecisionConfig(ctx context.Context, req protocol.UpdateDecisionConfigRequest) (protocol.DecisionConfigDTO, error) {
	proto := protocol.DecisionProtocol(strings.TrimSpace(string(req.Protocol)))
	if !proto.IsValid() {
		return protocol.DecisionConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "不支持的决策协议格式，仅支持 openai_decisions、systemone 或 gemini_decisions")
	}

	prevStored, _, hasPrev, err := s.loadStoredDecisionConfig(ctx)
	if err != nil {
		return protocol.DecisionConfigDTO{}, err
	}

	priceMicros := config.DefaultDecisionPriceInputMicros
	if hasPrev {
		priceMicros = prevStored.PriceInputMicros
		if priceMicros < 0 {
			priceMicros = 0
		}
	}
	if req.PriceInputMicros != nil {
		if *req.PriceInputMicros < 0 {
			return protocol.DecisionConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "输入单价不能为负数")
		}
		priceMicros = *req.PriceInputMicros
	}

	modelID := strings.TrimSpace(req.ModelID)
	if req.Enabled && modelID == "" {
		return protocol.DecisionConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "启用独立决策模型时必须填写模型 ID")
	}
	baseURL := strings.TrimSpace(req.BaseURL)

	var endpointHost string
	if req.Enabled || baseURL != "" {
		endpoint, _, normErr := llm.NormalizeDecisionEndpoint(proto, baseURL)
		if normErr != nil {
			msg := ssrfguard.MsgInvalidURL
			var decErr *llm.DecisionError
			if errors.As(normErr, &decErr) && decErr.AdminMsg != "" {
				msg = decErr.AdminMsg
			}
			return protocol.DecisionConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, msg)
		}
		ssrfOpts := llm.BuildDecisionSSRFOptions(req.AllowPrivateIP, 5*time.Second)
		if _, err := ssrfguard.ValidateURL(endpoint, ssrfOpts); err != nil {
			return protocol.DecisionConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, ssrfguard.AdminMessage(err))
		}
		if u, uErr := url.Parse(endpoint); uErr == nil && u != nil {
			endpointHost = u.Host
		}
	}

	// Strict same-origin + path key reuse guard (also prevents two-step disabled-draft exfiltration).
	var cipherText string
	if plainKey := strings.TrimSpace(req.APIKey); plainKey != "" {
		enc, encErr := config.EncryptSecret(s.secretKey, plainKey)
		if encErr != nil {
			return protocol.DecisionConfigDTO{}, encErr
		}
		cipherText = enc
	} else if hasPrev && strings.TrimSpace(prevStored.APIKeyCiphertext) != "" {
		if !sameSavedDecisionTarget(prevStored, proto, baseURL, req.AllowPrivateIP) {
			return protocol.DecisionConfigDTO{}, httpx.NewError(
				http.StatusBadRequest,
				protocol.ErrValidation,
				"修改协议、接口地址或内网访问开关后，出于安全原因请重新填写 API Key",
			)
		}
		cipherText = prevStored.APIKeyCiphertext
	}

	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = modelID
	}

	stored := config.StoredDecisionConfig{
		Enabled:          req.Enabled,
		Protocol:         string(proto),
		BaseURL:          baseURL,
		APIKeyCiphertext: cipherText,
		ModelID:          modelID,
		DisplayName:      displayName,
		PriceInputMicros: priceMicros,
		AllowPrivateIP:   req.AllowPrivateIP,
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		return protocol.DecisionConfigDTO{}, err
	}
	if _, err := s.store.SetSetting(ctx, config.SettingKeyDecisionConfig, raw); err != nil {
		return protocol.DecisionConfigDTO{}, err
	}

	var keysToClear []string
	if hasPrev && strings.TrimSpace(prevStored.ModelID) != "" {
		prevProto := protocol.DecisionProtocol(strings.TrimSpace(prevStored.Protocol))
		if prevProto.IsValid() {
			keysToClear = append(keysToClear, llm.DecisionCircuitModelKey(prevProto, prevStored.BaseURL, prevStored.ModelID))
		}
	}
	if modelID != "" {
		keysToClear = append(keysToClear, llm.DecisionCircuitModelKey(proto, baseURL, modelID))
	}
	s.clearDecisionConfigCircuits(ctx, keysToClear...)

	actorID := ""
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		actorID = p.UserID
	}
	slog.Info("admin updated decision_config",
		"actor_user_id", actorID,
		"enabled", stored.Enabled,
		"protocol", stored.Protocol,
		"endpoint_host", endpointHost,
		"model_id", stored.ModelID,
		"allow_private_ip", stored.AllowPrivateIP,
		"has_api_key", stored.APIKeyCiphertext != "",
	)

	return s.GetDecisionConfig(ctx)
}

func (s *Service) TestDecisionConfig(ctx context.Context, req protocol.TestDecisionConfigRequest) (protocol.TestDecisionConfigResponse, error) {
	prevStored, _, hasPrev, err := s.loadStoredDecisionConfig(ctx)
	if err != nil {
		return protocol.TestDecisionConfigResponse{}, err
	}

	isEmptyReq := strings.TrimSpace(string(req.Protocol)) == "" &&
		strings.TrimSpace(req.BaseURL) == "" &&
		strings.TrimSpace(req.APIKey) == "" &&
		strings.TrimSpace(req.ModelID) == "" &&
		req.AllowPrivateIP == nil

	var (
		proto        protocol.DecisionProtocol
		baseURL      string
		modelID      string
		allowPrivate bool
		plainAPIKey  string
	)

	if isEmptyReq {
		if !hasPrev || strings.TrimSpace(prevStored.ModelID) == "" {
			return protocol.TestDecisionConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "尚未配置决策模型，请先填写配置后再测试连接")
		}
		proto = protocol.DecisionProtocol(strings.TrimSpace(prevStored.Protocol))
		baseURL = strings.TrimSpace(prevStored.BaseURL)
		modelID = strings.TrimSpace(prevStored.ModelID)
		allowPrivate = prevStored.AllowPrivateIP
		if strings.TrimSpace(prevStored.APIKeyCiphertext) != "" {
			dec, decErr := config.DecryptSecret(s.secretKey, prevStored.APIKeyCiphertext)
			if decErr != nil {
				return protocol.TestDecisionConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "已保存的 API Key 无法解密，请重新填写 API Key")
			}
			plainAPIKey = dec
		}
	} else {
		proto = protocol.DecisionProtocol(strings.TrimSpace(string(req.Protocol)))
		if proto == "" && hasPrev {
			proto = protocol.DecisionProtocol(strings.TrimSpace(prevStored.Protocol))
		}
		if proto == "" {
			proto = protocol.DecisionProtocolOpenAI
		}
		baseURL = strings.TrimSpace(req.BaseURL)
		modelID = strings.TrimSpace(req.ModelID)
		if modelID == "" && hasPrev {
			modelID = strings.TrimSpace(prevStored.ModelID)
		}
		if req.AllowPrivateIP != nil {
			allowPrivate = *req.AllowPrivateIP
		} else if hasPrev {
			allowPrivate = prevStored.AllowPrivateIP
		}

		if !proto.IsValid() {
			return protocol.TestDecisionConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "不支持的决策协议格式")
		}
		if modelID == "" {
			return protocol.TestDecisionConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请填写模型 ID")
		}

		if k := strings.TrimSpace(req.APIKey); k != "" {
			plainAPIKey = k
		} else if hasPrev && strings.TrimSpace(prevStored.APIKeyCiphertext) != "" {
			if !sameSavedDecisionTarget(prevStored, proto, baseURL, allowPrivate) {
				return protocol.TestDecisionConfigResponse{}, httpx.NewError(
					http.StatusBadRequest,
					protocol.ErrValidation,
					"修改协议、接口地址或内网访问开关后，出于安全原因请重新填写 API Key",
				)
			}
			dec, decErr := config.DecryptSecret(s.secretKey, prevStored.APIKeyCiphertext)
			if decErr != nil {
				return protocol.TestDecisionConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "已保存的 API Key 无法解密，请重新填写 API Key")
			}
			plainAPIKey = dec
		}
	}

	if !proto.IsValid() {
		return protocol.TestDecisionConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "不支持的决策协议格式")
	}
	if modelID == "" {
		return protocol.TestDecisionConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请填写模型 ID")
	}

	endpoint, _, normErr := llm.NormalizeDecisionEndpoint(proto, baseURL)
	if normErr != nil {
		msg := ssrfguard.MsgInvalidURL
		var decErr *llm.DecisionError
		if errors.As(normErr, &decErr) && decErr.AdminMsg != "" {
			msg = decErr.AdminMsg
		}
		return protocol.TestDecisionConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, msg)
	}
	ssrfOpts := llm.BuildDecisionSSRFOptions(allowPrivate, llm.DefaultDecisionTestTimeout)
	if _, err := ssrfguard.ValidateURL(endpoint, ssrfOpts); err != nil {
		return protocol.TestDecisionConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, ssrfguard.AdminMessage(err))
	}

	probeCtx, cancel := context.WithTimeout(ctx, llm.DefaultDecisionTestTimeout)
	defer cancel()

	probeReq := llm.DecisionRequest{
		Config: llm.DecisionRuntimeConfig{
			Protocol:       proto,
			BaseURL:        baseURL,
			APIKey:         plainAPIKey,
			ModelID:        modelID,
			AllowPrivateIP: allowPrivate,
			Enabled:        true,
		},
		InputText: "1 + 1 = 2",
		Questions: []llm.DecisionQuestion{
			{
				Name:             "is_true",
				Type:             llm.DecisionQuestionBinary,
				Instructions:     "Determine whether the statement in input is mathematically true.",
				TrueDescription:  "The statement is mathematically true.",
				FalseDescription: "The statement is mathematically false.",
			},
		},
	}

	started := time.Now()
	resp, decideErr := s.effectiveDecisionClient().Decide(probeCtx, probeReq)
	latencyMs := resp.LatencyMs
	if latencyMs <= 0 {
		latencyMs = time.Since(started).Milliseconds()
		if latencyMs < 0 {
			latencyMs = 0
		}
	}

	if decideErr != nil {
		msg := "连接失败：上游决策接口调用失败"
		var decErr *llm.DecisionError
		if errors.As(decideErr, &decErr) && decErr.AdminMsg != "" {
			msg = decErr.AdminMsg
		} else if errors.Is(decideErr, context.DeadlineExceeded) || probeCtx.Err() == context.DeadlineExceeded {
			msg = "连接失败：请求超时（>3s）"
		} else if errors.Is(decideErr, ssrfguard.ErrSSRFBlocked) || errors.Is(decideErr, ssrfguard.ErrRedirectDisallowed) {
			msg = ssrfguard.AdminMessage(decideErr)
		}
		return protocol.TestDecisionConfigResponse{
			OK:        false,
			Protocol:  string(proto),
			ModelID:   modelID,
			LatencyMs: latencyMs,
			Message:   msg,
		}, nil
	}

	ans, ok := resp.Answers["is_true"]
	if !ok {
		return protocol.TestDecisionConfigResponse{
			OK:        false,
			Protocol:  string(proto),
			ModelID:   modelID,
			LatencyMs: latencyMs,
			Message:   "连接失败：上游响应缺少预期的测试问题结果",
		}, nil
	}
	if ans.RefusedOrBlocked {
		return protocol.TestDecisionConfigResponse{
			OK:        false,
			Protocol:  string(proto),
			ModelID:   modelID,
			LatencyMs: latencyMs,
			Message:   "连接失败：上游接口触发安全拦截，请检查模型或网关策略",
		}, nil
	}

	// Probe succeeded: clear any stale circuit breaker for this tuple without mutating DB.
	s.clearDecisionConfigCircuits(ctx, llm.DecisionCircuitModelKey(proto, baseURL, modelID))

	return protocol.TestDecisionConfigResponse{
		OK:          true,
		Protocol:    string(proto),
		ModelID:     modelID,
		LatencyMs:   latencyMs,
		Probability: ans.TrueProbability,
		Message:     fmt.Sprintf("连接正常（%d ms · 返回概率 %.2f）", latencyMs, ans.TrueProbability),
	}, nil
}
