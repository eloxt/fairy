package llm

import (
	"encoding/json"
	"math"
	"strings"
)

type systemOneRequestBody struct {
	Model     string                       `json:"model"`
	State     any                          `json:"state"`
	Questions map[string]systemOneQuestion `json:"questions"`
}

type systemOneQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	Criteria     any    `json:"criteria,omitempty"`
}

func encodeSystemOneDecisionRequest(req DecisionRequest) ([]byte, map[string]string, error) {
	// Guardrail G1: state MUST NEVER be null (use StructuredData when non-empty, otherwise string including "").
	var state any = req.InputText
	if len(req.StructuredData) > 0 {
		state = req.StructuredData
	}

	questions := make(map[string]systemOneQuestion, len(req.Questions))
	for _, q := range req.Questions {
		name := strings.TrimSpace(q.Name)
		instr := strings.TrimSpace(q.Instructions)
		switch q.Type {
		case DecisionQuestionBinary:
			var criteria map[string]string
			t := strings.TrimSpace(q.TrueDescription)
			f := strings.TrimSpace(q.FalseDescription)
			if t != "" || f != "" {
				criteria = make(map[string]string, 2)
				if t != "" {
					criteria["true"] = t
				}
				if f != "" {
					criteria["false"] = f
				}
			}
			var criteriaAny any
			if len(criteria) > 0 {
				criteriaAny = criteria
			}
			questions[name] = systemOneQuestion{
				Type:         "noul",
				Instructions: instr,
				Criteria:     criteriaAny,
			}
		case DecisionQuestionChoice:
			criteria := make(map[string]string, len(q.Choices))
			for _, opt := range q.Choices {
				criteria[strings.TrimSpace(opt.Value)] = strings.TrimSpace(opt.Description)
			}
			questions[name] = systemOneQuestion{
				Type:         "choice",
				Instructions: instr,
				Criteria:     criteria,
			}
		case DecisionQuestionScore:
			questions[name] = systemOneQuestion{
				Type:         "score",
				Instructions: instr,
				Criteria:     decisionScoreCriteriaStrings(q.ScoreLevels),
			}
		}
	}

	body := systemOneRequestBody{
		Model:     strings.TrimSpace(req.Config.ModelID),
		State:     state,
		Questions: questions,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, nil, &DecisionError{
			Kind:       DecisionErrValidation,
			SafeDetail: "failed to encode systemone decision request",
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

type systemOneResponseBody struct {
	Answers map[string]systemOneAnswerItem `json:"answers"`
	Usage   *struct {
		InputTokens int64 `json:"input_tokens"`
	} `json:"usage"`
}

type systemOneAnswerItem struct {
	Type          string             `json:"type"`
	Noul          *float64           `json:"noul"`
	Choice        string             `json:"choice"`
	Value         string             `json:"value"`
	Probabilities map[string]float64 `json:"probabilities"`
	Score         *float64           `json:"score"`
	Confidence    *float64           `json:"confidence"`
}

func decodeSystemOneDecisionResponse(req DecisionRequest, body []byte) (DecisionResponse, error) {
	var parsed systemOneResponseBody
	if err := json.Unmarshal(body, &parsed); err != nil {
		return DecisionResponse{}, &DecisionError{
			Kind:       DecisionErrParse,
			SafeDetail: "invalid json from systemone endpoint",
			AdminMsg:   "连接失败：上游响应格式不符合 System One 协议",
			Cause:      err,
		}
	}
	if len(parsed.Answers) == 0 {
		return DecisionResponse{}, &DecisionError{
			Kind:       DecisionErrParse,
			SafeDetail: "empty answers map from systemone",
			AdminMsg:   "连接失败：上游响应缺少 answers 字段",
		}
	}

	out := DecisionResponse{
		Answers: make(map[string]DecisionAnswer, len(req.Questions)),
	}
	if parsed.Usage != nil {
		out.Usage = DecisionUsage{
			InputTokens: clampNonNegInt64(parsed.Usage.InputTokens),
		}
	}

	for _, q := range req.Questions {
		qName := strings.TrimSpace(q.Name)
		rawAns, ok := parsed.Answers[qName]
		if !ok {
			return DecisionResponse{}, &DecisionError{
				Kind:       DecisionErrParse,
				SafeDetail: "missing answer key from systemone",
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
			if rawAns.Noul == nil || !isValidDecisionProb(*rawAns.Noul) {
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
