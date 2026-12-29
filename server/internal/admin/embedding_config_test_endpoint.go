package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	defaultEmbeddingOpenAIBaseURL = "https://api.openai.com/v1"
	defaultEmbeddingGeminiBaseURL = "https://generativelanguage.googleapis.com"
	defaultEmbeddingTestTimeout   = 5 * time.Second
)

var embeddingSensitiveQueryRe = regexp.MustCompile(`(?i)([?&](?:key|api_key|apikey|token|access_token|secret)=)[^&\s"'<>]+`)

func effectiveEmbeddingBaseURL(provider protocol.ModelProvider, rawBaseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(rawBaseURL), "/")
	if trimmed != "" {
		return trimmed
	}
	if provider == protocol.ProviderGemini {
		return defaultEmbeddingGeminiBaseURL
	}
	return defaultEmbeddingOpenAIBaseURL
}

func normalizeEmbeddingTarget(provider protocol.ModelProvider, rawBaseURL string) (string, error) {
	eff := effectiveEmbeddingBaseURL(provider, rawBaseURL)
	u, err := url.Parse(eff)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("invalid base_url")
	}
	if u.User != nil {
		return "", errors.New("embedded credentials not allowed")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	port := strings.TrimSpace(u.Port())
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	hostPort := host
	if port != "" {
		hostPort = host + ":" + port
	}
	path := strings.TrimRight(strings.TrimSpace(u.Path), "/")
	return scheme + "://" + hostPort + path, nil
}

func sameSavedEmbeddingTarget(saved config.StoredEmbeddingConfig, draftProvider protocol.ModelProvider, draftBaseURL string) bool {
	savedProv := protocol.ModelProvider(strings.TrimSpace(saved.Provider))
	if savedProv == "" {
		savedProv = protocol.ProviderOpenAICompat
	}
	if savedProv != draftProvider {
		return false
	}
	a, err1 := normalizeEmbeddingTarget(savedProv, saved.BaseURL)
	b, err2 := normalizeEmbeddingTarget(draftProvider, draftBaseURL)
	if err1 != nil || err2 != nil {
		return false
	}
	return a == b
}

func sanitizeEmbeddingTestError(err error, secret string) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.ToLower(err.Error()), "timeout") || strings.Contains(strings.ToLower(err.Error()), "deadline exceeded") {
		return "连接失败：请求超时（>5s）"
	}
	if errors.Is(err, ssrfguard.ErrSSRFBlocked) || errors.Is(err, ssrfguard.ErrRedirectDisallowed) {
		if msg := ssrfguard.AdminMessage(err); msg != "" {
			return msg
		}
		return ssrfguard.MsgBlockedSecurity
	}
	raw := err.Error()
	if strings.TrimSpace(secret) != "" {
		raw = strings.ReplaceAll(raw, strings.TrimSpace(secret), "[REDACTED]")
	}
	raw = embeddingSensitiveQueryRe.ReplaceAllString(raw, "${1}[REDACTED]")
	lower := strings.ToLower(raw)
	switch {
	case strings.Contains(lower, "error 401") || strings.Contains(lower, "status 401") || strings.Contains(lower, " 401:"):
		return "连接失败：API Key 鉴权失败（401）"
	case strings.Contains(lower, "error 403") || strings.Contains(lower, "status 403") || strings.Contains(lower, " 403:"):
		return "连接失败：API Key 无访问权限（403）"
	case strings.Contains(lower, "error 404") || strings.Contains(lower, "status 404") || strings.Contains(lower, " 404:"):
		return "连接失败：模型或接口路径不存在（404）"
	case strings.Contains(lower, "error 429") || strings.Contains(lower, "status 429") || strings.Contains(lower, " 429:"):
		return "连接失败：上游请求过于频繁或额度不足（429）"
	}
	raw = strings.Join(strings.Fields(raw), " ")
	runes := []rune(raw)
	if len(runes) > 160 {
		raw = string(runes[:160]) + "…"
	}
	return "连接失败：" + raw
}

// TestEmbeddingConfig probes the draft (or saved) embedding model with a single lightweight "ping"
// call under a strict 5s timeout, SSRF guard, and same-origin API key reuse guard.
// It NEVER writes to system_settings or usage_ledger.
func (s *Service) TestEmbeddingConfig(ctx context.Context, req protocol.TestEmbeddingConfigRequest) (protocol.TestEmbeddingConfigResponse, error) {
	var prev config.StoredEmbeddingConfig
	var hasPrev bool
	if rec, ok, err := s.store.GetSetting(ctx, "embedding_config"); err != nil {
		return protocol.TestEmbeddingConfigResponse{}, err
	} else if ok {
		if json.Unmarshal(rec.ValueJSON, &prev) == nil {
			hasPrev = true
		}
	}

	isEmptyReq := strings.TrimSpace(string(req.Provider)) == "" &&
		strings.TrimSpace(req.BaseURL) == "" &&
		strings.TrimSpace(req.ProviderModelID) == "" &&
		strings.TrimSpace(req.APIKey) == "" &&
		req.Dimensions == 0

	var (
		provider    protocol.ModelProvider
		baseURL     string
		modelID     string
		dims        int
		plainAPIKey string
	)

	if isEmptyReq {
		if !hasPrev || strings.TrimSpace(prev.ProviderModelID) == "" {
			return protocol.TestEmbeddingConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "尚未配置向量模型，请先填写配置后再测试连接")
		}
		provider = protocol.ModelProvider(strings.TrimSpace(prev.Provider))
		if provider == "" {
			provider = protocol.ProviderOpenAICompat
		}
		baseURL = strings.TrimSpace(prev.BaseURL)
		modelID = strings.TrimSpace(prev.ProviderModelID)
		dims = prev.Dimensions
		if dims <= 0 {
			dims = 1536
		}
		if strings.TrimSpace(prev.APIKeyCiphertext) != "" {
			dec, decErr := config.DecryptSecret(s.secretKey, prev.APIKeyCiphertext)
			if decErr != nil {
				return protocol.TestEmbeddingConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "已保存的 API Key 无法解密，请重新填写 API Key")
			}
			plainAPIKey = strings.TrimSpace(dec)
		}
	} else {
		provider = protocol.ModelProvider(strings.TrimSpace(string(req.Provider)))
		if provider == "" && hasPrev {
			provider = protocol.ModelProvider(strings.TrimSpace(prev.Provider))
		}
		if provider == "" {
			provider = protocol.ProviderOpenAICompat
		}
		if !provider.IsEmbeddingProvider() {
			return protocol.TestEmbeddingConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "向量模型服务商仅支持 openai_compat 或 gemini")
		}

		baseURL = strings.TrimSpace(req.BaseURL)
		modelID = strings.TrimSpace(req.ProviderModelID)
		if modelID == "" {
			return protocol.TestEmbeddingConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请填写向量模型名")
		}
		dims = req.Dimensions
		if dims <= 0 {
			dims = 1536
		}
		if dims > 4096 {
			return protocol.TestEmbeddingConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "向量维度需在 1 到 4096 之间")
		}

		if k := strings.TrimSpace(req.APIKey); k != "" {
			plainAPIKey = k
		} else if hasPrev && strings.TrimSpace(prev.APIKeyCiphertext) != "" {
			if !sameSavedEmbeddingTarget(prev, provider, baseURL) {
				return protocol.TestEmbeddingConfigResponse{}, httpx.NewError(
					http.StatusBadRequest,
					protocol.ErrValidation,
					"修改服务商或 Base URL 后，出于安全原因请重新填写 API Key",
				)
			}
			dec, decErr := config.DecryptSecret(s.secretKey, prev.APIKeyCiphertext)
			if decErr != nil {
				return protocol.TestEmbeddingConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "已保存的 API Key 无法解密，请重新填写 API Key")
			}
			plainAPIKey = strings.TrimSpace(dec)
		}
	}

	if !provider.IsEmbeddingProvider() {
		return protocol.TestEmbeddingConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "向量模型服务商仅支持 openai_compat 或 gemini")
	}
	if modelID == "" {
		return protocol.TestEmbeddingConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请填写向量模型名")
	}
	if plainAPIKey == "" {
		return protocol.TestEmbeddingConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请先填写 API Key")
	}

	effectiveURL := effectiveEmbeddingBaseURL(provider, baseURL)
	ssrfOpts := ssrfguard.Options{
		AllowPrivate:      false,
		AllowInsecureHTTP: false,
		Timeout:           defaultEmbeddingTestTimeout,
	}
	if _, err := ssrfguard.ValidateURL(effectiveURL, ssrfOpts); err != nil {
		msg := ssrfguard.AdminMessage(err)
		if msg == "" {
			msg = ssrfguard.MsgBlockedSecurity
		}
		return protocol.TestEmbeddingConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, msg)
	}

	httpClient := s.embeddingTestClient
	if httpClient == nil {
		httpClient = ssrfguard.NewSafeHTTPClient(ssrfOpts)
	}

	probeCtx, cancel := context.WithTimeout(ctx, defaultEmbeddingTestTimeout)
	defer cancel()

	var embedder llm.Embedder
	if provider == protocol.ProviderGemini {
		embedder = llm.NewGeminiEmbedder(httpClient)
	} else {
		embedder = llm.NewOpenAIEmbedder(httpClient)
	}

	started := time.Now()
	res, embedErr := embedder.Embed(probeCtx, llm.EmbedRequest{
		Texts: []string{"ping"},
		Config: protocol.EmbeddingModelConfig{
			Provider:        provider,
			ProviderModelID: modelID,
			BaseURL:         baseURL,
			APIKeyRef:       plainAPIKey,
			Dimensions:      dims,
		},
	})
	latencyMs := time.Since(started).Milliseconds()
	if latencyMs < 0 {
		latencyMs = 0
	}

	if embedErr != nil {
		if errors.Is(embedErr, ssrfguard.ErrSSRFBlocked) {
			msg := ssrfguard.AdminMessage(embedErr)
			if msg == "" {
				msg = ssrfguard.MsgBlockedSecurity
			}
			return protocol.TestEmbeddingConfigResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, msg)
		}
		return protocol.TestEmbeddingConfigResponse{
			OK:         false,
			Provider:   provider,
			ModelID:    modelID,
			Dimensions: dims,
			LatencyMs:  latencyMs,
			Message:    sanitizeEmbeddingTestError(embedErr, plainAPIKey),
		}, nil
	}

	if len(res.Vectors) == 0 || len(res.Vectors[0]) == 0 {
		return protocol.TestEmbeddingConfigResponse{
			OK:         false,
			Provider:   provider,
			ModelID:    modelID,
			Dimensions: dims,
			LatencyMs:  latencyMs,
			Message:    "连接失败：上游未返回有效向量结果",
		}, nil
	}

	gotDims := len(res.Vectors[0])
	return protocol.TestEmbeddingConfigResponse{
		OK:         true,
		Provider:   provider,
		ModelID:    modelID,
		Dimensions: gotDims,
		LatencyMs:  latencyMs,
		Message:    fmt.Sprintf("连接正常（%d ms · %d 维）", latencyMs, gotDims),
	}, nil
}
