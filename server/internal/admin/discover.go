package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	defaultDiscoverTimeout      = 15 * time.Second
	maxDiscoverResponseBytes    = 8 << 20 // 8 MiB
	defaultOpenAIDiscoverBase   = "https://api.openai.com/v1"
	defaultAnthropicDiscoverBase = "https://api.anthropic.com"
	defaultGeminiDiscoverBase   = "https://generativelanguage.googleapis.com"
)

var reVersionPathSuffix = regexp.MustCompile(`/v\d+(?:beta|alpha)?$`)

// DiscoverModels proxies the configured provider's model-list endpoint from the server,
// optionally reusing an existing saved model's decrypted API key during edit flows.
func (s *Service) DiscoverModels(ctx context.Context, req protocol.DiscoverModelsRequest) (protocol.DiscoverModelsResponse, error) {
	provider := normalizeChatProvider(req.Provider)
	if !provider.IsChatProvider() {
		return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "invalid chat model provider")
	}

	var existingModel *store.Model
	if existingID := strings.TrimSpace(req.ExistingModelID); existingID != "" {
		m, err := s.store.GetModelByID(ctx, existingID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusNotFound, protocol.ErrNotFound, "existing_model_id not found")
			}
			return protocol.DiscoverModelsResponse{}, err
		}
		existingModel = &m
	}

	baseURL := strings.TrimSpace(req.BaseURL)
	if baseURL == "" && existingModel != nil && existingModel.BaseURL != nil {
		baseURL = strings.TrimSpace(*existingModel.BaseURL)
	}
	if baseURL == "" {
		baseURL = defaultDiscoverBaseURL(provider)
	}
	baseURL = strings.TrimRight(baseURL, "/")

	parsedURL, err := url.Parse(baseURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
		return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "Base URL 格式无效，请填写以 http:// 或 https:// 开头的完整地址")
	}

	apiKey := ""
	if rawKey := strings.TrimSpace(req.APIKey); rawKey != "" {
		// Interactive request keys are always used literally; never resolve host env vars.
		apiKey = rawKey
	} else if existingModel != nil && strings.TrimSpace(existingModel.APIKeyRef) != "" {
		// Enforce same-origin BaseURL check before reusing a saved model's API key.
		savedBaseURL := ""
		if existingModel.BaseURL != nil {
			savedBaseURL = strings.TrimSpace(*existingModel.BaseURL)
		}
		if savedBaseURL == "" {
			savedBaseURL = defaultDiscoverBaseURL(normalizeChatProvider(existingModel.Provider))
		}
		savedParsedURL, parseErr := url.Parse(strings.TrimRight(savedBaseURL, "/"))
		if parseErr != nil || (savedParsedURL.Scheme != "http" && savedParsedURL.Scheme != "https") || savedParsedURL.Host == "" ||
			normalizeURLOrigin(parsedURL) != normalizeURLOrigin(savedParsedURL) {
			return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "修改接口地址后需重新填写 API Key")
		}

		storedRef := strings.TrimSpace(existingModel.APIKeyRef)
		if strings.HasPrefix(storedRef, "ENV:") {
			apiKey = strings.TrimSpace(os.Getenv(strings.TrimPrefix(storedRef, "ENV:")))
		} else {
			plain, decErr := config.DecryptSecret(s.secretKey, storedRef)
			if decErr != nil {
				return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusInternalServerError, protocol.ErrInternal, "无法解密已保存模型的 API Key")
			}
			apiKey = strings.TrimSpace(plain)
		}
	}

	if apiKey == "" && isOfficialProviderHost(parsedURL.Host) {
		return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请先填写 API Key 后再拉取可用模型")
	}

	endpoint := buildDiscoverEndpoint(provider, baseURL)

	reqCtx, cancel := context.WithTimeout(ctx, defaultDiscoverTimeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "无法构建供应商模型列表请求，请检查 Base URL")
	}
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("User-Agent", "Fairy-Server/1.7")

	switch provider {
	case protocol.ProviderOpenAICompat:
		if apiKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+apiKey)
		}
	case protocol.ProviderAnthropic:
		httpReq.Header.Set("anthropic-version", "2023-06-01")
		if apiKey != "" {
			httpReq.Header.Set("x-api-key", apiKey)
		}
	case protocol.ProviderGemini:
		if apiKey != "" {
			// Pass Gemini API key exclusively via header (never in URL query parameters).
			httpReq.Header.Set("x-goog-api-key", apiKey)
		}
	}

	var client http.Client
	if s.discoveryHTTPClient != nil {
		client = *s.discoveryHTTPClient
	} else {
		client = http.Client{Timeout: defaultDiscoverTimeout}
	}
	// Never follow 3xx redirects automatically so API keys are never forwarded to another host.
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		if isTimeoutErr(err) {
			return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusGatewayTimeout, protocol.ErrInternal, "拉取模型列表超时，请检查网络连接、Base URL 或手动输入模型 ID")
		}
		return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, sanitizeDiscoveryError("无法连接供应商接口，请检查 Base URL 或手动输入模型 ID", apiKey))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscoverResponseBytes+1))
	if err != nil {
		if isTimeoutErr(err) {
			return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusGatewayTimeout, protocol.ErrInternal, "读取供应商模型列表超时，请重试或手动输入模型 ID")
		}
		return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, "读取供应商响应失败，请重试或手动输入模型 ID")
	}
	if int64(len(body)) > maxDiscoverResponseBytes {
		return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, "供应商返回的模型列表体积过大，请手动输入模型 ID")
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusBadRequest, protocol.ErrBadRequest, fmt.Sprintf("API Key 鉴权失败（上游返回 HTTP %d），请检查 API Key 或权限配置", resp.StatusCode))
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, fmt.Sprintf("供应商接口返回重定向（HTTP %d），为保护 API Key 安全已拒绝自动跳转，请填写最终 Base URL 或手动输入模型 ID", resp.StatusCode))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, fmt.Sprintf("供应商接口返回错误（HTTP %d），请检查 Base URL 或手动输入模型 ID", resp.StatusCode))
	}

	models, parseErr := parseDiscoveredModels(provider, body)
	if parseErr != nil {
		return protocol.DiscoverModelsResponse{}, httpx.NewError(http.StatusBadGateway, protocol.ErrInternal, "供应商返回的模型列表格式无法解析，请检查 Base URL 或手动输入模型 ID")
	}

	// Enrich with cached models.dev metadata when available (non-blocking, no extra network call).
	if s.catalogSvc != nil {
		for i := range models {
			models[i].CatalogMetadata = s.catalogSvc.LookupCachedOnly(provider, models[i].ID)
		}
	}

	return protocol.DiscoverModelsResponse{
		Provider: provider,
		BaseURL:  baseURL,
		Models:   models,
	}, nil
}

func defaultDiscoverBaseURL(provider protocol.ModelProvider) string {
	switch provider {
	case protocol.ProviderAnthropic:
		return defaultAnthropicDiscoverBase
	case protocol.ProviderGemini:
		return defaultGeminiDiscoverBase
	default:
		return defaultOpenAIDiscoverBase
	}
}

func isOfficialProviderHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "api.openai.com" || h == "api.anthropic.com" || h == "generativelanguage.googleapis.com"
}

func normalizeURLOrigin(u *url.URL) string {
	if u == nil {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	port := strings.TrimSpace(u.Port())
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		return scheme + "://" + net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return scheme + "://[" + host + "]"
	}
	return scheme + "://" + host
}

func buildDiscoverEndpoint(provider protocol.ModelProvider, baseURL string) string {
	lower := strings.ToLower(baseURL)
	switch provider {
	case protocol.ProviderAnthropic:
		if strings.HasSuffix(lower, "/v1") {
			return baseURL + "/models"
		}
		return baseURL + "/v1/models"
	case protocol.ProviderGemini:
		if strings.HasSuffix(lower, "/v1beta") || strings.HasSuffix(lower, "/v1") {
			return baseURL + "/models"
		}
		return baseURL + "/v1beta/models"
	default:
		if strings.HasSuffix(lower, "/v1") || reVersionPathSuffix.MatchString(lower) {
			return baseURL + "/models"
		}
		return baseURL + "/v1/models"
	}
}

func parseDiscoveredModels(provider protocol.ModelProvider, body []byte) ([]protocol.DiscoveredModelDTO, error) {
	seen := make(map[string]protocol.DiscoveredModelDTO)
	add := func(id, displayName string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		displayName = strings.TrimSpace(displayName)
		if existing, ok := seen[id]; ok {
			if existing.DisplayName == "" && displayName != "" {
				existing.DisplayName = displayName
				seen[id] = existing
			}
			return
		}
		seen[id] = protocol.DiscoveredModelDTO{
			ID:          id,
			DisplayName: displayName,
		}
	}

	switch provider {
	case protocol.ProviderAnthropic:
		var payload struct {
			Data []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, err
		}
		for _, item := range payload.Data {
			add(item.ID, item.DisplayName)
		}
	case protocol.ProviderGemini:
		var payload struct {
			Models []struct {
				Name                       string   `json:"name"`
				DisplayName                string   `json:"displayName"`
				SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, err
		}
		for _, item := range payload.Models {
			if len(item.SupportedGenerationMethods) > 0 && !geminiSupportsGenerate(item.SupportedGenerationMethods) {
				continue
			}
			id := strings.TrimPrefix(strings.TrimSpace(item.Name), "models/")
			add(id, item.DisplayName)
		}
	default:
		var payload struct {
			Data []struct {
				ID          string `json:"id"`
				Name        string `json:"name"`
				DisplayName string `json:"display_name"`
			} `json:"data"`
			Models []struct {
				ID          string `json:"id"`
				Name        string `json:"name"`
				DisplayName string `json:"display_name"`
			} `json:"models"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, err
		}
		for _, item := range payload.Data {
			name := item.DisplayName
			if name == "" {
				name = item.Name
			}
			add(item.ID, name)
		}
		if len(payload.Data) == 0 {
			for _, item := range payload.Models {
				name := item.DisplayName
				if name == "" {
					name = item.Name
				}
				id := strings.TrimPrefix(strings.TrimSpace(item.ID), "models/")
				add(id, name)
			}
		}
	}

	out := make([]protocol.DiscoveredModelDTO, 0, len(seen))
	for _, m := range seen {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func geminiSupportsGenerate(methods []string) bool {
	hasEmbed := false
	for _, m := range methods {
		if m == "generateContent" || m == "streamGenerateContent" {
			return true
		}
		if m == "embedContent" || m == "batchEmbedContents" {
			hasEmbed = true
		}
	}
	return !hasEmbed
}

func isTimeoutErr(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func sanitizeDiscoveryError(msg, apiKey string) string {
	if apiKey == "" {
		return msg
	}
	return strings.ReplaceAll(msg, apiKey, "[REDACTED]")
}
