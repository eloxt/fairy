package llm

import (
	"encoding/json"
	"strings"
)

type geminiDecisionRequestBody struct {
	Model     string                            `json:"model"`
	Input     string                            `json:"input"`
	Questions map[string]geminiDecisionQuestion `json:"questions"`
}

type geminiDecisionQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	Criteria     any    `json:"criteria,omitempty"`
}

type geminiNoulCriteria struct {
	TrueDescription  string `json:"true_description,omitempty"`
	FalseDescription string `json:"false_description,omitempty"`
}

func encodeGeminiDecisionRequest(req DecisionRequest) ([]byte, map[string]string, error) {
	inputStr, err := decisionInputAsString(req)
	if err != nil {
		return nil, nil, err
	}
	questions := make(map[string]geminiDecisionQuestion, len(req.Questions))
	for _, q := range req.Questions {
		name := strings.TrimSpace(q.Name)
		instr := strings.TrimSpace(q.Instructions)
		switch q.Type {
		case DecisionQuestionBinary:
			t := strings.TrimSpace(q.TrueDescription)
			f := strings.TrimSpace(q.FalseDescription)
			var criteriaAny any
			if t != "" || f != "" {
				criteriaAny = &geminiNoulCriteria{
					TrueDescription:  t,
					FalseDescription: f,
				}
			}
			questions[name] = geminiDecisionQuestion{
				Type:         "noul",
				Instructions: instr,
				Criteria:     criteriaAny,
			}
		case DecisionQuestionChoice:
			criteria := make(map[string]string, len(q.Choices))
			for _, opt := range q.Choices {
				criteria[strings.TrimSpace(opt.Value)] = strings.TrimSpace(opt.Description)
			}
			questions[name] = geminiDecisionQuestion{
				Type:         "choice",
				Instructions: instr,
				Criteria:     criteria,
			}
		case DecisionQuestionScore:
			questions[name] = geminiDecisionQuestion{
				Type:         "score",
				Instructions: instr,
				Criteria:     decisionScoreCriteriaStrings(q.ScoreLevels),
			}
		}
	}

	body := geminiDecisionRequestBody{
		Model:     strings.TrimSpace(req.Config.ModelID),
		Input:     inputStr,
		Questions: questions,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, nil, &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "failed to encode gemini decision request",
			AdminMsg:   "决策请求编码失败",
			Cause:      err,
		}
	}
	headers := map[string]string{}
	if key := strings.TrimSpace(req.Config.APIKey); key != "" {
		headers["x-goog-api-key"] = key
	}
	return raw, headers, nil
}

type geminiDecisionErrorBody struct {
	Error struct {
		Code    any    `json:"code"`
		Status  string `json:"status"`
		Message string `json:"message"`
		Details []struct {
			Reason string `json:"reason"`
			Code   string `json:"code"`
		} `json:"details"`
	} `json:"error"`
}

var geminiSafetyCodes = map[string]struct{}{
	"safety":             {},
	"prohibited_content": {},
	"blocklist":          {},
	"image_safety":       {},
	"content_blocked":    {},
}

func matchGeminiSafetyToken(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", false
	}
	if _, ok := geminiSafetyCodes[s]; ok {
		return s, true
	}
	return "", false
}

// tryDecodeGemini400SafetyBlock inspects ONLY structured error.code (when string),
// error.status, and error.details[].reason|code so ordinary invalid-argument errors
// mentioning "safety" in free-form error.message are never misclassified as safety blocks.
func tryDecodeGemini400SafetyBlock(req DecisionRequest, body []byte, latencyMs int64) (DecisionResponse, bool) {
	var parsed geminiDecisionErrorBody
	if err := json.Unmarshal(body, &parsed); err != nil {
		return DecisionResponse{}, false
	}
	candidates := make([]string, 0, 2+len(parsed.Error.Details)*2)
	if codeStr, ok := parsed.Error.Code.(string); ok {
		candidates = append(candidates, codeStr)
	}
	candidates = append(candidates, parsed.Error.Status)
	for _, d := range parsed.Error.Details {
		candidates = append(candidates, d.Reason, d.Code)
	}
	matched := ""
	for _, c := range candidates {
		if tok, ok := matchGeminiSafetyToken(c); ok {
			matched = tok
			break
		}
	}
	if matched == "" {
		return DecisionResponse{}, false
	}
	answers := make(map[string]DecisionAnswer, len(req.Questions))
	reason := "gemini_400_" + sanitizeDecisionReasonCode(matched)
	for _, q := range req.Questions {
		qName := strings.TrimSpace(q.Name)
		answers[qName] = DecisionAnswer{
			Name:             qName,
			Type:             q.Type,
			RefusedOrBlocked: true,
			RefusalReason:    reason,
		}
	}
	return DecisionResponse{
		Answers:   answers,
		LatencyMs: latencyMs,
	}, true
}

type geminiDecisionResponseBody struct {
	Answers        map[string]systemOneAnswerItem `json:"answers"`
	PromptFeedback *struct {
		BlockReason string `json:"block_reason"`
	} `json:"prompt_feedback"`
	Usage *struct {
		TotalInputTokens int64 `json:"total_input_tokens"`
		InputTokens      int64 `json:"input_tokens"`
	} `json:"usage"`
}

func decodeGeminiDecisionResponse(req DecisionRequest, body []byte) (DecisionResponse, error) {
	var parsed geminiDecisionResponseBody
	if err := json.Unmarshal(body, &parsed); err != nil {
		return DecisionResponse{}, &DecisionError{
			Kind:       DecisionErrParse,
			SafeDetail: "invalid json from gemini decisions endpoint",
			AdminMsg:   "连接失败：上游响应格式不符合 Gemini Decisions 协议",
			Cause:      err,
		}
	}

	out := DecisionResponse{
		Answers: make(map[string]DecisionAnswer, len(req.Questions)),
	}
	if parsed.Usage != nil {
		inTokens := clampNonNegInt64(parsed.Usage.TotalInputTokens)
		if inTokens == 0 && parsed.Usage.InputTokens > 0 {
			inTokens = clampNonNegInt64(parsed.Usage.InputTokens)
		}
		out.Usage = DecisionUsage{
			InputTokens: inTokens,
		}
	}

	blockReason := ""
	if parsed.PromptFeedback != nil {
		blockReason = strings.TrimSpace(parsed.PromptFeedback.BlockReason)
	}

	for _, q := range req.Questions {
		qName := strings.TrimSpace(q.Name)
		rawAns, ok := parsed.Answers[qName]
		if !ok {
			if blockReason != "" {
				out.Answers[qName] = DecisionAnswer{
					Name:             qName,
					Type:             q.Type,
					RefusedOrBlocked: true,
					RefusalReason:    "gemini_block_" + sanitizeDecisionReasonCode(blockReason),
				}
				continue
			}
			return DecisionResponse{}, &DecisionError{
				Kind:       DecisionErrParse,
				SafeDetail: "missing answer key from gemini decisions",
				AdminMsg:   "连接失败：上游响应缺少预期的问题答案",
			}
		}

		ans := DecisionAnswer{
			Name: qName,
			Type: q.Type,
		}
		if rawAns.Confidence != nil {
			if !isValidDecisionProb(*rawAns.Confidence) {
				return DecisionResponse{}, &DecisionError{
					Kind:       DecisionErrParse,
					SafeDetail: "invalid confidence value",
					AdminMsg:   "连接失败：上游返回的置信度无效",
				}
			}
			ans.Confidence = *rawAns.Confidence
		}
		probs, err := validateProbMap(rawAns.Probabilities)
		if err != nil {
			return DecisionResponse{}, err
		}
		ans.Probabilities = probs

		switch q.Type {
		case DecisionQuestionBinary:
			if rawAns.Noul == nil {
				if blockReason != "" {
					out.Answers[qName] = DecisionAnswer{
						Name:             qName,
						Type:             q.Type,
						RefusedOrBlocked: true,
						RefusalReason:    "gemini_block_" + sanitizeDecisionReasonCode(blockReason),
					}
					continue
				}
				return DecisionResponse{}, &DecisionError{
					Kind:       DecisionErrParse,
					SafeDetail: "invalid or missing noul probability",
					AdminMsg:   "连接失败：上游响应缺少有效的 noul 概率值",
				}
			}
			if !isValidDecisionProb(*rawAns.Noul) {
				return DecisionResponse{}, &DecisionError{
					Kind:       DecisionErrParse,
					SafeDetail: "invalid or missing noul probability",
					AdminMsg:   "连接失败：上游响应缺少有效的 noul 概率值",
				}
			}
			ans.TrueProbability = *rawAns.Noul
		case DecisionQuestionChoice:
			choice := strings.TrimSpace(rawAns.Choice)
			if choice == "" {
				choice = strings.TrimSpace(rawAns.Value)
			}
			if choice == "" && blockReason != "" {
				out.Answers[qName] = DecisionAnswer{
					Name:             qName,
					Type:             q.Type,
					RefusedOrBlocked: true,
					RefusalReason:    "gemini_block_" + sanitizeDecisionReasonCode(blockReason),
				}
				continue
			}
			if err := validateDecisionChoiceValue(q, choice); err != nil {
				return DecisionResponse{}, err
			}
			ans.Choice = choice
		case DecisionQuestionScore:
			if rawAns.Score == nil && blockReason != "" {
				out.Answers[qName] = DecisionAnswer{
					Name:             qName,
					Type:             q.Type,
					RefusedOrBlocked: true,
					RefusalReason:    "gemini_block_" + sanitizeDecisionReasonCode(blockReason),
				}
				continue
			}
			sc, err := validateDecisionScoreValue(q, rawAns.Score)
			if err != nil {
				return DecisionResponse{}, err
			}
			ans.Score = sc
		}
		out.Answers[qName] = ans
	}

	return out, nil
}
