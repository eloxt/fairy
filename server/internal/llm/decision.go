package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	DefaultDecisionTimeout         = 1000 * time.Millisecond
	DefaultDecisionTestTimeout     = 3000 * time.Millisecond
	MaxDecisionResponseBytes int64 = 1 << 20 // 1 MiB

	DefaultOpenAIDecisionsBaseURL = "https://api.openai.com/v1"
	DefaultSystemOneBaseURL       = "https://api.typesafe.ai/v1"
	DefaultGeminiDecisionsBaseURL = "https://generativelanguage.googleapis.com/v1beta"
)

var reDecisionQuestionName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type DecisionQuestionType string

const (
	DecisionQuestionBinary DecisionQuestionType = "binary"
	DecisionQuestionChoice DecisionQuestionType = "choice"
	DecisionQuestionScore  DecisionQuestionType = "score"
)

type DecisionChoiceOption struct {
	Value       string
	Description string
}

type DecisionScoreLevel struct {
	Label       string
	Description string
}

type DecisionQuestion struct {
	Name             string
	Type             DecisionQuestionType
	Instructions     string
	TrueDescription  string
	FalseDescription string
	Choices          []DecisionChoiceOption
	ScoreLevels      []DecisionScoreLevel
}

type DecisionRuntimeConfig struct {
	Protocol         protocol.DecisionProtocol
	BaseURL          string
	APIKey           string
	ModelID          string
	DisplayName      string
	PriceInputMicros int64
	AllowPrivateIP   bool
	Enabled          bool
}

type DecisionRequest struct {
	Config         DecisionRuntimeConfig
	InputText      string
	StructuredData map[string]any
	Questions      []DecisionQuestion
}

type DecisionAnswer struct {
	Name             string
	Type             DecisionQuestionType
	RefusedOrBlocked bool
	RefusalReason    string
	TrueProbability  float64
	Choice           string
	Probabilities    map[string]float64
	Score            float64
	Confidence       float64
}

type DecisionUsage struct {
	InputTokens       int64
	CachedInputTokens int64
}

type DecisionResponse struct {
	Answers   map[string]DecisionAnswer
	Usage     DecisionUsage
	LatencyMs int64
}

type DecisionClient interface {
	Decide(ctx context.Context, req DecisionRequest) (DecisionResponse, error)
}

type DecisionErrorKind string

const (
	DecisionErrValidation DecisionErrorKind = "validation"
	DecisionErrSSRF       DecisionErrorKind = "ssrf"
	DecisionErrTimeout    DecisionErrorKind = "timeout"
	DecisionErrNetwork    DecisionErrorKind = "network"
	DecisionErrAuth       DecisionErrorKind = "auth"
	DecisionErrNotFound   DecisionErrorKind = "not_found"
	DecisionErrUpstream4x DecisionErrorKind = "upstream_4xx"
	DecisionErrUpstream5x DecisionErrorKind = "upstream_5xx"
	DecisionErrParse      DecisionErrorKind = "parse"
)

type DecisionError struct {
	Kind       DecisionErrorKind
	StatusCode int
	SafeDetail string
	AdminMsg   string
	Cause      error
}

func (e *DecisionError) Error() string {
	if e == nil {
		return ""
	}
	if e.SafeDetail != "" {
		return fmt.Sprintf("decision %s: %s", e.Kind, e.SafeDetail)
	}
	return fmt.Sprintf("decision %s", e.Kind)
}

func (e *DecisionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func DefaultDecisionBaseURL(proto protocol.DecisionProtocol) string {
	switch proto {
	case protocol.DecisionProtocolSystemOne:
		return DefaultSystemOneBaseURL
	case protocol.DecisionProtocolGemini:
		return DefaultGeminiDecisionsBaseURL
	default:
		return DefaultOpenAIDecisionsBaseURL
	}
}

// NormalizeDecisionEndpoint validates and normalizes a decision provider base URL and returns:
//   - endpoint: the exact POST URL to dial (including /decisions or /systemone)
//   - normalizedBase: canonical base URL without trailing action suffix (scheme + normalized host/port + path)
//
// URLs containing query parameters, fragments, or userinfo are rejected to prevent API key leakage.
func NormalizeDecisionEndpoint(proto protocol.DecisionProtocol, rawBaseURL string) (endpoint string, normalizedBase string, err error) {
	if !proto.IsValid() {
		return "", "", &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "unsupported decision protocol",
			AdminMsg:   "不支持的决策协议格式",
		}
	}
	raw := strings.TrimSpace(rawBaseURL)
	if raw == "" {
		raw = DefaultDecisionBaseURL(proto)
	}
	u, parseErr := url.Parse(raw)
	if parseErr != nil || u == nil {
		return "", "", &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "invalid base_url syntax",
			AdminMsg:   ssrfguard.MsgInvalidURL,
			Cause:      parseErr,
		}
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return "", "", &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "unsupported scheme",
			AdminMsg:   ssrfguard.MsgInvalidURL,
		}
	}
	hostname := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if hostname == "" {
		return "", "", &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "missing host",
			AdminMsg:   ssrfguard.MsgInvalidURL,
		}
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", "", &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "base_url must not contain query, fragment, or userinfo",
			AdminMsg:   "Base URL 不能包含查询参数、片段或认证信息",
		}
	}

	port := strings.TrimSpace(u.Port())
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	var host string
	if port != "" {
		host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	} else {
		host = hostname
	}

	cleanPath := strings.TrimRight(strings.TrimSpace(u.Path), "/")
	pathLower := strings.ToLower(cleanPath)

	buildURL := func(p string) string {
		return scheme + "://" + host + p
	}

	switch proto {
	case protocol.DecisionProtocolOpenAI:
		if strings.HasSuffix(pathLower, "/decisions") {
			basePath := cleanPath[:len(cleanPath)-len("/decisions")]
			return buildURL(cleanPath), buildURL(basePath), nil
		}
		return buildURL(cleanPath + "/decisions"), buildURL(cleanPath), nil

	case protocol.DecisionProtocolSystemOne:
		if strings.HasSuffix(pathLower, "/systemone") {
			basePath := cleanPath[:len(cleanPath)-len("/systemone")]
			return buildURL(cleanPath), buildURL(basePath), nil
		}
		return buildURL(cleanPath + "/systemone"), buildURL(cleanPath), nil

	case protocol.DecisionProtocolGemini:
		if hostname == "generativelanguage.googleapis.com" {
			switch pathLower {
			case "", "/v1", "/v1/decisions", "/v1beta", "/v1beta/decisions":
				return buildURL("/v1beta/decisions"), buildURL("/v1beta"), nil
			}
		}
		if strings.HasSuffix(pathLower, "/decisions") {
			basePath := cleanPath[:len(cleanPath)-len("/decisions")]
			return buildURL(cleanPath), buildURL(basePath), nil
		}
		return buildURL(cleanPath + "/decisions"), buildURL(cleanPath), nil
	default:
		return "", "", &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "unsupported decision protocol",
			AdminMsg:   "不支持的决策协议格式",
		}
	}
}

// DecisionCircuitModelKey builds the deterministic circuit breaker tuple key
// (protocol + normalized_base_url + model_id) with zero secrets or PII.
func DecisionCircuitModelKey(proto protocol.DecisionProtocol, rawBaseURL, modelID string) string {
	_, normBase, err := NormalizeDecisionEndpoint(proto, rawBaseURL)
	if err != nil {
		normBase = strings.TrimRight(strings.TrimSpace(rawBaseURL), "/")
	}
	return fmt.Sprintf("decision:%s:%s:%s",
		strings.TrimSpace(string(proto)),
		normBase,
		strings.TrimSpace(modelID),
	)
}

func BuildDecisionSSRFOptions(allowPrivateIP bool, timeout time.Duration) ssrfguard.Options {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return ssrfguard.Options{
		AllowPrivate:          allowPrivateIP,
		AllowHTTPForPrivate:   allowPrivateIP,
		AllowInsecureHTTP:     false,
		Timeout:               timeout,
		DialTimeout:           3 * time.Second,
		TLSHandshakeTimeout:   3 * time.Second,
		ResponseHeaderTimeout: timeout,
	}
}

func ValidateDecisionRequest(req DecisionRequest) error {
	if !req.Config.Protocol.IsValid() {
		return &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "invalid protocol",
			AdminMsg:   "不支持的决策协议格式",
		}
	}
	if strings.TrimSpace(req.Config.ModelID) == "" {
		return &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "missing model_id",
			AdminMsg:   "请填写模型 ID",
		}
	}
	if len(req.Questions) == 0 {
		return &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "questions must not be empty",
			AdminMsg:   "决策问题不能为空",
		}
	}
	seen := make(map[string]struct{}, len(req.Questions))
	for _, q := range req.Questions {
		name := strings.TrimSpace(q.Name)
		if !reDecisionQuestionName.MatchString(name) {
			return &DecisionError{
				Kind:       DecisionErrValidation,
				SafeDetail: "invalid question name",
				AdminMsg:   "决策问题名称格式无效",
			}
		}
		if _, dup := seen[name]; dup {
			return &DecisionError{
				Kind:       DecisionErrValidation,
				SafeDetail: "duplicate question name",
				AdminMsg:   "决策问题名称重复",
			}
		}
		seen[name] = struct{}{}
		if strings.TrimSpace(q.Instructions) == "" {
			return &DecisionError{
				Kind:       DecisionErrValidation,
				SafeDetail: "question instructions must not be empty",
				AdminMsg:   "决策问题说明不能为空",
			}
		}
		switch q.Type {
		case DecisionQuestionBinary:
			// valid
		case DecisionQuestionChoice:
			if len(q.Choices) < 2 || len(q.Choices) > 255 {
				return &DecisionError{
					Kind:       DecisionErrValidation,
					SafeDetail: "choice question requires 2..255 choices",
					AdminMsg:   "选择题选项数量必须在 2 到 255 之间",
				}
			}
			choiceSeen := make(map[string]struct{}, len(q.Choices))
			for _, opt := range q.Choices {
				v := strings.TrimSpace(opt.Value)
				if v == "" {
					return &DecisionError{
						Kind:       DecisionErrValidation,
						SafeDetail: "choice value must not be empty",
						AdminMsg:   "选择题选项值不能为空",
					}
				}
				if _, dup := choiceSeen[v]; dup {
					return &DecisionError{
						Kind:       DecisionErrValidation,
						SafeDetail: "duplicate choice value",
						AdminMsg:   "选择题选项值重复",
					}
				}
				choiceSeen[v] = struct{}{}
			}
		case DecisionQuestionScore:
			if len(q.ScoreLevels) < 2 || len(q.ScoreLevels) > 10 {
				return &DecisionError{
					Kind:       DecisionErrValidation,
					SafeDetail: "score question requires 2..10 levels",
					AdminMsg:   "评分题档位数量必须在 2 到 10 之间",
				}
			}
			for _, lvl := range q.ScoreLevels {
				if strings.TrimSpace(lvl.Label) == "" && strings.TrimSpace(lvl.Description) == "" {
					return &DecisionError{
						Kind:       DecisionErrValidation,
						SafeDetail: "score level requires label or description",
						AdminMsg:   "评分档位描述不能为空",
					}
				}
			}
		default:
			return &DecisionError{
				Kind:       DecisionErrValidation,
				SafeDetail: "unsupported question type",
				AdminMsg:   "不支持的决策问题类型",
			}
		}
	}
	return nil
}

type DecisionClientOption func(*HTTPDecisionClient)

// WithDecisionHTTPClient injects a custom *http.Client (primarily for unit tests).
// The client is shallow-copied and CheckRedirect is always enforced to disallow 3xx redirects.
func WithDecisionHTTPClient(c *http.Client) DecisionClientOption {
	return func(dc *HTTPDecisionClient) {
		if c == nil {
			return
		}
		cp := *c
		cp.CheckRedirect = func(*http.Request, []*http.Request) error {
			return ssrfguard.ErrRedirectDisallowed
		}
		dc.customClient = &cp
	}
}

// WithDecisionSSRFPolicy overrides the process-wide SSRF policy (for isolated tests).
func WithDecisionSSRFPolicy(p *ssrfguard.OutboundPolicy) DecisionClientOption {
	return func(dc *HTTPDecisionClient) {
		dc.ssrfPolicy = p
	}
}

// HTTPDecisionClient implements DecisionClient across OpenAI Decisions, System One, and Gemini Decisions.
type HTTPDecisionClient struct {
	mu                sync.Mutex
	safeClientPublic  *http.Client
	safeClientPrivate *http.Client
	customClient      *http.Client
	ssrfPolicy        *ssrfguard.OutboundPolicy
}

func NewHTTPDecisionClient(opts ...DecisionClientOption) *HTTPDecisionClient {
	dc := &HTTPDecisionClient{}
	for _, opt := range opts {
		if opt != nil {
			opt(dc)
		}
	}
	return dc
}

func (c *HTTPDecisionClient) clientFor(allowPrivateIP bool) *http.Client {
	if c.customClient != nil {
		return c.customClient
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if allowPrivateIP {
		if c.safeClientPrivate == nil {
			opts := BuildDecisionSSRFOptions(true, 10*time.Second)
			opts.Policy = c.ssrfPolicy
			hc := ssrfguard.NewSafeHTTPClient(opts)
			hc.CheckRedirect = func(*http.Request, []*http.Request) error {
				return ssrfguard.ErrRedirectDisallowed
			}
			c.safeClientPrivate = hc
		}
		return c.safeClientPrivate
	}
	if c.safeClientPublic == nil {
		opts := BuildDecisionSSRFOptions(false, 10*time.Second)
		opts.Policy = c.ssrfPolicy
		hc := ssrfguard.NewSafeHTTPClient(opts)
		hc.CheckRedirect = func(*http.Request, []*http.Request) error {
			return ssrfguard.ErrRedirectDisallowed
		}
		c.safeClientPublic = hc
	}
	return c.safeClientPublic
}

func (c *HTTPDecisionClient) Decide(ctx context.Context, req DecisionRequest) (DecisionResponse, error) {
	if err := ValidateDecisionRequest(req); err != nil {
		return DecisionResponse{}, err
	}
	endpoint, _, err := NormalizeDecisionEndpoint(req.Config.Protocol, req.Config.BaseURL)
	if err != nil {
		return DecisionResponse{}, err
	}
	if c.customClient == nil {
		ssrfOpts := BuildDecisionSSRFOptions(req.Config.AllowPrivateIP, 10*time.Second)
		ssrfOpts.Policy = c.ssrfPolicy
		if _, err := ssrfguard.ValidateURL(endpoint, ssrfOpts); err != nil {
			return DecisionResponse{}, &DecisionError{
				Kind:       DecisionErrSSRF,
				SafeDetail: "endpoint blocked by ssrfguard",
				AdminMsg:   ssrfguard.AdminMessage(err),
				Cause:      err,
			}
		}
	}

	var (
		payload []byte
		headers map[string]string
	)
	switch req.Config.Protocol {
	case protocol.DecisionProtocolOpenAI:
		payload, headers, err = encodeOpenAIDecisionRequest(req)
	case protocol.DecisionProtocolSystemOne:
		payload, headers, err = encodeSystemOneDecisionRequest(req)
	case protocol.DecisionProtocolGemini:
		payload, headers, err = encodeGeminiDecisionRequest(req)
	default:
		return DecisionResponse{}, &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "unsupported protocol",
			AdminMsg:   "不支持的决策协议格式",
		}
	}
	if err != nil {
		return DecisionResponse{}, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return DecisionResponse{}, &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "failed to construct http request",
			AdminMsg:   ssrfguard.MsgInvalidURL,
			Cause:      err,
		}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	for k, v := range headers {
		if v != "" {
			httpReq.Header.Set(k, v)
		}
	}

	started := time.Now()
	resp, doErr := c.clientFor(req.Config.AllowPrivateIP).Do(httpReq)
	latencyMs := time.Since(started).Milliseconds()
	if latencyMs < 0 {
		latencyMs = 0
	}
	if doErr != nil {
		return DecisionResponse{LatencyMs: latencyMs}, classifyDecisionTransportError(ctx, doErr)
	}
	defer resp.Body.Close()

	body, readErr := ssrfguard.ReadLimitedBody(resp.Body, MaxDecisionResponseBytes)
	if readErr != nil {
		if errors.Is(readErr, ssrfguard.ErrResponseTooLarge) {
			return DecisionResponse{LatencyMs: latencyMs}, &DecisionError{
				Kind:       DecisionErrParse,
				StatusCode: resp.StatusCode,
				SafeDetail: "response body exceeded 1 MiB limit",
				AdminMsg:   "连接失败：上游响应体过大，不符合决策接口规范",
				Cause:      readErr,
			}
		}
		return DecisionResponse{LatencyMs: latencyMs}, classifyDecisionTransportError(ctx, readErr)
	}

	// Gemini HTTP 400 dual-mode safety block check BEFORE generic 4xx classification.
	if req.Config.Protocol == protocol.DecisionProtocolGemini && resp.StatusCode == http.StatusBadRequest {
		if blockedResp, ok := tryDecodeGemini400SafetyBlock(req, body, latencyMs); ok {
			return blockedResp, nil
		}
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return DecisionResponse{LatencyMs: latencyMs}, classifyDecisionHTTPStatusError(resp.StatusCode)
	}

	var parsed DecisionResponse
	switch req.Config.Protocol {
	case protocol.DecisionProtocolOpenAI:
		parsed, err = decodeOpenAIDecisionResponse(req, body)
	case protocol.DecisionProtocolSystemOne:
		parsed, err = decodeSystemOneDecisionResponse(req, body)
	case protocol.DecisionProtocolGemini:
		parsed, err = decodeGeminiDecisionResponse(req, body)
	}
	parsed.LatencyMs = latencyMs
	if err != nil {
		return parsed, err
	}
	return parsed, nil
}

func classifyDecisionTransportError(ctx context.Context, err error) error {
	if errors.Is(err, ssrfguard.ErrRedirectDisallowed) {
		return &DecisionError{
			Kind:       DecisionErrSSRF,
			SafeDetail: "redirect disallowed",
			AdminMsg:   "出于安全限制，决策接口不允许 HTTP 重定向",
			Cause:      err,
		}
	}
	if errors.Is(err, ssrfguard.ErrSSRFBlocked) {
		return &DecisionError{
			Kind:       DecisionErrSSRF,
			SafeDetail: "blocked by ssrfguard",
			AdminMsg:   ssrfguard.AdminMessage(err),
			Cause:      err,
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &DecisionError{
			Kind:       DecisionErrTimeout,
			SafeDetail: "request timed out",
			AdminMsg:   "连接失败：请求超时（>3s）",
			Cause:      err,
		}
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return &DecisionError{
			Kind:       DecisionErrNetwork,
			SafeDetail: "transport canceled",
			AdminMsg:   "连接失败：请求连接被中断",
			Cause:      err,
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &DecisionError{
			Kind:       DecisionErrTimeout,
			SafeDetail: "network timeout",
			AdminMsg:   "连接失败：请求超时（>3s）",
			Cause:      err,
		}
	}
	return &DecisionError{
		Kind:       DecisionErrNetwork,
		SafeDetail: "network transport error",
		AdminMsg:   "连接失败：无法连接到目标地址，请检查 Base URL 与网络连通性",
		Cause:      err,
	}
}

func classifyDecisionHTTPStatusError(status int) error {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return &DecisionError{
			Kind:       DecisionErrAuth,
			StatusCode: status,
			SafeDetail: fmt.Sprintf("upstream auth failed (%d)", status),
			AdminMsg:   fmt.Sprintf("连接失败：API Key 鉴权失败（%d）", status),
		}
	case status == http.StatusNotFound:
		return &DecisionError{
			Kind:       DecisionErrNotFound,
			StatusCode: status,
			SafeDetail: "upstream returned 404",
			AdminMsg:   "连接失败：上游返回 404，请检查协议格式与 Base URL 是否匹配",
		}
	case status >= 400 && status < 500:
		return &DecisionError{
			Kind:       DecisionErrUpstream4x,
			StatusCode: status,
			SafeDetail: fmt.Sprintf("upstream returned %d", status),
			AdminMsg:   fmt.Sprintf("连接失败：上游返回 %d，请检查模型 ID 与协议格式", status),
		}
	default:
		return &DecisionError{
			Kind:       DecisionErrUpstream5x,
			StatusCode: status,
			SafeDetail: fmt.Sprintf("upstream returned %d", status),
			AdminMsg:   fmt.Sprintf("连接失败：上游服务不可用（%d）", status),
		}
	}
}

func isValidDecisionProb(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1
}

func validateProbMap(m map[string]float64) (map[string]float64, error) {
	if len(m) == 0 {
		return nil, nil
	}
	out := make(map[string]float64, len(m))
	for k, v := range m {
		if !isValidDecisionProb(v) {
			return nil, &DecisionError{
				Kind:       DecisionErrParse,
				SafeDetail: "probability value out of [0,1] or non-finite",
				AdminMsg:   "连接失败：上游返回的概率值无效",
			}
		}
		out[k] = v
	}
	return out, nil
}

func validateDecisionChoiceValue(q DecisionQuestion, choice string) error {
	if choice == "" {
		return &DecisionError{
			Kind:       DecisionErrParse,
			SafeDetail: "missing choice value",
			AdminMsg:   "连接失败：上游响应缺少选择题结果",
		}
	}
	for _, opt := range q.Choices {
		if strings.TrimSpace(opt.Value) == choice {
			return nil
		}
	}
	return &DecisionError{
		Kind:       DecisionErrParse,
		SafeDetail: "choice value not in allowed options",
		AdminMsg:   "连接失败：上游返回的选择题结果不在候选范围内",
	}
}

func validateDecisionScoreValue(q DecisionQuestion, score *float64) (float64, error) {
	if score == nil || math.IsNaN(*score) || math.IsInf(*score, 0) {
		return 0, &DecisionError{
			Kind:       DecisionErrParse,
			SafeDetail: "invalid or missing score value",
			AdminMsg:   "连接失败：上游响应缺少有效的评分值",
		}
	}
	maxScore := float64(len(q.ScoreLevels))
	if *score < 0 || *score > maxScore {
		return 0, &DecisionError{
			Kind:       DecisionErrParse,
			SafeDetail: "score value out of allowed scale bounds",
			AdminMsg:   "连接失败：上游返回的评分超出量表范围",
		}
	}
	return *score, nil
}

func decisionInputAsString(req DecisionRequest) (string, error) {
	if req.InputText != "" {
		return req.InputText, nil
	}
	if len(req.StructuredData) > 0 {
		raw, err := json.Marshal(req.StructuredData)
		if err != nil {
			return "", &DecisionError{
				Kind:       DecisionErrValidation,
				SafeDetail: "failed to marshal structured input",
				AdminMsg:   "决策输入编码失败",
				Cause:      err,
			}
		}
		return string(raw), nil
	}
	return "", nil
}

func clampNonNegInt64(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

func decisionScoreCriteriaStrings(levels []DecisionScoreLevel) []string {
	out := make([]string, 0, len(levels))
	for _, lvl := range levels {
		label := strings.TrimSpace(lvl.Label)
		desc := strings.TrimSpace(lvl.Description)
		switch {
		case label != "" && desc != "":
			out = append(out, label+": "+desc)
		case label != "":
			out = append(out, label)
		default:
			out = append(out, desc)
		}
	}
	return out
}

func sanitizeDecisionReasonCode(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "blocked"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 48 {
			break
		}
	}
	res := strings.Trim(b.String(), "_")
	if res == "" {
		return "blocked"
	}
	return res
}
