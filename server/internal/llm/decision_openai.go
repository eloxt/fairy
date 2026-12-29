package llm

import (
	"encoding/json"
	"math"
	"strings"
)

type openaiDecisionRequestBody struct {
	Model     string                   `json:"model"`
	Input     string                   `json:"input"`
	Questions []openaiDecisionQuestion `json:"questions"`
}

type openaiDecisionQuestion struct {
	Type         string                       `json:"type"`
	Name         string                       `json:"name"`
	Instructions string                       `json:"instructions"`
	Choices      []openaiDecisionChoiceOption `json:"choices,omitempty"`
	Levels       []openaiDecisionScoreLevel   `json:"levels,omitempty"`
}

type openaiDecisionChoiceOption struct {
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
}

type openaiDecisionScoreLevel struct {
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
}

func mergeBinaryCriteriaIntoInstructions(instructions, trueDesc, falseDesc string) string {
	base := strings.TrimSpace(instructions)
	t := strings.TrimSpace(trueDesc)
	f := strings.TrimSpace(falseDesc)
	if t == "" && f == "" {
		return base
	}
	var b strings.Builder
	b.WriteString(base)
	if t != "" {
		b.WriteString("\nTrue: ")
		b.WriteString(t)
	}
	if f != "" {
		b.WriteString("\nFalse: ")
		b.WriteString(f)
	}
	return b.String()
}

func encodeOpenAIDecisionRequest(req DecisionRequest) ([]byte, map[string]string, error) {
	inputStr, err := decisionInputAsString(req)
	if err != nil {
		return nil, nil, err
	}
	questions := make([]openaiDecisionQuestion, 0, len(req.Questions))
	for _, q := range req.Questions {
		name := strings.TrimSpace(q.Name)
		switch q.Type {
		case DecisionQuestionBinary:
			questions = append(questions, openaiDecisionQuestion{
				Type:         "predicate",
				Name:         name,
				Instructions: mergeBinaryCriteriaIntoInstructions(q.Instructions, q.TrueDescription, q.FalseDescription),
			})
		case DecisionQuestionChoice:
			choices := make([]openaiDecisionChoiceOption, 0, len(q.Choices))
			for _, opt := range q.Choices {
				choices = append(choices, openaiDecisionChoiceOption{
					Value:       strings.TrimSpace(opt.Value),
					Description: strings.TrimSpace(opt.Description),
				})
			}
			questions = append(questions, openaiDecisionQuestion{
				Type:         "choice",
				Name:         name,
				Instructions: strings.TrimSpace(q.Instructions),
				Choices:      choices,
			})
		case DecisionQuestionScore:
			levels := make([]openaiDecisionScoreLevel, 0, len(q.ScoreLevels))
			for _, lvl := range q.ScoreLevels {
				levels = append(levels, openaiDecisionScoreLevel{
					Label:       strings.TrimSpace(lvl.Label),
					Description: strings.TrimSpace(lvl.Description),
				})
			}
			questions = append(questions, openaiDecisionQuestion{
				Type:         "score",
				Name:         name,
				Instructions: strings.TrimSpace(q.Instructions),
				Levels:       levels,
			})
		}
	}

	body := openaiDecisionRequestBody{
		Model:     strings.TrimSpace(req.Config.ModelID),
		Input:     inputStr,
		Questions: questions,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, nil, &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "failed to encode openai decision request",
			AdminMsg:   "决策请求编码失败",
			Cause:      err,
		}
	}
	headers := map[string]string{}
	if key := strings.TrimSpace(req.Config.APIKey); key != "" {
		headers["Authorization"] = "Bearer " + key
	}
	return raw, headers, nil
}

type openaiDecisionResponseBody struct {
	Answers []openaiDecisionAnswerItem `json:"answers"`
	Usage   *struct {
		InputTokens        int64 `json:"input_tokens"`
		InputTokensDetails *struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
	} `json:"usage"`
}

type openaiDecisionAnswerItem struct {
	Type          string             `json:"type"`
	Name          string             `json:"name"`
	Probability   *float64           `json:"probability"`
	Choice        string             `json:"choice"`
	Value         string             `json:"value"`
	Probabilities map[string]float64 `json:"probabilities"`
	Score         *float64           `json:"score"`
	Confidence    *float64           `json:"confidence"`
	Refusal       string             `json:"refusal"`
	Reason        string             `json:"reason"`
}

func decodeOpenAIDecisionResponse(req DecisionRequest, body []byte) (DecisionResponse, error) {
	var parsed openaiDecisionResponseBody
	if err := json.Unmarshal(body, &parsed); err != nil {
		return DecisionResponse{}, &DecisionError{
			Kind:       DecisionErrParse,
			SafeDetail: "invalid json from openai decisions endpoint",
			AdminMsg:   "连接失败：上游响应格式不符合 OpenAI Decisions 协议",
			Cause:      err,
		}
	}

	byName := make(map[string]openaiDecisionAnswerItem, len(parsed.Answers))
	for _, ans := range parsed.Answers {
		name := strings.TrimSpace(ans.Name)
		if name != "" {
			byName[name] = ans
		}
	}
	singleUnnamed := len(req.Questions) == 1 && len(parsed.Answers) == 1 && strings.TrimSpace(parsed.Answers[0].Name) == ""

	out := DecisionResponse{
		Answers: make(map[string]DecisionAnswer, len(req.Questions)),
	}
	if parsed.Usage != nil {
		totalIn := clampNonNegInt64(parsed.Usage.InputTokens)
		var cached int64
		if parsed.Usage.InputTokensDetails != nil {
			cached = clampNonNegInt64(parsed.Usage.InputTokensDetails.CachedTokens)
		}
		if cached > totalIn {
			cached = totalIn
		}
		out.Usage = DecisionUsage{
			InputTokens:       totalIn,
			CachedInputTokens: cached,
		}
	}

	for _, q := range req.Questions {
		qName := strings.TrimSpace(q.Name)
		rawAns, ok := byName[qName]
		if !ok && singleUnnamed {
			rawAns = parsed.Answers[0]
			ok = true
		}
		if !ok {
			return DecisionResponse{}, &DecisionError{
				Kind:       DecisionErrParse,
				SafeDetail: "missing answer for question",
				AdminMsg:   "连接失败：上游响应缺少预期的问题答案",
			}
		}

		if strings.EqualFold(strings.TrimSpace(rawAns.Type), "refusal") || strings.TrimSpace(rawAns.Refusal) != "" {
			out.Answers[qName] = DecisionAnswer{
				Name:             qName,
				Type:             q.Type,
				RefusedOrBlocked: true,
				RefusalReason:    "openai_refusal",
			}
			continue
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
			if rawAns.Probability == nil || !isValidDecisionProb(*rawAns.Probability) {
				return DecisionResponse{}, &DecisionError{
					Kind:       DecisionErrParse,
					SafeDetail: "invalid or missing predicate probability",
					AdminMsg:   "连接失败：上游响应缺少有效的概率值",
				}
			}
			ans.TrueProbability = *rawAns.Probability
		case DecisionQuestionChoice:
			choice := strings.TrimSpace(rawAns.Choice)
			if choice == "" {
				choice = strings.TrimSpace(rawAns.Value)
			}
			if choice == "" {
				return DecisionResponse{}, &DecisionError{
					Kind:       DecisionErrParse,
					SafeDetail: "missing choice value",
					AdminMsg:   "连接失败：上游响应缺少选择题结果",
				}
			}
			ans.Choice = choice
		case DecisionQuestionScore:
			if rawAns.Score == nil || math.IsNaN(*rawAns.Score) || math.IsInf(*rawAns.Score, 0) {
				return DecisionResponse{}, &DecisionError{
					Kind:       DecisionErrParse,
					SafeDetail: "invalid or missing score value",
					AdminMsg:   "连接失败：上游响应缺少有效的评分值",
				}
			}
			ans.Score = *rawAns.Score
		}
		out.Answers[qName] = ans
	}

	return out, nil
}
